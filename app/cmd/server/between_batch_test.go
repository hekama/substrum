package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/views"
)

func TestBetweenBatchCardRendersAutoSaveDropdowns(t *testing.T) {
	phases := []views.LookupOption{
		{Code: "changeover", Label: "Sortbyte", SortOrder: 10},
		{Code: "startup", Label: "Uppstart", SortOrder: 20},
		{Code: "shutdown", Label: "Avslut", SortOrder: 30},
	}
	activities := []views.LookupOption{
		{Code: "rinse", Label: "Sköljning", SortOrder: 10},
		{Code: "cip_hot_water", Label: "CIP varmvatten", SortOrder: 20},
		{Code: "cip_caustic", Label: "CIP med lut", SortOrder: 30},
	}

	t.Run("renders auto-saving PATCH dropdowns when open between-batch stop exists", func(t *testing.T) {
		var buf bytes.Buffer
		active := &views.BetweenBatchStopView{
			ID:            55,
			Line:          "B02",
			PhaseCode:     "changeover",
			PhaseLabel:    "Sortbyte",
			ActivityCode:  "rinse",
			ActivityLabel: "Sköljning",
			StartTime:     "10:42",
		}
		if err := views.BetweenBatchCard("B02", active, phases, activities).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render BetweenBatchCard: %v", err)
		}
		html := buf.String()
		for _, want := range []string{
			`Ingen aktiv batch på B02`,
			`hx-patch="/machines/B02/between-batch-stop"`,
			`hx-trigger="change"`,
			`hx-target="#between-batch-save-status"`,
			`name="phase"`,
			`name="activity"`,
			`value="changeover" selected`,
			`Sortbyte`,
			`value="rinse" selected`,
			`Sköljning`,
			`sedan 10:42`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("BetweenBatchCard missing %q", want)
			}
		}
		// Must have NO Start/Stop/Save submit buttons
		if strings.Contains(html, `<button`) {
			t.Errorf("BetweenBatchCard should auto-save on change with no buttons, got:\n%s", html)
		}
	})

	t.Run("renders compact empty-state without dropdowns when no open between-batch stop exists", func(t *testing.T) {
		var buf bytes.Buffer
		if err := views.BetweenBatchCard("B02", nil, phases, activities).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render empty BetweenBatchCard: %v", err)
		}
		html := buf.String()
		if !strings.Contains(html, `Ingen aktiv batch på B02`) {
			t.Errorf("empty card missing heading")
		}
		if strings.Contains(html, `hx-patch=`) {
			t.Errorf("empty card must not render PATCH dropdown form when no stop is open")
		}
	})
}

func TestListLookupOptionsAndAutoBetweenBatchStopDBIntegration(t *testing.T) {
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

	// 1. Verify seeded lookup_options ordering and is_active = false filtering
	inactiveCode := fmt.Sprintf("inactive_%d", time.Now().UnixNano()%1000000)
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM lookup_options WHERE code = $1`, inactiveCode)
	}()

	if _, err := pool.Exec(
		ctx,
		`INSERT INTO lookup_options (category, code, label, sort_order, is_active)
		 VALUES ('between_batch_phase', $1, 'Inaktiv fas', 5, FALSE)`,
		inactiveCode,
	); err != nil {
		t.Fatalf("insert inactive lookup option: %v", err)
	}

	phases, err := ListLookupOptions(ctx, pool, "between_batch_phase")
	if err != nil {
		t.Fatalf("ListLookupOptions phase: %v", err)
	}
	if len(phases) < 3 || phases[0].Code != "changeover" || phases[0].Label != "Sortbyte" ||
		phases[1].Code != "startup" || phases[2].Code != "shutdown" {
		t.Fatalf("unexpected phase order: %+v", phases)
	}
	for _, p := range phases {
		if p.Code == inactiveCode {
			t.Fatalf("inactive lookup option %q must not be returned", inactiveCode)
		}
	}

	activities, err := ListLookupOptions(ctx, pool, "between_batch_activity")
	if err != nil {
		t.Fatalf("ListLookupOptions activity: %v", err)
	}
	if len(activities) < 3 || activities[0].Code != "rinse" || activities[0].Label != "Sköljning" ||
		activities[1].Code != "cip_hot_water" || activities[2].Code != "cip_caustic" {
		t.Fatalf("unexpected activity order: %+v", activities)
	}

	// 2. Test PATCH validation (invalid phase, invalid activity, inactive code, invalid line -> 400)
	//    and a valid HTTP PATCH update (200 + HTMX "Sparat" snippet + DB row updated).
	mux := http.NewServeMux()
	hub := events.NewHub()
	docs := newDocumentRenderer("../../templates/documents")
	registerBatchRoutes(mux, pool, hub, docs)

	for _, tc := range []struct {
		name string
		path string
		form url.Values
	}{
		{
			name: "invalid phase",
			path: "/machines/B02/between-batch-stop",
			form: url.Values{"phase": {"bogus"}, "activity": {"rinse"}},
		},
		{
			name: "invalid activity",
			path: "/machines/B02/between-batch-stop",
			form: url.Values{"phase": {"changeover"}, "activity": {"bogus"}},
		},
		{
			name: "inactive phase option",
			path: "/machines/B02/between-batch-stop",
			form: url.Values{"phase": {inactiveCode}, "activity": {"rinse"}},
		},
		{
			name: "invalid machine line",
			path: "/machines/INVALID/between-batch-stop",
			form: url.Values{"phase": {"changeover"}, "activity": {"rinse"}},
		},
	} {
		req := httptest.NewRequest(http.MethodPatch, tc.path, strings.NewReader(tc.form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s (%s) status = %d, want 400", tc.path, tc.name, rec.Code)
		}
	}

	// Valid HTTP PATCH update on a dedicated open between-batch stop on P01
	var httpStopID int64
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO stops (batch_id, line, started_at, ended_at, stop_type, reason, phase_code, activity_code, extra)
		 VALUES (NULL, 'P01', NOW() + interval '5 seconds', NULL, 'Sortbyte', 'Sortbyte - Sköljning', 'changeover', 'rinse', '{"Start":"10:00","between_batch":true}'::jsonb)
		 RETURNING id`,
	).Scan(&httpStopID); err != nil {
		t.Fatalf("insert test open between-batch stop on P01: %v", err)
	}
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM stops WHERE id = $1`, httpStopID)
	}()

	validForm := url.Values{"phase": {"startup"}, "activity": {"cip_hot_water"}}
	validReq := httptest.NewRequest(http.MethodPatch, "/machines/P01/between-batch-stop", strings.NewReader(validForm.Encode()))
	validReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	validRec := httptest.NewRecorder()
	mux.ServeHTTP(validRec, validReq)
	if validRec.Code != http.StatusOK {
		t.Fatalf("valid PATCH /machines/P01/between-batch-stop status = %d, want 200 (body=%q)", validRec.Code, validRec.Body.String())
	}
	if !strings.Contains(validRec.Body.String(), "Sparat") {
		t.Fatalf("valid PATCH response missing 'Sparat' HTMX badge, got: %q", validRec.Body.String())
	}
	var httpReason, httpPhase, httpActivity string
	if err := pool.QueryRow(
		ctx,
		`SELECT COALESCE(reason, ''), COALESCE(phase_code, ''), COALESCE(activity_code, '') FROM stops WHERE id = $1`,
		httpStopID,
	).Scan(&httpReason, &httpPhase, &httpActivity); err != nil {
		t.Fatalf("query HTTP-updated stop: %v", err)
	}
	if httpReason != "Uppstart - CIP varmvatten" || httpPhase != "startup" || httpActivity != "cip_hot_water" {
		t.Fatalf("HTTP-updated stop = (%q, %q, %q), want (Uppstart - CIP varmvatten, startup, cip_hot_water)", httpReason, httpPhase, httpActivity)
	}

	// 3. Complete an active batch -> automatically creates open between-batch stop with "Sortbyte - Sköljning",
	//    then update it to "Sortbyte - CIP med lut", then start next batch -> auto-closes it!
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	isoLine := "Z" + suffix[:4]
	artNo := "BBS-" + suffix
	var articleID, shiftID, batch1ID, batch2ID int64
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM stops WHERE line = $1`, isoLine)
		if batch2ID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batch2ID)
		}
		if batch1ID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batch1ID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, bb_days)
		 VALUES ($1, 'Auto Between-Batch Test', 'Godkänd', TRUE, 365) RETURNING id`,
		artNo,
	).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ($1, 'FM', $2, 'active', '{"Date":"2026-12-27","Shift_Type":"FM"}'::jsonb) RETURNING id`,
		isoLine, "261227-"+isoLine+"-FM",
	).Scan(&shiftID); err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	// Start Batch 1
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("start Batch 1: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine).Scan(&batch1ID); err != nil {
		t.Fatalf("find Batch 1: %v", err)
	}

	// Complete Batch 1 -> must automatically open between-batch stop with reason = "Sortbyte - Sköljning"
	if _, _, err := finishOrHandoverBatch(ctx, pool, batch1ID, url.Values{
		"handover":   {"false"},
		"stop_count": {"1000"},
	}); err != nil {
		t.Fatalf("finish Batch 1: %v", err)
	}

	var stopID int64
	var stopBatchID *int64
	var reason, phaseCode, actCode string
	var endedAt *time.Time
	if err := pool.QueryRow(
		ctx,
		`SELECT id, batch_id, COALESCE(reason, ''), COALESCE(phase_code, ''), COALESCE(activity_code, ''), ended_at
		 FROM stops
		 WHERE line = $1 AND batch_id IS NULL AND ended_at IS NULL
		 ORDER BY id DESC LIMIT 1`,
		isoLine,
	).Scan(&stopID, &stopBatchID, &reason, &phaseCode, &actCode, &endedAt); err != nil {
		t.Fatalf("expected automatic open between-batch stop after finishing Batch 1: %v", err)
	}
	if stopBatchID != nil || reason != "Sortbyte - Sköljning" || phaseCode != "changeover" || actCode != "rinse" || endedAt != nil {
		t.Fatalf("auto stop = (batch=%v reason=%q phase=%q act=%q ended=%v), want (nil, Sortbyte - Sköljning, changeover, rinse, nil)",
			stopBatchID, reason, phaseCode, actCode, endedAt)
	}

	// Update open stop to changeover + cip_caustic -> reason becomes "Sortbyte - CIP med lut"
	updated, err := updateBetweenBatchStop(ctx, pool, isoLine, "changeover", "cip_caustic")
	if err != nil {
		t.Fatalf("updateBetweenBatchStop: %v", err)
	}
	if updated.ID != stopID || updated.PhaseLabel != "Sortbyte" || updated.ActivityLabel != "CIP med lut" {
		t.Fatalf("unexpected updated stop: %+v", updated)
	}
	if err := pool.QueryRow(
		ctx,
		`SELECT COALESCE(reason, ''), COALESCE(phase_code, ''), COALESCE(activity_code, '') FROM stops WHERE id = $1`,
		stopID,
	).Scan(&reason, &phaseCode, &actCode); err != nil {
		t.Fatalf("verify updated stop: %v", err)
	}
	if reason != "Sortbyte - CIP med lut" || phaseCode != "changeover" || actCode != "cip_caustic" {
		t.Fatalf("updated DB row = (%q, %q, %q), want (Sortbyte - CIP med lut, changeover, cip_caustic)", reason, phaseCode, actCode)
	}

	// Start Batch 2 -> automatically closes the open between-batch stop while preserving its updated reason
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("start Batch 2: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine).Scan(&batch2ID); err != nil {
		t.Fatalf("find Batch 2: %v", err)
	}

	if err := pool.QueryRow(ctx, `SELECT COALESCE(reason, ''), ended_at FROM stops WHERE id = $1`, stopID).Scan(&reason, &endedAt); err != nil {
		t.Fatalf("verify auto-closed stop: %v", err)
	}
	if endedAt == nil || reason != "Sortbyte - CIP med lut" {
		t.Fatalf("after Batch 2 start, stop = (reason=%q ended=%v), want (Sortbyte - CIP med lut, non-nil)", reason, endedAt)
	}
}
