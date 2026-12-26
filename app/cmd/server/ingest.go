package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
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

	// Admin-only live machine debug partial for the Batchlogg header (backed directly by machine_events JSONB)
	mux.Handle("GET /partials/admin/machine-debug", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dbg, err := queryLatestMachineDebug(r.Context(), pool)
		if err != nil {
			log.Printf("query machine debug: %v", err)
			http.Error(w, "Databasfel vid hämtning av maskindata", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.AdminMachineDebugContent(dbg).Render(r.Context(), w); err != nil {
			log.Printf("render machine debug: %v", err)
		}
	})))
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
			case msg := <-ch:
				evName := strings.TrimSpace(msg.Event)
				if evName == "" {
					evName = events.EventMachineEvent
				}
				clean := strings.ReplaceAll(strings.ReplaceAll(msg.Data, "\r", ""), "\n", " ")
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, clean); err != nil {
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

func queryLatestMachineDebug(ctx context.Context, pool *pgxpool.Pool) (views.MachineDebugData, error) {
	const sql = `
		WITH recent AS (
			SELECT machine_id, payload, created_at
			FROM machine_events
			WHERE created_at > NOW() - INTERVAL '24 hours'
		)
		SELECT DISTINCT ON (r.machine_id, kv.key)
			r.machine_id,
			kv.key AS metric,
			kv.value #>> '{}' AS val,
			r.created_at
		FROM recent r,
		LATERAL jsonb_each(r.payload) AS kv(key, value)
		WHERE jsonb_typeof(kv.value) IN ('number', 'string')
		ORDER BY r.machine_id, kv.key, r.created_at DESC
	`
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return views.MachineDebugData{}, fmt.Errorf("query latest machine_events metrics: %w", err)
	}
	defer rows.Close()

	var out views.MachineDebugData
	var latestTime time.Time
	groupIdx := map[string]int{}

	for rows.Next() {
		var machineID, metric, val string
		var ts time.Time
		if err := rows.Scan(&machineID, &metric, &val, &ts); err != nil {
			return views.MachineDebugData{}, fmt.Errorf("scan machine_events metric: %w", err)
		}
		if ts.After(latestTime) {
			latestTime = ts
		}
		idx, exists := groupIdx[machineID]
		if !exists {
			idx = len(out.Machines)
			groupIdx[machineID] = idx
			out.Machines = append(out.Machines, views.MachineDebugGroup{MachineID: machineID})
		}
		out.Machines[idx].Metrics = append(out.Machines[idx].Metrics, views.MachineMetricItem{
			Metric: metric,
			Value:  val,
		})
	}
	if err := rows.Err(); err != nil {
		return views.MachineDebugData{}, err
	}

	if !latestTime.IsZero() {
		loc, err := time.LoadLocation("Europe/Stockholm")
		if err == nil {
			latestTime = latestTime.In(loc)
		}
		out.LatestReading = latestTime.Format("2006-01-02 15:04:05")
	}
	return out, nil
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

// GetLatestTotalCans returns the most recent numeric payload->>'total_cans' reading
// for machineID from machine_events, or (nil, nil) if no telemetry exists yet.
func GetLatestTotalCans(ctx context.Context, q dbQuerier, machineID string) (*int64, error) {
	id := strings.TrimSpace(machineID)
	if id == "" {
		return nil, nil
	}
	var total int64
	err := q.QueryRow(
		ctx,
		`SELECT ((payload->>'total_cans')::numeric)::bigint
		 FROM machine_events
		 WHERE machine_id = $1
		   AND payload ? 'total_cans'
		   AND jsonb_typeof(payload->'total_cans') = 'number'
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`,
		id,
	).Scan(&total)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest total_cans for %q: %w", id, err)
	}
	return &total, nil
}

// GetLatestBrix returns the most recent numeric payload->>'brix' reading
// for machineID from machine_events, or (nil, nil) if no reading exists yet.
func GetLatestBrix(ctx context.Context, q dbQuerier, machineID string) (*float64, error) {
	id := strings.TrimSpace(machineID)
	if id == "" {
		return nil, nil
	}
	var brix float64
	err := q.QueryRow(
		ctx,
		`SELECT (payload->>'brix')::double precision
		 FROM machine_events
		 WHERE machine_id = $1
		   AND payload ? 'brix'
		   AND jsonb_typeof(payload->'brix') = 'number'
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`,
		id,
	).Scan(&brix)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest brix for %q: %w", id, err)
	}
	return &brix, nil
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
