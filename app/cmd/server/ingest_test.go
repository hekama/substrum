package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/views"
)

func TestIngestAPIAuthAndValidation(t *testing.T) {
	t.Run("unset INGEST_API_KEY fails closed with 503", func(t *testing.T) {
		h := makeIngestHandler(nil, "")
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(`{"machine_id":"line-1","event_type":"status"}`))
		req.Header.Set("X-API-Key", "anything")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("missing or invalid X-API-Key returns 401", func(t *testing.T) {
		h := makeIngestHandler(nil, "secret-key")
		for _, hdr := range []string{"", "wrong-key"} {
			req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(`{"machine_id":"line-1","event_type":"status"}`))
			if hdr != "" {
				req.Header.Set("X-API-Key", hdr)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("key=%q status = %d, want 401", hdr, rec.Code)
			}
		}
	})

	t.Run("missing required fields returns 400", func(t *testing.T) {
		h := makeIngestHandler(nil, "secret-key")
		for _, body := range []string{`{}`, `{"machine_id":"line-1"}`, `{"event_type":"status"}`, `not-json`} {
			req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(body))
			req.Header.Set("X-API-Key", "secret-key")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body=%q status = %d, want 400", body, rec.Code)
			}
		}
	})

	t.Run("/api/ingest bypasses OAuth while /events and /live-test require auth", func(t *testing.T) {
		authSvc := auth.NewService(auth.Config{
			AppBaseURL:    "http://localhost:8080",
			DevAuthBypass: false,
		}, nil, nil)

		mux := http.NewServeMux()
		registerIngestRoutes(mux, nil, events.NewBroker(), "secret-key")
		handler := authSvc.RequireAuth(mux)

		// /api/ingest without session cookie reaches API key check (401 JSON, not 303 /login)
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(`{"machine_id":"line-1","event_type":"status"}`))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" {
			t.Fatalf("/api/ingest unauth = %d loc=%q, want 401 without redirect", rec.Code, rec.Header().Get("Location"))
		}

		// /live-test without session cookie redirects to /login
		req2 := httptest.NewRequest(http.MethodGet, "/live-test", nil)
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusSeeOther || rec2.Header().Get("Location") != "/login" {
			t.Fatalf("/live-test unauth = %d loc=%q, want 303 /login", rec2.Code, rec2.Header().Get("Location"))
		}

		// /events SSE without session cookie returns 401
		req3 := httptest.NewRequest(http.MethodGet, "/events", nil)
		req3.Header.Set("Accept", "text/event-stream")
		rec3 := httptest.NewRecorder()
		handler.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusUnauthorized {
			t.Fatalf("/events unauth = %d, want 401", rec3.Code)
		}
	})
}

func TestLiveTestViewsRender(t *testing.T) {
	rows := []views.MachineEventRow{
		{ID: 42, MachineID: "line-1", EventType: "status", Payload: `{"cpm":420,"state":"running"}`, CreatedAt: "2026-12-26 09:45:00"},
	}
	var buf bytes.Buffer
	if err := views.LiveTestPage(rows).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render LiveTestPage: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`new EventSource('/events')`,
		`hx-get="/partials/machine-events"`,
		`machine_event`,
		`line-1`,
		`status`,
		`420`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("LiveTestPage HTML missing %q", want)
		}
	}
}

func TestIngestNotifySSEAndPartialDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	var insertedID int64
	defer func() {
		if insertedID > 0 {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanCancel()
			_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE id = $1`, insertedID)
		}
	}()

	broker := events.NewBroker()
	if err := broker.StartPostgresListener(ctx, dbURL); err != nil {
		t.Fatalf("start broker listener: %v", err)
	}

	mux := http.NewServeMux()
	registerIngestRoutes(mux, pool, broker, "test-ingest-secret")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Connect SSE client to GET /events
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect /events: %v", err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(firstLine, ": connected") {
		t.Fatalf("initial SSE line = %q err=%v", firstLine, err)
	}
	_, _ = reader.ReadString('\n')

	// 2. POST /api/ingest with valid API key
	body := `{"machine_id":"line-1","event_type":"status","payload":{"state":"running","cpm":420}}`
	postReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/ingest", strings.NewReader(body))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("X-API-Key", "test-ingest-secret")
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("POST /api/ingest: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/ingest status = %d, want 201", postResp.StatusCode)
	}

	var created ingestEventResponse
	if err := json.NewDecoder(postResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode ingest response: %v", err)
	}
	if created.ID <= 0 || created.MachineID != "line-1" || created.EventType != "status" {
		t.Fatalf("unexpected ingest response: %+v", created)
	}
	insertedID = created.ID

	// 3. Confirm GET /events immediately emits event: machine_event with metadata JSON
	evLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE event line: %v", err)
	}
	dataLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE data line: %v", err)
	}
	if strings.TrimSpace(evLine) != "event: machine_event" {
		t.Fatalf("SSE event line = %q, want event: machine_event", evLine)
	}
	if !strings.HasPrefix(dataLine, "data: ") {
		t.Fatalf("SSE data line = %q", dataLine)
	}
	var notif struct {
		ID        int64  `json:"id"`
		MachineID string `json:"machine_id"`
		EventType string `json:"event_type"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(dataLine), "data: ")), &notif); err != nil {
		t.Fatalf("unmarshal SSE data JSON: %v (line=%q)", err, dataLine)
	}
	if notif.ID != created.ID || notif.MachineID != "line-1" || notif.EventType != "status" || notif.CreatedAt == "" {
		t.Fatalf("unexpected SSE notification metadata: %+v", notif)
	}

	// 4. Confirm GET /partials/machine-events renders the inserted row
	partResp, err := http.Get(srv.URL + "/partials/machine-events")
	if err != nil {
		t.Fatalf("GET /partials/machine-events: %v", err)
	}
	defer partResp.Body.Close()
	if partResp.StatusCode != http.StatusOK {
		t.Fatalf("partial status = %d, want 200", partResp.StatusCode)
	}
	var partBuf bytes.Buffer
	_, _ = partBuf.ReadFrom(partResp.Body)
	if !strings.Contains(partBuf.String(), "line-1") || !strings.Contains(partBuf.String(), "420") {
		t.Fatalf("partial HTML missing inserted event: %s", partBuf.String())
	}
}
