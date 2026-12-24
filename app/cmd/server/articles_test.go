package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestParseArticleForm(t *testing.T) {
	t.Run("valid complete article with Swedish decimals, specs, and BOM items", func(t *testing.T) {
		form := url.Values{
			"banco_art":              {"99801"},
			"customer_art":           {"CUST-01"},
			"name":                   {"Test Apelsin 330ml"},
			"name_print":             {"Apelsin 330ml"},
			"batch_prefix":           {"S99801"},
			"brand":                  {"Fazer"},
			"product_type":           {"ALU"},
			"compatible_lines":       {"B01", "B02"},
			"status":                 {"Granskad"},
			"gtin":                   {"7350171620693"},
			"gtin_dfp":               {"17350077750972"},
			"gtin_pallet":            {"17350077750989"},
			"bb_days":                {"365"},
			"product_size_ml":        {"330"},
			"can_type":               {"Silver"},
			"lid_type":               {"CDL 202 Black Ends/Black Tab"},
			"dfp_tray":               {"Vit Neutral"},
			"dfp_size":               {"24"},
			"dfps_per_pallet":        {"70"},
			"pallet_type":            {"EUR"},
			"co2_nominal":            {"5,20"},
			"brix_nominal":           {"8,50"},
			"pasteur_temp":           {"72-74"},
			"co2_setting_l1":         {"1,1"},
			"mixer_setting_l1":       {"29"},
			"co2_setting_l2":         {"210"},
			"mixer_setting_l2":       {"18,5"},
			"mixer_water_setting_l2": {"50"},
			"brix_min":               {"8,2"},
			"brix_max":               {"8,8"},
			"ph_target":              {"3,3"},
			"ph_min":                 {"3,1"},
			"ph_max":                 {"3,5"},
			"fill_height_target":     {"12"},
			"fill_height_min":        {"10"},
			"fill_height_max":        {"14"},
			"fill_height_unit":       {"mm"},
			"has_can_label":          {"1"},
			"can_label_name":         {"Label Apelsin 330"},
			"bom_type":               {"ingredient", "packaging"},
			"bom_code":               {"AR-100", "TR-24"},
			"bom_name":               {"Apelsinarom", "Krympfilm"},
			"bom_qty":                {"1.5", "0.2"},
			"bom_unit":               {"kg", "m"},
			"bom_notes":              {"Kylvara", ""},
		}

		in, err := parseArticleForm(form, false, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.BancoArt != "99801" || in.BatchPrefix != "S99801" || in.BBDays != 365 || !in.HasCanLabel {
			t.Fatalf("unexpected parsed fields: %+v", in)
		}
		if in.BrixNominal == nil || *in.BrixNominal != 8.5 || in.CO2Nominal == nil || *in.CO2Nominal != 5.2 {
			t.Fatalf("unexpected nominals: brix=%v co2=%v", in.BrixNominal, in.CO2Nominal)
		}
		if in.QualitySpecs.PHMin == nil || *in.QualitySpecs.PHMin != 3.1 || in.QualitySpecs.BrixMax == nil || *in.QualitySpecs.BrixMax != 8.8 {
			t.Fatalf("unexpected quality_specs: %+v", in.QualitySpecs)
		}
		if len(in.BomItems) != 2 || in.BomItems[0].Name != "Apelsinarom" || in.BomItems[1].ItemType != "packaging" {
			t.Fatalf("unexpected bom items: %+v", in.BomItems)
		}
		if in.LineSettings["mixer_setting_l2"] != 18.5 {
			t.Fatalf("unexpected line_settings: %+v", in.LineSettings)
		}
	})

	t.Run("invalid EAN-13 rejected", func(t *testing.T) {
		form := url.Values{
			"banco_art": {"99802"},
			"name":      {"Bad EAN"},
			"gtin":      {"7350171620699"},
		}
		if _, err := parseArticleForm(form, false, ""); err == nil {
			t.Fatal("expected error for invalid EAN-13 check digit")
		}
	})

	t.Run("invalid GTIN_DFP rejected", func(t *testing.T) {
		form := url.Values{
			"banco_art": {"99803"},
			"name":      {"Bad DFP"},
			"gtin_dfp":  {"17350077750979"},
		}
		if _, err := parseArticleForm(form, false, ""); err == nil {
			t.Fatal("expected error for invalid GTIN_DFP check digit")
		}
	})

	t.Run("invalid GTIN_Pallet rejected and legacy 0 accepted", func(t *testing.T) {
		bad := url.Values{
			"banco_art":   {"99805"},
			"name":        {"Bad Pallet"},
			"gtin_pallet": {"17350077750980"},
		}
		if _, err := parseArticleForm(bad, false, ""); err == nil {
			t.Fatal("expected error for invalid GTIN_Pallet check digit")
		}
		legacyZero := url.Values{
			"banco_art":   {"99806"},
			"name":        {"Legacy Pallet Zero"},
			"gtin_pallet": {"0"},
		}
		if _, err := parseArticleForm(legacyZero, false, ""); err != nil {
			t.Fatalf("expected legacy '0' GTIN_Pallet to be accepted, got: %v", err)
		}
	})

	t.Run("min greater than max rejected", func(t *testing.T) {
		form := url.Values{
			"banco_art": {"99804"},
			"name":      {"Bad Spec"},
			"brix_min":  {"5.0"},
			"brix_max":  {"4.0"},
		}
		if _, err := parseArticleForm(form, false, ""); err == nil {
			t.Fatal("expected error when brix_min > brix_max")
		}
	})
}

func TestArticleEventsSSEHandler(t *testing.T) {
	hub := events.NewHub()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /articles/events", makeArticleEventsHandler(hub, time.Hour))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/articles/events", nil)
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

	hub.PublishArticle()
	evLine, _ := reader.ReadString('\n')
	dataLine, _ := reader.ReadString('\n')
	if strings.TrimSpace(evLine) != "event: article-updated" || strings.TrimSpace(dataLine) != "data: refresh" {
		t.Fatalf("unexpected SSE lines: %q / %q", evLine, dataLine)
	}
}

func TestArticleViewsRender(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	art := views.ArticleDetail{
		ID:              1,
		BancoArt:        "29619",
		Name:            "Fazer Lemonade 330ml",
		Brand:           "Fazer",
		ProductType:     "ALU",
		CompatibleLines: []string{"B01", "B02"},
		Status:          "Utkast",
		Active:          true,
		GTIN:            "7350171620693",
		BBDays:          546,
		BBFPreview:      "2028-06-22",
		JulianToday:     "26358",
		IsFazer:         true,
		ProductSizeML:   "330",
		CanType:         "Silver",
		LidType:         "CDL 202 Silver Ends/Silver Tab",
		DFPSize:         24,
		DFPsPerPallet:   70,
		UnitsPerPal:     1680,
		PalletType:      "EUR",
		BrixNominal:     "6.5",
		CO2Nominal:      "5.0",
		PasteurTemp:     "72-74",
		RecipeFile:      "1aCUC4hQpVHRMUI4VMTYJx5UAXJe0Yg8a",
		RecipeLink:      production.ResolveDriveRecipeLinks("1aCUC4hQpVHRMUI4VMTYJx5UAXJe0Yg8a"),
		QualitySpecs:    production.QualitySpecs{PHMin: f(3.0), PHMax: f(3.5)},
		RecipeItems:     []production.BomItem{{ID: 10, ItemType: "ingredient", Code: "AR-1", Name: "Citronarom", Quantity: "1.2", Unit: "kg"}},
	}
	enrichArticleDerived(&art, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC))

	// 1. Overview Page
	listData := views.ArticleListData{
		Filter:           views.ArticleFilter{Tab: "all", ProductType: "ALL", Line: "ALL", Brand: "ALL", Status: "ALL", ViewMode: "cards"},
		Articles:         []views.ArticleDetail{art},
		Groups:           []views.ArticleBrandGroup{{Brand: "Fazer", Articles: []views.ArticleDetail{art}}},
		TotalActive:      1,
		UnvalidatedCount: 1,
		Brands:           []string{"Fazer"},
	}
	var listBuf bytes.Buffer
	if err := views.ArticlesPage(listData).Render(context.Background(), &listBuf); err != nil {
		t.Fatalf("render ArticlesPage: %v", err)
	}
	for _, want := range []string{
		`sse-connect="/articles/events"`,
		`hx-get="/articles/search"`,
		`<sub-barcode-scanner`,
		`Valideras!`,
		`NiceLabel CSV`,
		`AI-receptimport`,
		`Fazer Lemonade 330ml`,
	} {
		if !strings.Contains(listBuf.String(), want) {
			t.Errorf("ArticlesPage missing %q", want)
		}
	}

	// 2. Detail Product Sheet
	var detailBuf bytes.Buffer
	if err := views.ArticleDetailPage(art, "", "").Render(context.Background(), &detailBuf); err != nil {
		t.Fatalf("render ArticleDetailPage: %v", err)
	}
	for _, want := range []string{
		`Julianskt datum (Fazer, idag)`,
		`Förhandsgranska PDF`,
		`Citronarom`,
		`Validera (Godkänd)`,
		`Redigera kopia`,
		`1 680 st`,
	} {
		if !strings.Contains(detailBuf.String(), want) {
			t.Errorf("ArticleDetailPage missing %q", want)
		}
	}

	// 3. Edit Form
	var formBuf bytes.Buffer
	formData := views.ArticleFormData{
		Mode:       "update",
		Title:      "Redigera artikel 29619",
		Article:    art,
		Brands:     []string{"Fazer"},
		CanOptions: production.DefaultCanOptions,
	}
	if err := views.ArticleFormPage(formData).Render(context.Background(), &formBuf); err != nil {
		t.Fatalf("render ArticleFormPage: %v", err)
	}
	for _, want := range []string{
		`action="/articles/29619/update"`,
		`name="brix_min"`,
		`name="ph_min"`,
		`name="fill_height_target"`,
		`name="compatible_lines"`,
		`Citronarom`,
	} {
		if !strings.Contains(formBuf.String(), want) {
			t.Errorf("ArticleFormPage missing %q", want)
		}
	}
}

// TestArticleCRUDAndFrozenBatchSnapshotDBIntegration verifies full PostgreSQL Article CRUD,
// BOM items, change_log diffing, NiceLabel CSV export, and guarantees that editing an article
// NEVER mutates an existing batch's frozen recept_bom_snapshot while new batches pick up updates.
func TestArticleCRUDAndFrozenBatchSnapshotDBIntegration(t *testing.T) {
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

	const artNo = "TEST-ART-99901"
	const batchNo1 = "TEST-BATCH-FROZEN-1"

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM batches WHERE batch_number = $1`, batchNo1)
		_, _ = pool.Exec(ctx, `DELETE FROM change_log WHERE record_id = $1`, artNo)
		_, _ = pool.Exec(ctx, `DELETE FROM articles WHERE banco_art = $1`, artNo)
	}
	cleanup()
	defer cleanup()

	// 1. Create article v1 with custom tolerances & BOM items
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	s := func(v string) *string { return &v }

	inV1 := articleFormInput{
		BancoArt:        artNo,
		Name:            "Original Cola V1",
		NamePrint:       "Original Cola V1",
		BatchPrefix:     "S99901",
		Brand:           s("TestBrand"),
		ProductType:     "ALU",
		CompatibleLines: []string{"B01", "B02"},
		Status:          "Utkast",
		GTIN:            "7350171620693",
		BBDays:          365,
		ProductSizeML:   f(330),
		CanType:         s("Silver"),
		LidType:         s("Silver Lid"),
		DFPSize:         i(24),
		DFPsPerPallet:   i(70),
		PalletType:      "EUR",
		BrixNominal:     f(5.0),
		CO2Nominal:      f(5.2),
		PasteurTemp:     "72-74",
		LineSettings:    map[string]any{"co2_setting_l1": 1.0, "mixer_setting_l1": 29.0},
		QualitySpecs:    production.QualitySpecs{BrixMin: f(4.8), BrixMax: f(5.2), PHMin: f(3.0), PHMax: f(3.4)},
		Editor:          "test@substrum.local",
		BomItems: []production.BomItem{
			{ItemType: "ingredient", Code: "ING-1", Name: "Cola Base V1", Quantity: "10", Unit: "kg"},
		},
	}
	if err := createArticle(ctx, pool, inV1); err != nil {
		t.Fatalf("createArticle v1: %v", err)
	}

	// Duplicate banco_art must fail cleanly
	if err := createArticle(ctx, pool, inV1); err == nil {
		t.Fatal("expected duplicate banco_art error, got nil")
	}

	// 2. Freeze BOM snapshot into a historical batch (simulating batch start)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	artID, snapV1, err := loadArticleBomSnapshot(ctx, pool, artNo, now)
	if err != nil {
		t.Fatalf("loadArticleBomSnapshot v1: %v", err)
	}
	if snapV1.LidType != "Silver Lid" || snapV1.BBDays != 365 || snapV1.BatchPrefix != "S99901" || len(snapV1.RecipeItems) != 1 {
		t.Fatalf("unexpected snapV1: %+v", snapV1)
	}
	snapV1JSON, _ := json.Marshal(snapV1)
	var batchID int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO batches (batch_number, article_id, line, status, best_before, article_snapshot, recept_bom_snapshot)
		 VALUES ($1, $2, 'B02', 'completed', $3::date, $4::jsonb, $4::jsonb)
		 RETURNING id`,
		batchNo1, artID, production.CalculateBBF(now, snapV1.BBDays), string(snapV1JSON),
	).Scan(&batchID)
	if err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	// 3. Edit live article to v2 (change name, lid, BB days, Brix, tolerances, BOM items)
	inV2 := inV1
	inV2.Name = "Updated Cola V2"
	inV2.LidType = s("Black Lid")
	inV2.BBDays = 730
	inV2.BrixNominal = f(9.5)
	inV2.QualitySpecs = production.QualitySpecs{BrixMin: f(9.2), BrixMax: f(9.8), PHMin: f(2.5), PHMax: f(2.9)}
	inV2.BomItems = []production.BomItem{
		{ItemType: "ingredient", Code: "ING-2", Name: "Cola Base V2", Quantity: "12", Unit: "kg"},
		{ItemType: "packaging", Code: "PKG-2", Name: "Black Tray", Quantity: "1", Unit: "st"},
	}
	if err := updateArticle(ctx, pool, artNo, inV2); err != nil {
		t.Fatalf("updateArticle v2: %v", err)
	}

	// 4. Verify historical batch STILL sees frozen V1 values (immutability guarantee!)
	historical, err := queryBatchDetail(ctx, pool, batchID)
	if err != nil {
		t.Fatalf("queryBatchDetail historical: %v", err)
	}
	if historical.ArticleName != "Original Cola V1" {
		t.Fatalf("historical batch name mutated! got %q, want 'Original Cola V1'", historical.ArticleName)
	}
	if historical.BomSnapshot.LidType != "Silver Lid" || historical.BomSnapshot.BBDays != 365 {
		t.Fatalf("historical BOM snapshot mutated! got lid=%q bb=%d", historical.BomSnapshot.LidType, historical.BomSnapshot.BBDays)
	}
	if historical.BrixSpec.Min != 4.8 || historical.BrixSpec.Max != 5.2 {
		t.Fatalf("historical BrixSpec mutated! got %+v", historical.BrixSpec)
	}
	if len(historical.BomSnapshot.RecipeItems) != 1 || historical.BomSnapshot.RecipeItems[0].Name != "Cola Base V1" {
		t.Fatalf("historical RecipeItems mutated! got %+v", historical.BomSnapshot.RecipeItems)
	}

	// 5. Verify a NEW batch snapshot picks up V2 values cleanly!
	_, snapV2, err := loadArticleBomSnapshot(ctx, pool, artNo, now)
	if err != nil {
		t.Fatalf("loadArticleBomSnapshot v2: %v", err)
	}
	if snapV2.Name != "Updated Cola V2" || snapV2.LidType != "Black Lid" || snapV2.BBDays != 730 {
		t.Fatalf("snapV2 did not pick up updates: %+v", snapV2)
	}
	if len(snapV2.RecipeItems) != 2 || snapV2.RecipeItems[0].Name != "Cola Base V2" {
		t.Fatalf("snapV2 RecipeItems wrong: %+v", snapV2.RecipeItems)
	}
	tolV2 := production.EvaluateControlTolerances(snapV2, f(9.5), nil, nil, f(3.1))
	if tolV2.BrixOut || !tolV2.PHOut {
		t.Fatalf("expected V2 tolerances (Brix 9.5 OK, pH 3.1 OUT of 2.5-2.9), got %+v", tolV2)
	}

	// 6. Verify 1-click validate, archive/restore, change_log entries, and NiceLabel CSV
	if err := setArticleStatus(ctx, pool, artNo, "Godkänd", "qa@substrum.local"); err != nil {
		t.Fatalf("setArticleStatus: %v", err)
	}
	if err := setArticleActive(ctx, pool, artNo, false, "qa@substrum.local"); err != nil {
		t.Fatalf("archive: %v", err)
	}
	csvArchived, err := exportNiceLabelCSV(ctx, pool)
	if err != nil {
		t.Fatalf("exportNiceLabelCSV: %v", err)
	}
	if strings.Contains(csvArchived, artNo) {
		t.Fatal("archived article must not appear in NiceLabel CSV")
	}
	if err := setArticleActive(ctx, pool, artNo, true, "qa@substrum.local"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	csvActive, err := exportNiceLabelCSV(ctx, pool)
	if err != nil {
		t.Fatalf("exportNiceLabelCSV active: %v", err)
	}
	if !strings.Contains(csvActive, artNo) {
		t.Fatal("restored active article missing from NiceLabel CSV")
	}

	logs, err := queryArticleChangeLogs(ctx, pool, artNo, 20)
	if err != nil {
		t.Fatalf("queryArticleChangeLogs: %v", err)
	}
	if len(logs) < 4 {
		t.Fatalf("expected >= 4 change_log entries (INSERT, UPDATE, status, ARCHIVE, RESTORE), got %d", len(logs))
	}
}
