package production

import "testing"

func TestISOWeekHelpers(t *testing.T) {
	y, w, ok := ParseISOWeekKey("2026-W52")
	if !ok || y != 2026 || w != 52 {
		t.Fatalf("ParseISOWeekKey = (%d, %d, %v)", y, w, ok)
	}
	if _, _, ok := ParseISOWeekKey("invalid"); ok {
		t.Fatal("expected invalid week key to fail")
	}

	days := WeekDays(2026, 52)
	if len(days) != 7 {
		t.Fatalf("expected 7 days, got %d", len(days))
	}
	if days[0].ISO != "2026-12-21" || days[3].ISO != "2026-12-24" || days[6].ISO != "2026-12-27" {
		t.Fatalf("unexpected 2026-W52 dates: mon=%s thu=%s sun=%s", days[0].ISO, days[3].ISO, days[6].ISO)
	}

	ny, nw := ShiftWeek(2026, 52, 1)
	if ny != 2026 || nw != 53 {
		t.Fatalf("ShiftWeek(2026, 52, +1) = (%d, %d), want (2026, 53)", ny, nw)
	}
	py, pw := ShiftWeek(2026, 52, -1)
	if py != 2026 || pw != 51 {
		t.Fatalf("ShiftWeek(2026, 52, -1) = (%d, %d), want (2026, 51)", py, pw)
	}
}

func TestBuildShiftCrewFromMembers(t *testing.T) {
	crew := BuildShiftCrewFromMembers([]PlannedMember{
		{StaffID: 1, Name: "Samuel Bengtsson", StationRole: "P01"},
		{StaffID: 2, Name: "Arne Hamberg", StationRole: "P02"},
		{StaffID: 3, Name: "Carmen Walker", StationRole: "P03"},
		{StaffID: 4, Name: "Peter Stefansson", StationRole: "Blandare"},
		{StaffID: 5, Name: "Jonatan Grenander", StationRole: "Truck"},
		{StaffID: 6, Name: "Bill Front", StationRole: "P02"},
	})

	if crew.P01 != "Samuel Bengtsson" {
		t.Fatalf("P01 = %q", crew.P01)
	}
	if crew.P02 != "Arne Hamberg, Bill Front" {
		t.Fatalf("P02 = %q", crew.P02)
	}
	if crew.P03 != "Carmen Walker" || crew.Mixer != "Peter Stefansson" || crew.Warehouse != "Jonatan Grenander" {
		t.Fatalf("unexpected crew: %+v", crew)
	}
}

func TestAlternateShiftType(t *testing.T) {
	if got := AlternateShiftType("FM"); got != "EM" {
		t.Fatalf("AlternateShiftType(FM) = %q, want EM", got)
	}
	if got := AlternateShiftType("EM"); got != "FM" {
		t.Fatalf("AlternateShiftType(EM) = %q, want FM", got)
	}
	if got := AlternateShiftType("DAG"); got != "DAG" {
		t.Fatalf("AlternateShiftType(DAG) = %q, want DAG", got)
	}
}

func TestOpPositionsAndShiftLeader(t *testing.T) {
	b02 := PositionsForLine("B02")
	if len(b02) < 4 || !b02[0].IsShiftLeader || b02[0].Code != "p01" || b02[0].DisplayLabel != "Op1 (Skiftledare)" {
		t.Fatalf("unexpected B02 positions: %+v", b02)
	}
	if !IsShiftLeaderRole("p01") || !IsShiftLeaderRole("P01") || IsShiftLeaderRole("p02") {
		t.Fatal("only p01/Op1 should be ShiftLeader")
	}
	if got := StationRoleShortOp("p02"); got != "Op2" {
		t.Fatalf("StationRoleShortOp(p02) = %q, want Op2", got)
	}
	if got := StationRoleShortOp("P02"); got != "Op2" {
		t.Fatalf("StationRoleShortOp(P02) = %q, want Op2", got)
	}
	if got, ok := NormalizeStationRole("Blandare"); !ok || got != "mixer" {
		t.Fatalf("NormalizeStationRole(Blandare) = (%q, %v), want (mixer, true)", got, ok)
	}
	if got, ok := NormalizeStationRole("Truck"); !ok || got != "warehouse" {
		t.Fatalf("NormalizeStationRole(Truck) = (%q, %v), want (warehouse, true)", got, ok)
	}
	crew := ShiftCrew{P01: "Anna Lind", P02: "Erik Holm"}
	if got := crew.ShiftLeader(); got != "Anna Lind" {
		t.Fatalf("ShiftLeader() = %q, want Anna Lind", got)
	}
}
