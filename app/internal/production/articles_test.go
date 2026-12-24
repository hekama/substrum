package production

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBarcodeValidationAndMatching(t *testing.T) {
	// Valid EAN-13 examples from live articles + AppSheet default
	for _, code := range []string{"", "0000000000000", "7350171620693", "7350190260429", "6430039222748"} {
		if !IsValidEAN13(code) {
			t.Errorf("IsValidEAN13(%q) = false, want true", code)
		}
	}
	for _, bad := range []string{"12345", "7350171620694", "735017162069A", "17350077750972"} {
		if IsValidEAN13(bad) {
			t.Errorf("IsValidEAN13(%q) = true, want false", bad)
		}
	}

	// Valid GTIN-13 and GTIN-14
	for _, code := range []string{"", "0000000000000", "00000000000000", "7350190260429", "07350190260429", "17350077750972"} {
		if !IsValidGTIN13Or14(code) {
			t.Errorf("IsValidGTIN13Or14(%q) = false, want true", code)
		}
	}
	for _, bad := range []string{"123456789012", "17350077750979"} {
		if IsValidGTIN13Or14(bad) {
			t.Errorf("IsValidGTIN13Or14(%q) = true, want false", bad)
		}
	}

	// Leading-zero equivalence between 13-digit EAN and 14-digit GTIN
	if !BarcodeMatches("07350190260429", "7350190260429") {
		t.Fatal("expected 14-digit 0-prefixed GTIN to match 13-digit EAN")
	}
	if !BarcodeMatches("7350190260429", " 07350190260429 ") {
		t.Fatal("expected 13-digit EAN to match padded 14-digit GTIN")
	}
	if BarcodeMatches("7350190260429", "7350171620693") {
		t.Fatal("distinct barcodes should not match")
	}
}

func TestResolveDriveRecipeLinksAndJulian(t *testing.T) {
	if got := ResolveDriveRecipeLinks(""); got != nil {
		t.Fatalf("expected nil for empty recipe file, got %+v", got)
	}

	direct := ResolveDriveRecipeLinks("1aCUC4hQpVHRMUI4VMTYJx5UAXJe0Yg8a")
	if direct == nil || !direct.IsDirectID || !strings.Contains(direct.PreviewURL, "/preview") {
		t.Fatalf("unexpected direct Drive link: %+v", direct)
	}

	fromURL := ResolveDriveRecipeLinks("https://drive.google.com/file/d/1aCUC4hQpVHRMUI4VMTYJx5UAXJe0Yg8a/view?usp=sharing")
	if fromURL == nil || !fromURL.IsDirectID || fromURL.ViewURL != "https://drive.google.com/file/d/1aCUC4hQpVHRMUI4VMTYJx5UAXJe0Yg8a/view" {
		t.Fatalf("unexpected URL Drive link: %+v", fromURL)
	}

	byName := ResolveDriveRecipeLinks("recipes/cola_2026.pdf")
	if byName == nil || byName.IsDirectID || byName.Label != "cola_2026.pdf" || !strings.Contains(byName.ViewURL, "drive.google.com/drive/search?q=") {
		t.Fatalf("unexpected filename link: %+v", byName)
	}

	jul := CalcJulianDate(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))
	if jul != "26358" {
		t.Fatalf("CalcJulianDate(2026-12-24) = %q, want 26358", jul)
	}

	if got := NormalizeBBDays(18); got != 546 {
		t.Fatalf("NormalizeBBDays(18) = %d, want 546", got)
	}
	if got := NormalizeBBDays(12); got != 365 {
		t.Fatalf("NormalizeBBDays(12) = %d, want 365", got)
	}
	if got := NormalizeBBDays(728); got != 728 {
		t.Fatalf("NormalizeBBDays(728) = %d, want 728", got)
	}
}

func TestQualitySpecsOverridesAndBomSerialization(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	snap := BomSnapshot{
		BancoArt:        "99001",
		Name:            "Test Dryck",
		BatchPrefix:     "S99001",
		CompatibleLines: []string{"B01", "B02"},
		BrixNominal:     "5.0",
		CO2Nominal:      "5.2",
		PasteurTemp:     "72.0",
		QualitySpecs: QualitySpecs{
			BrixMin:          f(4.8),
			BrixMax:          f(5.2),
			CO2Min:           f(5.0),
			CO2Max:           f(5.4),
			PasteurMin:       f(71.5),
			PasteurMax:       f(73.5),
			PHTarget:         f(3.2),
			PHMin:            f(3.0),
			PHMax:            f(3.5),
			FillHeightTarget: f(12.0),
			FillHeightMin:    f(10.0),
			FillHeightMax:    f(14.0),
			FillHeightUnit:   "mm",
		},
		RecipeItems: []BomItem{
			{ItemType: "ingredient", Code: "AR-01", Name: "Arom Citron", Quantity: "2.5", Unit: "kg"},
			{ItemType: "packaging", Code: "LBL-01", Name: "Etikett Citron", Quantity: "1", Unit: "st"},
		},
	}

	// Verify round-trip JSON serialization for frozen recept_bom_snapshot
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal BomSnapshot: %v", err)
	}
	var decoded BomSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal BomSnapshot: %v", err)
	}
	if decoded.BatchPrefix != "S99001" || len(decoded.RecipeItems) != 2 || decoded.QualitySpecs.PHMin == nil || *decoded.QualitySpecs.PHMin != 3.0 {
		t.Fatalf("round-trip mismatch: %+v", decoded)
	}

	// Custom tighter Brix tolerance (4.8–5.2): 5.3 would be OK under default +/-0.4, but OUT under override!
	tol := EvaluateControlTolerances(decoded, f(5.3), f(5.2), f(72.5), f(3.6))
	if !tol.BrixOut {
		t.Fatal("expected Brix 5.3 to be out of custom range 4.8–5.2")
	}
	if tol.CO2Out || tol.PasteurOut {
		t.Fatalf("expected CO2 & Pasteur in range, got %+v", tol)
	}
	if !tol.PHOut {
		t.Fatal("expected pH 3.6 to be out of custom range 3.0–3.5")
	}
	if tol.FillHeightSpec.Label != "12 mm" || tol.FillHeightSpec.Hint != "(10–14)" {
		t.Fatalf("unexpected FillHeightSpec: %+v", tol.FillHeightSpec)
	}
}

func TestBuildNiceLabelCSV(t *testing.T) {
	csv := BuildNiceLabelCSV([]NiceLabelRow{
		{
			BancoArt:      "19652",
			Name:          "Herrljunga; Sour \"Cola\"",
			GTIN:          "7312720144531",
			BBDays:        "548",
			DFPSize:       24,
			DFPsPerPallet: 70,
			HasCanLabel:   true,
			Status:        "Godkänd",
		},
	})
	if !strings.HasPrefix(csv, "\uFEFFBanco_Art;") {
		t.Fatalf("missing UTF-8 BOM or header: %q", csv[:40])
	}
	if !strings.Contains(csv, `"Herrljunga; Sour ""Cola"""`) {
		t.Fatalf("CSV escaping failed: %s", csv)
	}
	if !strings.Contains(csv, ";24;70;1680;") {
		t.Fatalf("expected calculated Units_Per_Pallet 1680 in CSV: %s", csv)
	}
	if !strings.Contains(csv, "\r\n") {
		t.Fatal("expected CRLF line endings for Loftware NiceLabel")
	}
}
