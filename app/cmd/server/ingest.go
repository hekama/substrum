package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/views"
)

type ingestEventRequest struct {
	MachineID string          `json:"machine_id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

type ingestEventResponse struct {
	ID        int64     `json:"id"`
	MachineID string    `json:"machine_id"`
	EventType string    `json:"event_type"`
	CreatedAt time.Time `json:"created_at"`
}

func registerIngestRoutes(mux *http.ServeMux, pool *pgxpool.Pool, broker *events.Broker, ingestAPIKey string) {
	mux.HandleFunc("POST /api/ingest", makeIngestHandler(pool, strings.TrimSpace(ingestAPIKey)))
	mux.HandleFunc("GET /events", makeMachineEventsSSEHandler(broker, 25*time.Second))

	mux.HandleFunc("GET /live-test", func(w http.ResponseWriter, r *http.Request) {
		rows, err := queryLatestMachineEvents(r.Context(), pool, 20)
		if err != nil {
			log.Printf("query machine events: %v", err)
			http.Error(w, "Databasfel vid hämtning av maskinhändelser", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.LiveTestPage(rows).Render(r.Context(), w); err != nil {
			log.Printf("render live-test: %v", err)
		}
	})

	mux.HandleFunc("GET /partials/machine-events", func(w http.ResponseWriter, r *http.Request) {
		rows, err := queryLatestMachineEvents(r.Context(), pool, 20)
		if err != nil {
			log.Printf("query machine events partial: %v", err)
			http.Error(w, "Databasfel vid hämtning av maskinhändelser", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.MachineEventsTable(rows).Render(r.Context(), w); err != nil {
			log.Printf("render machine events table: %v", err)
		}
	})
}

func makeIngestHandler(pool *pgxpool.Pool, apiKey string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if apiKey == "" {
			writeJSONError(w, http.StatusServiceUnavailable, "ingest api key is not configured")
			return
		}

		provided := r.Header.Get("X-API-Key")
		if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(apiKey)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req ingestEventRequest
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}

		machineID := strings.TrimSpace(req.MachineID)
		eventType := strings.TrimSpace(req.EventType)
		if machineID == "" || eventType == "" {
			writeJSONError(w, http.StatusBadRequest, "machine_id and event_type are required")
			return
		}

		payloadBytes := bytes.TrimSpace(req.Payload)
		if len(payloadBytes) == 0 || bytes.Equal(payloadBytes, []byte("null")) {
			payloadBytes = []byte("{}")
		} else if !json.Valid(payloadBytes) {
			writeJSONError(w, http.StatusBadRequest, "payload must be valid JSON")
			return
		}

		var id int64
		var createdAt time.Time
		err := pool.QueryRow(
			r.Context(),
			`INSERT INTO machine_events (machine_id, event_type, payload)
			 VALUES ($1, $2, $3::jsonb)
			 RETURNING id, created_at`,
			machineID,
			eventType,
			string(payloadBytes),
		).Scan(&id, &createdAt)
		if err != nil {
			log.Printf("insert machine_event (%s/%s): %v", machineID, eventType, err)
			writeJSONError(w, http.StatusInternalServerError, "failed to store machine event")
			return
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(ingestEventResponse{
			ID:        id,
			MachineID: machineID,
			EventType: eventType,
			CreatedAt: createdAt.UTC(),
		})
	}
}

func makeMachineEventsSSEHandler(broker *events.Broker, keepalive time.Duration) http.HandlerFunc {
	if keepalive <= 0 {
		keepalive = 25 * time.Second
	}
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "SSE stöds inte av servern", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsubscribe := broker.Subscribe()
		defer unsubscribe()

		if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
			return
		}
		flusher.Flush()

		ticker := time.NewTicker(keepalive)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case payload := <-ch:
				clean := strings.ReplaceAll(strings.ReplaceAll(payload, "\r", ""), "\n", " ")
				if _, err := fmt.Fprintf(w, "event: machine_event\ndata: %s\n\n", clean); err != nil {
					return
				}
				flusher.Flush()
			case <-ticker.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

func queryLatestMachineEvents(ctx context.Context, pool *pgxpool.Pool, limit int) ([]views.MachineEventRow, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := pool.Query(
		ctx,
		`SELECT id,
		        machine_id,
		        event_type,
		        COALESCE(payload, '{}'::jsonb),
		        to_char(created_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD HH24:MI:SS')
		 FROM machine_events
		 ORDER BY created_at DESC, id DESC
		 LIMIT $1`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query latest machine_events: %w", err)
	}
	defer rows.Close()

	var list []views.MachineEventRow
	for rows.Next() {
		var ev views.MachineEventRow
		var payloadRaw []byte
		if err := rows.Scan(&ev.ID, &ev.MachineID, &ev.EventType, &payloadRaw, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan machine_event: %w", err)
		}
		ev.Payload = formatCompactJSON(payloadRaw)
		list = append(list, ev)
	}
	return list, rows.Err()
}

func formatCompactJSON(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "{}"
	}
	var out bytes.Buffer
	if err := json.Compact(&out, trimmed); err != nil {
		return string(trimmed)
	}
	return out.String()
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
