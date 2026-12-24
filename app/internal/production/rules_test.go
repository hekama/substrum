package production

import (
	"testing"
	"time"
)

func TestCalculateBBF(t *testing.T) {
	base := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)

	if got := CalculateBBF(base, 546); got != "2028-06-22" {
		t.Fatalf("CalculateBBF(2026-12-24, 546) = %q, want 2028-06-22", got)
	}
	if got := CalculateBBF(base, 365); got != "2027-12-24" {
		t.Fatalf("CalculateBBF(2026-12-24, 365) = %q, want 2027-12-24", got)
	}
	// Fallback to 546 days when bb_days <= 0.
	if got := CalculateBBF(base, 0); got != "2028-06-22" {
		t.Fatalf("CalculateBBF(2026-12-24, 0) = %q, want 2028-06-22", got)
	}
}

func TestBuildBatchNumberAndShiftRef(t *testing.T) {
	now := time.Date(2026, 12, 24, 8, 15, 0, 0, time.UTC)
	if got := BuildBatchNumber("29619", now); got != "2961924122026" {
		t.Fatalf("BuildBatchNumber = %q, want 2961924122026", got)
	}
	if got := BuildShiftRef("B02", "FM", now); got != "261224-B02-FM" {
		t.Fatalf("BuildShiftRef = %q, want 261224-B02-FM", got)
	}
}

func TestEvaluateControlTolerances(t *testing.T) {
	snap := BomSnapshot{
		BrixNominal: "1.60",
		CO2Nominal:  "5.00",
		PasteurTemp: "72-74",
	}

	ptr := func(v float64) *float64 { return &v }

	// All within tolerances (Brix 1.2–2.0, CO2 4.7–5.3, Pasteur 72–74, pH 0–13)
	inRange := EvaluateControlTolerances(snap, ptr(1.8), ptr(5.2), ptr(73.2), ptr(3.3))
	if inRange.AnyOutOfRange() {
		t.Fatalf("expected all in range, got %+v", inRange)
	}

	// Brix out high (2.1 > 2.0), CO2 out low (4.5 < 4.7), Pasteur out high (74.5 > 74), pH out (13.5 > 13)
	outRange := EvaluateControlTolerances(snap, ptr(2.1), ptr(4.5), ptr(74.5), ptr(13.5))
	if !outRange.BrixOut || !outRange.CO2Out || !outRange.PasteurOut || !outRange.PHOut {
		t.Fatalf("expected all out of range, got %+v", outRange)
	}

	// Single-value pasteur target uses -1.0 / +2.0 asymmetric tolerance
	snapSingle := BomSnapshot{PasteurTemp: "72.0"}
	okHigh := EvaluateControlTolerances(snapSingle, nil, nil, ptr(74.0), nil)
	if okHigh.PasteurOut {
		t.Fatalf("expected 74.0 within 71–74, got out")
	}
	tooLow := EvaluateControlTolerances(snapSingle, nil, nil, ptr(70.9), nil)
	if !tooLow.PasteurOut {
		t.Fatalf("expected 70.9 below 71.0 to be out of range")
	}
}

func TestEvaluateLidChange(t *testing.T) {
	// Same lid -> none
	r := EvaluateLidChange("Silver", "silver", "100", "Next", 30000, 25000, false)
	if r.Status != "none" {
		t.Fatalf("same lid status = %q, want none", r.Status)
	}

	// Different lid, > 8000 remaining -> upcoming
	r = EvaluateLidChange("Silver", "Svart", "100", "Next", 30000, 10000, false)
	if r.Status != "upcoming" || r.RemainingCans != 20000 {
		t.Fatalf("upcoming lid status = %+v", r)
	}

	// Different lid, <= 8000 remaining -> due
	r = EvaluateLidChange("Silver", "Svart", "100", "Next", 30000, 22500, false)
	if r.Status != "due" || r.RemainingCans != 7500 {
		t.Fatalf("due lid status = %+v", r)
	}

	// Acknowledged -> acknowledged
	r = EvaluateLidChange("Silver", "Svart", "100", "Next", 30000, 22500, true)
	if r.Status != "acknowledged" {
		t.Fatalf("acknowledged lid status = %q, want acknowledged", r.Status)
	}
}

func TestCalcHmDiffAndInheritStartupChecks(t *testing.T) {
	dur, mins, ok := CalcHmDiff("08:15", "08:42")
	if !ok || dur != "00:27:00" || mins != 27 {
		t.Fatalf("CalcHmDiff(08:15, 08:42) = (%q, %d, %v)", dur, mins, ok)
	}

	if _, _, ok := CalcHmDiff("09:00", "08:30"); ok {
		t.Fatal("expected ok=false when stop <= start")
	}

	inherited := InheritStartupChecks(ShiftChecklist{
		CIPCheck:      "OK",
		DesFiller:     "OK",
		FillLevel:     "OK",
		DateMarker:    "OK",
		RinserType:    "OK",
		Refractometer: "OK",
	}, "AH")
	if inherited.CIPControl != "OK" || inherited.Foaming != "OK" || inherited.FillLevelCheck != "OK" ||
		inherited.DateCheck != "OK" || inherited.RinseWater != "OK" || inherited.ProductSheet != "" || inherited.OperatorSign != "AH" {
		t.Fatalf("unexpected inherited startup checks: %+v", inherited)
	}
}
