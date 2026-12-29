package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/gemini"
	"substrum/internal/production"
	"substrum/views"
)

func TestSafeJoinUploadPath(t *testing.T) {
	base := t.TempDir()

	t.Run("allows clean nested relative traceability path", func(t *testing.T) {
		got, err := safeJoinUploadPath(base, "traceability/2026/12/test-uuid.jpg")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.HasPrefix(got, base) || !strings.HasSuffix(got, filepath.Join("traceability", "2026", "12", "test-uuid.jpg")) {
			t.Fatalf("unexpected resolved path: %q", got)
		}
	})

	t.Run("blocks path traversal and absolute paths", func(t *testing.T) {
		badPaths := []string{
			"",
			".",
			"..",
			"../etc/passwd",
			`..\..\Windows\win.ini`,
			"traceability/../../secret.jpg",
			"/etc/passwd",
			`\windows\system32`,
			"traceability/2026/bad\x00.jpg",
		}
		for _, p := range badPaths {
			if got, err := safeJoinUploadPath(base, p); err == nil {
				t.Errorf("expected error for unsafe path %q, got %q", p, got)
			}
		}
	})
}

func TestExtractEndpointValidation(t *testing.T) {
	mux := http.NewServeMux()
	registerExtractRoutes(mux, nil, extractConfig{
		UploadDir: t.TempDir(),
		Extractor: func(_ context.Context, extractType, _ string, _ []byte, _ string) (gemini.ExtractFieldResult, error) {
			if _, ok := gemini.LookupExtractPrompt(extractType); !ok {
				return gemini.ExtractFieldResult{}, gemini.ErrUnknownExtractType
			}
			return gemini.ExtractFieldResult{}, gemini.ErrNotConfigured
		},
	})

	t.Run("unknown extract_type returns 400", func(t *testing.T) {
		req := newExtractMultipartRequest(t, map[string]string{"extract_type": "bogus_type"}, "photo", "flag.png", tinyPNG)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing extract_type returns 400", func(t *testing.T) {
		req := newExtractMultipartRequest(t, map[string]string{}, "photo", "flag.png", tinyPNG)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("non-image file returns 400", func(t *testing.T) {
		req := newExtractMultipartRequest(t, map[string]string{"extract_type": "lid_batch"}, "photo", "notes.txt", []byte("plain text not image"))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing GEMINI_API_KEY returns 503", func(t *testing.T) {
		req := newExtractMultipartRequest(t, map[string]string{"extract_type": "lid_batch"}, "photo", "flag.png", tinyPNG)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestExtractEndpointForwardsCompareExpected(t *testing.T) {
	var gotExpected string
	val := "261007L21"
	prodName := "CDL 202 Silver Ends"

	mux := http.NewServeMux()
	registerExtractRoutes(mux, nil, extractConfig{
		UploadDir: t.TempDir(),
		Extractor: func(_ context.Context, extractType, _ string, _ []byte, compareExpected string) (gemini.ExtractFieldResult, error) {
			if extractType != "lid_batch" {
				return gemini.ExtractFieldResult{}, gemini.ErrUnknownExtractType
			}
			gotExpected = compareExpected
			return gemini.ExtractFieldResult{
				Value:       &val,
				Confidence:  "high",
				Notes:       "",
				ProductName: &prodName,
				MatchStatus: "mismatch",
				MatchNote:   "Avvikelse: Etiketten anger 'Silver', men BOM kräver 'Svart'.",
			}, nil
		},
	})

	req := newExtractMultipartRequest(t, map[string]string{
		"extract_type":     "lid_batch",
		"compare_expected": "CDL 202 Black Ends/Black Tab",
	}, "photo", "flag.png", tinyPNG)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if gotExpected != "CDL 202 Black Ends/Black Tab" {
		t.Fatalf("forwarded compare_expected = %q, want %q", gotExpected, "CDL 202 Black Ends/Black Tab")
	}

	var apiResp extractAPIResponse
	if err := json.NewDecoder(rec.Body).Decode(&apiResp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if apiResp.Value == nil || *apiResp.Value != "261007L21" ||
		apiResp.ProductName == nil || *apiResp.ProductName != "CDL 202 Silver Ends" ||
		apiResp.MatchStatus != "mismatch" ||
		apiResp.MatchNote != "Avvikelse: Etiketten anger 'Silver', men BOM kräver 'Svart'." {
		t.Fatalf("unexpected response: %+v", apiResp)
	}
}

func TestLidBatchUsesUiGeminiInput(t *testing.T) {
	ws := views.WorkspaceData{
		SelectedLine: "B02",
		ActiveTab:    "operator",
		ActiveShift:  &views.ShiftSummary{ID: 1, ShiftRef: "261226-B02-FM", Line: "B02", ShiftType: "FM", Status: "active"},
		ActiveBatch: &views.BatchDetail{
			ID: 1060, Line: "B02", BatchNumber: "2788326122026", BancoArt: "27883",
			ArticleName: "Test Dryck", Status: "active", LidBatchNo: "Silver 261007L21",
			BomSnapshot: production.BomSnapshot{LidType: "CDL 202 Black Ends/Black Tab"},
		},
	}
	var buf bytes.Buffer
	if err := views.BatchesWorkspace(ws).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render BatchesWorkspace: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`<ui-gemini-input`,
		`name="lid_batch_no"`,
		`extract-type="lid_batch"`,
		`save-image`,
		`batch-id="1060"`,
		`value="Silver 261007L21"`,
		`compare-expected="CDL 202 Black Ends/Black Tab"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("BatchesWorkspace HTML missing %q", want)
		}
	}
}

func TestExtractArchiveAndServeImageDBIntegration(t *testing.T) {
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

	suffix := fmt.Sprintf("EXT%d", time.Now().UnixNano()%10000000)
	var batchID int64
	var imageIDs []int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		for _, id := range imageIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM traceability_images WHERE id = $1`, id)
		}
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO batches (batch_number, line, status, extra)
		 VALUES ($1, 'B02', 'completed', '{"Line":"B02"}'::jsonb) RETURNING id`,
		"99999"+suffix,
	).Scan(&batchID); err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	uploadDir := t.TempDir()
	fixedNow := time.Date(2026, 12, 26, 18, 30, 0, 0, time.UTC)
	val := "261234-A"

	mux := http.NewServeMux()
	registerExtractRoutes(mux, pool, extractConfig{
		UploadDir: uploadDir,
		Now:       func() time.Time { return fixedNow },
		Extractor: func(_ context.Context, extractType, _ string, _ []byte, _ string) (gemini.ExtractFieldResult, error) {
			if extractType != "lid_batch" {
				return gemini.ExtractFieldResult{}, gemini.ErrUnknownExtractType
			}
			return gemini.ExtractFieldResult{
				Value:      &val,
				Confidence: "high",
				Notes:      "",
			}, nil
		},
	})

	opCtx := auth.WithUser(ctx, &auth.User{ID: 7, Name: "Henrik Ingo", Role: "admin", IsAdmin: true})

	// 1. POST /api/extract with save_image=true archives file + DB row
	req := newExtractMultipartRequest(t, map[string]string{
		"extract_type": "lid_batch",
		"save_image":   "true",
		"batch_id":     fmt.Sprintf("%d", batchID),
	}, "photo", "../../evil.png", tinyPNG).WithContext(opCtx)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/extract status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var apiResp extractAPIResponse
	if err := json.NewDecoder(rec.Body).Decode(&apiResp); err != nil {
		t.Fatalf("decode extract response: %v", err)
	}
	if apiResp.Value == nil || *apiResp.Value != "261234-A" || apiResp.Confidence != "high" || apiResp.ImageID == nil || *apiResp.ImageID <= 0 {
		t.Fatalf("unexpected extract response: %+v", apiResp)
	}
	imageIDs = append(imageIDs, *apiResp.ImageID)

	// 2. Verify traceability_images DB row + file written under <UPLOAD_DIR>/traceability/2026/12/<uuid>.png
	var dbBatchID *int64
	var dbType, dbVal, dbPath, dbMime, dbBy string
	var dbSize int
	if err := pool.QueryRow(
		ctx,
		`SELECT batch_id, extract_type, COALESCE(extracted_value, ''), file_path, mime_type, file_size_bytes, COALESCE(created_by, '')
		 FROM traceability_images WHERE id = $1`,
		*apiResp.ImageID,
	).Scan(&dbBatchID, &dbType, &dbVal, &dbPath, &dbMime, &dbSize, &dbBy); err != nil {
		t.Fatalf("query traceability_images: %v", err)
	}
	if dbBatchID == nil || *dbBatchID != batchID || dbType != "lid_batch" || dbVal != "261234-A" || dbMime != "image/png" || dbSize != len(tinyPNG) || dbBy != "Henrik Ingo" {
		t.Fatalf("unexpected traceability_images row: batch=%v type=%q val=%q mime=%q size=%d by=%q", dbBatchID, dbType, dbVal, dbMime, dbSize, dbBy)
	}
	if !strings.HasPrefix(dbPath, "traceability/2026/12/") || !strings.HasSuffix(dbPath, ".png") || strings.Contains(dbPath, "evil") {
		t.Fatalf("unexpected file_path: %q", dbPath)
	}

	diskBytes, err := os.ReadFile(filepath.Join(uploadDir, filepath.FromSlash(dbPath)))
	if err != nil {
		t.Fatalf("read archived file: %v", err)
	}
	if !bytes.Equal(diskBytes, tinyPNG) {
		t.Fatalf("archived file bytes mismatch")
	}

	// 3. Verify GET /api/traceability-images/{id} serves the archived file safely
	getReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/traceability-images/%d", *apiResp.ImageID), nil).WithContext(opCtx)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET traceability image status = %d, want 200", getRec.Code)
	}
	if getRec.Header().Get("Content-Type") != "image/png" || getRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected headers: CT=%q nosniff=%q", getRec.Header().Get("Content-Type"), getRec.Header().Get("X-Content-Type-Options"))
	}
	if !bytes.Equal(getRec.Body.Bytes(), tinyPNG) {
		t.Fatalf("served image bytes mismatch")
	}

	// 4. POST /api/extract without save_image does NOT archive
	reqNoSave := newExtractMultipartRequest(t, map[string]string{
		"extract_type": "lid_batch",
	}, "photo", "flag.png", tinyPNG).WithContext(opCtx)
	recNoSave := httptest.NewRecorder()
	mux.ServeHTTP(recNoSave, reqNoSave)
	if recNoSave.Code != http.StatusOK {
		t.Fatalf("no-save extract status = %d, want 200", recNoSave.Code)
	}
	var noSaveResp extractAPIResponse
	_ = json.NewDecoder(recNoSave.Body).Decode(&noSaveResp)
	if noSaveResp.ImageID != nil {
		t.Fatalf("expected nil image_id when save_image not set, got %d", *noSaveResp.ImageID)
	}
}

func newExtractMultipartRequest(t *testing.T, fields map[string]string, fileField, filename string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField %s: %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile(fileField, filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatalf("write file: %v", err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/extract", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}
