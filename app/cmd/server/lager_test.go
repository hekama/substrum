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

func TestExtractBatchCodeWithGemini(t *testing.T) {
	t.Run("missing API key fails gracefully with errGeminiNotConfigured", func(t *testing.T) {
		_, err := extractBatchCodeWithGemini(context.Background(), nil, geminiEndpointFormat, "", "gemini-2.5-flash", "image/png", tinyPNG)
		if err != errGeminiNotConfigured {
			t.Fatalf("err = %v, want errGeminiNotConfigured", err)
		}
	})

	t.Run("parses strict JSON schema response and sends x-goog-api-key header", func(t *testing.T) {
		var gotKey string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotKey = r.Header.Get("x-goog-api-key")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"batch_code\":\"  2962024122026  \"}"}]}}]}`))
		}))
		defer srv.Close()

		code, err := extractBatchCodeWithGemini(context.Background(), srv.Client(), srv.URL+"/%s", "test-gemini-key", "gemini-2.5-flash", "image/png", tinyPNG)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if code != "2962024122026" {
			t.Fatalf("batch_code = %q, want 2962024122026", code)
		}
		if gotKey != "test-gemini-key" {
			t.Fatalf("x-goog-api-key = %q, want test-gemini-key", gotKey)
		}
		genCfg, _ := gotBody["generationConfig"].(map[string]any)
		if genCfg["responseMimeType"] != "application/json" {
			t.Fatalf("missing strict JSON responseMimeType in request: %+v", genCfg)
		}
	})
}

func TestLagerViewsAreStandaloneAndMobileFirst(t *testing.T) {
	var buf bytes.Buffer
	if err := views.LagerFullgodsPage("Jonatan Grenander", true).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render LagerFullgodsPage: %v", err)
	}
	html := buf.String()

	for _, want := range []string{
		`Fullgods lager`,
		`Logga ut`,
		`action="/logout"`,
		`Fota pallflagga`,
		`accept="image/*"`,
		`capture="environment"`,
		`Läser pallflagga...`,
		`hx-post="/lager/fullgods/scan"`,
		`hx-post="/lager/fullgods/lookup"`,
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

func TestLagerScanSaveIsolationAndTapprapportSyncDBIntegration(t *testing.T) {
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
		`INSERT INTO batches (batch_number, shift_id, line, status, produced_units, extra, recept_bom_snapshot)
		 VALUES ($1, $2, 'B02', 'completed', 24000,
		         '{"Banco_Art":"14514","Name":"GAAM Julmust","Comment":"Rör ej","Empties_Pallets":"12"}'::jsonb,
		         '{"banco_art":"14514","name":"GAAM Julmust","dfp_size":24,"dfps_per_pallet":90}'::jsonb)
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

	var mockOCRResult string
	mux := http.NewServeMux()
	registerLagerRoutes(mux, pool, lagerConfig{
		GeminiAPIKey: "fake-key",
		Extractor: func(_ context.Context, _ string, _ []byte) (string, error) {
			return mockOCRResult, nil
		},
	})

	whCtx := auth.WithUser(ctx, &auth.User{
		ID:    88,
		Name:  "Truckförare Test",
		Email: "lager@13protein.com",
		Role:  "warehouse",
	})

	// 1. Photo scan with matched batch code returns pre-filled form
	mockOCRResult = "  " + batchCode + " \n"
	scanReq := newMultipartImageRequest(t, "/lager/fullgods/scan", "flag.png", tinyPNG).WithContext(whCtx)
	scanRec := httptest.NewRecorder()
	mux.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan status = %d, want 200", scanRec.Code)
	}
	scanHTML := scanRec.Body.String()
	for _, want := range []string{batchCode, "GAAM Julmust", "Totalt antal pallar", "Överskjutande tråg", `name="fullgods_pallets"`, `name="fullgods_surplus_trays"`} {
		if !strings.Contains(scanHTML, want) {
			t.Errorf("scan matched HTML missing %q", want)
		}
	}

	// 2. Photo scan with unknown batch code shows fallback with pre-filled extracted code
	mockOCRResult = "UNREADABLE-999"
	missReq := newMultipartImageRequest(t, "/lager/fullgods/scan", "flag.png", tinyPNG).WithContext(whCtx)
	missRec := httptest.NewRecorder()
	mux.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusOK {
		t.Fatalf("miss scan status = %d, want 200", missRec.Code)
	}
	missHTML := missRec.Body.String()
	if !strings.Contains(missHTML, "Kunde inte hitta batchen automatiskt") || !strings.Contains(missHTML, `value="UNREADABLE-999"`) {
		t.Fatalf("expected Swedish not-found fallback with pre-filled code, got: %s", missHTML)
	}

	// 3. Save ONLY the two warehouse fields (even if extra malicious fields are posted!)
	form := url.Values{
		"batch_id":              {fmt.Sprintf("%d", batchID)},
		"fullgods_pallets":      {"14"},
		"fullgods_surplus_trays": {"9"},
		// Attempted unauthorized overwrites — must be ignored!
		"produced_units":  {"999999"},
		"status":          {"archived"},
		"comment":         {"HACKED"},
		"empties_pallets": {"99"},
	}
	saveReq := httptest.NewRequest(http.MethodPost, "/lager/fullgods/save", strings.NewReader(form.Encode())).WithContext(whCtx)
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRec := httptest.NewRecorder()
	mux.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save status = %d, want 200: %s", saveRec.Code, saveRec.Body.String())
	}
	saveHTML := saveRec.Body.String()
	if !strings.Contains(saveHTML, "14 pallar, 9 överskjutande tråg") || !strings.Contains(saveHTML, batchCode) {
		t.Fatalf("save confirmation HTML missing expected text: %s", saveHTML)
	}

	// 4. Verify DB updated ONLY the two fullgods fields & preserved all other batch data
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
	if prodPalExtra != "14" || prodDfpsExtra != "9" {
		t.Fatalf("extra fullgods = (%q, %q), want (14, 9)", prodPalExtra, prodDfpsExtra)
	}
	if produced != 24000 || status != "completed" || comment != "Rör ej" || empPal != "12" {
		t.Fatalf("other batch fields were mutated! produced=%d status=%q comment=%q empPal=%q", produced, status, comment, empPal)
	}

	// 5. Verify live-mirroring shift_updated notification fired immediately
	select {
	case <-shiftCh:
		// Live SSE notification received for tapprapport!
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for shift_updated pg_notify after lager save")
	}

	// 6. Verify tapprapport.html renders the saved values in Fullgods > Lager cells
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

func newMultipartImageRequest(t *testing.T, target, filename string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("image", filename)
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
