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

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestBomModalFragmentAcknowledgeButton(t *testing.T) {
	base := views.BomModalData{
		Title: "Testdryck",
		Bom:   production.BomSnapshot{BancoArt: "14514", Name: "Testdryck"},
	}

	t.Run("unacknowledged batch shows explicit acknowledge button", func(t *testing.T) {
		m := base
		m.BatchID = 42
		m.MarkedProductSheet = false
		var buf bytes.Buffer
		if err := views.BomModalFragment(m).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render BomModalFragment: %v", err)
		}
		html := buf.String()
		if !strings.Contains(html, `hx-post="/batches/42/bom/acknowledge"`) {
			t.Fatalf("expected explicit POST acknowledge button in BOM modal")
		}
		if strings.Contains(html, `Kontroll Produktblad = OK`) {
			t.Fatalf("must not show OK badge before acknowledgement")
		}
	})

	t.Run("acknowledged batch shows OK badge and hides acknowledge button", func(t *testing.T) {
		m := base
		m.BatchID = 42
		m.MarkedProductSheet = true
		var buf bytes.Buffer
		if err := views.BomModalFragment(m).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render BomModalFragment: %v", err)
		}
		html := buf.String()
		if !strings.Contains(html, `Kontroll Produktblad = OK`) {
			t.Fatalf("expected OK badge after acknowledgement")
		}
		if strings.Contains(html, `/bom/acknowledge`) {
			t.Fatalf("acknowledged modal must not render acknowledge button")
		}
	})

	t.Run("order BOM modal (BatchID=0) never renders acknowledge button", func(t *testing.T) {
		m := base
		m.BatchID = 0
		m.MarkedProductSheet = false
		var buf bytes.Buffer
		if err := views.BomModalFragment(m).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render BomModalFragment: %v", err)
		}
		if strings.Contains(buf.String(), `/bom/acknowledge`) {
			t.Fatalf("order modal must not render batch acknowledge button")
		}
	})
}

func TestBatchlogStep1DBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	// Ensure migration 21 is applied in test DB (idempotent) when repo root is accessible.
	if migSQL, err := os.ReadFile("../../../db/init/21_batchlog_step1_fixes.sql"); err == nil {
		if _, err := pool.Exec(ctx, string(migSQL)); err != nil {
			t.Fatalf("apply migration 21: %v", err)
		}
	}

	// Point 7: version columns dropped on batches and batch_controls, checklists table preserved.
	var versionCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND table_name IN ('batches', 'batch_controls')
		  AND column_name = 'version'
	`).Scan(&versionCount); err != nil {
		t.Fatalf("check version columns: %v", err)
	}
	if versionCount != 0 {
		t.Fatalf("expected 0 version columns on batches/batch_controls, got %d", versionCount)
	}

	var checklistsExists bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = 'checklists'
		)
	`).Scan(&checklistsExists); err != nil {
		t.Fatalf("check checklists table: %v", err)
	}
	if !checklistsExists {
		t.Fatal("checklists table must be preserved")
	}

	// Setup isolated test fixtures on line P01 (temporarily archiving any conflicting active shift/batch).
	const testLine = "P01"
	now := swedishNow()
	today := now.Format("2006-01-02")
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)

	var prevShiftIDs, prevBatchIDs []int64
	if rows, err := pool.Query(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, testLine); err == nil {
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			prevBatchIDs = append(prevBatchIDs, id)
		}
		rows.Close()
	}
	if rows, err := pool.Query(ctx, `SELECT id FROM shifts WHERE line = $1 AND status = 'active'`, testLine); err == nil {
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			prevShiftIDs = append(prevShiftIDs, id)
		}
		rows.Close()
	}
	for _, id := range prevBatchIDs {
		_, _ = pool.Exec(ctx, `UPDATE batches SET status = 'completed', ended_at = COALESCE(ended_at, NOW()) WHERE id = $1`, id)
	}
	for _, id := range prevShiftIDs {
		_, _ = pool.Exec(ctx, `UPDATE shifts SET status = 'closed', ended_at = COALESCE(ended_at, NOW()) WHERE id = $1`, id)
	}

	var shiftID, batchID, stopID, staffID int64
	defer func() {
		if stopID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM stops WHERE id = $1`, stopID)
		}
		if batchID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if staffID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM staff WHERE id = $1`, staffID)
		}
		for _, id := range prevShiftIDs {
			_, _ = pool.Exec(ctx, `UPDATE shifts SET status = 'active', ended_at = NULL WHERE id = $1`, id)
		}
		for _, id := range prevBatchIDs {
			_, _ = pool.Exec(ctx, `UPDATE batches SET status = 'active', ended_at = NULL WHERE id = $1`, id)
		}
	}()

	err = pool.QueryRow(ctx, `
		INSERT INTO shifts (line, shift_team, status, shift_ref, started_at, data)
		VALUES ($1, 'FM', 'active', $2, NOW(), $3::jsonb)
		RETURNING id
	`, testLine, "STEP1-"+suffix, fmt.Sprintf(`{"Date":%q,"Shift_Type":"FM"}`, today)).Scan(&shiftID)
	if err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	err = pool.QueryRow(ctx, `
		INSERT INTO batches (batch_number, shift_id, line, status, started_at, start_count, display_start_count, startup_checks, extra)
		VALUES ($1, $2, $3, 'completed', NOW(), 55000, 0, '{}'::jsonb, '{}'::jsonb)
		RETURNING id
	`, "STEP1-"+suffix, shiftID, testLine).Scan(&batchID)
	if err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	registerBatchRoutes(mux, pool, hub, nil)
	registerStaffRoutes(mux, pool, hub)

	adminCtx := auth.WithUser(ctx, &auth.User{ID: 1, Name: "Admin", Role: "admin", IsAdmin: true})

	// Point 1: GET /batches/{id}/bom is strictly read-only; POST /batches/{id}/bom/acknowledge writes OK.
	getBomReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/batches/%d/bom", batchID), nil).WithContext(adminCtx)
	getBomRec := httptest.NewRecorder()
	mux.ServeHTTP(getBomRec, getBomReq)
	if getBomRec.Code != http.StatusOK {
		t.Fatalf("GET /bom status = %d, want 200", getBomRec.Code)
	}
	if !strings.Contains(getBomRec.Body.String(), fmt.Sprintf("/batches/%d/bom/acknowledge", batchID)) {
		t.Fatalf("GET /bom should render explicit acknowledge button when not yet OK")
	}
	var psAfterGet string
	_ = pool.QueryRow(ctx, `SELECT COALESCE(startup_checks->>'productSheet', '') FROM batches WHERE id = $1`, batchID).Scan(&psAfterGet)
	if psAfterGet != "" {
		t.Fatalf("GET /bom mutated startup_checks.productSheet to %q, must be read-only", psAfterGet)
	}

	ackReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/bom/acknowledge", batchID), nil).WithContext(adminCtx)
	ackRec := httptest.NewRecorder()
	mux.ServeHTTP(ackRec, ackReq)
	if ackRec.Code != http.StatusOK {
		t.Fatalf("POST /bom/acknowledge status = %d, want 200", ackRec.Code)
	}
	var psAfterPost string
	_ = pool.QueryRow(ctx, `SELECT COALESCE(startup_checks->>'productSheet', '') FROM batches WHERE id = $1`, batchID).Scan(&psAfterPost)
	if psAfterPost != "OK" {
		t.Fatalf("POST /bom/acknowledge did not set productSheet=OK, got %q", psAfterPost)
	}

	// Point 2 & 3: POST /batches/{id}/update writes fullgods ONLY to typed columns and NEVER overwrites raw start_count.
	updForm := url.Values{
		"product_pallets": {"11"},
		"product_dfps":    {"6"},
		"start_count":     {"250"},
	}
	updReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/update", batchID), strings.NewReader(updForm.Encode())).WithContext(adminCtx)
	updReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updRec := httptest.NewRecorder()
	mux.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusNoContent {
		t.Fatalf("POST /batches/%d/update status = %d, want 204", batchID, updRec.Code)
	}

	var fgPal, fgSurplus *int
	var extraPal, extraDfps string
	var rawStart *int64
	var dispStart int64
	if err := pool.QueryRow(ctx, `
		SELECT fullgods_pallets, fullgods_surplus_trays,
		       COALESCE(extra->>'Product_Pallets', ''),
		       COALESCE(extra->>'Product_DFPs', ''),
		       start_count, display_start_count
		FROM batches WHERE id = $1
	`, batchID).Scan(&fgPal, &fgSurplus, &extraPal, &extraDfps, &rawStart, &dispStart); err != nil {
		t.Fatalf("verify batch fullgods & counters: %v", err)
	}
	if fgPal == nil || *fgPal != 11 || fgSurplus == nil || *fgSurplus != 6 {
		t.Fatalf("typed fullgods = (%v, %v), want (11, 6)", fgPal, fgSurplus)
	}
	if extraPal != "" || extraDfps != "" {
		t.Fatalf("extra should not contain Product_Pallets/Product_DFPs, got (%q, %q)", extraPal, extraDfps)
	}
	if rawStart == nil || *rawStart != 55000 {
		t.Fatalf("raw start_count was overwritten to %v, want 55000", rawStart)
	}
	if dispStart != 250 {
		t.Fatalf("display_start_count = %d, want 250", dispStart)
	}

	// Verify tapprapport.html renders name="display_start_count" with value="250" and fullgods from typed cols.
	tappData, err := loadTappningsRapportData(ctx, pool, shiftID)
	if err != nil {
		t.Fatalf("loadTappningsRapportData: %v", err)
	}
	docs := newDocumentRenderer("../../templates/documents")
	docRec := httptest.NewRecorder()
	if err := docs.renderTapprapportBody(docRec, tappData); err != nil {
		t.Fatalf("renderTapprapportBody: %v", err)
	}
	docHTML := docRec.Body.String()
	if !strings.Contains(docHTML, `name="display_start_count" value="250"`) {
		t.Fatalf("tapprapport.html missing name=\"display_start_count\" value=\"250\"")
	}
	if !strings.Contains(docHTML, `name="product_pallets" value="11"`) || !strings.Contains(docHTML, `name="product_dfps" value="6"`) {
		t.Fatalf("tapprapport.html missing fullgods values from typed columns")
	}

	// Point 6 (DB trigger): inserting a between-batch stop (batch_id IS NULL) must NOT emit batch_updated.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire listen conn: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `LISTEN batch_updated`); err != nil {
		t.Fatalf("LISTEN batch_updated: %v", err)
	}

	err = pool.QueryRow(ctx, `
		INSERT INTO stops (batch_id, shift_id, line, started_at, stop_type, phase_code, activity_code, reason)
		VALUES (NULL, $1, $2, NOW(), 'Sortbyte', 'changeover', 'rinse', 'Sortbyte - Sköljning')
		RETURNING id
	`, shiftID, testLine).Scan(&stopID)
	if err != nil {
		t.Fatalf("insert between-batch stop: %v", err)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	notif, nErr := conn.Conn().WaitForNotification(waitCtx)
	waitCancel()
	if nErr == nil && notif != nil {
		t.Fatalf("between-batch stop (batch_id IS NULL) unexpectedly emitted batch_updated: %s", notif.Payload)
	}

	// Point 4: loadBatchQueueData / GET /batches/queue loads ActiveBetweenBatchStop & lookup options.
	qData, err := loadBatchQueueData(ctx, pool, testLine, operatorScope{})
	if err != nil {
		t.Fatalf("loadBatchQueueData: %v", err)
	}
	if qData.ActiveBetweenBatchStop == nil || qData.ActiveBetweenBatchStop.ID != stopID {
		t.Fatalf("loadBatchQueueData missing ActiveBetweenBatchStop (got %+v, want ID %d)", qData.ActiveBetweenBatchStop, stopID)
	}
	if len(qData.BetweenBatchPhases) == 0 || len(qData.BetweenBatchActivities) == 0 {
		t.Fatalf("loadBatchQueueData missing lookup options: phases=%d activities=%d", len(qData.BetweenBatchPhases), len(qData.BetweenBatchActivities))
	}

	// Point 5: GET /batches/planned-crew enforces requireLineScope for restricted op1/op2 users.
	err = pool.QueryRow(ctx, `
		INSERT INTO staff (personal_id, name, app_role, is_admin, active)
		VALUES ($1, 'Step1 Op', 'op1', FALSE, TRUE)
		RETURNING id
	`, "STEP1-OP-"+suffix).Scan(&staffID)
	if err != nil {
		t.Fatalf("insert test op1: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		VALUES ($1::date, $2, 'scheduled', $3, 'FM', 'p01')
	`, today, staffID, testLine); err != nil {
		t.Fatalf("insert test roster: %v", err)
	}

	opCtx := auth.WithUser(ctx, &auth.User{ID: staffID, Name: "Step1 Op", Role: "op1", IsAdmin: false})

	// Forbidden for another line
	forbLineReq := httptest.NewRequest(http.MethodGet, "/batches/planned-crew?line=B02&shift=FM&date="+today, nil).WithContext(opCtx)
	forbLineRec := httptest.NewRecorder()
	mux.ServeHTTP(forbLineRec, forbLineReq)
	if forbLineRec.Code != http.StatusForbidden {
		t.Fatalf("GET /batches/planned-crew other line = %d, want 403", forbLineRec.Code)
	}

	// Forbidden for another shift on same line
	forbShiftReq := httptest.NewRequest(http.MethodGet, "/batches/planned-crew?line="+testLine+"&shift=EM&date="+today, nil).WithContext(opCtx)
	forbShiftRec := httptest.NewRecorder()
	mux.ServeHTTP(forbShiftRec, forbShiftReq)
	if forbShiftRec.Code != http.StatusForbidden {
		t.Fatalf("GET /batches/planned-crew other shift = %d, want 403", forbShiftRec.Code)
	}

	// Allowed for assigned line & shift
	okReq := httptest.NewRequest(http.MethodGet, "/batches/planned-crew?line="+testLine+"&shift=FM&date="+today, nil).WithContext(opCtx)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("GET /batches/planned-crew assigned line/shift = %d, want 200", okRec.Code)
	}
}
