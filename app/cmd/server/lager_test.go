package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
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
	"substrum/internal/gemini"
	"substrum/views"
)

// Minimal valid 1x1 PNG bytes for multipart upload tests.
var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

func testStrPtr(s string) *string { return &s }

func TestLagerViewsAreStandaloneAndMobileFirst(t *testing.T) {
	opts := []views.LagerBatchOption{
		{BatchID: 1060, BatchNumber: "2788326122026", BancoArt: "27883", ArticleName: "Test Dryck", Line: "B02", Status: "active"},
	}
	var buf bytes.Buffer
	if err := views.LagerFullgodsPage("Jonatan Grenander", true, opts).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render LagerFullgodsPage: %v", err)
	}
	html := buf.String()

	for _, want := range []string{
		`Fullgods lager`,
		`Logga ut`,
		`action="/logout"`,
		`Fota pallflagga`,
		`name="photo"`,
		`accept="image/*"`,
		`capture="environment"`,
		`Läser pallflagga...`,
		`hx-post="/lager/fullgods/scan"`,
		`hx-post="/lager/fullgods/select"`,
		`hx-post="/lager/fullgods/lookup"`,
		`[PÅGÅENDE] B02 · 2788326122026`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("LagerFullgodsPage missing %q", want)
		}
	}

	// Must have NO navigation links to other app modules
	for _, forbid := range []string{
		`href="/batches"`,
		`href="/planning"`,
		`href="/staff"`,
		`href="/articles"`,
		`href="/documents/`,
	} {
		if strings.Contains(html, forbid) {
			t.Errorf("LagerFullgodsPage must not contain link %q", forbid)
		}
	}
}

func TestLagerScanVerifyReportAndTapprapportSyncDBIntegration(t *testing.T) {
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

	suffix := fmt.Sprintf("LG%d", time.Now().UnixNano()%10000000)
	batchCode := "99999" + suffix
	var shiftID, batchID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
	}()

	err = pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, shift_ref, status, data)
		 VALUES ('B02', 'FM', $1, 'closed', '{"Date":"2026-12-26","Shift_Type":"FM"}'::jsonb)
		 RETURNING id`,
		"261226-B02-"+suffix,
	).Scan(&shiftID)
	if err != nil {
		t.Fatalf("insert test shift: %v", err)
	}

	err = pool.QueryRow(
		ctx,
		`INSERT INTO batches (batch_number, shift_id, line, status, best_before, produced_units, extra, article_snapshot)
		 VALUES ($1, $2, 'B02', 'completed', '2027-12-26', 24000,
		         '{"Banco_Art":"14514","Name":"GAAM Julmust","Comment":"Rör ej","Empties_Pallets":"12"}'::jsonb,
		         '{"banco_art":"14514","name":"GAAM Julmust","gtin":"7350089451111","gtin_pallet":"17350089451118","dfp_size":24,"dfps_per_pallet":90}'::jsonb)
		 RETURNING id`,
		batchCode, shiftID,
	).Scan(&batchID)
	if err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	// Start PostgreSQL LISTEN hub to confirm live-mirroring shift_updated fires on save
	hub := events.NewHub()
	if err := hub.StartPostgresListener(ctx, dbURL); err != nil {
		t.Fatalf("start pg listener: %v", err)
	}
	shiftCh, unsubShift := hub.SubscribeShift(shiftID)
	defer unsubShift()

	var mockExtracted gemini.PalletFlagData
	mux := http.NewServeMux()
	registerLagerRoutes(mux, pool, lagerConfig{
		GeminiAPIKey: "fake-key",
		Extractor: func(_ context.Context, _ string, _ []byte) (gemini.PalletFlagData, error) {
			return mockExtracted, nil
		},
	})

	whCtx := auth.WithUser(ctx, &auth.User{
		ID:    88,
		Name:  "Truckförare Test",
		Email: "lager@13protein.com",
		Role:  "warehouse",
	})

	// 1. Scan matching pallet flag (with whitespace inside batch number) -> Pallflagga OK + report form
	mockExtracted = gemini.PalletFlagData{
		BatchNumber:    testStrPtr("99999 " + suffix),
		ArticleNumber:  testStrPtr("14514"),
		ProductName:    testStrPtr("GAAM Julmust"),
		BestBeforeDate: testStrPtr("2027-12-26"),
		GTIN:           testStrPtr("17350089451118"),
	}
	scanReq := newMultipartPhotoRequest(t, "/lager/fullgods/scan", "photo", "flag.png", tinyPNG).WithContext(whCtx)
	scanRec := httptest.NewRecorder()
	mux.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan status = %d, want 200", scanRec.Code)
	}
	scanHTML := scanRec.Body.String()
	for _, want := range []string{
		"Pallflagga OK",
		"På pallflaggan",
		"I databasen",
		"26-12-2027",
		batchCode,
		"GAAM Julmust",
		"Godkänn startkontroll av pallflagga",
		fmt.Sprintf("/lager/fullgods/%d/verify", batchID),
		fmt.Sprintf("/lager/fullgods/%d/report", batchID),
		"Antal helpallar",
		"Överskjutande tråg",
		`name="full_pallets"`,
		`name="surplus_trays"`,
	} {
		if !strings.Contains(scanHTML, want) {
			t.Errorf("scan matched HTML missing %q", want)
		}
	}
	if strings.Contains(scanHTML, ">2027-12-26<") {
		t.Errorf("scan HTML visible date cells should display DD-MM-YYYY (26-12-2027), not raw ISO 2027-12-26")
	}

	// 2. Scan with mismatched date & article -> Avvikelse upptäckt
	mockExtracted = gemini.PalletFlagData{
		BatchNumber:    testStrPtr(batchCode),
		ArticleNumber:  testStrPtr("00000"),
		BestBeforeDate: testStrPtr("2029-01-01"),
		GTIN:           testStrPtr("17350089451118"),
	}
	misReq := newMultipartPhotoRequest(t, "/lager/fullgods/scan", "photo", "flag.png", tinyPNG).WithContext(whCtx)
	misRec := httptest.NewRecorder()
	mux.ServeHTTP(misRec, misReq)
	if misRec.Code != http.StatusOK {
		t.Fatalf("mismatch scan status = %d, want 200", misRec.Code)
	}
	misHTML := misRec.Body.String()
	if !strings.Contains(misHTML, "Avvikelse upptäckt") || !strings.Contains(misHTML, "Avvikelse") {
		t.Fatalf("expected Avvikelse upptäckt in mismatch HTML")
	}

	// 3. Approve pallet flag start control via POST /lager/fullgods/{batch_id}/verify
	extractedBytes, _ := json.Marshal(gemini.PalletFlagData{
		BatchNumber:    testStrPtr(batchCode),
		ArticleNumber:  testStrPtr("14514"),
		BestBeforeDate: testStrPtr("2027-12-26"),
		GTIN:           testStrPtr("17350089451118"),
	})
	verForm := url.Values{"extracted_json": {string(extractedBytes)}}
	verReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/lager/fullgods/%d/verify", batchID), strings.NewReader(verForm.Encode())).WithContext(whCtx)
	verReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	verRec := httptest.NewRecorder()
	mux.ServeHTTP(verRec, verReq)
	if verRec.Code != http.StatusOK {
		t.Fatalf("verify status = %d, want 200: %s", verRec.Code, verRec.Body.String())
	}
	if !strings.Contains(verRec.Body.String(), "Startkontroll godkänd") || !strings.Contains(verRec.Body.String(), "Truckförare Test") {
		t.Fatalf("unexpected verify response: %s", verRec.Body.String())
	}

	var verBy string
	var verAt *time.Time
	var verJSON []byte
	if err := pool.QueryRow(
		ctx,
		`SELECT pallet_flag_verified_at, COALESCE(pallet_flag_verified_by, ''), pallet_flag_extracted FROM batches WHERE id = $1`,
		batchID,
	).Scan(&verAt, &verBy, &verJSON); err != nil {
		t.Fatalf("verify DB columns: %v", err)
	}
	if verAt == nil || verBy != "Truckförare Test" || !strings.Contains(string(verJSON), batchCode) {
		t.Fatalf("pallet flag verification columns = (%v, %q, %s)", verAt, verBy, string(verJSON))
	}

	// 4. Report finished goods via POST /lager/fullgods/{batch_id}/report (and confirm unrelated fields cannot be overwritten)
	repForm := url.Values{
		"full_pallets":    {"14"},
		"surplus_trays":   {"9"},
		"produced_units":  {"999999"},
		"status":          {"archived"},
		"comment":         {"HACKED"},
		"empties_pallets": {"99"},
	}
	repReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/lager/fullgods/%d/report", batchID), strings.NewReader(repForm.Encode())).WithContext(whCtx)
	repReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	repRec := httptest.NewRecorder()
	mux.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("report status = %d, want 200: %s", repRec.Code, repRec.Body.String())
	}
	if !strings.Contains(repRec.Body.String(), "14 pallar, 9 överskjutande tråg") || !strings.Contains(repRec.Body.String(), batchCode) {
		t.Fatalf("report confirmation HTML missing expected text: %s", repRec.Body.String())
	}

	// 5. Verify DB updated ONLY the warehouse fields & preserved all other batch data
	var pallets, surplus, produced int
	var status, updatedBy, comment, empPal, prodPalExtra, prodDfpsExtra string
	var updatedAt *time.Time
	err = pool.QueryRow(
		ctx,
		`SELECT fullgods_pallets, fullgods_surplus_trays, fullgods_updated_at, COALESCE(fullgods_updated_by, ''),
		        produced_units, status,
		        COALESCE(extra->>'Comment', ''),
		        COALESCE(extra->>'Empties_Pallets', ''),
		        COALESCE(extra->>'Product_Pallets', ''),
		        COALESCE(extra->>'Product_DFPs', '')
		 FROM batches WHERE id = $1`,
		batchID,
	).Scan(&pallets, &surplus, &updatedAt, &updatedBy, &produced, &status, &comment, &empPal, &prodPalExtra, &prodDfpsExtra)
	if err != nil {
		t.Fatalf("verify batch row: %v", err)
	}
	if pallets != 14 || surplus != 9 || updatedAt == nil || updatedBy != "Truckförare Test" {
		t.Fatalf("fullgods columns = (%d, %d, %v, %q), want (14, 9, non-nil, Truckförare Test)", pallets, surplus, updatedAt, updatedBy)
	}
	if prodPalExtra != "" || prodDfpsExtra != "" {
		t.Fatalf("extra fullgods should not be synced anymore, got (%q, %q)", prodPalExtra, prodDfpsExtra)
	}
	if produced != 24000 || status != "completed" || comment != "Rör ej" || empPal != "12" {
		t.Fatalf("other batch fields were mutated! produced=%d status=%q comment=%q empPal=%q", produced, status, comment, empPal)
	}

	// 6. Verify live-mirroring shift_updated notification fired immediately
	select {
	case <-shiftCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for shift_updated pg_notify after lager report")
	}

	// 7. Verify tapprapport.html renders the saved values in Fullgods > Lager cells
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
	if !strings.Contains(docHTML, `name="product_pallets" value="14"`) || !strings.Contains(docHTML, `name="product_dfps" value="9"`) {
		t.Fatalf("tapprapport body missing live-mirrored fullgods values (14 / 9)")
	}
}

func newMultipartPhotoRequest(t *testing.T, target, fieldName, filename string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile(fieldName, filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatalf("write image bytes: %v", err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, target, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}
