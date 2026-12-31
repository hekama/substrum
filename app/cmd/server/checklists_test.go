package main

import (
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
	"substrum/internal/production"
)

func TestParseChecklistTemplateForm(t *testing.T) {
	t.Run("long FM shift_start template with sections and customer filter", func(t *testing.T) {
		itemsJSON := `[
			{"label":"Hygien kontrollerad","section":"Hygien","type":"ok_nok","required":true},
			{"label":"Brix-mätare kalibrerad","section":"Lab","type":"ok_nok","required":true},
			{"label":"Pastörtemp vid start","section":"Process","type":"number","unit":"°C","min":72,"max":75,"required":true},
			{"label":"Kommentar","section":"Övrigt","type":"text","required":false}
		]`
		form := url.Values{
			"name":              {"Skiftstart FM – Lång kontroll"},
			"code":              {""},
			"category":          {"shift_start"},
			"trigger_event":     {"shift_start"},
			"filter_shift_type": {"FM"},
			"filter_brand":      {"Latitude 65"},
			"applicable_lines":  {"B02", "B01"},
			"is_blocking":       {"on"},
			"requires_sign":     {"on"},
			"is_active":         {"on"},
			"items_json":        {itemsJSON},
		}
		in, err := parseChecklistTemplateForm(form)
		if err != nil {
			t.Fatalf("parseChecklistTemplateForm: %v", err)
		}
		if in.Code != "skiftstart_fm_lang_kontroll" {
			t.Fatalf("generated code = %q, want skiftstart_fm_lang_kontroll", in.Code)
		}
		if in.TriggerFilter["shift_type"] != "FM" || in.TriggerFilter["brand"] != "Latitude 65" {
			t.Fatalf("unexpected trigger_filter: %+v", in.TriggerFilter)
		}
		if len(in.Items) != 4 || in.Items[2].Unit != "°C" || in.Items[2].Min == nil || *in.Items[2].Min != 72 {
			t.Fatalf("unexpected parsed items: %+v", in.Items)
		}
	})

	t.Run("rejects min > max on number item", func(t *testing.T) {
		form := url.Values{
			"name":          {"Ogiltig ATP"},
			"trigger_event": {"manual"},
			"items_json":    {`[{"label":"ATP","type":"number","unit":"RLU","min":50,"max":10,"required":true}]`},
		}
		if _, err := parseChecklistTemplateForm(form); err == nil {
			t.Fatal("expected error when min > max")
		}
	})

	t.Run("preserves canonical camelCase A4 checklist keys", func(t *testing.T) {
		form := url.Values{
			"name":          {"Uppstartskontroll skift"},
			"code":          {"shift_start"},
			"trigger_event": {"shift_start"},
			"items_json":    {`[{"key":"cipCheck","label":"CIP","type":"ok_nok","required":true},{"key":"desFiller","label":"Skumning","type":"ok_nok","required":true}]`},
		}
		in, err := parseChecklistTemplateForm(form)
		if err != nil {
			t.Fatalf("parseChecklistTemplateForm: %v", err)
		}
		if len(in.Items) != 2 || in.Items[0].Key != "cipCheck" || in.Items[1].Key != "desFiller" {
			t.Fatalf("A4 camelCase keys were not preserved: %+v", in.Items)
		}
	})
}

func TestChecklistsAdminHTTPAndDBIntegration(t *testing.T) {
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

	mux := http.NewServeMux()
	registerChecklistRoutes(mux, pool)

	adminCtx := auth.WithUser(ctx, &auth.User{ID: 1, Name: "Admin Test", Role: "admin", IsAdmin: true})
	opCtx := auth.WithUser(ctx, &auth.User{ID: 2, Name: "Op Test", Role: "op1", IsAdmin: false})

	// 1. Non-admin gets 403 Forbidden
	opReq := httptest.NewRequest(http.MethodGet, "/checklists", nil).WithContext(opCtx)
	opRec := httptest.NewRecorder()
	mux.ServeHTTP(opRec, opReq)
	if opRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /checklists = %d, want 403", opRec.Code)
	}

	// 2. Admin can load /checklists
	getReq := httptest.NewRequest(http.MethodGet, "/checklists?tab=templates", nil).WithContext(adminCtx)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("admin GET /checklists = %d, want 200", getRec.Code)
	}
	if !strings.Contains(getRec.Body.String(), "Uppstartskontroll skift") {
		t.Fatal("expected seeded template in /checklists HTML")
	}

	// 3. Create a shift_start FM template and verify spawn_checklists_for_event matches FM only
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	tplCode := "test_fm_long_" + suffix
	var tplID, shiftID, oneOffID int64
	defer func() {
		if oneOffID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM checklists WHERE id = $1`, oneOffID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if tplID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM checklist_templates WHERE id = $1`, tplID)
		}
	}()

	createForm := url.Values{
		"name":              {"Skiftstart FM Test " + suffix},
		"code":              {tplCode},
		"category":          {"shift_start"},
		"trigger_event":     {"shift_start"},
		"filter_shift_type": {"FM"},
		"applicable_lines":  {"P01"},
		"is_blocking":       {"on"},
		"requires_sign":     {"on"},
		"is_active":         {"on"},
		"items_json":        {`[{"label":"Punkt 1","section":"Start","type":"ok_nok","required":true},{"label":"Punkt 2","section":"Start","type":"ok_nok","required":true}]`},
	}
	cReq := httptest.NewRequest(http.MethodPost, "/checklists/templates", strings.NewReader(createForm.Encode())).WithContext(adminCtx)
	cReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cRec := httptest.NewRecorder()
	mux.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /checklists/templates = %d, want 303", cRec.Code)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM checklist_templates WHERE code = $1`, tplCode).Scan(&tplID); err != nil {
		t.Fatalf("created template not found: %v", err)
	}

	// Insert isolated closed shift for testing spawn + one-off
	if err := pool.QueryRow(ctx, `
		INSERT INTO shifts (line, shift_team, status, shift_ref, started_at, ended_at, data)
		VALUES ('P01', 'FM', 'closed', $1, NOW(), NOW(), '{}'::jsonb)
		RETURNING id
	`, "CHKADM-"+suffix).Scan(&shiftID); err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	// EM shift_start must NOT match the FM-filtered template
	var matchedEM int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM checklist_templates
		WHERE id = $1 AND '{"shift_type":"EM"}'::jsonb @> trigger_filter
	`, tplID).Scan(&matchedEM); err != nil || matchedEM != 0 {
		t.Fatalf("FM template unexpectedly matched EM context: count=%d err=%v", matchedEM, err)
	}

	// FM shift_start MUST match
	var matchedFM int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM checklist_templates
		WHERE id = $1 AND '{"shift_type":"FM"}'::jsonb @> trigger_filter
	`, tplID).Scan(&matchedFM); err != nil || matchedFM != 1 {
		t.Fatalf("FM template did not match FM context: count=%d err=%v", matchedFM, err)
	}

	// 4. Dispatch a one-off random 3-test ATP checklist
	atpItems := `[
		{"key":"atp_1","label":"ATP-test 1","type":"number","unit":"RLU","min":0,"max":30,"required":true},
		{"key":"atp_2","label":"ATP-test 2","type":"number","unit":"RLU","min":0,"max":30,"required":true},
		{"key":"atp_3","label":"ATP-test 3","type":"number","unit":"RLU","min":0,"max":30,"required":true}
	]`
	oneOffForm := url.Values{
		"mode":                   {"adhoc"},
		"line":                   {"P01"},
		"shift_id":               {fmt.Sprintf("%d", shiftID)},
		"title":                  {"Slumpmässig ATP-test " + suffix},
		"category":               {"atp"},
		"requires_sign_override": {"1"},
		"requires_sign":          {"on"},
		"items_json":             {atpItems},
	}
	oReq := httptest.NewRequest(http.MethodPost, "/checklists/one-off", strings.NewReader(oneOffForm.Encode())).WithContext(adminCtx)
	oReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	oRec := httptest.NewRecorder()
	mux.ServeHTTP(oRec, oReq)
	if oRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /checklists/one-off = %d, want 303", oRec.Code)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM checklists WHERE shift_id = $1 AND template_id IS NULL ORDER BY id DESC LIMIT 1`, shiftID).Scan(&oneOffID); err != nil {
		t.Fatalf("one-off checklist not created: %v", err)
	}

	// 5. Complete the 3-test ATP one-off with one value out of bounds -> status must become 'failed'
	compForm := url.Values{
		"action":        {"complete"},
		"resp_atp_1":    {"12"},
		"resp_atp_2":    {"18"},
		"resp_atp_3":    {"42"}, // > max 30 => failed
		"comment":       {"Omtest krävs på punkt 3"},
		"signature_svg": {"data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"},
	}
	compReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/checklists/instances/%d/complete", oneOffID), strings.NewReader(compForm.Encode())).WithContext(adminCtx)
	compReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	compRec := httptest.NewRecorder()
	mux.ServeHTTP(compRec, compReq)
	if compRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /checklists/instances/%d/complete = %d, want 303", oneOffID, compRec.Code)
	}

	var status, completedBy string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(completed_by, '') FROM checklists WHERE id = $1`, oneOffID).Scan(&status, &completedBy); err != nil {
		t.Fatalf("query completed one-off: %v", err)
	}
	if status != "failed" || completedBy != "Admin Test" {
		t.Fatalf("completed ATP checklist = (%q, %q), want (failed, Admin Test)", status, completedBy)
	}
}

func TestChecklistsOperatorFlowAndA4FallbackDBIntegration(t *testing.T) {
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

	const isoLine = "P01"
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	artNo := "CHKFLOW-" + suffix
	today := swedishNow().Format("2006-01-02")

	// Temporarily close any existing active batch/shift on P01 and restore on cleanup
	var prevShifts, prevBatches []int64
	if rows, err := pool.Query(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine); err == nil {
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			prevBatches = append(prevBatches, id)
		}
		rows.Close()
	}
	if rows, err := pool.Query(ctx, `SELECT id FROM shifts WHERE line = $1 AND status = 'active'`, isoLine); err == nil {
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			prevShifts = append(prevShifts, id)
		}
		rows.Close()
	}
	for _, id := range prevBatches {
		_, _ = pool.Exec(ctx, `UPDATE batches SET status = 'completed', ended_at = COALESCE(ended_at, NOW()) WHERE id = $1`, id)
	}
	for _, id := range prevShifts {
		_, _ = pool.Exec(ctx, `UPDATE shifts SET status = 'closed', ended_at = COALESCE(ended_at, NOW()) WHERE id = $1`, id)
	}

	var shiftID, legacyShiftID, articleID, batch1ID, batch2ID, batch3ID, staffID int64
	defer func() {
		if batch3ID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE id = $1`, batch3ID)
		}
		if batch2ID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE id = $1`, batch2ID)
		}
		if batch1ID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE id = $1`, batch1ID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM stops WHERE shift_id = $1`, shiftID)
			_, _ = pool.Exec(ctx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
		if legacyShiftID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM shifts WHERE id = $1`, legacyShiftID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
		if staffID > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM staff WHERE id = $1`, staffID)
		}
		for _, id := range prevShifts {
			_, _ = pool.Exec(ctx, `UPDATE shifts SET status = 'active', ended_at = NULL WHERE id = $1`, id)
		}
		for _, id := range prevBatches {
			_, _ = pool.Exec(ctx, `UPDATE batches SET status = 'active', ended_at = NULL WHERE id = $1`, id)
		}
	}()

	if err := pool.QueryRow(ctx, `
		INSERT INTO articles (banco_art, name, brand, status, active)
		VALUES ($1, 'Checklist Flow Dryck', 'TestKund', 'Godkänd', TRUE)
		RETURNING id
	`, artNo).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}

	// 1. Shift start writes NO checklist into shifts.data and spawns an OPEN blocking shift_start checklist in checklists.
	shiftID, err = createActiveShift(ctx, pool, isoLine, "FM", production.ShiftCrew{P01: "Op1 Flow"}, nil)
	if err != nil {
		t.Fatalf("createActiveShift: %v", err)
	}

	var hasLegacyShiftChk bool
	if err := pool.QueryRow(ctx, `SELECT (data ? 'checklist') FROM shifts WHERE id = $1`, shiftID).Scan(&hasLegacyShiftChk); err != nil {
		t.Fatalf("check shifts.data ? checklist: %v", err)
	}
	if hasLegacyShiftChk {
		t.Fatal("new shift must not store checklist inside shifts.data")
	}

	var shiftStartChkID int64
	if err := pool.QueryRow(ctx, `
		SELECT id FROM checklists
		WHERE shift_id = $1 AND template_code = 'shift_start' AND status = 'open' AND is_blocking = TRUE
	`, shiftID).Scan(&shiftStartChkID); err != nil {
		t.Fatalf("expected open blocking shift_start checklist for shift %d: %v", shiftID, err)
	}

	// Starting Batch 1 MUST be blocked until shift_start checklist is completed!
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err == nil || !strings.Contains(err.Error(), "spärrande checklista") {
		t.Fatalf("expected first batch to be blocked by open shift_start checklist, got err=%v", err)
	}

	// Register operator + routes so we can submit shift_start via POST /checklists/{id}/submit
	if err := pool.QueryRow(ctx, `
		INSERT INTO staff (personal_id, name, app_role, is_admin, active)
		VALUES ($1, 'Op1 Flow', 'op1', FALSE, TRUE)
		RETURNING id
	`, "OP-FLOW-"+suffix).Scan(&staffID); err != nil {
		t.Fatalf("insert op1: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		VALUES ($1::date, $2, 'scheduled', $3, 'FM', 'p01')
	`, today, staffID, isoLine); err != nil {
		t.Fatalf("insert roster: %v", err)
	}

	mux := http.NewServeMux()
	registerChecklistRoutes(mux, pool)
	opCtx := auth.WithUser(ctx, &auth.User{ID: staffID, Name: "Op1 Flow", Role: "op1", IsAdmin: false})

	startChkForm := url.Values{
		"resp_cipCheck":      {"OK"},
		"resp_desFiller":     {"OK"},
		"resp_fillLevel":     {"OK"},
		"resp_dateMarker":    {"EJ OK"},
		"resp_rinserType":    {"OK"},
		"resp_refractometer": {"OK"},
		"signature_svg":      {"data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"},
	}
	scReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/checklists/%d/submit", shiftStartChkID), strings.NewReader(startChkForm.Encode())).WithContext(opCtx)
	scReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	scReq.Header.Set("HX-Request", "true")
	scRec := httptest.NewRecorder()
	mux.ServeHTTP(scRec, scReq)
	if scRec.Code != http.StatusOK {
		t.Fatalf("submit shift_start checklist = %d: %s", scRec.Code, scRec.Body.String())
	}

	// Verify Tappningsrapport (queryShiftByID) reads startup checks + BrixCal from v_shift_startup_checklist!
	loadedShift, err := queryShiftByID(ctx, pool, shiftID, nil)
	if err != nil {
		t.Fatalf("queryShiftByID: %v", err)
	}
	if loadedShift.Checklist.CIPCheck != "OK" || loadedShift.Checklist.DateMarker != "EJ OK" || loadedShift.BrixCal.Status != "OK" || loadedShift.BrixCal.Signature != "Op1 Flow" {
		t.Fatalf("loadedShift from v_shift_startup_checklist = (checklist=%+v brixCal=%+v)", loadedShift.Checklist, loadedShift.BrixCal)
	}

	// Historical shift WITHOUT a checklists row still falls back to shifts.data->'checklist'
	if err := pool.QueryRow(ctx, `
		INSERT INTO shifts (line, shift_team, status, shift_ref, started_at, ended_at, data)
		VALUES ($1, 'EM', 'closed', $2, NOW() - interval '1 day', NOW() - interval '1 day', '{"checklist":{"cipCheck":"OK","fillLevel":"EJ OK"}}'::jsonb)
		RETURNING id
	`, isoLine, "LEGACY-"+suffix).Scan(&legacyShiftID); err != nil {
		t.Fatalf("insert legacy shift: %v", err)
	}
	legacyLoaded, err := queryShiftByID(ctx, pool, legacyShiftID, nil)
	if err != nil {
		t.Fatalf("queryShiftByID legacy: %v", err)
	}
	if legacyLoaded.Checklist.CIPCheck != "OK" || legacyLoaded.Checklist.FillLevel != "EJ OK" {
		t.Fatalf("legacy fallback checklist = %+v, want CIPCheck=OK FillLevel='EJ OK'", legacyLoaded.Checklist)
	}

	// 2. Restricted operator cannot query open checklists for another line (B02)
	forbReq := httptest.NewRequest(http.MethodGet, "/checklists/open?line=B02", nil).WithContext(opCtx)
	forbRec := httptest.NewRecorder()
	mux.ServeHTTP(forbRec, forbReq)
	if forbRec.Code != http.StatusForbidden {
		t.Fatalf("GET /checklists/open wrong line = %d, want 403", forbRec.Code)
	}

	// Start batch 1 -> now unblocked! Verify KVA-03-01 (queryBatchDetail) inherits startup checks from checklists without duplicating batches.startup_checks.
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("startBatchFromForm: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine).Scan(&batch1ID); err != nil {
		t.Fatalf("find batch1: %v", err)
	}
	var rawBatchSC string
	if err := pool.QueryRow(ctx, `SELECT startup_checks::text FROM batches WHERE id = $1`, batch1ID).Scan(&rawBatchSC); err != nil {
		t.Fatalf("read batches.startup_checks: %v", err)
	}
	if rawBatchSC != "{}" {
		t.Fatalf("new batch must not duplicate shift checklist into batches.startup_checks, got %s", rawBatchSC)
	}
	batch1Detail, err := queryBatchDetail(ctx, pool, batch1ID)
	if err != nil {
		t.Fatalf("queryBatchDetail: %v", err)
	}
	if batch1Detail.StartupChecks.CIPControl != "OK" || batch1Detail.StartupChecks.DateCheck != "EJ OK" || batch1Detail.StartupChecks.OperatorSign != "Op1 Flow" {
		t.Fatalf("KVA-03-01 StartupChecks from checklists = %+v, want CIPControl=OK DateCheck='EJ OK' OperatorSign='Op1 Flow'", batch1Detail.StartupChecks)
	}

	var batchStartChkID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM checklists WHERE batch_id = $1 AND template_code = 'batch_start' AND status = 'open'`, batch1ID).Scan(&batchStartChkID); err != nil {
		t.Fatalf("expected open batch_start checklist for batch %d: %v", batch1ID, err)
	}

	// Handover batch 1 -> spawns shift_handover checklist on Part 2
	if _, _, err := finishOrHandoverBatch(ctx, pool, batch1ID, url.Values{"handover": {"true"}, "stop_count": {"500"}}); err != nil {
		t.Fatalf("handover batch 1: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine).Scan(&batch2ID); err != nil {
		t.Fatalf("find batch2: %v", err)
	}
	var handoverCnt int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM checklists WHERE batch_id = $1 AND template_code = 'shift_handover' AND status = 'open'`, batch2ID).Scan(&handoverCnt); err != nil || handoverCnt != 1 {
		t.Fatalf("expected 1 open shift_handover checklist on part2 %d, got %d (err=%v)", batch2ID, handoverCnt, err)
	}

	// Operator manually starts cleaning_daily via POST /checklists/manual
	manForm := url.Values{"line": {isoLine}, "template_code": {"cleaning_daily"}}
	manReq := httptest.NewRequest(http.MethodPost, "/checklists/manual", strings.NewReader(manForm.Encode())).WithContext(opCtx)
	manReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	manReq.Header.Set("HX-Request", "true")
	manRec := httptest.NewRecorder()
	mux.ServeHTTP(manRec, manReq)
	if manRec.Code != http.StatusOK || !strings.Contains(manRec.Body.String(), "Städning &amp; hygien") {
		t.Fatalf("POST /checklists/manual = %d, body missing cleaning_daily", manRec.Code)
	}

	var manualID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM checklists WHERE shift_id = $1 AND template_code = 'cleaning_daily' ORDER BY id DESC LIMIT 1`, shiftID).Scan(&manualID); err != nil {
		t.Fatalf("find manual checklist: %v", err)
	}

	// Open modal via GET /checklists/{id}
	modReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/checklists/%d", manualID), nil).WithContext(opCtx)
	modRec := httptest.NewRecorder()
	mux.ServeHTTP(modRec, modReq)
	if modRec.Code != http.StatusOK || !strings.Contains(modRec.Body.String(), fmt.Sprintf("/checklists/%d/submit", manualID)) {
		t.Fatalf("GET /checklists/%d = %d, missing submit form", manualID, modRec.Code)
	}

	// Submit via POST /checklists/{id}/submit with client_id and verify idempotent replay
	cid := "11111111-2222-4333-8444-555555555555"
	subForm := url.Values{
		"client_id":          {cid},
		"resp_floor_drains_clean": {"OK"},
		"resp_conveyors_rinsed":   {"OK"},
		"resp_waste_emptied":      {"OK"},
		"signature_svg":           {"data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"},
	}
	subReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/checklists/%d/submit", manualID), strings.NewReader(subForm.Encode())).WithContext(opCtx)
	subReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	subReq.Header.Set("HX-Request", "true")
	subRec := httptest.NewRecorder()
	mux.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK || subRec.Header().Get("HX-Trigger") != "checklists-updated" {
		t.Fatalf("POST /checklists/%d/submit = %d (HX-Trigger=%q), body=%s", manualID, subRec.Code, subRec.Header().Get("HX-Trigger"), subRec.Body.String())
	}

	// Replay same client_id -> succeeds idempotently
	subReq2 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/checklists/%d/submit", manualID), strings.NewReader(subForm.Encode())).WithContext(opCtx)
	subReq2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	subReq2.Header.Set("X-Offline-Replay", "true")
	subRec2 := httptest.NewRecorder()
	mux.ServeHTTP(subRec2, subReq2)
	if subRec2.Code != http.StatusNoContent {
		t.Fatalf("idempotent replay POST /submit = %d, want 204", subRec2.Code)
	}

	// 3. Finish batch 2 -> opens between-batch stop (rinse -> spawns blocking rinse_check),
	//    switching to cip_caustic prunes rinse_check and spawns blocking cip_check + non-blocking atp_swab,
	//    and startBatchFromForm is blocked until cip_check is submitted!
	if _, _, err := finishOrHandoverBatch(ctx, pool, batch2ID, url.Values{"handover": {"false"}, "stop_count": {"1000"}}); err != nil {
		t.Fatalf("finish batch 2: %v", err)
	}
	if _, err := updateBetweenBatchStop(ctx, pool, isoLine, "changeover", "cip_caustic"); err != nil {
		t.Fatalf("updateBetweenBatchStop to cip_caustic: %v", err)
	}

	var cipChkID int64
	if err := pool.QueryRow(ctx, `
		SELECT id FROM checklists
		WHERE line = $1 AND shift_id = $2 AND template_code = 'cip_check' AND status = 'open' AND is_blocking = TRUE
		ORDER BY id DESC LIMIT 1
	`, isoLine, shiftID).Scan(&cipChkID); err != nil {
		t.Fatalf("expected open blocking cip_check after switching to cip_caustic: %v", err)
	}
	var leftoverRinse int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM checklists WHERE line = $1 AND shift_id = $2 AND template_code = 'rinse_check' AND status = 'open'`, isoLine, shiftID).Scan(&leftoverRinse)
	if leftoverRinse != 0 {
		t.Fatalf("untouched rinse_check should have been pruned when switching to cip_caustic, got %d", leftoverRinse)
	}

	// Starting Batch 3 MUST be blocked by cip_check
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err == nil || !strings.Contains(err.Error(), "spärrande checklista") {
		t.Fatalf("expected Batch 3 to be blocked by open cip_check, got err=%v", err)
	}

	// Submit cip_check via operator endpoint -> unblocks Batch 3
	cipForm := url.Values{
		"resp_cip_temp_return":    {"80"},
		"resp_cip_conductivity":   {"30"},
		"resp_cip_final_ph":       {"7.2"},
		"resp_cip_cycle_complete": {"OK"},
		"signature_svg":           {"data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"},
	}
	cipReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/checklists/%d/submit", cipChkID), strings.NewReader(cipForm.Encode())).WithContext(opCtx)
	cipReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cipReq.Header.Set("HX-Request", "true")
	cipRec := httptest.NewRecorder()
	mux.ServeHTTP(cipRec, cipReq)
	if cipRec.Code != http.StatusOK {
		t.Fatalf("submit cip_check = %d: %s", cipRec.Code, cipRec.Body.String())
	}

	// Now Batch 3 starts cleanly!
	if _, err := startBatchFromForm(ctx, pool, isoLine, url.Values{"banco_art": {artNo}}); err != nil {
		t.Fatalf("start Batch 3 after completing cip_check: %v", err)
	}
	_ = pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active'`, isoLine).Scan(&batch3ID)
}
