package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/views"
)

const (
	defaultGeminiModel   = "gemini-2.5-flash"
	maxPalletImageBytes  = 12 << 20 // 12 MiB
	geminiEndpointFormat = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent"
)

var errGeminiNotConfigured = errors.New("GEMINI_API_KEY is not configured")

// BatchCodeExtractor reads a pallet flag photo and returns the extracted batch code.
type BatchCodeExtractor func(ctx context.Context, mimeType string, imageBytes []byte) (string, error)

type lagerConfig struct {
	GeminiAPIKey string
	GeminiModel  string
	Extractor    BatchCodeExtractor
}

func lagerConfigFromEnv() lagerConfig {
	apiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	model := strings.TrimSpace(os.Getenv("GEMINI_MODEL"))
	if model == "" {
		model = defaultGeminiModel
	}
	client := &http.Client{Timeout: 25 * time.Second}
	return lagerConfig{
		GeminiAPIKey: apiKey,
		GeminiModel:  model,
		Extractor: func(ctx context.Context, mimeType string, imageBytes []byte) (string, error) {
			return extractBatchCodeWithGemini(ctx, client, geminiEndpointFormat, apiKey, model, mimeType, imageBytes)
		},
	}
}

func registerLagerRoutes(mux *http.ServeMux, pool *pgxpool.Pool, cfg lagerConfig) {
	if cfg.Extractor == nil {
		client := &http.Client{Timeout: 25 * time.Second}
		model := cfg.GeminiModel
		if model == "" {
			model = defaultGeminiModel
		}
		cfg.Extractor = func(ctx context.Context, mimeType string, imageBytes []byte) (string, error) {
			return extractBatchCodeWithGemini(ctx, client, geminiEndpointFormat, cfg.GeminiAPIKey, model, mimeType, imageBytes)
		}
	}

	mux.HandleFunc("GET /lager/fullgods", func(w http.ResponseWriter, r *http.Request) {
		userName := ""
		if u, ok := auth.UserFromContext(r.Context()); ok {
			userName = u.Name
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.LagerFullgodsPage(userName, cfg.GeminiAPIKey != "").Render(r.Context(), w); err != nil {
			log.Printf("render lager fullgods page: %v", err)
		}
	})

	mux.HandleFunc("POST /lager/fullgods/scan", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		r.Body = http.MaxBytesReader(w, r.Body, maxPalletImageBytes)
		if err := r.ParseMultipartForm(maxPalletImageBytes); err != nil {
			_ = views.LagerBatchNotFound("", "Kunde inte läsa bilden (kontrollera att filen är under 12 MB).").Render(r.Context(), w)
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}

		file, header, err := r.FormFile("image")
		if err != nil {
			_ = views.LagerBatchNotFound("", "Ingen bild skickades. Ta en bild på pallflaggan eller ange batchkod manuellt.").Render(r.Context(), w)
			return
		}
		defer file.Close()

		imgBytes, err := io.ReadAll(io.LimitReader(file, maxPalletImageBytes+1))
		if err != nil || len(imgBytes) == 0 {
			_ = views.LagerBatchNotFound("", "Bilden var tom eller kunde inte läsas.").Render(r.Context(), w)
			return
		}
		if len(imgBytes) > maxPalletImageBytes {
			_ = views.LagerBatchNotFound("", "Bilden är för stor (max 12 MB).").Render(r.Context(), w)
			return
		}

		mimeType := detectPalletImageMIME(imgBytes, header.Header.Get("Content-Type"))
		if !strings.HasPrefix(mimeType, "image/") {
			_ = views.LagerBatchNotFound("", "Filen måste vara en bild (JPEG, PNG eller WebP).").Render(r.Context(), w)
			return
		}

		rawCode, err := cfg.Extractor(r.Context(), mimeType, imgBytes)
		if errors.Is(err, errGeminiNotConfigured) {
			_ = views.LagerBatchNotFound("", "Automatisk bildläsning (Gemini API) är inte konfigurerad. Skriv in batchkoden manuellt nedan.").Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager scan gemini error: %v", err)
			_ = views.LagerBatchNotFound("", "Kunde inte tolka pallflaggan just nu. Skriv in batchkoden manuellt nedan.").Render(r.Context(), w)
			return
		}

		batchCode := strings.TrimSpace(rawCode)
		if batchCode == "" {
			_ = views.LagerBatchNotFound("", "Ingen batchkod kunde läsas från bilden. Skriv in batchkoden manuellt nedan.").Render(r.Context(), w)
			return
		}

		match, err := findBatchByCode(r.Context(), pool, batchCode)
		if errors.Is(err, pgx.ErrNoRows) {
			_ = views.LagerBatchNotFound(batchCode, fmt.Sprintf("Hittade ingen batch med koden %q i systemet. Kontrollera och korrigera nedan.", batchCode)).Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager lookup batch %q: %v", batchCode, err)
			_ = views.LagerBatchNotFound(batchCode, "Databasfel vid sökning efter batch. Försök igen.").Render(r.Context(), w)
			return
		}

		_ = views.LagerBatchForm(match, "").Render(r.Context(), w)
	})

	mux.HandleFunc("POST /lager/fullgods/lookup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := r.ParseForm(); err != nil {
			_ = views.LagerBatchNotFound("", "Kunde inte läsa sökformuläret.").Render(r.Context(), w)
			return
		}
		batchCode := strings.TrimSpace(r.PostForm.Get("batch_code"))
		if batchCode == "" {
			_ = views.LagerBatchNotFound("", "Ange en batchkod att söka efter.").Render(r.Context(), w)
			return
		}

		match, err := findBatchByCode(r.Context(), pool, batchCode)
		if errors.Is(err, pgx.ErrNoRows) {
			_ = views.LagerBatchNotFound(batchCode, fmt.Sprintf("Hittade ingen batch med koden %q. Kontrollera koden och försök igen.", batchCode)).Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager manual lookup %q: %v", batchCode, err)
			_ = views.LagerBatchNotFound(batchCode, "Databasfel vid sökning. Försök igen.").Render(r.Context(), w)
			return
		}

		_ = views.LagerBatchForm(match, "").Render(r.Context(), w)
	})

	mux.HandleFunc("POST /lager/fullgods/save", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}

		batchID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("batch_id")), 10, 64)
		if err != nil || batchID <= 0 {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}

		pallets, errP := parseNonNegativeInt(r.PostForm.Get("fullgods_pallets"))
		surplus, errS := parseNonNegativeInt(r.PostForm.Get("fullgods_surplus_trays"))
		if errP != nil || errS != nil {
			match, loadErr := findBatchByIDForLager(r.Context(), pool, batchID)
			if loadErr != nil {
				http.Error(w, "Batch hittades inte", http.StatusNotFound)
				return
			}
			match.Pallets = strings.TrimSpace(r.PostForm.Get("fullgods_pallets"))
			match.SurplusTrays = strings.TrimSpace(r.PostForm.Get("fullgods_surplus_trays"))
			w.WriteHeader(http.StatusBadRequest)
			_ = views.LagerBatchForm(match, "Ange giltiga heltal (0 eller större) för både antal pallar och överskjutande tråg.").Render(r.Context(), w)
			return
		}

		updatedBy := "Lager"
		if u, ok := auth.UserFromContext(r.Context()); ok && strings.TrimSpace(u.Name) != "" {
			updatedBy = u.Name
		}

		saved, err := saveWarehouseFullgods(r.Context(), pool, batchID, pallets, surplus, updatedBy)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("lager save fullgods batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte spara fullgods", http.StatusInternalServerError)
			return
		}

		_ = views.LagerSavedBanner(saved).Render(r.Context(), w)
	})
}

func parseNonNegativeInt(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("required")
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return 0, errors.New("must be >= 0")
	}
	return v, nil
}

func detectPalletImageMIME(data []byte, headerCT string) string {
	detected := http.DetectContentType(data)
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(headerCT, ";")[0]))
	if strings.HasPrefix(ct, "image/") {
		return ct
	}
	return detected
}

func extractBatchCodeWithGemini(
	ctx context.Context,
	client *http.Client,
	endpointFmt string,
	apiKey string,
	model string,
	mimeType string,
	imageBytes []byte,
) (string, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return "", errGeminiNotConfigured
	}
	if model == "" {
		model = defaultGeminiModel
	}
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}

	reqBody := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{
						"text": "Du läser en tryckt pallflagga / produktionsetikett från dryckesproduktion. Extrahera batchkoden / lot-numret exakt som den står tryckt (t.ex. 1451412112026, 2962024122026 eller 261224-B02-99999). Svara enbart enligt JSON-schemat med fältet batch_code (tom sträng om ej läsbar).",
					},
					{
						"inline_data": map[string]any{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(imageBytes),
						},
					},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      0,
			"responseMimeType": "application/json",
			"responseSchema": map[string]any{
				"type": "OBJECT",
				"properties": map[string]any{
					"batch_code": map[string]any{
						"type":        "STRING",
						"description": "Batch- eller lotkod avläst från pallflaggan, tom sträng om oläsbar.",
					},
				},
				"required": []string{"batch_code"},
			},
		},
	}

	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshal gemini request: %w", err)
	}

	endpoint := fmt.Sprintf(endpointFmt, model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return "", fmt.Errorf("build gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", apiKey)

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("call gemini api: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read gemini response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gemini api status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var apiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &apiResp); err != nil {
		return "", fmt.Errorf("decode gemini response: %w", err)
	}
	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return "", nil
	}

	var parsed struct {
		BatchCode string `json:"batch_code"`
	}
	rawJSON := strings.TrimSpace(apiResp.Candidates[0].Content.Parts[0].Text)
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		return "", fmt.Errorf("parse gemini batch_code JSON: %w", err)
	}
	return strings.TrimSpace(parsed.BatchCode), nil
}

func findBatchByCode(ctx context.Context, pool *pgxpool.Pool, rawCode string) (views.LagerBatchMatch, error) {
	code := strings.TrimSpace(rawCode)
	if code == "" {
		return views.LagerBatchMatch{}, pgx.ErrNoRows
	}

	var m views.LagerBatchMatch
	err := pool.QueryRow(
		ctx,
		`SELECT
			b.id,
			b.batch_number,
			COALESCE(a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(a.name, b.extra->>'Name', ''),
			COALESCE(b.line, b.extra->>'Line', ''),
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
			COALESCE(NULLIF(b.extra->>'Product_Pallets', ''), b.fullgods_pallets::text, ''),
			COALESCE(NULLIF(b.extra->>'Product_DFPs', ''), b.fullgods_surplus_trays::text, ''),
			COALESCE(b.fullgods_updated_by, ''),
			COALESCE(to_char(b.fullgods_updated_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD HH24:MI'), '')
		 FROM batches b
		 LEFT JOIN articles a ON a.id = b.article_id
		 WHERE LOWER(TRIM(b.batch_number)) = LOWER($1)
		    OR (
		        LENGTH(regexp_replace(LOWER($1), '[^a-z0-9]', '', 'g')) >= 4
		        AND regexp_replace(LOWER(b.batch_number), '[^a-z0-9]', '', 'g') = regexp_replace(LOWER($1), '[^a-z0-9]', '', 'g')
		    )
		 ORDER BY (LOWER(TRIM(b.batch_number)) = LOWER($1)) DESC,
		          (b.status = 'active') DESC,
		          b.started_at DESC,
		          b.id DESC
		 LIMIT 1`,
		code,
	).Scan(
		&m.BatchID, &m.BatchNumber, &m.BancoArt, &m.ArticleName,
		&m.Line, &m.BatchDate, &m.Pallets, &m.SurplusTrays,
		&m.UpdatedBy, &m.UpdatedAt,
	)
	if err != nil {
		return views.LagerBatchMatch{}, err
	}
	return m, nil
}

func findBatchByIDForLager(ctx context.Context, pool *pgxpool.Pool, batchID int64) (views.LagerBatchMatch, error) {
	var m views.LagerBatchMatch
	err := pool.QueryRow(
		ctx,
		`SELECT
			b.id,
			b.batch_number,
			COALESCE(a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(a.name, b.extra->>'Name', ''),
			COALESCE(b.line, b.extra->>'Line', ''),
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
			COALESCE(NULLIF(b.extra->>'Product_Pallets', ''), b.fullgods_pallets::text, ''),
			COALESCE(NULLIF(b.extra->>'Product_DFPs', ''), b.fullgods_surplus_trays::text, ''),
			COALESCE(b.fullgods_updated_by, ''),
			COALESCE(to_char(b.fullgods_updated_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD HH24:MI'), '')
		 FROM batches b
		 LEFT JOIN articles a ON a.id = b.article_id
		 WHERE b.id = $1`,
		batchID,
	).Scan(
		&m.BatchID, &m.BatchNumber, &m.BancoArt, &m.ArticleName,
		&m.Line, &m.BatchDate, &m.Pallets, &m.SurplusTrays,
		&m.UpdatedBy, &m.UpdatedAt,
	)
	if err != nil {
		return views.LagerBatchMatch{}, err
	}
	return m, nil
}

// saveWarehouseFullgods updates ONLY the two finished-goods warehouse fields on batches
// (fullgods_pallets / extra.Product_Pallets and fullgods_surplus_trays / extra.Product_DFPs)
// plus audit columns, firing trg_batches_notify -> shift_updated SSE for live tapprapport sync.
func saveWarehouseFullgods(
	ctx context.Context,
	pool *pgxpool.Pool,
	batchID int64,
	pallets int,
	surplusTrays int,
	updatedBy string,
) (views.LagerSaveResult, error) {
	var res views.LagerSaveResult
	err := pool.QueryRow(
		ctx,
		`UPDATE batches b
		 SET fullgods_pallets = $2,
		     fullgods_surplus_trays = $3,
		     fullgods_updated_at = NOW(),
		     fullgods_updated_by = $4,
		     extra = COALESCE(b.extra, '{}'::jsonb)
		             || jsonb_build_object('Product_Pallets', $2::int, 'Product_DFPs', $3::int),
		     updated_at = NOW()
		 FROM (
		     SELECT b2.id,
		            COALESCE(a.banco_art, b2.extra->>'Banco_Art', '') AS banco_art,
		            COALESCE(a.name, b2.extra->>'Name', '') AS article_name
		     FROM batches b2
		     LEFT JOIN articles a ON a.id = b2.article_id
		     WHERE b2.id = $1
		 ) meta
		 WHERE b.id = meta.id
		 RETURNING b.id, b.batch_number, meta.banco_art, meta.article_name`,
		batchID,
		pallets,
		surplusTrays,
		strings.TrimSpace(updatedBy),
	).Scan(&res.BatchID, &res.BatchNumber, &res.BancoArt, &res.ArticleName)
	if err != nil {
		return views.LagerSaveResult{}, err
	}
	res.Pallets = pallets
	res.SurplusTrays = surplusTrays
	return res, nil
}
