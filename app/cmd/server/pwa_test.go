package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/views"
)

func TestPWARoutesManifestAndServiceWorker(t *testing.T) {
	staticDir := filepath.Join("..", "..", "static")
	mux := http.NewServeMux()
	registerPWARoutes(mux, staticDir)

	t.Run("manifest.json returns valid standalone PWA manifest", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/manifest.json", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/manifest+json") {
			t.Fatalf("Content-Type = %q, want application/manifest+json", ct)
		}

		var manifest struct {
			Name      string `json:"name"`
			ShortName string `json:"short_name"`
			Display   string `json:"display"`
			StartURL  string `json:"start_url"`
			Icons     []struct {
				Src   string `json:"src"`
				Sizes string `json:"sizes"`
				Type  string `json:"type"`
			} `json:"icons"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
			t.Fatalf("unmarshal manifest: %v", err)
		}
		if manifest.ShortName != "Substrum" || manifest.Display != "standalone" || manifest.StartURL != "/" {
			t.Fatalf("unexpected manifest fields: %+v", manifest)
		}
		var has192, has512 bool
		for _, ic := range manifest.Icons {
			if ic.Sizes == "192x192" && ic.Type == "image/png" {
				has192 = true
			}
			if ic.Sizes == "512x512" && ic.Type == "image/png" {
				has512 = true
			}
		}
		if !has192 || !has512 {
			t.Fatalf("manifest missing required 192x192 and 512x512 PNG icons: %+v", manifest.Icons)
		}
	})

	t.Run("sw.js served from root with Service-Worker-Allowed header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
			t.Fatalf("Content-Type = %q, want javascript", ct)
		}
		if swa := rec.Header().Get("Service-Worker-Allowed"); swa != "/" {
			t.Fatalf("Service-Worker-Allowed = %q, want /", swa)
		}
		body := rec.Body.String()
		for _, want := range []string{"substrum-static-", "/static/js/components.js", "/static/js/offline-queue.js", "text/event-stream"} {
			if !strings.Contains(body, want) {
				t.Errorf("sw.js missing %q", want)
			}
		}
	})
}

func TestLayoutRendersPWAMetaAndOfflineBanner(t *testing.T) {
	var buf bytes.Buffer
	if err := views.Layout("Test", "batches").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render layout: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`rel="manifest" href="/manifest.json"`,
		`name="theme-color" content="#0f172a"`,
		`rel="apple-touch-icon" href="/static/icons/apple-touch-icon.png"`,
		`/static/js/offline-queue.js`,
		`id="pwa-sync-banner"`,
		`data-pwa-install-btn`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("layout HTML missing %q", want)
		}
	}
}

func TestPWAIdempotentRetryDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("pwa-test-%d", time.Now().UnixNano())
	var shiftID, batchID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if shiftID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM stops WHERE shift_id = $1`, shiftID)
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, shiftID)
		}
	}()

	err = pool.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, status, data) VALUES ('B01', 'TEST', 'closed', '{}'::jsonb) RETURNING id`,
	).Scan(&shiftID)
	if err != nil {
		t.Fatalf("create test shift: %v", err)
	}

	err = pool.QueryRow(
		ctx,
		`INSERT INTO batches (batch_number, line, status, article_snapshot) VALUES ($1, 'B01', 'completed', '{}'::jsonb) RETURNING id`,
		suffix,
	).Scan(&batchID)
	if err != nil {
		t.Fatalf("create test batch: %v", err)
	}

	// 1. Duplicate batch_controls submission with the same client_id must insert only once.
	ctrlCID := "ctrl-" + suffix
	ctrlIn, err := parseControlForm(url.Values{
		"brix":      {"1.50"},
		"time":      {"10:15"},
		"client_id": {ctrlCID},
	})
	if err != nil {
		t.Fatalf("parseControlForm: %v", err)
	}
	if err := insertBatchControl(ctx, pool, batchID, ctrlIn); err != nil {
		t.Fatalf("first insertBatchControl: %v", err)
	}
	if err := insertBatchControl(ctx, pool, batchID, ctrlIn); err != nil {
		t.Fatalf("retry insertBatchControl: %v", err)
	}
	var ctrlCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM batch_controls WHERE batch_id = $1 AND client_id = $2`, batchID, ctrlCID).Scan(&ctrlCount); err != nil {
		t.Fatalf("count controls: %v", err)
	}
	if ctrlCount != 1 {
		t.Fatalf("control count = %d, want 1 (idempotent retry)", ctrlCount)
	}

	// 2. Duplicate stop submission with the same client_id must insert only once.
	stopCID := "stop-" + suffix
	stopVals := url.Values{
		"stop_type":  {"Tekniskt"},
		"reason":     {"PWA retry test"},
		"start_time": {"10:20"},
		"client_id":  {stopCID},
	}
	if err := createStopForShift(ctx, pool, shiftID, stopVals); err != nil {
		t.Fatalf("first createStopForShift: %v", err)
	}
	if err := createStopForShift(ctx, pool, shiftID, stopVals); err != nil {
		t.Fatalf("retry createStopForShift: %v", err)
	}
	var stopCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM stops WHERE shift_id = $1 AND client_id = $2`, shiftID, stopCID).Scan(&stopCount); err != nil {
		t.Fatalf("count stops: %v", err)
	}
	if stopCount != 1 {
		t.Fatalf("stop count = %d, want 1 (idempotent retry)", stopCount)
	}
}
