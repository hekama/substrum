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

func TestLiveTestAndAdminMachineDebugViews(t *testing.T) {
	t.Run("LiveTestPage renders SSE and HTMX table", func(t *testing.T) {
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
			`26-12-2026 09:45`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("LiveTestPage HTML missing %q", want)
			}
		}
	})

	t.Run("empty debug strip renders Ingen maskindata (24h)", func(t *testing.T) {
		var buf bytes.Buffer
		if err := views.AdminMachineDebugContent(views.MachineDebugData{}).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render empty AdminMachineDebugContent: %v", err)
		}
		if !strings.Contains(buf.String(), "Ingen maskindata (24h)") {
			t.Fatalf("empty debug box missing 'Ingen maskindata (24h)': %s", buf.String())
		}
	})

	t.Run("Batchlogg renders machine debug strip ONLY for admin users", func(t *testing.T) {
		wsData := views.WorkspaceData{
			SelectedLine: "B02",
			ActiveTab:    "operator",
			MachineDebug: views.MachineDebugData{
				Machines: []views.MachineDebugGroup{
					{
						MachineID: "line-1",
						Metrics: []views.MachineMetricItem{
							{Metric: "brix", Value: "10.52"},
							{Metric: "cpm", Value: "415"},
							{Metric: "temp_c", Value: "4.1"},
						},
					},
				},
				LatestReading: "2026-12-26 13:50:00",
			},
		}

		// Admin receives debug box
		adminCtx := auth.WithUser(context.Background(), &auth.User{ID: 1, Name: "Admin", Role: "admin", IsAdmin: true})
		var adminBuf bytes.Buffer
		if err := views.BatchesWorkspace(wsData).Render(adminCtx, &adminBuf); err != nil {
			t.Fatalf("render admin workspace: %v", err)
		}
		adminHTML := adminBuf.String()
		for _, want := range []string{"ADMIN DEBUG", `/partials/admin/machine-debug`, "line-1", "10.52", "415", "machine_event"} {
			if !strings.Contains(adminHTML, want) {
				t.Errorf("admin Batchlogg HTML missing %q", want)
			}
		}

		// Non-admin (op1) must NOT receive debug box markup at all
		opCtx := auth.WithUser(context.Background(), &auth.User{ID: 2, Name: "Op1", Role: "op1", IsAdmin: false})
		var opBuf bytes.Buffer
		if err := views.BatchesWorkspace(wsData).Render(opCtx, &opBuf); err != nil {
			t.Fatalf("render op1 workspace: %v", err)
		}
		opHTML := opBuf.String()
		for _, forbid := range []string{"ADMIN DEBUG", `/partials/admin/machine-debug`, `id="admin-machine-debug"`} {
			if strings.Contains(opHTML, forbid) {
				t.Errorf("non-admin Batchlogg HTML must NOT contain %q", forbid)
			}
		}
	})

	t.Run("GET /partials/admin/machine-debug returns 403 for non-admin users", func(t *testing.T) {
		mux := http.NewServeMux()
		registerIngestRoutes(mux, nil, events.NewBroker(), "secret")

		opReq := httptest.NewRequest(http.MethodGet, "/partials/admin/machine-debug", nil).WithContext(
			auth.WithUser(context.Background(), &auth.User{ID: 2, Name: "Op1", Role: "op1", IsAdmin: false}),
		)
		opRec := httptest.NewRecorder()
		mux.ServeHTTP(opRec, opReq)
		if opRec.Code != http.StatusForbidden {
			t.Fatalf("non-admin partial status = %d, want 403", opRec.Code)
		}
	})
}

func TestIngestNotifySSEAndMachineDebugDBIntegration(t *testing.T) {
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

	machineID := "line-jsonb-test"
	var insertedIDs []int64
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		for _, id := range insertedIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE id = $1`, id)
		}
	}()

	// Verify machine_telemetry table no longer exists
	var regclass *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.machine_telemetry')::text`).Scan(&regclass); err != nil {
		t.Fatalf("check regclass: %v", err)
	}
	if regclass != nil && *regclass != "" {
		t.Fatalf("machine_telemetry should be dropped, found %q", *regclass)
	}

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

	// 2. POST grouped telemetry event to /api/ingest
	body1 := `{"machine_id":"` + machineID + `","event_type":"telemetry","payload":{"brix":10.52,"cpm":415,"temp_c":4.1}}`
	postReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/ingest", strings.NewReader(body1))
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

	var created1 ingestEventResponse
	if err := json.NewDecoder(postResp.Body).Decode(&created1); err != nil {
		t.Fatalf("decode ingest response: %v", err)
	}
	if created1.ID <= 0 || created1.MachineID != machineID || created1.EventType != "telemetry" {
		t.Fatalf("unexpected ingest response: %+v", created1)
	}
	insertedIDs = append(insertedIDs, created1.ID)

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
	if !strings.Contains(dataLine, machineID) {
		t.Fatalf("SSE data line missing machine_id: %q", dataLine)
	}

	// 4. POST a separate brix-only update event -> latest debug query must merge brix=11.00 with cpm=415 & temp_c=4.1
	body2 := `{"machine_id":"` + machineID + `","event_type":"brix","payload":{"brix":11.00,"state":"running"}}`
	postReq2, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/ingest", strings.NewReader(body2))
	postReq2.Header.Set("Content-Type", "application/json")
	postReq2.Header.Set("X-API-Key", "test-ingest-secret")
	postResp2, err := http.DefaultClient.Do(postReq2)
	if err != nil {
		t.Fatalf("POST /api/ingest 2: %v", err)
	}
	defer postResp2.Body.Close()
	var created2 ingestEventResponse
	_ = json.NewDecoder(postResp2.Body).Decode(&created2)
	insertedIDs = append(insertedIDs, created2.ID)

	// 5. Verify GET /partials/admin/machine-debug returns merged latest values for admin
	adminReq := httptest.NewRequest(http.MethodGet, "/partials/admin/machine-debug", nil).WithContext(
		auth.WithUser(ctx, &auth.User{ID: 1, Name: "Admin", Role: "admin", IsAdmin: true}),
	)
	adminRec := httptest.NewRecorder()
	mux.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin partial status = %d, want 200", adminRec.Code)
	}
	html := adminRec.Body.String()
	for _, want := range []string{"ADMIN DEBUG", machineID, "brix:", "11", "cpm:", "415", "temp_c:", "4.1", "state:", "running"} {
		if !strings.Contains(html, want) {
			t.Errorf("admin machine-debug HTML missing %q: %s", want, html)
		}
	}
}
