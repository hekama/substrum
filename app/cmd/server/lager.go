package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/gemini"
	"substrum/views"
)

// PalletFlagExtractor reads a pallet flag photo and returns structured fields.
type PalletFlagExtractor func(ctx context.Context, mimeType string, imageBytes []byte) (gemini.PalletFlagData, error)

type lagerConfig struct {
	GeminiClient *gemini.Client
	GeminiAPIKey string
	GeminiModel  string
	Extractor    PalletFlagExtractor
}

func lagerConfigFromEnv() lagerConfig {
	client := gemini.NewClientFromEnv()
	return lagerConfig{
		GeminiClient: client,
		GeminiAPIKey: client.APIKey,
		GeminiModel:  client.Model,
		Extractor:    client.ExtractPalletFlag,
	}
}

func registerLagerRoutes(mux *http.ServeMux, pool *pgxpool.Pool, cfg lagerConfig) {
	if cfg.Extractor == nil {
		client := cfg.GeminiClient
		if client == nil {
			client = &gemini.Client{
				APIKey: strings.TrimSpace(cfg.GeminiAPIKey),
				Model:  strings.TrimSpace(cfg.GeminiModel),
			}
		}
		cfg.Extractor = client.ExtractPalletFlag
	}
	geminiConfigured := strings.TrimSpace(cfg.GeminiAPIKey) != "" || (cfg.GeminiClient != nil && cfg.GeminiClient.IsConfigured())

	// Step 1: Mobile-first /lager/fullgods entry view
	mux.HandleFunc("GET /lager/fullgods", func(w http.ResponseWriter, r *http.Request) {
		userName := ""
		if u, ok := auth.UserFromContext(r.Context()); ok {
			userName = u.Name
		}
		options, err := listRecentBatchesForLager(r.Context(), pool, 25)
		if err != nil {
			log.Printf("lager list recent batches: %v", err)
			options = nil
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.LagerFullgodsPage(userName, geminiConfigured, options).Render(r.Context(), w); err != nil {
			log.Printf("render lager fullgods page: %v", err)
		}
	})

	// Step 1 -> Step 2 & 3: Upload pallet flag photo -> Gemini extraction -> match & verify
	mux.HandleFunc("POST /lager/fullgods/scan", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		r.Body = http.MaxBytesReader(w, r.Body, gemini.MaxImageBytes+64*1024)
		if err := r.ParseMultipartForm(gemini.MaxImageBytes); err != nil {
			_ = views.LagerBatchNotFound("", "Kunde inte läsa bilden (kontrollera att filen är under 10 MB).").Render(r.Context(), w)
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}

		// Accept canonical "photo" field and backwards-compatible "image" field
		file, header, err := r.FormFile("photo")
		if err != nil {
			file, header, err = r.FormFile("image")
		}
		if err != nil {
			_ = views.LagerBatchNotFound("", "Ingen bild skickades. Ta en bild på pallflaggan eller välj batch manuellt.").Render(r.Context(), w)
			return
		}
		defer file.Close()

		imgBytes, err := io.ReadAll(io.LimitReader(file, gemini.MaxImageBytes+1))
		if err != nil || len(imgBytes) == 0 {
			_ = views.LagerBatchNotFound("", "Bilden var tom eller kunde inte läsas.").Render(r.Context(), w)
			return
		}
		if len(imgBytes) > gemini.MaxImageBytes {
			_ = views.LagerBatchNotFound("", "Bilden är för stor (max 10 MB).").Render(r.Context(), w)
			return
		}

		mimeType, err := gemini.ValidateImageMIME(imgBytes, header.Header.Get("Content-Type"))
		if err != nil {
			_ = views.LagerBatchNotFound("", "Endast JPEG, PNG eller WebP-bilder stöds.").Render(r.Context(), w)
			return
		}

		extracted, err := cfg.Extractor(r.Context(), mimeType, imgBytes)
		if errors.Is(err, gemini.ErrNotConfigured) {
			_ = views.LagerBatchNotFound("", "Automatisk bildläsning (Gemini API) är inte konfigurerad. Välj batch i listan eller ange batchkod manuellt.").Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager scan gemini error: %v", err)
			msg := "Kunde inte tolka pallflaggan just nu. Försök ta en tydligare bild eller välj batch manuellt."
			if errors.Is(err, context.DeadlineExceeded) {
				msg = "Bildläsningen tog för lång tid (timeout). Försök igen eller välj batch manuellt."
			}
			_ = views.LagerBatchNotFound("", msg).Render(r.Context(), w)
			return
		}

		extractedCode := ""
		if extracted.BatchNumber != nil {
			extractedCode = strings.TrimSpace(*extracted.BatchNumber)
		}

		options, _ := listRecentBatchesForLager(r.Context(), pool, 25)

		// Lookup order: 1) normalized batch_number match, 2) fallback to currently active (PÅGÅENDE) batch
		var match views.LagerBatchMatch
		fallbackToActive := false
		fallbackReason := ""

		if extractedCode != "" {
			match, err = findBatchByCode(r.Context(), pool, extractedCode)
		} else {
			err = pgx.ErrNoRows
		}
		if errors.Is(err, pgx.ErrNoRows) {
			activeMatch, actErr := findActiveBatchForLager(r.Context(), pool)
			if actErr == nil {
				match = activeMatch
				fallbackToActive = true
				if extractedCode != "" {
					fallbackReason = fmt.Sprintf("Hittade ingen batch med koden %q — jämför mot pågående batch %s.", extractedCode, activeMatch.BatchNumber)
				} else {
					fallbackReason = fmt.Sprintf("Kunde inte läsa batchnummer på pallflaggan — jämför mot pågående batch %s.", activeMatch.BatchNumber)
				}
				err = nil
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			msg := "Ingen batch hittades för pallflaggan och ingen pågående batch finns aktiv. Välj batch eller sök manuellt nedan."
			if extractedCode != "" {
				msg = fmt.Sprintf("Hittade ingen batch med koden %q och ingen pågående batch är aktiv. Kontrollera och korrigera nedan.", extractedCode)
			}
			_ = views.LagerBatchNotFound(extractedCode, msg).Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager lookup batch %q: %v", extractedCode, err)
			_ = views.LagerBatchNotFound(extractedCode, "Databasfel vid sökning efter batch. Försök igen.").Render(r.Context(), w)
			return
		}

		scanView := buildLagerScanView(extracted, match, fallbackToActive, fallbackReason)
		_ = views.LagerBatchForm(match, &scanView, options, "").Render(r.Context(), w)
	})

	// Manual dropdown selection (optionally re-comparing an already scanned pallet flag against another batch)
	mux.HandleFunc("POST /lager/fullgods/select", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := r.ParseForm(); err != nil {
			_ = views.LagerBatchNotFound("", "Kunde inte läsa valformuläret.").Render(r.Context(), w)
			return
		}
		batchID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("batch_id")), 10, 64)
		if err != nil || batchID <= 0 {
			_ = views.LagerBatchNotFound("", "Välj en batch i listan.").Render(r.Context(), w)
			return
		}
		match, err := findBatchByIDForLager(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			_ = views.LagerBatchNotFound("", "Vald batch hittades inte.").Render(r.Context(), w)
			return
		}
		if err != nil {
			log.Printf("lager select batch %d: %v", batchID, err)
			_ = views.LagerBatchNotFound("", "Databasfel vid laddning av batch.").Render(r.Context(), w)
			return
		}

		options, _ := listRecentBatchesForLager(r.Context(), pool, 25)
		var scanView *views.LagerScanView
		if rawExtracted := strings.TrimSpace(r.PostForm.Get("extracted_json")); rawExtracted != "" {
			if parsed, pErr := gemini.ParsePalletFlagJSON(rawExtracted); pErr == nil {
				sv := buildLagerScanView(parsed, match, false, "")
				scanView = &sv
			}
		}
		_ = views.LagerBatchForm(match, scanView, options, "").Render(r.Context(), w)
	})

	// Manual batch code search fallback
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

		options, _ := listRecentBatchesForLager(r.Context(), pool, 25)
		_ = views.LagerBatchForm(match, nil, options, "").Render(r.Context(), w)
	})

	// Step 2 action: Approve pallet flag start control for a batch
	mux.HandleFunc("POST /lager/fullgods/{batch_id}/verify", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		batchID, err := parsePathInt64(r, "batch_id")
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}

		var extractedRaw []byte
		if raw := strings.TrimSpace(r.PostForm.Get("extracted_json")); raw != "" {
			if !json.Valid([]byte(raw)) {
				http.Error(w, "Ogiltig extraherad JSON-data", http.StatusBadRequest)
				return
			}
			extractedRaw = []byte(raw)
		}

		verifiedBy := "Lager"
		if u, ok := auth.UserFromContext(r.Context()); ok && strings.TrimSpace(u.Name) != "" {
			verifiedBy = u.Name
		}

		verifiedAt, err := savePalletFlagVerification(r.Context(), pool, batchID, verifiedBy, extractedRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("lager verify pallet flag batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte spara godkännande av pallflagga", http.StatusInternalServerError)
			return
		}

		_ = views.LagerVerifiedBadge(verifiedAt, verifiedBy).Render(r.Context(), w)
	})

	// Step 3 action: Report finished goods (full_pallets + surplus_trays) for a batch
	handleReport := func(w http.ResponseWriter, r *http.Request, pathBatchID int64) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}

		batchID := pathBatchID
		if batchID <= 0 {
			var err error
			batchID, err = strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("batch_id")), 10, 64)
			if err != nil || batchID <= 0 {
				http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
				return
			}
		}

		rawPallets := r.PostForm.Get("full_pallets")
		if strings.TrimSpace(rawPallets) == "" {
			rawPallets = r.PostForm.Get("fullgods_pallets")
		}
		rawSurplus := r.PostForm.Get("surplus_trays")
		if strings.TrimSpace(rawSurplus) == "" {
			rawSurplus = r.PostForm.Get("fullgods_surplus_trays")
		}

		pallets, errP := parseNonNegativeInt(rawPallets)
		surplus, errS := parseNonNegativeInt(rawSurplus)
		if errP != nil || errS != nil {
			match, loadErr := findBatchByIDForLager(r.Context(), pool, batchID)
			if loadErr != nil {
				http.Error(w, "Batch hittades inte", http.StatusNotFound)
				return
			}
			match.Pallets = strings.TrimSpace(rawPallets)
			match.SurplusTrays = strings.TrimSpace(rawSurplus)
			options, _ := listRecentBatchesForLager(r.Context(), pool, 25)
			w.WriteHeader(http.StatusBadRequest)
			_ = views.LagerBatchForm(match, nil, options, "Ange giltiga heltal (0 eller större) för både antal helpallar och överskjutande tråg.").Render(r.Context(), w)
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
	}

	mux.HandleFunc("POST /lager/fullgods/{batch_id}/report", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parsePathInt64(r, "batch_id")
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		handleReport(w, r, batchID)
	})

	// Legacy route kept for backwards compatibility
	mux.HandleFunc("POST /lager/fullgods/save", func(w http.ResponseWriter, r *http.Request) {
		handleReport(w, r, 0)
	})
}

func buildLagerScanView(extracted gemini.PalletFlagData, match views.LagerBatchMatch, fallback bool, fallbackReason string) views.LagerScanView {
	expected := gemini.BatchExpected{
		BatchNumber:   match.BatchNumber,
		ArticleNumber: match.BancoArt,
		ProductName:   match.ArticleName,
		BestBefore:    match.BestBefore,
		GTIN:          match.GTIN,
		GTINDfp:       match.GTINDfp,
		GTINPallet:    match.GTINPallet,
	}
	res := gemini.VerifyPalletFlag(extracted, expected)
	fields := make([]views.LagerVerificationField, 0, len(res.Fields))
	for _, f := range res.Fields {
		fields = append(fields, views.LagerVerificationField{
			Field:     f.Field,
			Extracted: f.Extracted,
			Expected:  f.Expected,
			Status:    f.Status,
		})
	}

	rawJSON, _ := json.Marshal(extracted)
	sv := views.LagerScanView{
		FallbackToActive: fallback,
		FallbackReason:   fallbackReason,
		AllMatched:       res.AllMatched,
		HasMismatch:      res.HasMismatch,
		HasMissing:       res.HasMissing,
		Fields:           fields,
		Notes:            extracted.Notes,
		ExtractedJSON:    string(rawJSON),
	}
	if extracted.ProductName != nil {
		sv.ProductName = *extracted.ProductName
	}
	if extracted.SSCC != nil {
		sv.SSCC = *extracted.SSCC
	}
	if extracted.TraysPerPallet != nil {
		sv.TraysPerPallet = strconv.Itoa(*extracted.TraysPerPallet)
	}
	if extracted.UnitsPerPallet != nil {
		sv.UnitsPerPallet = strconv.Itoa(*extracted.UnitsPerPallet)
	}
	return sv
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

const lagerBatchSelectCols = `
	b.id,
	b.batch_number,
	COALESCE(NULLIF(b.recept_bom_snapshot->>'banco_art', ''), a.banco_art, b.extra->>'Banco_Art', ''),
	COALESCE(NULLIF(b.recept_bom_snapshot->>'name', ''), a.name, b.extra->>'Name', ''),
	COALESCE(b.line, b.extra->>'Line', ''),
	b.status,
	COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
	COALESCE(b.best_before::text, b.extra->>'BB', ''),
	COALESCE(NULLIF(b.recept_bom_snapshot->>'gtin', ''), a.gtin, b.extra->>'GTIN', ''),
	COALESCE(NULLIF(b.recept_bom_snapshot->>'gtin_dfp', ''), a.gtin_dfp, ''),
	COALESCE(NULLIF(b.recept_bom_snapshot->>'gtin_pallet', ''), a.gtin_pallet, ''),
	COALESCE(NULLIF(b.extra->>'Product_Pallets', ''), b.fullgods_pallets::text, ''),
	COALESCE(NULLIF(b.extra->>'Product_DFPs', ''), b.fullgods_surplus_trays::text, ''),
	COALESCE(b.fullgods_updated_by, ''),
	COALESCE(to_char(b.fullgods_updated_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI'), ''),
	COALESCE(to_char(b.pallet_flag_verified_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI'), ''),
	COALESCE(b.pallet_flag_verified_by, '')
`

func scanLagerBatchMatch(row pgx.Row) (views.LagerBatchMatch, error) {
	var m views.LagerBatchMatch
	err := row.Scan(
		&m.BatchID, &m.BatchNumber, &m.BancoArt, &m.ArticleName,
		&m.Line, &m.Status, &m.BatchDate, &m.BestBefore,
		&m.GTIN, &m.GTINDfp, &m.GTINPallet,
		&m.Pallets, &m.SurplusTrays,
		&m.UpdatedBy, &m.UpdatedAt,
		&m.FlagVerifiedAt, &m.FlagVerifiedBy,
	)
	return m, err
}

func findBatchByCode(ctx context.Context, pool *pgxpool.Pool, rawCode string) (views.LagerBatchMatch, error) {
	code := strings.TrimSpace(rawCode)
	if code == "" {
		return views.LagerBatchMatch{}, pgx.ErrNoRows
	}
	return scanLagerBatchMatch(pool.QueryRow(
		ctx,
		`SELECT `+lagerBatchSelectCols+`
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
	))
}

func findActiveBatchForLager(ctx context.Context, pool *pgxpool.Pool) (views.LagerBatchMatch, error) {
	return scanLagerBatchMatch(pool.QueryRow(
		ctx,
		`SELECT `+lagerBatchSelectCols+`
		 FROM batches b
		 LEFT JOIN articles a ON a.id = b.article_id
		 WHERE b.status = 'active'
		 ORDER BY b.started_at DESC, b.id DESC
		 LIMIT 1`,
	))
}

func findBatchByIDForLager(ctx context.Context, pool *pgxpool.Pool, batchID int64) (views.LagerBatchMatch, error) {
	return scanLagerBatchMatch(pool.QueryRow(
		ctx,
		`SELECT `+lagerBatchSelectCols+`
		 FROM batches b
		 LEFT JOIN articles a ON a.id = b.article_id
		 WHERE b.id = $1`,
		batchID,
	))
}

func listRecentBatchesForLager(ctx context.Context, pool *pgxpool.Pool, limit int) ([]views.LagerBatchOption, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := pool.Query(
		ctx,
		`SELECT
			b.id,
			b.batch_number,
			COALESCE(NULLIF(b.recept_bom_snapshot->>'banco_art', ''), a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(NULLIF(b.recept_bom_snapshot->>'name', ''), a.name, b.extra->>'Name', ''),
			COALESCE(b.line, b.extra->>'Line', ''),
			b.status,
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'))
		 FROM batches b
		 LEFT JOIN articles a ON a.id = b.article_id
		 ORDER BY (b.status = 'active') DESC, b.started_at DESC, b.id DESC
		 LIMIT $1`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.LagerBatchOption
	for rows.Next() {
		var o views.LagerBatchOption
		if err := rows.Scan(&o.BatchID, &o.BatchNumber, &o.BancoArt, &o.ArticleName, &o.Line, &o.Status, &o.BatchDate); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

func savePalletFlagVerification(
	ctx context.Context,
	pool *pgxpool.Pool,
	batchID int64,
	verifiedBy string,
	extractedJSON []byte,
) (string, error) {
	var extractedArg any
	if len(extractedJSON) > 0 {
		extractedArg = string(extractedJSON)
	}
	var verifiedAt string
	err := pool.QueryRow(
		ctx,
		`UPDATE batches
		 SET pallet_flag_verified_at = NOW(),
		     pallet_flag_verified_by = $2,
		     pallet_flag_extracted = COALESCE($3::jsonb, pallet_flag_extracted),
		     updated_at = NOW()
		 WHERE id = $1
		 RETURNING to_char(pallet_flag_verified_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')`,
		batchID,
		strings.TrimSpace(verifiedBy),
		extractedArg,
	).Scan(&verifiedAt)
	if err != nil {
		return "", err
	}
	return verifiedAt, nil
}

// saveWarehouseFullgods updates ONLY the finished-goods warehouse fields on batches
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
		            COALESCE(NULLIF(b2.recept_bom_snapshot->>'banco_art', ''), a.banco_art, b2.extra->>'Banco_Art', '') AS banco_art,
		            COALESCE(NULLIF(b2.recept_bom_snapshot->>'name', ''), a.name, b2.extra->>'Name', '') AS article_name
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
