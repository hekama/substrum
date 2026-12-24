package main

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestParseStaffForm(t *testing.T) {
	t.Run("valid operator input", func(t *testing.T) {
		form := url.Values{
			"personal_id":          {"105"},
			"name":                 {"  Anna Lind  "},
			"email":                {"anna@13protein.com"},
			"phone":                {"070-123456"},
			"app_role":             {"planner"},
			"shift_team":           {"TEAM-A"},
			"default_station_role": {"P01"},
			"competencies":         {"Tappförare, Pastör"},
		}
		in, err := parseStaffForm(form)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.PersonalID != "105" || in.Name != "Anna Lind" || in.AppRole != "planner" || in.IsAdmin {
			t.Fatalf("unexpected parsed staff: %+v", in)
		}
		if in.ShiftTeam == nil || *in.ShiftTeam != "TEAM-A" {
			t.Fatalf("shift_team = %v, want TEAM-A", in.ShiftTeam)
		}
		if in.DefaultStationRole == nil || *in.DefaultStationRole != "P01" {
			t.Fatalf("default_station_role = %v, want P01", in.DefaultStationRole)
		}
	})

	t.Run("admin role sets IsAdmin", func(t *testing.T) {
		in, err := parseStaffForm(url.Values{"personal_id": {"200"}, "name": {"Admin User"}, "app_role": {"admin"}})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !in.IsAdmin || in.AppRole != "admin" {
			t.Fatalf("expected IsAdmin=true, got %+v", in)
		}
	})

	t.Run("missing required fields rejected", func(t *testing.T) {
		if _, err := parseStaffForm(url.Values{"name": {"Only Name"}}); err == nil {
			t.Fatal("expected error when personal_id missing")
		}
	})

	t.Run("invalid station role rejected", func(t *testing.T) {
		if _, err := parseStaffForm(url.Values{"personal_id": {"201"}, "name": {"Bad Role"}, "default_station_role": {"INVALID"}}); err == nil {
			t.Fatal("expected error for invalid station role")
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

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}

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

	cancel()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if hub.ScheduleSubscriberCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected 0 schedule subscribers after disconnect, got %d", hub.ScheduleSubscriberCount())
}

func TestStaffViewsRender(t *testing.T) {
	days := production.WeekDays(2026, 52)
	data := views.StaffPlannerData{
		ActiveTab:    "schedule",
		WeekKey:      "2026-W52",
		PrevWeekKey:  "2026-W51",
		NextWeekKey:  "2026-W53",
		WeekOptions:  []views.WeekOption{{Key: "2026-W52", Label: "2026 – Vecka 52"}},
		Days:         days,
		Teams:        []views.TeamRow{{Code: "TEAM-A", Name: "Lag TEAM-A", Color: "#2563eb", Category: "linje", MemberCount: 5}},
		Cells: map[string]views.ScheduleCell{
			"2026-12-24_B02_FM": {
				ScheduleID: 1,
				Date:       "2026-12-24",
				Line:       "B02",
				ShiftType:  "FM",
				TeamCode:   "TEAM-A",
				TeamName:   "Lag TEAM-A",
				TeamColor:  "#2563eb",
				Members: []views.ScheduleCellMember{
					{ID: 1, StaffID: 78, PersonalID: "15", Name: "Samuel Bengtsson", StationRole: "P01"},
				},
			},
		},
		Staff: []views.StaffMemberRow{
			{ID: 78, PersonalID: "15", Name: "Samuel Bengtsson", AppRole: "admin", ShiftTeam: "TEAM-A", DefaultStationRole: "P01", Active: true},
		},
		StatusFilter: "active",
	}

	var schedBuf bytes.Buffer
	if err := views.StaffPage(data).Render(context.Background(), &schedBuf); err != nil {
		t.Fatalf("render StaffPage schedule: %v", err)
	}
	schedHTML := schedBuf.String()
	for _, want := range []string{
		`Schema`,
		`sse-connect="/staff/events"`,
		`hx-trigger="sse:schedule-updated"`,
		`/staff/schedule/copy-week`,
		`FM ↔ EM`,
		`/staff/schedule/fill-week`,
		`Samuel Bengtsson`,
		`Lag TEAM-A`,
	} {
		if !strings.Contains(schedHTML, want) {
			t.Errorf("schedule HTML missing %q", want)
		}
	}

	data.ActiveTab = "directory"
	var dirBuf bytes.Buffer
	if err := views.StaffPage(data).Render(context.Background(), &dirBuf); err != nil {
		t.Fatalf("render StaffPage directory: %v", err)
	}
	for _, want := range []string{`Personalregister`, `/staff/members`, `Samuel Bengtsson`, `Avaktivera`} {
		if !strings.Contains(dirBuf.String(), want) {
			t.Errorf("directory HTML missing %q", want)
		}
	}

	data.ActiveTab = "builder"
	data.Builder = &views.ScheduleCellModalData{
		WeekKey:      "2026-W52",
		Date:         "2026-12-24",
		Line:         "B02",
		ShiftType:    "FM",
		InlineTarget: "#crew-builder-panel",
		Slots: []views.OpSlotView{
			{
				Position: production.AllOpPositions[0],
				Member:   &views.ScheduleCellMember{ID: 1, StaffID: 78, PersonalID: "15", Name: "Samuel Bengtsson", StationRole: "P01"},
			},
			{
				Position: production.AllOpPositions[1],
			},
		},
		Available: []views.StaffOptionWithConflict{
			{Member: views.StaffMemberRow{ID: 78, Name: "Samuel Bengtsson"}, SameShiftOp: "Op1"},
			{Member: views.StaffMemberRow{ID: 79, Name: "Arne Hamberg"}, Conflict: "B01 FM – Op2"},
		},
	}
	var builderBuf bytes.Buffer
	if err := views.StaffPage(data).Render(context.Background(), &builderBuf); err != nil {
		t.Fatalf("render StaffPage builder: %v", err)
	}
	builderHTML := builderBuf.String()
	for _, want := range []string{
		`Skiftlagsbyggare`,
		`Op1 (Skiftledare)`,
		`hx-post="/staff/schedule/slot"`,
		`Bokad: B01 FM – Op2`,
		`Samuel Bengtsson`,
	} {
		if !strings.Contains(builderHTML, want) {
			t.Errorf("builder HTML missing %q", want)
		}
	}
	if strings.Contains(builderHTML, `draggable="true"`) {
		t.Error("builder HTML must not use drag-and-drop")
	}

	var crewBuf bytes.Buffer
	crew := production.ShiftCrew{P01: "Samuel Bengtsson", P02: "Arne Hamberg", Mixer: "Peter Stefansson", Warehouse: "Jonatan Grenander"}
	if err := views.ShiftCrewInputs(crew, "Lag TEAM-A", true).Render(context.Background(), &crewBuf); err != nil {
		t.Fatalf("render ShiftCrewInputs: %v", err)
	}
	for _, want := range []string{`Förifylld från Schema`, `Op1 (Skiftledare`, `Samuel Bengtsson`, `Arne Hamberg`, `Peter Stefansson`, `Jonatan Grenander`} {
		if !strings.Contains(crewBuf.String(), want) {
			t.Errorf("crew inputs HTML missing %q", want)
		}
	}
}

// TestStaffCRUDAndScheduleDBIntegration verifies staff CRUD, double-booking enforcement,
// and planned crew lookup for Batchlogg directly against PostgreSQL when DATABASE_URL is set.
func TestStaffCRUDAndScheduleDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set; skipping DB integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect pg: %v", err)
	}
	defer pool.Close()

	const testPID = "TEST-SCHED-999"
	const testPID2 = "TEST-SCHED-998"
	const testPID3 = "TEST-SCHED-997"
	// 2099-06-15 is Monday of 2099-W25; 2099-06-22 is Monday of 2099-W26.
	const testDate = "2099-06-15"
	const nextWeekDate = "2099-06-22"

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM staff_schedule WHERE work_date IN ($1::date, $2::date)`, testDate, nextWeekDate)
		_, _ = pool.Exec(ctx, `DELETE FROM staff WHERE personal_id IN ($1, $2, $3)`, testPID, testPID2, testPID3)
	}
	cleanup()
	defer cleanup()

	// 1. Create staff members
	roleP01 := "P01"
	for _, m := range []struct {
		pid  string
		name string
	}{
		{testPID, "Test Operatör"},
		{testPID2, "Test EM Operatör"},
		{testPID3, "Test DAG Operatör"},
	} {
		in := staffFormInput{
			PersonalID:         m.pid,
			Name:               m.name,
			AppRole:            "op1",
			DefaultStationRole: &roleP01,
			Competencies:       "Tappförare",
		}
		if err := createStaffMember(ctx, pool, in); err != nil {
			t.Fatalf("createStaffMember %s: %v", m.pid, err)
		}
	}

	var staffID, staffID2, staffID3 int64
	if err := pool.QueryRow(ctx, `SELECT id FROM staff WHERE personal_id = $1`, testPID).Scan(&staffID); err != nil {
		t.Fatalf("lookup created staff: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM staff WHERE personal_id = $1`, testPID2).Scan(&staffID2); err != nil {
		t.Fatalf("lookup created staff 2: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM staff WHERE personal_id = $1`, testPID3).Scan(&staffID3); err != nil {
		t.Fatalf("lookup created staff 3: %v", err)
	}

	// 2. Assign FM, EM, and DAG on testDate (2099-W25 Monday)
	if err := addMemberToSlot(ctx, pool, testDate, "B02", "FM", staffID, "P01"); err != nil {
		t.Fatalf("addMemberToSlot B02 FM: %v", err)
	}
	if err := addMemberToSlot(ctx, pool, testDate, "B02", "EM", staffID2, "P01"); err != nil {
		t.Fatalf("addMemberToSlot B02 EM: %v", err)
	}
	if err := addMemberToSlot(ctx, pool, testDate, "P01", "DAG", staffID3, "P01"); err != nil {
		t.Fatalf("addMemberToSlot P01 DAG: %v", err)
	}

	// 3. Double-booking on B01 EM same date must be rejected!
	if err := addMemberToSlot(ctx, pool, testDate, "B01", "EM", staffID, "P02"); err == nil {
		t.Fatal("expected double-booking error on same work_date, got nil")
	}

	// 4. Batchlogg shift-start crew lookup must return Test Operatör in P01
	crew, _, hasSched, err := queryPlannedCrewForShift(ctx, pool, testDate, "B02", "FM")
	if err != nil {
		t.Fatalf("queryPlannedCrewForShift: %v", err)
	}
	if !hasSched || crew.P01 != "Test Operatör" {
		t.Fatalf("planned crew = (%+v, hasSched=%v), want P01='Test Operatör'", crew, hasSched)
	}

	// 5. Copy 2099-W25 -> 2099-W26 with FM <-> EM rotation (DAG unchanged)
	copied, skipped, err := copyWeekSchedule(ctx, pool, "2099-W25", "2099-W26", true)
	if err != nil {
		t.Fatalf("copyWeekSchedule rotated: %v", err)
	}
	if copied != 3 || skipped != 0 {
		t.Fatalf("copyWeekSchedule = (copied=%d, skipped=%d), want (3, 0)", copied, skipped)
	}

	// Previous FM (Test Operatör) is now on EM; previous EM (Test EM Operatör) is now on FM; DAG stays DAG
	emCrew, _, hasEM, err := queryPlannedCrewForShift(ctx, pool, nextWeekDate, "B02", "EM")
	if err != nil || !hasEM || emCrew.P01 != "Test Operatör" {
		t.Fatalf("next week B02 EM = (%+v, has=%v, err=%v), want P01='Test Operatör'", emCrew, hasEM, err)
	}
	fmCrew, _, hasFM, err := queryPlannedCrewForShift(ctx, pool, nextWeekDate, "B02", "FM")
	if err != nil || !hasFM || fmCrew.P01 != "Test EM Operatör" {
		t.Fatalf("next week B02 FM = (%+v, has=%v, err=%v), want P01='Test EM Operatör'", fmCrew, hasFM, err)
	}
	dagCrew, _, hasDAG, err := queryPlannedCrewForShift(ctx, pool, nextWeekDate, "P01", "DAG")
	if err != nil || !hasDAG || dagCrew.P01 != "Test DAG Operatör" {
		t.Fatalf("next week P01 DAG = (%+v, has=%v, err=%v), want P01='Test DAG Operatör'", dagCrew, hasDAG, err)
	}
}

// TestShiftCrewBuilderSlotAndDoubleBookingDBIntegration verifies:
// 1. Assigning Op1 (Skiftledare), Op2, Op3 via slot builder & Batchlogg ShiftLeader integration
// 2. PostgreSQL UNIQUE constraints rejecting both cross-line double-booking and duplicate OP slots
// 3. HTMX POST /staff/schedule/slot returning a clear Swedish inline error on conflict
// 4. Atomic swap (Op2 -> Op1) and clearing a single slot
func TestShiftCrewBuilderSlotAndDoubleBookingDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set; skipping DB integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect pg: %v", err)
	}
	defer pool.Close()

	const testDate = "2099-07-06"
	pids := []string{"TEST-CREW-1", "TEST-CREW-2", "TEST-CREW-3"}

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM staff_schedule WHERE work_date = $1::date`, testDate)
		_, _ = pool.Exec(ctx, `DELETE FROM staff WHERE personal_id = ANY($1)`, pids)
	}
	cleanup()
	defer cleanup()

	names := []string{"Skiftledare Anna", "Operatör Erik", "Operatör Sara"}
	ids := make([]int64, len(pids))
	for i := range pids {
		if err := createStaffMember(ctx, pool, staffFormInput{
			PersonalID: pids[i],
			Name:       names[i],
			AppRole:    "op1",
		}); err != nil {
			t.Fatalf("create staff %s: %v", pids[i], err)
		}
		if err := pool.QueryRow(ctx, `SELECT id FROM staff WHERE personal_id = $1`, pids[i]).Scan(&ids[i]); err != nil {
			t.Fatalf("lookup staff %s: %v", pids[i], err)
		}
	}

	// 1. Assign Op1 (Skiftledare), Op2, Op3 on B02 FM
	if _, err := assignSlotMember(ctx, pool, testDate, "B02", "FM", "P01", ids[0]); err != nil {
		t.Fatalf("assign Op1: %v", err)
	}
	if _, err := assignSlotMember(ctx, pool, testDate, "B02", "FM", "P02", ids[1]); err != nil {
		t.Fatalf("assign Op2: %v", err)
	}
	if _, err := assignSlotMember(ctx, pool, testDate, "B02", "FM", "P03", ids[2]); err != nil {
		t.Fatalf("assign Op3: %v", err)
	}

	// Batchlogg planned crew must identify Anna as Op1 / Skiftledare
	crew, _, hasSched, err := queryPlannedCrewForShift(ctx, pool, testDate, "B02", "FM")
	if err != nil || !hasSched || crew.ShiftLeader() != "Skiftledare Anna" || crew.P02 != "Operatör Erik" || crew.P03 != "Operatör Sara" {
		t.Fatalf("unexpected Batchlogg planned crew: %+v (has=%v, err=%v)", crew, hasSched, err)
	}

	// 2. Attempt to double-book Skiftledare Anna on B01 FM same date & shift via HTMX handler
	hub := events.NewHub()
	mux := http.NewServeMux()
	registerStaffRoutes(mux, pool, hub)

	form := url.Values{
		"week":         {"2099-W28"},
		"date":         {testDate},
		"line":         {"B01"},
		"shift_type":   {"FM"},
		"station_role": {"P01"},
		"staff_id":     {strconv.FormatInt(ids[0], 10)},
		"target":       {"#crew-builder-panel"},
	}
	req := httptest.NewRequest(http.MethodPost, "/staff/schedule/slot", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /staff/schedule/slot status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Dubbelbokning stoppad") || !strings.Contains(body, "Skiftledare Anna") {
		t.Fatalf("expected Swedish double-booking inline warning, got body len=%d", len(body))
	}

	// 3. Direct PostgreSQL UNIQUE constraint checks (race-condition protection)
	var b02SchedID, b01SchedID int64
	_ = pool.QueryRow(ctx, `SELECT id FROM staff_schedule WHERE work_date = $1::date AND line = 'B02' AND shift_type = 'FM'`, testDate).Scan(&b02SchedID)
	_ = pool.QueryRow(ctx, `INSERT INTO staff_schedule (work_date, line, shift_type) VALUES ($1::date, 'B01', 'FM') ON CONFLICT (work_date, line, shift_type) DO UPDATE SET updated_at = NOW() RETURNING id`, testDate).Scan(&b01SchedID)

	// 3a. Same person on two different lines on same date + shift must violate PostgreSQL UNIQUE
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO staff_schedule_members (schedule_id, work_date, line, shift_type, staff_id, station_role)
		 VALUES ($1, $2::date, 'B01', 'FM', $3, 'P01')`,
		b01SchedID, testDate, ids[0],
	); err == nil {
		t.Fatal("expected PostgreSQL UNIQUE violation for double-booking across lines")
	}

	// 3b. Two different people occupying the same OP slot on same line/date/shift must violate idx_schedule_members_one_per_op_slot
	if _, err := pool.Exec(
		ctx,
		`UPDATE staff_schedule_members SET station_role = 'P01' WHERE schedule_id = $1 AND staff_id = $2`,
		b02SchedID, ids[1],
	); err == nil {
		t.Fatal("expected PostgreSQL UNIQUE violation for duplicate OP slot P01 on same line/date/shift")
	}

	// 4. Atomic swap within same shift: promote Operatör Erik (Op2) -> Op1 (Skiftledare)
	if _, err := assignSlotMember(ctx, pool, testDate, "B02", "FM", "P01", ids[1]); err != nil {
		t.Fatalf("atomic swap Op2 -> Op1 failed: %v", err)
	}
	swappedCrew, _, _, err := queryPlannedCrewForShift(ctx, pool, testDate, "B02", "FM")
	if err != nil || swappedCrew.ShiftLeader() != "Operatör Erik" || swappedCrew.P02 != "Skiftledare Anna" {
		t.Fatalf("unexpected swapped crew: %+v (err=%v)", swappedCrew, err)
	}

	// 5. Clear Op3 slot cleanly
	if _, err := assignSlotMember(ctx, pool, testDate, "B02", "FM", "P03", 0); err != nil {
		t.Fatalf("clear Op3 failed: %v", err)
	}
	afterClear, _, _, err := queryPlannedCrewForShift(ctx, pool, testDate, "B02", "FM")
	if err != nil || afterClear.P03 != "" || afterClear.ShiftLeader() != "Operatör Erik" {
		t.Fatalf("unexpected crew after clearing Op3: %+v", afterClear)
	}
}
