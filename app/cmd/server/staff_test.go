package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestParseStaffForm(t *testing.T) {
	t.Run("valid operator input normalizes competencies", func(t *testing.T) {
		v := url.Values{
			"personal_id":  {"42"},
			"name":         {"Test Operatör"},
			"email":        {"test@13protein.com"},
			"phone":        {"070-1234567"},
			"app_role":     {"op1"},
			"competencies": {"P01, Blandare, Truck, Pastör"},
		}
		in, err := parseStaffForm(v)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.PersonalID != "42" || in.Name != "Test Operatör" || in.IsAdmin {
			t.Fatalf("unexpected parsed input: %+v", in)
		}
		for _, want := range []string{"p01", "mixer", "warehouse", "Pastör"} {
			if !slices.Contains(in.Competencies, want) {
				t.Errorf("competencies %v missing %q", in.Competencies, want)
			}
		}
	})

	t.Run("admin role sets IsAdmin", func(t *testing.T) {
		in, err := parseStaffForm(url.Values{
			"personal_id": {"99"},
			"name":        {"Admin Test"},
			"app_role":    {"admin"},
		})
		if err != nil || !in.IsAdmin {
			t.Fatalf("expected IsAdmin=true, got (%+v, %v)", in, err)
		}
	})

	t.Run("missing required fields rejected", func(t *testing.T) {
		if _, err := parseStaffForm(url.Values{"name": {"Only Name"}}); err == nil {
			t.Fatal("expected error when personal_id missing")
		}
	})

	t.Run("invalid app role rejected", func(t *testing.T) {
		if _, err := parseStaffForm(url.Values{
			"personal_id": {"10"},
			"name":        {"Bad Role"},
			"app_role":    {"superboss"},
		}); err == nil {
			t.Fatal("expected error for invalid app_role")
		}
	})
}

func TestScheduleEventsSSEHandler(t *testing.T) {
	hub := events.NewHub()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /staff/events", makeScheduleEventsHandler(hub, time.Hour))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/staff/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	line, _ := reader.ReadString('\n')
	if !strings.HasPrefix(line, ": connected") {
		t.Fatalf("initial SSE line = %q", line)
	}
	_, _ = reader.ReadString('\n')

	hub.PublishSchedule()
	evLine, _ := reader.ReadString('\n')
	dataLine, _ := reader.ReadString('\n')
	if strings.TrimSpace(evLine) != "event: schedule-updated" || strings.TrimSpace(dataLine) != "data: refresh" {
		t.Fatalf("unexpected SSE lines: %q / %q", evLine, dataLine)
	}
}

func TestStaffViewsRender(t *testing.T) {
	days := production.WeekDays(2026, 52)
	data := views.StaffPlannerData{
		ActiveTab:   "schedule",
		IsAdmin:     true,
		WeekKey:     "2026-W52",
		PrevWeekKey: "2026-W51",
		NextWeekKey: "2026-W53",
		WeekOptions: []views.WeekOption{{Key: "2026-W52", Label: "2026 – Vecka 52"}},
		Days:        days,
		Teams: []views.TeamRow{
			{Code: "TEAM-A", Name: "Lag TEAM-A", Color: "#2563eb", Category: "linje", MemberCount: 5},
		},
		AbsenceReasons: []views.LookupOption{{Code: "sick", Label: "Sjuk", SortOrder: 10}},
		Cells: map[string]views.ScheduleCell{
			days[0].ISO + "_B02_FM": {
				Date:      days[0].ISO,
				Line:      "B02",
				ShiftType: "FM",
				TeamCode:  "TEAM-A",
				TeamName:  "Lag TEAM-A",
				TeamColor: "#2563eb",
				Members: []views.ScheduleCellMember{
					{ID: 1, StaffID: 10, PersonalID: "15", Name: "Samuel Bengtsson", StationRole: "p01"},
				},
			},
		},
		Staff: []views.StaffMemberRow{
			{ID: 10, PersonalID: "15", Name: "Samuel Bengtsson", AppRole: "admin", Competencies: []string{"p01", "mixer"}, Active: true},
		},
		ActiveStaff: []views.StaffMemberRow{
			{ID: 10, PersonalID: "15", Name: "Samuel Bengtsson", AppRole: "admin", Competencies: []string{"p01", "mixer"}, Active: true},
		},
	}

	var buf bytes.Buffer
	if err := views.StaffPage(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render StaffPage: %v", err)
	}
	html := buf.String()
	for _, want := range []string{"Schema", "Skiftmallar", "Stämpla period", "Registrera frånvaro", "Lag TEAM-A", "Samuel Bengtsson", "Op1", `sse-connect="/staff/events"`, `/staff/roster/stamp`, `hx-target="#staff-schedule-view"`, `hx-push-url="true"`, `__substrumSSEGuarded`} {
		if !strings.Contains(html, want) {
			t.Errorf("StaffPage HTML missing %q", want)
		}
	}
	if strings.Contains(html, "Skiftlag:") {
		t.Errorf("StaffPage schedule toolbar should not render the removed static Skiftlag: pill strip")
	}

	// Render Skiftmallar tab
	tplData := data
	tplData.ActiveTab = "templates"
	tplData.TeamBuilders = []views.TeamBuilderCard{
		{
			Team: data.Teams[0],
			Slots: []views.TeamSlotView{
				{Position: production.AllOpPositions[0], Member: &data.Staff[0]},
			},
		},
	}
	buf.Reset()
	if err := views.StaffPage(tplData).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render StaffTemplatesTab: %v", err)
	}
	tplHTML := buf.String()
	for _, want := range []string{"Skiftmallar", "+ Ny mall", "Lag TEAM-A", "/staff/teams/TEAM-A/slot"} {
		if !strings.Contains(tplHTML, want) {
			t.Errorf("StaffTemplatesTab HTML missing %q", want)
		}
	}

	buf.Reset()
	absences := []production.ShiftAbsence{{StaffID: 78, Name: "Samuel Bengtsson", Reason: "sick", Note: ""}}
	if err := views.ShiftCrewInputs(
		production.ShiftCrew{P01: "Fredrik Sjöberg", Mixer: "Andris Eglitis", Absent: "Samuel Bengtsson (Sjuk)"},
		absences,
		"Lag TEAM-1",
		true,
	).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render ShiftCrewInputs: %v", err)
	}
	crewHTML := buf.String()
	for _, want := range []string{"Förifylld från Schema", "Lag TEAM-1", "Fredrik Sjöberg", "Andris Eglitis", `name="absences_json"`, "Samuel Bengtsson"} {
		if !strings.Contains(crewHTML, want) {
			t.Errorf("ShiftCrewInputs HTML missing %q", want)
		}
	}
}

func TestStaffRosterMigrationVerificationDBIntegration(t *testing.T) {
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
	t.Cleanup(pool.Close)

	// 1. Legacy tables must be dropped
	for _, legacy := range []string{"staff_teams", "staff_schedule", "staff_schedule_members"} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`,
			legacy,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", legacy, err)
		}
		if exists {
			t.Errorf("legacy table %q still exists; expected dropped", legacy)
		}
	}

	// 2. New tables must exist
	for _, tbl := range []string{"shift_templates", "staff_roster"} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`,
			tbl,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if !exists {
			t.Fatalf("expected table %q to exist", tbl)
		}
	}

	// 3. staff.competencies is TEXT[] and shift_team / default_station_role are dropped
	var compType string
	if err := pool.QueryRow(ctx,
		`SELECT data_type FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'staff' AND column_name = 'competencies'`,
	).Scan(&compType); err != nil {
		t.Fatalf("check staff.competencies type: %v", err)
	}
	if compType != "ARRAY" {
		t.Fatalf("staff.competencies data_type = %q, want ARRAY", compType)
	}
	for _, droppedCol := range []string{"shift_team", "default_station_role"} {
		var colExists bool
		_ = pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'staff' AND column_name = $1)`,
			droppedCol,
		).Scan(&colExists)
		if colExists {
			t.Errorf("legacy column staff.%s still exists", droppedCol)
		}
	}

	// 4. Seeded absence_reason lookup_options
	opts, err := ListLookupOptions(ctx, pool, lookupCategoryAbsenceReason)
	if err != nil {
		t.Fatalf("list absence_reason: %v", err)
	}
	gotReasons := map[string]string{}
	for _, o := range opts {
		gotReasons[o.Code] = o.Label
	}
	for code, wantLabel := range map[string]string{"sick": "Sjuk", "vab": "VAB", "vacation": "Semester", "leave": "Ledig"} {
		if gotReasons[code] != wantLabel {
			t.Errorf("absence_reason[%q] = %q, want %q", code, gotReasons[code], wantLabel)
		}
	}

	// 5. Migrated shift_templates (TEAM-1, TEAM-A present; FAST TJÄNS absent) and backfilled roster
	templates, err := listShiftTemplates(ctx, pool)
	if err != nil {
		t.Fatalf("listShiftTemplates: %v", err)
	}
	tplCodes := map[string]ShiftTemplate{}
	for _, tpl := range templates {
		tplCodes[tpl.Code] = tpl
	}
	if _, ok := tplCodes["FAST TJÄNS"]; ok {
		t.Errorf("FAST TJÄNS should not be migrated as a line shift_template")
	}
	if t1, ok := tplCodes["TEAM-1"]; !ok || len(t1.Slots) == 0 {
		t.Errorf("expected migrated TEAM-1 with populated slots, got %+v", t1)
	}
	var decRows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM staff_roster WHERE work_date BETWEEN '2026-12-21' AND '2027-01-01'`).Scan(&decRows); err != nil {
		t.Fatalf("count backfilled roster rows: %v", err)
	}
	if decRows == 0 {
		t.Errorf("expected backfilled December 2026 roster rows, got 0")
	}
}

func TestStaffRosterUniqueConstraintsDBIntegration(t *testing.T) {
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
	t.Cleanup(pool.Close)

	ts := time.Now().UnixNano() % 10000000
	var s1, s2 int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO staff (personal_id, name, app_role, competencies, active) VALUES ($1, 'UQ Op 1', 'op1', ARRAY['p01'], TRUE) RETURNING id`,
		fmt.Sprintf("UQ1-%d", ts),
	).Scan(&s1); err != nil {
		t.Fatalf("insert s1: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO staff (personal_id, name, app_role, competencies, active) VALUES ($1, 'UQ Op 2', 'op1', ARRAY['p01'], TRUE) RETURNING id`,
		fmt.Sprintf("UQ2-%d", ts),
	).Scan(&s2); err != nil {
		t.Fatalf("insert s2: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id IN ($1, $2)`, s1, s2)
	})

	testDate := "2098-06-02"
	if _, err := pool.Exec(ctx,
		`INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		 VALUES ($1::date, $2, 'scheduled', 'B02', 'FM', 'p01')`,
		testDate, s1,
	); err != nil {
		t.Fatalf("initial insert: %v", err)
	}

	// idx_roster_slot must reject a second person in the same (work_date, line, shift_type, station_role)
	_, err = pool.Exec(ctx,
		`INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		 VALUES ($1::date, $2, 'scheduled', 'B02', 'FM', 'p01')`,
		testDate, s2,
	)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected 23505 unique violation on idx_roster_slot, got %v", err)
	}

	// idx_roster_person_day must reject booking s1 on another line/shift the same day
	_, err = pool.Exec(ctx,
		`INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		 VALUES ($1::date, $2, 'scheduled', 'B01', 'EM', 'p02')`,
		testDate, s1,
	)
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected 23505 unique violation on idx_roster_person_day, got %v", err)
	}
}

func TestStampPeriod4WeeksAlternateAndOverridesDBIntegration(t *testing.T) {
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
	t.Cleanup(pool.Close)

	ts := time.Now().UnixNano() % 10000000
	insertStaff := func(pid, name, role string, isAdmin bool, comp []string) int64 {
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO staff (personal_id, name, app_role, is_admin, competencies, active)
			 VALUES ($1, $2, $3, $4, $5, TRUE) RETURNING id`,
			pid, name, role, isAdmin, comp,
		).Scan(&id); err != nil {
			t.Fatalf("insert staff %s: %v", name, err)
		}
		return id
	}

	adminID := insertStaff(fmt.Sprintf("ST-ADM-%d", ts), "Stamp Admin", "admin", true, []string{})
	op1ID := insertStaff(fmt.Sprintf("ST-OP1-%d", ts), "Stamp Op1 A", "op1", false, []string{"p01"})
	op2ID := insertStaff(fmt.Sprintf("ST-OP2-%d", ts), "Stamp Op2 A", "op2", false, []string{"p02"})
	op3ID := insertStaff(fmt.Sprintf("ST-OP3-%d", ts), "Stamp Op1 B", "op1", false, []string{"p01"})
	op4ID := insertStaff(fmt.Sprintf("ST-OP4-%d", ts), "Stamp Op2 B", "op2", false, []string{"p02"})
	overrideOpID := insertStaff(fmt.Sprintf("ST-OVR-%d", ts), "Stamp Override Op", "op1", false, []string{"p01"})
	freeCompID := insertStaff(fmt.Sprintf("ST-CMP-%d", ts), "Stamp Free Competent", "op1", false, []string{"p01"})

	tplA := fmt.Sprintf("TSTA-%d", ts)
	tplB := fmt.Sprintf("TSTB-%d", ts)

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM shift_templates WHERE code IN ($1, $2)`, tplA, tplB)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id = ANY($1)`, []int64{adminID, op1ID, op2ID, op3ID, op4ID, overrideOpID, freeCompID})
	})

	if _, err := upsertShiftTemplate(ctx, pool, ShiftTemplate{
		Code:  tplA,
		Name:  "Test Mall A",
		Color: "#16a34a",
		Slots: map[string]int64{"p01": op1ID, "p02": op2ID},
	}); err != nil {
		t.Fatalf("create tplA: %v", err)
	}
	if _, err := upsertShiftTemplate(ctx, pool, ShiftTemplate{
		Code:  tplB,
		Name:  "Test Mall B",
		Color: "#2563eb",
		Slots: map[string]int64{"p01": op3ID, "p02": op4ID},
	}); err != nil {
		t.Fatalf("create tplB: %v", err)
	}

	// ISO week 2097-W10 (Monday = 2097-03-04)
	w1Mon := production.MondayOfISOWeek(2097, 10)
	w1MonISO := w1Mon.Format("2006-01-02")
	w2TueISO := w1Mon.AddDate(0, 0, 8).Format("2006-01-02") // Week 2 Tuesday
	w3MonISO := w1Mon.AddDate(0, 0, 14).Format("2006-01-02")

	// Pre-existing vacation absence for op1ID on Week 1 Monday (line IS NULL)
	if _, err := markStaffAbsent(ctx, pool, w1MonISO, op1ID, "vacation", "Planerad semester"); err != nil {
		t.Fatalf("pre-mark absent: %v", err)
	}

	// Pre-existing manual override on Week 2 Tuesday FM p01 (occupied by overrideOpID)
	if _, err := assignRosterSlotOverride(ctx, pool, w2TueISO, "B02", "FM", "p01", overrideOpID, "Specialpass"); err != nil {
		t.Fatalf("pre-assign override: %v", err)
	}

	// Test HTTP auth on POST /staff/roster/stamp (non-admin -> 403, admin -> 200)
	mux := http.NewServeMux()
	registerStaffRoutes(mux, pool, events.NewHub())

	stampPayload, _ := json.Marshal(StampPeriodRequest{
		Line:            "B02",
		StartWeek:       "2097-W10",
		Weeks:           4,
		FMTemplate:      tplA,
		EMTemplate:      tplB,
		AlternateWeekly: true,
	})

	opReq := httptest.NewRequest(http.MethodPost, "/staff/roster/stamp", bytes.NewReader(stampPayload))
	opReq.Header.Set("Content-Type", "application/json")
	opReq = opReq.WithContext(auth.WithUser(ctx, &auth.User{ID: op1ID, Role: "op1", IsAdmin: false}))
	opRec := httptest.NewRecorder()
	mux.ServeHTTP(opRec, opReq)
	if opRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /staff/roster/stamp = %d, want 403", opRec.Code)
	}

	adminUser := &auth.User{ID: adminID, Name: "Stamp Admin", Role: "admin", IsAdmin: true}
	admReq := httptest.NewRequest(http.MethodPost, "/staff/roster/stamp", bytes.NewReader(stampPayload))
	admReq.Header.Set("Content-Type", "application/json")
	admReq = admReq.WithContext(auth.WithUser(ctx, adminUser))
	admRec := httptest.NewRecorder()
	mux.ServeHTTP(admRec, admReq)
	if admRec.Code != http.StatusOK {
		t.Fatalf("admin POST /staff/roster/stamp = %d body=%s", admRec.Code, admRec.Body.String())
	}

	var res StampPeriodResult
	if err := json.Unmarshal(admRec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode stamp result: %v", err)
	}
	// 4 weeks * 5 days * 4 slots/day = 80 total slots.
	// 1 pre-existing absent (w1Mon FM p01 -> vacant) + 1 pre-existing manual override (w2Tue FM p01 -> skipped) = 78 created, 2 skipped.
	if res.CreatedCount != 78 || res.SkippedCount != 2 {
		t.Fatalf("StampPeriod result = %+v, want created=78 skipped=2", res)
	}
	if len(res.VacantSlots) != 1 || res.VacantSlots[0].WorkDate != w1MonISO || res.VacantSlots[0].StationRole != "p01" || res.VacantSlots[0].Reason != "absent" {
		t.Fatalf("unexpected VacantSlots: %+v", res.VacantSlots)
	}

	// Verify Week 1 Monday absent row kept status='absent', station_role IS NULL, and attached line='B02', shift_type='FM', source_template=tplA
	var absStatus, absLine, absShift, absTpl string
	var absRole *string
	if err := pool.QueryRow(ctx,
		`SELECT status, COALESCE(line, ''), COALESCE(shift_type, ''), station_role, COALESCE(source_template, '')
		 FROM staff_roster WHERE work_date = $1::date AND staff_id = $2`,
		w1MonISO, op1ID,
	).Scan(&absStatus, &absLine, &absShift, &absRole, &absTpl); err != nil {
		t.Fatalf("query preserved absent row: %v", err)
	}
	if absStatus != "absent" || absRole != nil || absLine != "B02" || absShift != "FM" || absTpl != tplA {
		t.Fatalf("absent row = (%q, %q, %q, %v, %q), want (absent, B02, FM, nil, %s)", absStatus, absLine, absShift, absRole, absTpl, tplA)
	}

	// Verify Week 2 Tuesday manual override was NOT overwritten AND alternation put tplB on FM (p02 = op4ID) & tplA on EM (p01 = op1ID)
	var w2OverrideStaff int64
	var w2IsManual bool
	if err := pool.QueryRow(ctx,
		`SELECT staff_id, is_manual_override FROM staff_roster
		 WHERE work_date = $1::date AND line = 'B02' AND shift_type = 'FM' AND station_role = 'p01' AND status = 'scheduled'`,
		w2TueISO,
	).Scan(&w2OverrideStaff, &w2IsManual); err != nil {
		t.Fatalf("query w2 override slot: %v", err)
	}
	if w2OverrideStaff != overrideOpID || !w2IsManual {
		t.Fatalf("w2Tue FM p01 = (staff=%d manual=%v), want (staff=%d manual=true)", w2OverrideStaff, w2IsManual, overrideOpID)
	}
	var w2EmP01, w3FmP01 int64
	_ = pool.QueryRow(ctx, `SELECT staff_id FROM staff_roster WHERE work_date = $1::date AND line = 'B02' AND shift_type = 'EM' AND station_role = 'p01'`, w2TueISO).Scan(&w2EmP01)
	_ = pool.QueryRow(ctx, `SELECT staff_id FROM staff_roster WHERE work_date = $1::date AND line = 'B02' AND shift_type = 'FM' AND station_role = 'p01'`, w3MonISO).Scan(&w3FmP01)
	if w2EmP01 != op1ID || w3FmP01 != op1ID {
		t.Fatalf("weekly alternation mismatch: w2EmP01=%d w3FmP01=%d, both want %d", w2EmP01, w3FmP01, op1ID)
	}

	// Verify editing template tplA does NOT retroactively mutate existing staff_roster rows
	editBody, _ := json.Marshal(ShiftTemplate{
		Name:  "Test Mall A Renamed",
		Color: "#9333ea",
		Slots: map[string]int64{"p01": freeCompID, "p02": op2ID},
	})
	putReq := httptest.NewRequest(http.MethodPut, "/staff/templates/"+tplA, bytes.NewReader(editBody))
	putReq.Header.Set("Content-Type", "application/json")
	putReq = putReq.WithContext(auth.WithUser(ctx, adminUser))
	putRec := httptest.NewRecorder()
	mux.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /staff/templates/%s = %d body=%s", tplA, putRec.Code, putRec.Body.String())
	}
	var stillOp1 int64
	_ = pool.QueryRow(ctx, `SELECT staff_id FROM staff_roster WHERE work_date = $1::date AND line = 'B02' AND shift_type = 'FM' AND station_role = 'p01'`, w3MonISO).Scan(&stillOp1)
	if stillOp1 != op1ID {
		t.Fatalf("editing shift_template mutated existing staff_roster! got staff=%d, want %d", stillOp1, op1ID)
	}

	// Verify availability query groups matching competency, other available, and unavailable (scheduled & absent)
	avail, err := queryStaffAvailability(ctx, pool, w1MonISO, "p01")
	if err != nil {
		t.Fatalf("queryStaffAvailability: %v", err)
	}
	foundComp, foundAbs, foundSched := false, false, false
	for _, e := range avail.MatchingCompetency {
		if e.StaffID == freeCompID {
			foundComp = true
		}
	}
	for _, e := range avail.Unavailable {
		if e.StaffID == op1ID && e.Status == "absent" && strings.Contains(e.StatusLabel, "Semester") {
			foundAbs = true
		}
		if e.StaffID == op3ID && e.Status == "scheduled" && e.StatusLabel == "B02 EM – Op1" {
			foundSched = true
		}
	}
	if !foundComp || !foundAbs || !foundSched {
		t.Fatalf("availability grouping mismatch: comp=%v abs=%v sched=%v", foundComp, foundAbs, foundSched)
	}
}

func TestMarkAbsentFreesSlotAndBatchloggShiftAbsencesDBIntegration(t *testing.T) {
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
	t.Cleanup(pool.Close)

	ts := time.Now().UnixNano() % 10000000
	insertStaff := func(pid, name, role string, isAdmin bool, comp []string) int64 {
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO staff (personal_id, name, app_role, is_admin, competencies, active)
			 VALUES ($1, $2, $3, $4, $5, TRUE) RETURNING id`,
			pid, name, role, isAdmin, comp,
		).Scan(&id); err != nil {
			t.Fatalf("insert staff %s: %v", name, err)
		}
		return id
	}

	adminID := insertStaff(fmt.Sprintf("AB-ADM-%d", ts), "Abs Admin", "admin", true, []string{})
	origOp1ID := insertStaff(fmt.Sprintf("AB-O1-%d", ts), "Samuel Test", "op1", false, []string{"p01"})
	replOp1ID := insertStaff(fmt.Sprintf("AB-R1-%d", ts), "Fredrik Ersatz", "op1", false, []string{"p01"})
	extraOpID := insertStaff(fmt.Sprintf("AB-EX-%d", ts), "Arne Extra", "op2", false, []string{"p02"})

	var createdShiftID int64
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if createdShiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, createdShiftID)
		}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id = ANY($1)`, []int64{adminID, origOp1ID, replOp1ID, extraOpID})
	})

	// Use today on P01 (no active shift on P01 in test DB) so operator scope + active shift work end-to-end
	todayISO := swedishNow().Format("2006-01-02")
	var preActiveShiftID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE line = 'P01' AND status = 'active' LIMIT 1`).Scan(&preActiveShiftID); err == nil {
		t.Skipf("P01 already has an active shift (#%d)", preActiveShiftID)
	}

	// 1. Schedule origOp1ID on P01 FM p01 and extraOpID on P01 FM p02
	if _, err := assignRosterSlotOverride(ctx, pool, todayISO, "P01", "FM", "p01", origOp1ID, ""); err != nil {
		t.Fatalf("assign origOp1ID: %v", err)
	}
	if _, err := assignRosterSlotOverride(ctx, pool, todayISO, "P01", "FM", "p02", extraOpID, ""); err != nil {
		t.Fatalf("assign extraOpID: %v", err)
	}

	// 2. Mark origOp1ID absent (sick) via POST /staff/roster/absence -> frees p01 slot while preserving line/shift_type
	mux := http.NewServeMux()
	hub := events.NewHub()
	registerStaffRoutes(mux, pool, hub)
	registerShiftRoutes(mux, pool, hub, newDocumentRenderer(""))

	adminUser := &auth.User{ID: adminID, Name: "Abs Admin", Role: "admin", IsAdmin: true}
	absBody, _ := json.Marshal(map[string]any{
		"work_date":      todayISO,
		"staff_id":       origOp1ID,
		"absence_reason": "sick",
		"note":           "Ringde in sjuk 05:30",
	})
	absReq := httptest.NewRequest(http.MethodPost, "/staff/roster/absence", bytes.NewReader(absBody))
	absReq.Header.Set("Content-Type", "application/json")
	absReq = absReq.WithContext(auth.WithUser(ctx, adminUser))
	absRec := httptest.NewRecorder()
	mux.ServeHTTP(absRec, absReq)
	if absRec.Code != http.StatusOK {
		t.Fatalf("POST /staff/roster/absence = %d body=%s", absRec.Code, absRec.Body.String())
	}

	// 3. Replacement replOp1ID can now take the freed P01 FM p01 slot
	if _, err := assignRosterSlotOverride(ctx, pool, todayISO, "P01", "FM", "p01", replOp1ID, ""); err != nil {
		t.Fatalf("expected p01 slot to be free for replacement, got error: %v", err)
	}

	// 4. Single-query Batchlogg pre-fill returns both crew (replOp1ID + extraOpID) and absences (origOp1ID)
	roster, err := queryPlannedRosterForShift(ctx, pool, todayISO, "P01", "FM")
	if err != nil {
		t.Fatalf("queryPlannedRosterForShift: %v", err)
	}
	if roster.Crew.P01 != "Fredrik Ersatz" || roster.Crew.P02 != "Arne Extra" {
		t.Fatalf("pre-filled crew = %+v, want P01=Fredrik Ersatz P02=Arne Extra", roster.Crew)
	}
	if len(roster.Absences) != 1 || roster.Absences[0].StaffID != origOp1ID || roster.Absences[0].Reason != "sick" || roster.Absences[0].Note != "Ringde in sjuk 05:30" {
		t.Fatalf("pre-filled absences = %+v, want origOp1ID sick", roster.Absences)
	}

	// 5. Start active shift -> freezes both crew and absences into shifts.data
	createdShiftID, err = createActiveShift(ctx, pool, "P01", "FM", roster.Crew, roster.Absences, production.ShiftChecklist{CIPCheck: "OK"})
	if err != nil {
		t.Fatalf("createActiveShift: %v", err)
	}
	loadedShift, err := queryShiftByID(ctx, pool, createdShiftID, nil)
	if err != nil {
		t.Fatalf("queryShiftByID: %v", err)
	}
	if loadedShift.Crew.P01 != "Fredrik Ersatz" || len(loadedShift.Absences) != 1 || loadedShift.Absences[0].StaffID != origOp1ID {
		t.Fatalf("frozen shift mismatch: crew=%+v absences=%+v", loadedShift.Crew, loadedShift.Absences)
	}

	// 6. Op1 (replOp1ID, assigned to P01 FM today) can add and remove absences directly on the active shift; op2 (extraOpID) gets 403
	op1User := &auth.User{ID: replOp1ID, Name: "Fredrik Ersatz", Role: "op1", IsAdmin: false}
	op2User := &auth.User{ID: extraOpID, Name: "Arne Extra", Role: "op2", IsAdmin: false}

	addAbsJSON, _ := json.Marshal(map[string]any{"staff_id": extraOpID, "reason": "vab", "note": "Gick hem kl 10"})
	op2Req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/shifts/%d/absences", createdShiftID), bytes.NewReader(addAbsJSON))
	op2Req.Header.Set("Content-Type", "application/json")
	op2Req = op2Req.WithContext(auth.WithUser(ctx, op2User))
	op2Rec := httptest.NewRecorder()
	mux.ServeHTTP(op2Rec, op2Req)
	if op2Rec.Code != http.StatusForbidden {
		t.Fatalf("op2 POST /shifts/{id}/absences = %d, want 403", op2Rec.Code)
	}

	op1Req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/shifts/%d/absences", createdShiftID), bytes.NewReader(addAbsJSON))
	op1Req.Header.Set("Content-Type", "application/json")
	op1Req = op1Req.WithContext(auth.WithUser(ctx, op1User))
	op1Rec := httptest.NewRecorder()
	mux.ServeHTTP(op1Rec, op1Req)
	if op1Rec.Code != http.StatusOK {
		t.Fatalf("op1 POST /shifts/{id}/absences = %d body=%s", op1Rec.Code, op1Rec.Body.String())
	}

	// Invalid reason rejected with 400
	badAbsJSON, _ := json.Marshal(map[string]any{"staff_id": extraOpID, "reason": "invalid_reason"})
	badReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/shifts/%d/absences", createdShiftID), bytes.NewReader(badAbsJSON))
	badReq.Header.Set("Content-Type", "application/json")
	badReq = badReq.WithContext(auth.WithUser(ctx, op1User))
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid absence reason = %d, want 400", badRec.Code)
	}

	// Verify shift now has 2 absences, then delete extraOpID's absence
	loadedShift, _ = queryShiftByID(ctx, pool, createdShiftID, nil)
	if len(loadedShift.Absences) != 2 {
		t.Fatalf("expected 2 shift absences after op1 add, got %+v", loadedShift.Absences)
	}

	delReq := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/shifts/%d/absences/%d", createdShiftID, extraOpID), nil)
	delReq.Header.Set("Accept", "application/json")
	delReq = delReq.WithContext(auth.WithUser(ctx, op1User))
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("op1 DELETE /shifts/{id}/absences/{staffId} = %d body=%s", delRec.Code, delRec.Body.String())
	}
	loadedShift, _ = queryShiftByID(ctx, pool, createdShiftID, nil)
	if len(loadedShift.Absences) != 1 || loadedShift.Absences[0].StaffID != origOp1ID {
		t.Fatalf("expected 1 shift absence after delete, got %+v", loadedShift.Absences)
	}

	// 7. Staff competencies update endpoint (PUT /staff/members/{id}/competencies)
	compBody, _ := json.Marshal(map[string]any{
		"competencies": []string{"p01", "p02", "mixer"},
		"active":       true,
		"app_role":     "op1",
	})
	compReq := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/staff/members/%d/competencies", replOp1ID), bytes.NewReader(compBody))
	compReq.Header.Set("Content-Type", "application/json")
	compReq = compReq.WithContext(auth.WithUser(ctx, adminUser))
	compRec := httptest.NewRecorder()
	mux.ServeHTTP(compRec, compReq)
	if compRec.Code != http.StatusOK {
		t.Fatalf("PUT /staff/members/{id}/competencies = %d body=%s", compRec.Code, compRec.Body.String())
	}
	var savedComp []string
	if err := pool.QueryRow(ctx, `SELECT competencies FROM staff WHERE id = $1`, replOp1ID).Scan(&savedComp); err != nil {
		t.Fatalf("query saved competencies: %v", err)
	}
	if !slices.Equal(savedComp, []string{"mixer", "p01", "p02"}) {
		t.Fatalf("saved competencies = %v, want [mixer p01 p02]", savedComp)
	}
}
