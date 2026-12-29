package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestComputeOdometerSuggestion(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }

	t.Run("calculates zero-based delta when latest >= start without leaking raw odometer", func(t *testing.T) {
		prod, hint := computeOdometerSuggestion(i64(10000), i64(12450))
		if prod != "2450" {
			t.Fatalf("produced = %q, want 2450", prod)
		}
		if strings.Contains(hint, "12450") || strings.Contains(hint, "10000") {
			t.Fatalf("hint must not leak raw odometer counts: %q", hint)
		}
		if !strings.Contains(hint, "2450") {
			t.Fatalf("unexpected hint: %q", hint)
		}
	})

	t.Run("calculates seamless Part 2 display_total and frozen closed batches", func(t *testing.T) {
		// Active Part 2: display_start=11234, start=111234, latest=115000 -> part=3766, total=15000
		p2 := computeOdometer(11234, i64(111234), nil, i64(115000))
		if p2.PartProduced == nil || *p2.PartProduced != 3766 {
			t.Fatalf("part_produced = %v, want 3766", p2.PartProduced)
		}
		if p2.DisplayTotal == nil || *p2.DisplayTotal != 15000 || p2.Produced != "15000" {
			t.Fatalf("display_total = %v / %q, want 15000", p2.DisplayTotal, p2.Produced)
		}

		// Closed Part 1: frozen at end_count=111234 even when latest=130000
		closed1 := computeOdometer(0, i64(100000), i64(111234), i64(130000))
		if closed1.DisplayTotal == nil || *closed1.DisplayTotal != 11234 || closed1.Produced != "11234" {
			t.Fatalf("closed Part 1 = %+v, want frozen 11234", closed1)
		}

		// Closed Part 2: frozen at end_count=120000 even when latest=130000
		closed2 := computeOdometer(11234, i64(111234), i64(120000), i64(130000))
		if closed2.PartProduced == nil || *closed2.PartProduced != 8766 {
			t.Fatalf("closed Part 2 part_produced = %v, want 8766", closed2.PartProduced)
		}
		if closed2.DisplayTotal == nil || *closed2.DisplayTotal != 20000 || closed2.Produced != "20000" {
			t.Fatalf("closed Part 2 display_total = %v, want 20000", closed2.DisplayTotal)
		}
	})

	t.Run("blank with hint when counter reset (latest < start)", func(t *testing.T) {
		prod, hint := computeOdometerSuggestion(i64(10000), i64(500))
		if prod != "" {
			t.Fatalf("produced = %q, want empty on counter reset", prod)
		}
		if hint == "" {
			t.Fatal("expected non-empty manual entry hint")
		}
	})

	t.Run("blank with hint when start or latest missing", func(t *testing.T) {
		if prod, hint := computeOdometerSuggestion(nil, i64(10000)); prod != "" || hint == "" {
			t.Fatalf("nil start = (%q, %q)", prod, hint)
		}
		if prod, hint := computeOdometerSuggestion(i64(10000), nil); prod != "" || hint == "" {
			t.Fatalf("nil latest = (%q, %q)", prod, hint)
		}
	})
}

func TestOdometerStartSnapshotAndTimkontrollDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	testLine := "T" + suffix[:4]
	artNo := "ODO-" + suffix
	var shiftID, articleID int64
	var batchIDs []int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM stops WHERE line = $1`, testLine)
		for _, id := range batchIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, id)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE machine_id = $1`, testLine)
	}()

	// Setup isolated test article and active shift on testLine
	err = pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, brix_nominal, co2_nominal, bb_days)
		 VALUES ($1, 'Odometer Test Dryck', 'Godkänd', TRUE, 10.50, 5.20, 365)
		 RETURNING id`,
		artNo,
	).Scan(&articleID)
	if err != nil {
		t.Fatalf("insert test article: %v", err)
	}

	err = pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ($1, 'FM', $2, 'active', '{"Date":"2026-12-26","Shift_Type":"FM"}'::jsonb)
		 RETURNING id`,
		testLine, "261226-"+testLine+"-FM",
	).Scan(&shiftID)
	if err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	broker := events.NewBroker()
	docs := newDocumentRenderer("../../templates/documents")
	registerIngestRoutes(mux, pool, broker, "odo-secret")
	registerBatchRoutes(mux, pool, hub, docs)

	postTotalCans := func(total int64) {
		t.Helper()
		body := fmt.Sprintf(`{"machine_id":%q,"event_type":"telemetry","payload":{"total_cans":%d}}`, testLine, total)
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "odo-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/ingest total_cans=%d status=%d body=%s", total, rec.Code, rec.Body.String())
		}
	}

	// Step 0: No telemetry yet -> GetLatestTotalCans returns (nil, nil), batch starts normally with start_count = NULL
	if got, err := GetLatestTotalCans(ctx, pool, testLine); err != nil || got != nil {
		t.Fatalf("GetLatestTotalCans with no data = (%v, %v), want (nil, nil)", got, err)
	}
	if _, err := startBatchFromForm(ctx, pool, testLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("start batch without telemetry should not block: %v", err)
	}
	var nullBatchID int64
	var nullSC *int64
	if err := pool.QueryRow(ctx, `SELECT id, start_count FROM batches WHERE line = $1 AND status = 'active'`, testLine).Scan(&nullBatchID, &nullSC); err != nil {
		t.Fatalf("query null start_count batch: %v", err)
	}
	batchIDs = append(batchIDs, nullBatchID)
	if nullSC != nil {
		t.Fatalf("start_count without telemetry = %d, want NULL", *nullSC)
	}
	// Close first batch so we can test starting with odometer telemetry
	if _, err := pool.Exec(ctx, `UPDATE batches SET status = 'completed', ended_at = NOW() WHERE id = $1`, nullBatchID); err != nil {
		t.Fatalf("close first batch: %v", err)
	}

	// Step 1: Post total_cans = 10000
	postTotalCans(10000)

	// Step 2: Start batch -> batches.start_count must snapshot 10000
	if _, err := startBatchFromForm(ctx, pool, testLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("startBatchFromForm with telemetry: %v", err)
	}
	var batchID int64
	var snappedStart *int64
	if err := pool.QueryRow(ctx, `SELECT id, start_count FROM batches WHERE line = $1 AND status = 'active'`, testLine).Scan(&batchID, &snappedStart); err != nil {
		t.Fatalf("query snapped start_count: %v", err)
	}
	batchIDs = append(batchIDs, batchID)
	if snappedStart == nil || *snappedStart != 10000 {
		t.Fatalf("batches.start_count = %v, want 10000", snappedStart)
	}

	// Step 3: Post total_cans = 12450
	postTotalCans(12450)

	// Step 4: Open timkontroll form & /batches/{id}/odometer -> produced pre-filled with 2450
	formReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d?view=mobile", batchID), nil)
	formRec := httptest.NewRecorder()
	mux.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusOK {
		t.Fatalf("GET mobile batch view = %d, want 200", formRec.Code)
	}
	if !strings.Contains(formRec.Body.String(), `name="cur_amount"`) || !strings.Contains(formRec.Body.String(), `value="2450"`) {
		t.Fatalf("timkontroll form missing pre-filled value=\"2450\"")
	}

	// Step 5: Save timkontroll with 2450, then post total_cans = 15000
	ctrlForm := url.Values{
		"time":       {"14:00"},
		"cur_amount": {"2450"},
		"brix":       {"10.52"},
		"taste":      {"OK"},
	}
	saveReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls?view=mobile", batchID), strings.NewReader(ctrlForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST control status = %d, want 200: %s", saveRec.Code, saveRec.Body.String())
	}

	postTotalCans(15000)

	// Verify saved historical QC row STILL shows 2450, while new form pre-fills 5000
	formReq2 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d?view=mobile", batchID), nil)
	formRec2 := httptest.NewRecorder()
	mux.ServeHTTP(formRec2, formReq2)
	html2 := formRec2.Body.String()
	if !strings.Contains(html2, "2450 st") {
		t.Errorf("historical saved QC row no longer shows 2450 st")
	}
	if !strings.Contains(html2, `value="5000"`) {
		t.Errorf("new timkontroll form did not pre-fill 5000 after total_cans=15000")
	}

	// Verify /batches/{id}/odometer JSON endpoint returns produced="5000"
	odoReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d/odometer", batchID), nil)
	odoRec := httptest.NewRecorder()
	mux.ServeHTTP(odoRec, odoReq)
	if odoRec.Code != http.StatusOK {
		t.Fatalf("GET /odometer = %d, want 200", odoRec.Code)
	}
	var odoResp struct {
		StartCount      *int64 `json:"start_count"`
		LatestTotalCans *int64 `json:"latest_total_cans"`
		Produced        string `json:"produced"`
	}
	if err := json.NewDecoder(odoRec.Body).Decode(&odoResp); err != nil {
		t.Fatalf("decode /odometer JSON: %v", err)
	}
	if odoResp.Produced != "5000" || odoResp.StartCount == nil || *odoResp.StartCount != 10000 {
		t.Fatalf("unexpected /odometer response: %+v", odoResp)
	}

	// Step 6: Edit display_start_count via POST /batches/{id}/update — must update display_start_count
	// and NEVER overwrite raw hardware odometer batches.start_count (10000).
	updForm := url.Values{"display_start_count": {"1000"}}
	updReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/update", batchID), strings.NewReader(updForm.Encode()))
	updReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusNoContent {
		t.Fatalf("POST /update display_start_count = %d, want 204", updRec.Code)
	}

	var rawStartAfter *int64
	var dispStartAfter int64
	if err := pool.QueryRow(ctx, `SELECT start_count, display_start_count FROM batches WHERE id = $1`, batchID).Scan(&rawStartAfter, &dispStartAfter); err != nil {
		t.Fatalf("query start_count/display_start_count: %v", err)
	}
	if rawStartAfter == nil || *rawStartAfter != 10000 {
		t.Fatalf("raw batches.start_count was mutated to %v, want 10000", rawStartAfter)
	}
	if dispStartAfter != 1000 {
		t.Fatalf("batches.display_start_count = %d, want 1000", dispStartAfter)
	}

	odoReq2 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d/odometer", batchID), nil)
	odoRec2 := httptest.NewRecorder()
	mux.ServeHTTP(odoRec2, odoReq2)
	var odoResp2 struct {
		Produced string `json:"produced"`
	}
	_ = json.NewDecoder(odoRec2.Body).Decode(&odoResp2)
	if odoResp2.Produced != "6000" {
		t.Fatalf("after updating display_start_count to 1000, produced = %q, want 6000", odoResp2.Produced)
	}

	// Step 7: Counter reset (total_cans < start_count) leaves pre-fill blank with hint
	postTotalCans(500)
	odoReq3 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d/odometer", batchID), nil)
	odoRec3 := httptest.NewRecorder()
	mux.ServeHTTP(odoRec3, odoReq3)
	var odoResp3 struct {
		Produced string `json:"produced"`
		Hint     string `json:"hint"`
	}
	_ = json.NewDecoder(odoRec3.Body).Decode(&odoResp3)
	if odoResp3.Produced != "" || odoResp3.Hint == "" {
		t.Fatalf("counter reset /odometer = %+v, want empty produced with hint", odoResp3)
	}
}

func TestBuildBatchLiveStatus(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	f64 := func(v float64) *float64 { return &v }

	brixSpec := production.ParseNumericTarget("0.70", production.BrixToleranceDown, production.BrixToleranceUp, "")

	t.Run("uses odometer delta, rounds percentage, caps at 100, evaluates live Brix", func(t *testing.T) {
		batch := views.BatchDetail{
			ID:                 10,
			Line:               "B02",
			OrderAmount:        60000,
			OdometerStartCount: i64(10000),
			BrixSpec:           brixSpec,
		}
		got := buildBatchLiveStatus(batch, 500, i64(12700), f64(0.72))
		// 2700 * 100 / 60000 = 4.5 -> rounds to 5
		if got.Produced != 2700 || got.Percent != 5 {
			t.Fatalf("got produced=%d pct=%d, want 2700 / 5", got.Produced, got.Percent)
		}
		if !got.HasLiveBrix || got.LiveBrixText != "0.72" || got.BrixOut {
			t.Fatalf("unexpected live brix state: %+v", got)
		}

		// Out-of-spec Brix and capped 100%
		over := buildBatchLiveStatus(batch, 500, i64(80000), f64(1.40))
		if over.Produced != 70000 || over.Percent != 100 {
			t.Fatalf("capped produced=%d pct=%d, want 70000 / 100", over.Produced, over.Percent)
		}
		if !over.HasLiveBrix || over.LiveBrixText != "1.40" || !over.BrixOut {
			t.Fatalf("expected out-of-spec brix warning, got %+v", over)
		}
	})

	t.Run("falls back cleanly when odometer missing or counter reset", func(t *testing.T) {
		// start_count == nil
		b1 := views.BatchDetail{ID: 11, Line: "B02", OrderAmount: 20000, BrixSpec: brixSpec}
		s1 := buildBatchLiveStatus(b1, 5000, i64(15000), nil)
		if s1.Produced != 5000 || s1.Percent != 25 || s1.HasLiveBrix {
			t.Fatalf("nil start fallback = %+v", s1)
		}

		// counter reset (latest < start_count)
		b2 := views.BatchDetail{ID: 12, Line: "B02", OrderAmount: 20000, OdometerStartCount: i64(10000), BrixSpec: brixSpec}
		s2 := buildBatchLiveStatus(b2, 4000, i64(500), nil)
		if s2.Produced != 4000 || s2.Percent != 20 {
			t.Fatalf("counter reset fallback = %+v", s2)
		}
	})
}

func TestSingleSharedEventsSourceAndActiveOnlySSE(t *testing.T) {
	ws := views.WorkspaceData{
		SelectedLine: "B02",
		ActiveTab:    "operator",
		ActiveShift: &views.ShiftSummary{
			ID: 1, ShiftRef: "261226-B02-FM", Line: "B02", ShiftType: "FM", Status: "active",
		},
		ActiveBatch: &views.BatchDetail{
			ID: 77, Line: "B02", BatchNumber: "1451426122026", BancoArt: "14514",
			ArticleName: "Test Dryck", Status: "active", OrderAmount: 60000,
			LiveStatus: views.BatchLiveStatus{
				BatchID: 77, MachineID: "B02", OrderAmount: 60000, Produced: 15000, Percent: 25,
				HasLiveBrix: true, LiveBrixText: "0.72", BrixOut: false,
			},
		},
		FinishedBatches: []views.FinishedBatchItem{
			{ID: 76, BatchNumber: "1451425122026", BancoArt: "14514", ArticleName: "Finished"},
		},
		QueuedOrders: []views.OrderRow{
			{ID: 200, BancoArt: "14515", Name: "Planned Next", Amount: 30000, Line: "B02", Status: "Planerad"},
		},
	}

	adminCtx := auth.WithUser(context.Background(), &auth.User{ID: 1, Name: "Admin", Role: "admin", IsAdmin: true})
	var buf bytes.Buffer
	if err := views.BatchesWorkspace(ws).Render(adminCtx, &buf); err != nil {
		t.Fatalf("render workspace: %v", err)
	}
	html := buf.String()

	// Exactly ONE EventSource('/events') even when both AdminMachineDebugBox and ActiveBatchCard are present
	if got := strings.Count(html, "new EventSource('/events')"); got != 1 {
		t.Fatalf("EventSource('/events') count = %d, want 1", got)
	}
	// Only the active batch card gets the live-status HTMX trigger (not completed or planned batches)
	if got := strings.Count(html, `hx-trigger="batch-live-refresh"`); got != 1 {
		t.Fatalf("batch-live-refresh trigger count = %d, want 1", got)
	}
	if !strings.Contains(html, `/partials/batches/77/live-status`) {
		t.Errorf("missing HTMX live-status endpoint on active batch card")
	}
	if strings.Contains(html, `/partials/batches/76/live-status`) {
		t.Errorf("completed batch must NOT wire live-status SSE")
	}
}

func TestActiveBatchLiveStatusPartialDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	testLine := "L" + suffix[:4]
	artNo := "LIVE-" + suffix
	var articleID, shiftID, batchID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE machine_id = $1`, testLine)
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, brix_nominal, co2_nominal, bb_days)
		 VALUES ($1, 'Live Progress Dryck', 'Godkänd', TRUE, 0.70, 5.00, 365) RETURNING id`,
		artNo,
	).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ($1, 'FM', $2, 'active', '{"Date":"2026-12-26","Shift_Type":"FM"}'::jsonb) RETURNING id`,
		testLine, "261226-"+testLine+"-FM",
	).Scan(&shiftID); err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	broker := events.NewBroker()
	docs := newDocumentRenderer("../../templates/documents")
	registerIngestRoutes(mux, pool, broker, "live-secret")
	registerBatchRoutes(mux, pool, hub, docs)

	postEvent := func(payload string) {
		t.Helper()
		body := fmt.Sprintf(`{"machine_id":%q,"event_type":"telemetry","payload":%s}`, testLine, payload)
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "live-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/ingest status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// Start with total_cans = 10000 and create active batch with Order_Amount = 60000
	postEvent(`{"total_cans":10000}`)
	if _, err := startBatchFromForm(ctx, pool, testLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("startBatchFromForm: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, testLine).Scan(&batchID); err != nil {
		t.Fatalf("find active batch: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE batches SET extra = extra || '{"Order_Amount": 60000}'::jsonb WHERE id = $1`, batchID); err != nil {
		t.Fatalf("set Order_Amount: %v", err)
	}

	// 1. In-spec Brix (0.72) and total_cans = 25000 -> 15 000 / 60 000 st (25%)
	postEvent(`{"total_cans":25000,"brix":0.72}`)
	req1 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", batchID), nil)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET live-status 1 = %d, want 200", rec1.Code)
	}
	html1 := rec1.Body.String()
	for _, want := range []string{"15 000 / 60 000 st", "(25%)", "width:25%", "Live Brix:", "0.72", `data-brix-warning="false"`} {
		if !strings.Contains(html1, want) {
			t.Errorf("live-status 1 missing %q in:\n%s", want, html1)
		}
	}

	// 2. Out-of-spec Brix (1.40) and total_cans = 30000 -> 20 000 / 60 000 st (33%) + warning active
	postEvent(`{"total_cans":30000,"brix":1.40}`)
	req2 := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", batchID), nil)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET live-status 2 = %d, want 200", rec2.Code)
	}
	html2 := rec2.Body.String()
	for _, want := range []string{"20 000 / 60 000 st", "(33%)", "width:33%", "Live Brix:", "1.40", `data-brix-warning="true"`} {
		if !strings.Contains(html2, want) {
			t.Errorf("live-status 2 missing %q in:\n%s", want, html2)
		}
	}
}

func TestHandoverZeroBasedCountersAndFreezeDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	testLine := "H" + suffix[:4]
	artNo := "HND-" + suffix
	var articleID, shiftID, orderID int64
	var batchIDs []int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM stops WHERE line = $1`, testLine)
		for _, id := range batchIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, id)
		}
		if orderID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM production_orders WHERE id = $1`, orderID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE machine_id = $1`, testLine)
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, brix_nominal, co2_nominal, bb_days)
		 VALUES ($1, 'Handover Test Dryck', 'Godkänd', TRUE, 0.70, 5.00, 365) RETURNING id`,
		artNo,
	).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}
	now := swedishNow()
	year, week := now.ISOWeek()
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO production_orders (article_id, banco_art, name, amount, result, line, status, week, year, sort_order)
		 VALUES ($1, $2, 'Handover Test Dryck', 60000, 0, $3, 'Planerad', $4, $5, 1) RETURNING id`,
		articleID, artNo, testLine, week, year,
	).Scan(&orderID); err != nil {
		t.Fatalf("insert test order: %v", err)
	}
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ($1, 'FM', $2, 'active', '{"Date":"2026-12-26","Shift_Type":"FM"}'::jsonb) RETURNING id`,
		testLine, "261226-"+testLine+"-FM",
	).Scan(&shiftID); err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	broker := events.NewBroker()
	docs := newDocumentRenderer("../../templates/documents")
	registerIngestRoutes(mux, pool, broker, "hnd-secret")
	registerBatchRoutes(mux, pool, hub, docs)

	postTotalCans := func(total int64) {
		t.Helper()
		body := fmt.Sprintf(`{"machine_id":%q,"event_type":"telemetry","payload":{"total_cans":%d}}`, testLine, total)
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "hnd-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/ingest %d status=%d body=%s", total, rec.Code, rec.Body.String())
		}
	}

	getOdo := func(batchID int64) OdometerResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d/odometer", batchID), nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /batches/%d/odometer = %d", batchID, rec.Code)
		}
		var out OdometerResult
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode odometer JSON: %v", err)
		}
		return out
	}

	// Step 1: total_cans = 100000 -> start Part 1 -> start_count = 100000, display_start_count = 0
	postTotalCans(100000)
	if _, err := startBatchFromForm(ctx, pool, testLine, url.Values{
		"order_id":  {fmt.Sprintf("%d", orderID)},
		"banco_art": {artNo},
	}); err != nil {
		t.Fatalf("start Part 1: %v", err)
	}

	var part1ID int64
	var p1Start, p1End *int64
	var p1DispStart int64
	if err := pool.QueryRow(
		ctx,
		`SELECT id, start_count, end_count, display_start_count FROM batches WHERE line = $1 AND status = 'active'`,
		testLine,
	).Scan(&part1ID, &p1Start, &p1End, &p1DispStart); err != nil {
		t.Fatalf("query Part 1: %v", err)
	}
	batchIDs = append(batchIDs, part1ID)
	if p1Start == nil || *p1Start != 100000 || p1End != nil || p1DispStart != 0 {
		t.Fatalf("Part 1 init = start:%v end:%v display_start:%d, want 100000 / nil / 0", p1Start, p1End, p1DispStart)
	}

	// Step 2: total_cans = 111234 -> Part 1 live total & timkontroll pre-fill = 11234
	postTotalCans(111234)
	odo1 := getOdo(part1ID)
	if odo1.DisplayStartCount != 0 || odo1.PartProduced == nil || *odo1.PartProduced != 11234 || odo1.DisplayTotal == nil || *odo1.DisplayTotal != 11234 || odo1.Produced != "11234" {
		t.Fatalf("Part 1 odometer at 111234 = %+v", odo1)
	}
	mob1Req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d?view=mobile", part1ID), nil)
	mob1Rec := httptest.NewRecorder()
	mux.ServeHTTP(mob1Rec, mob1Req)
	if !strings.Contains(mob1Rec.Body.String(), `value="11234"`) {
		t.Errorf("Part 1 timkontroll form did not pre-fill 11234")
	}

	// Step 3: Trigger Överlämna at total_cans = 111234 -> Part 1 end_count=111234, Part 2 start_count=111234 & display_start_count=11234
	hoReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/finish", part1ID), strings.NewReader(url.Values{"handover": {"true"}}.Encode()))
	hoReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hoRec := httptest.NewRecorder()
	mux.ServeHTTP(hoRec, hoReq)
	if hoRec.Code != http.StatusSeeOther {
		t.Fatalf("handover status = %d, want 303: %s", hoRec.Code, hoRec.Body.String())
	}

	var p1Status string
	if err := pool.QueryRow(ctx, `SELECT status, end_count FROM batches WHERE id = $1`, part1ID).Scan(&p1Status, &p1End); err != nil {
		t.Fatalf("query Part 1 after handover: %v", err)
	}
	if p1Status != "completed" || p1End == nil || *p1End != 111234 {
		t.Fatalf("Part 1 after handover = status:%s end_count:%v, want completed / 111234", p1Status, p1End)
	}

	var part2ID int64
	var p2Start, p2End *int64
	var p2DispStart int64
	if err := pool.QueryRow(
		ctx,
		`SELECT id, start_count, end_count, display_start_count FROM batches WHERE line = $1 AND status = 'active'`,
		testLine,
	).Scan(&part2ID, &p2Start, &p2End, &p2DispStart); err != nil {
		t.Fatalf("query Part 2 created by handover: %v", err)
	}
	batchIDs = append(batchIDs, part2ID)
	if part2ID == part1ID || p2Start == nil || *p2Start != 111234 || p2End != nil || p2DispStart != 11234 {
		t.Fatalf("Part 2 after handover = id:%d start:%v end:%v display_start:%d, want !=%d / 111234 / nil / 11234", part2ID, p2Start, p2End, p2DispStart, part1ID)
	}

	// Step 4: total_cans = 115000 -> Part 1 stays frozen at 11234; Part 2 shows Starträkneverk 11 234, live total & timkontroll = 15000 (part_produced = 3766)
	postTotalCans(115000)
	odo1Frozen := getOdo(part1ID)
	if odo1Frozen.DisplayTotal == nil || *odo1Frozen.DisplayTotal != 11234 {
		t.Fatalf("Part 1 must remain frozen at 11234 after 115000, got %+v", odo1Frozen)
	}

	odo2 := getOdo(part2ID)
	if odo2.DisplayStartCount != 11234 || odo2.PartProduced == nil || *odo2.PartProduced != 3766 || odo2.DisplayTotal == nil || *odo2.DisplayTotal != 15000 || odo2.Produced != "15000" {
		t.Fatalf("Part 2 odometer at 115000 = %+v, want dispStart=11234 part=3766 total=15000", odo2)
	}

	live2Req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", part2ID), nil)
	live2Rec := httptest.NewRecorder()
	mux.ServeHTTP(live2Rec, live2Req)
	if live2Rec.Code != http.StatusOK || !strings.Contains(live2Rec.Body.String(), "15 000 / 60 000 st") || !strings.Contains(live2Rec.Body.String(), "(25%)") {
		t.Fatalf("Part 2 live-status at 115000 = %d:\n%s", live2Rec.Code, live2Rec.Body.String())
	}

	mob2Req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d?view=mobile", part2ID), nil)
	mob2Rec := httptest.NewRecorder()
	mux.ServeHTTP(mob2Rec, mob2Req)
	mob2HTML := mob2Rec.Body.String()
	if !strings.Contains(mob2HTML, "11 234") || !strings.Contains(mob2HTML, `value="15000"`) {
		t.Errorf("Part 2 mobile view missing Starträkneverk 11 234 or pre-filled 15000")
	}
	if strings.Contains(mob2HTML, "111 234") || strings.Contains(mob2HTML, "111234") {
		t.Errorf("Part 2 operator view must NOT expose raw odometer start_count 111234")
	}

	// Step 5: Trigger Slutför batch at total_cans = 120000 -> Part 2 freezes end_count = 120000 (display_total = 20000) even after total_cans = 130000
	postTotalCans(120000)
	finReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/finish", part2ID), strings.NewReader(url.Values{
		"handover":       {"false"},
		"order_finished": {"true"},
	}.Encode()))
	finReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	finRec := httptest.NewRecorder()
	mux.ServeHTTP(finRec, finReq)
	if finRec.Code != http.StatusSeeOther {
		t.Fatalf("finish Part 2 status = %d, want 303: %s", finRec.Code, finRec.Body.String())
	}

	postTotalCans(130000)
	var p2Status string
	if err := pool.QueryRow(ctx, `SELECT status, end_count FROM batches WHERE id = $1`, part2ID).Scan(&p2Status, &p2End); err != nil {
		t.Fatalf("query Part 2 after finish: %v", err)
	}
	if p2Status != "completed" || p2End == nil || *p2End != 120000 {
		t.Fatalf("Part 2 after finish = status:%s end_count:%v, want completed / 120000", p2Status, p2End)
	}
	odo2Frozen := getOdo(part2ID)
	if odo2Frozen.PartProduced == nil || *odo2Frozen.PartProduced != 8766 || odo2Frozen.DisplayTotal == nil || *odo2Frozen.DisplayTotal != 20000 {
		t.Fatalf("Part 2 must stay frozen at 20000 after 130000, got %+v", odo2Frozen)
	}
	live2FrozenReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", part2ID), nil)
	live2FrozenRec := httptest.NewRecorder()
	mux.ServeHTTP(live2FrozenRec, live2FrozenReq)
	if !strings.Contains(live2FrozenRec.Body.String(), "20 000 / 60 000 st") {
		t.Errorf("Part 2 live-status must remain frozen at 20 000 / 60 000 st, got:\n%s", live2FrozenRec.Body.String())
	}
}

func TestCounterResetWarningAndAdminSyncOdometerDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	testLine := "S" + suffix[:4]
	artNo := "SYN-" + suffix
	var articleID, shiftID, batchID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM machine_events WHERE machine_id = $1`, testLine)
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, brix_nominal, co2_nominal, bb_days)
		 VALUES ($1, 'Sync Odometer Test', 'Godkänd', TRUE, 0.70, 5.00, 365) RETURNING id`,
		artNo,
	).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ($1, 'FM', $2, 'active', '{"Date":"2026-12-26","Shift_Type":"FM"}'::jsonb) RETURNING id`,
		testLine, "261226-"+testLine+"-FM",
	).Scan(&shiftID); err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	broker := events.NewBroker()
	docs := newDocumentRenderer("../../templates/documents")
	registerIngestRoutes(mux, pool, broker, "syn-secret")
	registerBatchRoutes(mux, pool, hub, docs)

	postTotalCans := func(total int64) {
		t.Helper()
		body := fmt.Sprintf(`{"machine_id":%q,"event_type":"telemetry","payload":{"total_cans":%d}}`, testLine, total)
		req := httptest.NewRequest(http.MethodPost, "/api/ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "syn-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/ingest %d status=%d", total, rec.Code)
		}
	}

	adminCtx := auth.WithUser(ctx, &auth.User{ID: 1, Name: "Admin", Role: "admin", IsAdmin: true})
	opCtx := auth.WithUser(ctx, &auth.User{ID: 2, Name: "QA Viewer", Role: "qa", IsAdmin: false})

	// 1. Start batch at 60000 with Order_Amount 50000, log 4000 cans in a QC row, then simulate counter reset to 15000
	postTotalCans(60000)
	if _, err := startBatchFromForm(ctx, pool, testLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("start batch: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, testLine).Scan(&batchID); err != nil {
		t.Fatalf("find active batch: %v", err)
	}
	_, _ = pool.Exec(ctx, `UPDATE batches SET extra = extra || '{"Order_Amount": 50000}'::jsonb WHERE id = $1`, batchID)
	_, _ = pool.Exec(ctx, `INSERT INTO batch_controls (batch_id, extra) VALUES ($1, '{"Cur_Amount": 4000}'::jsonb)`, batchID)

	postTotalCans(15000)

	// 2. Non-admin sees warning chip "Räkneverk nollställt" but NO "Synka räkneverk" button
	opLiveReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", batchID), nil).WithContext(opCtx)
	opLiveRec := httptest.NewRecorder()
	mux.ServeHTTP(opLiveRec, opLiveReq)
	opHTML := opLiveRec.Body.String()
	if !strings.Contains(opHTML, "Räkneverk nollställt") {
		t.Fatalf("operator live-status missing Räkneverk nollställt warning:\n%s", opHTML)
	}
	if strings.Contains(opHTML, "Synka räkneverk") {
		t.Errorf("operator live-status must NOT show admin-only Synka räkneverk button")
	}

	// 3. Non-admin calling POST /batches/{id}/sync-odometer gets 403 Forbidden
	opSyncReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/sync-odometer", batchID), nil).WithContext(opCtx)
	opSyncRec := httptest.NewRecorder()
	mux.ServeHTTP(opSyncRec, opSyncReq)
	if opSyncRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin sync-odometer status = %d, want 403", opSyncRec.Code)
	}

	// 4. Admin sees both warning chip AND "Synka räkneverk" button
	admLiveReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", batchID), nil).WithContext(adminCtx)
	admLiveRec := httptest.NewRecorder()
	mux.ServeHTTP(admLiveRec, admLiveReq)
	admHTML := admLiveRec.Body.String()
	if !strings.Contains(admHTML, "Räkneverk nollställt") || !strings.Contains(admHTML, "Synka räkneverk") {
		t.Fatalf("admin live-status missing warning or sync button:\n%s", admHTML)
	}

	// 5. Admin calls POST /batches/{id}/sync-odometer -> re-baselines start_count=15000, preserves logged 4000 in display_start_count
	admSyncReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/sync-odometer", batchID), nil).WithContext(adminCtx)
	admSyncRec := httptest.NewRecorder()
	mux.ServeHTTP(admSyncRec, admSyncReq)
	if admSyncRec.Code != http.StatusOK {
		t.Fatalf("admin sync-odometer status = %d, want 200: %s", admSyncRec.Code, admSyncRec.Body.String())
	}
	syncHTML := admSyncRec.Body.String()
	if strings.Contains(syncHTML, "Räkneverk nollställt") {
		t.Errorf("warning chip should disappear after sync:\n%s", syncHTML)
	}
	if !strings.Contains(syncHTML, "4 000 / 50 000 st") {
		t.Errorf("expected preserved 4 000 / 50 000 st after sync, got:\n%s", syncHTML)
	}

	// 6. New telemetry total_cans = 16500 -> live total seamlessly advances to 5500 (4000 + 1500)
	postTotalCans(16500)
	afterReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/partials/batches/%d/live-status", batchID), nil).WithContext(adminCtx)
	afterRec := httptest.NewRecorder()
	mux.ServeHTTP(afterRec, afterReq)
	if !strings.Contains(afterRec.Body.String(), "5 500 / 50 000 st") || !strings.Contains(afterRec.Body.String(), "(11%)") {
		t.Fatalf("expected 5 500 / 50 000 st (11%%) after sync + 1500 cans, got:\n%s", afterRec.Body.String())
	}
}
