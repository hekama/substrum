package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/format"
	"substrum/internal/production"
	"substrum/views"
)

type articleFormInput struct {
	BancoArt        string
	CustomerArt     *string
	Name            string
	NamePrint       string
	BatchPrefix     string
	Brand           *string
	ProductType     string
	CompatibleLines []string
	Status          string
	GTIN            string
	GTINDfp         *string
	GTINPallet      *string
	BBDays          int
	ProductSizeML   *float64
	CanType         *string
	LidType         *string
	DFPTray         *string
	DFPSize         *int
	DFPsPerPallet   *int
	PalletType      string
	CO2Nominal      *float64
	BrixNominal     *float64
	PasteurTemp     string
	LineSettings    map[string]any
	QualitySpecs    production.QualitySpecs
	RecipeFile      *string
	LogotypeImage   *string
	HasCanLabel     bool
	CanLabelName    *string
	CanLabelImage   *string
	Notes           *string
	Editor          string
	BomItems        []production.BomItem
}

func registerArticleRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub) {
	// Main Artiklar workspace (Artiklar, Valideras!, Veckans produktion, Ändringslogg)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		filter := parseArticleFilter(r)
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))
		errMsg := strings.TrimSpace(r.URL.Query().Get("err"))

		data, err := loadArticleListData(r.Context(), pool, filter, flash, errMsg)
		if err != nil {
			log.Printf("load articles page: %v", err)
			http.Error(w, "Databasfel vid laddning av Artiklar", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticlesPage(data).Render(r.Context(), w); err != nil {
			log.Printf("render articles page: %v", err)
		}
	})

	// HTMX partial for live search, filtering, view toggle & SSE refresh
	mux.HandleFunc("GET /articles/search", func(w http.ResponseWriter, r *http.Request) {
		filter := parseArticleFilter(r)
		data, err := loadArticleListData(r.Context(), pool, filter, "", "")
		if err != nil {
			log.Printf("search articles: %v", err)
			http.Error(w, "Databasfel vid sökning av artiklar", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticlesListContent(data).Render(r.Context(), w); err != nil {
			log.Printf("render articles list: %v", err)
		}
	})

	// Smart barcode lookup (matches GTIN / DFP GTIN / Pallet GTIN / BancoArt / CustomerArt with leading-zero normalization)
	mux.HandleFunc("GET /articles/barcode-lookup", func(w http.ResponseWriter, r *http.Request) {
		code := strings.TrimSpace(r.URL.Query().Get("q"))
		if code == "" {
			filter := parseArticleFilter(r)
			data, err := loadArticleListData(r.Context(), pool, filter, "", "")
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = views.ArticlesListContent(data).Render(r.Context(), w)
			return
		}

		matched, err := lookupArticlesByBarcode(r.Context(), pool, code)
		if err != nil {
			log.Printf("barcode lookup %q: %v", code, err)
			http.Error(w, "Databasfel vid streckkodssökning", http.StatusInternalServerError)
			return
		}
		if len(matched) == 1 {
			target := fmt.Sprintf("/articles/%s?msg=%s",
				url.PathEscape(matched[0].BancoArt),
				url.QueryEscape(fmt.Sprintf("Hittade %s – %s", matched[0].BancoArt, matched[0].Name)),
			)
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Redirect", target)
				w.WriteHeader(http.StatusOK)
				return
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}

		filter := parseArticleFilter(r)
		filter.Query = code
		filter.Tab = "all"
		filter.ProductType = "ALL"
		filter.Line = "ALL"
		filter.Brand = "ALL"
		filter.Status = "ALL"
		if len(matched) == 0 {
			filter.ShowArchived = true
		}
		data, err := loadArticleListData(r.Context(), pool, filter, "", "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if len(data.Articles) == 0 {
			data.ErrorMessage = fmt.Sprintf("Ingen artikel hittades med streckkod '%s'.", code)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.ArticlesListContent(data).Render(r.Context(), w)
	})

	// SSE stream for real-time article updates
	mux.HandleFunc("GET /articles/events", makeArticleEventsHandler(hub, 25*time.Second))

	// Loftware NiceLabel CSV export (UTF-8 BOM, semicolon-delimited, CRLF)
	mux.HandleFunc("GET /articles/export.csv", func(w http.ResponseWriter, r *http.Request) {
		csvBody, err := exportNiceLabelCSV(r.Context(), pool)
		if err != nil {
			log.Printf("export nicelabel csv: %v", err)
			http.Error(w, "Kunde inte exportera artiklar.csv", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="artiklar.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(csvBody))
	})

	// Create new article form
	mux.HandleFunc("GET /articles/new", func(w http.ResponseWriter, r *http.Request) {
		formData, err := loadArticleFormData(r.Context(), pool, "create", defaultNewArticle(), "", "")
		if err != nil {
			log.Printf("load new article form: %v", err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticleFormPage(formData).Render(r.Context(), w); err != nil {
			log.Printf("render new article form: %v", err)
		}
	})

	// Save newly created (or cloned) article
	mux.HandleFunc("POST /articles", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		in, parseErr := parseArticleForm(r.PostForm, false, "")
		if parseErr != nil {
			draft := articleDetailFromInput(in)
			formData, _ := loadArticleFormData(r.Context(), pool, "create", draft, r.PostForm.Get("source_art"), parseErr.Error())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = views.ArticleFormPage(formData).Render(r.Context(), w)
			return
		}

		if err := createArticle(r.Context(), pool, in); err != nil {
			draft := articleDetailFromInput(in)
			formData, _ := loadArticleFormData(r.Context(), pool, "create", draft, r.PostForm.Get("source_art"), err.Error())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			_ = views.ArticleFormPage(formData).Render(r.Context(), w)
			return
		}

		msg := fmt.Sprintf("Artikel %s skapad", in.BancoArt)
		http.Redirect(w, r, fmt.Sprintf("/articles/%s?msg=%s", url.PathEscape(in.BancoArt), url.QueryEscape(msg)), http.StatusSeeOther)
	})

	// Article Detail / Product Sheet
	mux.HandleFunc("GET /articles/{artNo}", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		article, err := queryArticleDetail(r.Context(), pool, artNo)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, fmt.Sprintf("Artikel %s hittades inte", artNo), http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query article %s: %v", artNo, err)
			http.Error(w, "Databasfel vid hämtning av artikel", http.StatusInternalServerError)
			return
		}
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))
		errMsg := strings.TrimSpace(r.URL.Query().Get("err"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticleDetailPage(article, flash, errMsg).Render(r.Context(), w); err != nil {
			log.Printf("render article detail %s: %v", artNo, err)
		}
	})

	// Edit existing article form
	mux.HandleFunc("GET /articles/{artNo}/edit", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		article, err := queryArticleDetail(r.Context(), pool, artNo)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Artikel hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load article edit %s: %v", artNo, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		formData, err := loadArticleFormData(r.Context(), pool, "update", article, "", "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticleFormPage(formData).Render(r.Context(), w); err != nil {
			log.Printf("render article edit %s: %v", artNo, err)
		}
	})

	// Clone / duplicate article form ("Redigera kopia")
	mux.HandleFunc("GET /articles/{artNo}/clone", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		src, err := queryArticleDetail(r.Context(), pool, artNo)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Artikel att kopiera hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load article clone %s: %v", artNo, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		cloned := src
		cloned.ID = 0
		cloned.BancoArt = ""
		cloned.BatchPrefix = ""
		cloned.Status = "Utkast"
		cloned.Active = true
		cloned.CreatedAt = ""
		cloned.UpdatedAt = ""
		cloned.ChangeLogs = nil

		formData, err := loadArticleFormData(r.Context(), pool, "clone", cloned, src.BancoArt, "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ArticleFormPage(formData).Render(r.Context(), w); err != nil {
			log.Printf("render article clone %s: %v", artNo, err)
		}
	})

	// Update existing article
	mux.HandleFunc("POST /articles/{artNo}/update", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		in, parseErr := parseArticleForm(r.PostForm, true, artNo)
		if parseErr != nil {
			draft := articleDetailFromInput(in)
			formData, _ := loadArticleFormData(r.Context(), pool, "update", draft, "", parseErr.Error())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = views.ArticleFormPage(formData).Render(r.Context(), w)
			return
		}

		if err := updateArticle(r.Context(), pool, artNo, in); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Artikel hittades inte", http.StatusNotFound)
				return
			}
			draft := articleDetailFromInput(in)
			formData, _ := loadArticleFormData(r.Context(), pool, "update", draft, "", err.Error())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			_ = views.ArticleFormPage(formData).Render(r.Context(), w)
			return
		}

		msg := fmt.Sprintf("Artikel %s uppdaterad", artNo)
		http.Redirect(w, r, fmt.Sprintf("/articles/%s?msg=%s", url.PathEscape(artNo), url.QueryEscape(msg)), http.StatusSeeOther)
	})

	// Quick 1-click status change (e.g. "Godkänd")
	mux.HandleFunc("POST /articles/{artNo}/status", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		nextStatus := strings.TrimSpace(r.PostForm.Get("status"))
		if !production.IsValidArticleStatus(nextStatus) {
			http.Error(w, "Ogiltig status", http.StatusBadRequest)
			return
		}
		editor := firstNonEmpty(strings.TrimSpace(r.PostForm.Get("editor")), "Substrum")

		if err := setArticleStatus(r.Context(), pool, artNo, nextStatus, editor); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Artikel hittades inte", http.StatusNotFound)
				return
			}
			log.Printf("set status on %s: %v", artNo, err)
			http.Error(w, "Kunde inte ändra status", http.StatusInternalServerError)
			return
		}

		redirectTo := safeArticleRedirect(r.PostForm.Get("return_to"), fmt.Sprintf("/articles/%s", url.PathEscape(artNo)))
		sep := "?"
		if strings.Contains(redirectTo, "?") {
			sep = "&"
		}
		http.Redirect(w, r, fmt.Sprintf("%s%smsg=%s", redirectTo, sep, url.QueryEscape(fmt.Sprintf("Artikel %s markerad som %s", artNo, nextStatus))), http.StatusSeeOther)
	})

	// Archive / Restore toggle
	mux.HandleFunc("POST /articles/{artNo}/archive", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		nextActive := strings.EqualFold(strings.TrimSpace(r.PostForm.Get("active")), "true")
		editor := firstNonEmpty(strings.TrimSpace(r.PostForm.Get("editor")), "Substrum")

		if err := setArticleActive(r.Context(), pool, artNo, nextActive, editor); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Artikel hittades inte", http.StatusNotFound)
				return
			}
			log.Printf("archive toggle on %s: %v", artNo, err)
			http.Error(w, "Kunde inte uppdatera arkivstatus", http.StatusInternalServerError)
			return
		}

		msg := fmt.Sprintf("Artikel %s arkiverad", artNo)
		if nextActive {
			msg = fmt.Sprintf("Artikel %s återställd", artNo)
		}
		redirectTo := safeArticleRedirect(r.PostForm.Get("return_to"), fmt.Sprintf("/articles/%s", url.PathEscape(artNo)))
		sep := "?"
		if strings.Contains(redirectTo, "?") {
			sep = "&"
		}
		http.Redirect(w, r, fmt.Sprintf("%s%smsg=%s", redirectTo, sep, url.QueryEscape(msg)), http.StatusSeeOther)
	})

	// Quick HTMX add BOM/recipe item on the product sheet
	mux.HandleFunc("POST /articles/{artNo}/bom-items", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		item := production.BomItem{
			ItemType: strings.TrimSpace(r.PostForm.Get("item_type")),
			Code:     strings.TrimSpace(r.PostForm.Get("code")),
			Name:     strings.TrimSpace(r.PostForm.Get("name")),
			Quantity: strings.TrimSpace(r.PostForm.Get("quantity")),
			Unit:     strings.TrimSpace(r.PostForm.Get("unit")),
			Notes:    strings.TrimSpace(r.PostForm.Get("notes")),
		}
		if !production.IsValidBomItemType(item.ItemType) {
			item.ItemType = "ingredient"
		}
		if item.Name == "" {
			http.Error(w, "Komponentnamn krävs", http.StatusBadRequest)
			return
		}

		if err := addArticleBomItem(r.Context(), pool, artNo, item); err != nil {
			log.Printf("add bom item on %s: %v", artNo, err)
			http.Error(w, "Kunde inte lägga till komponent", http.StatusInternalServerError)
			return
		}

		article, err := queryArticleDetail(r.Context(), pool, artNo)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.ArticleBomItemsSection(article).Render(r.Context(), w)
	})

	// Quick HTMX delete BOM/recipe item on the product sheet
	mux.HandleFunc("POST /articles/{artNo}/bom-items/{itemId}/delete", func(w http.ResponseWriter, r *http.Request) {
		artNo := strings.TrimSpace(r.PathValue("artNo"))
		itemID, err := parsePathInt64(r, "itemId")
		if err != nil {
			http.Error(w, "Ogiltigt komponent-ID", http.StatusBadRequest)
			return
		}
		if _, err := pool.Exec(
			r.Context(),
			`DELETE FROM article_bom_items bi
			 USING articles a
			 WHERE bi.id = $1 AND bi.article_id = a.id AND a.banco_art = $2`,
			itemID,
			artNo,
		); err != nil {
			log.Printf("delete bom item %d on %s: %v", itemID, artNo, err)
			http.Error(w, "Kunde inte ta bort komponent", http.StatusInternalServerError)
			return
		}

		article, err := queryArticleDetail(r.Context(), pool, artNo)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.ArticleBomItemsSection(article).Render(r.Context(), w)
	})
}

func makeArticleEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "SSE stöds inte av servern", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsubscribe := hub.SubscribeArticle()
		defer unsubscribe()

		if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
			return
		}
		flusher.Flush()

		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-ch:
				if _, err := fmt.Fprint(w, "event: article-updated\ndata: refresh\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case <-ticker.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}
}

func parseArticleFilter(r *http.Request) views.ArticleFilter {
	q := r.URL.Query()
	tab := strings.TrimSpace(q.Get("tab"))
	switch tab {
	case "validate", "production", "changelog":
	default:
		tab = "all"
	}
	pt := strings.ToUpper(strings.TrimSpace(q.Get("type")))
	if pt != "ALU" && pt != "PET" {
		pt = "ALL"
	}
	line := strings.ToUpper(strings.TrimSpace(q.Get("line")))
	if !production.IsValidLine(line) {
		line = "ALL"
	}
	brand := strings.TrimSpace(q.Get("brand"))
	if brand == "" {
		brand = "ALL"
	}
	status := strings.TrimSpace(q.Get("status"))
	if !production.IsValidArticleStatus(status) {
		status = "ALL"
	}
	viewMode := strings.ToLower(strings.TrimSpace(q.Get("view")))
	if viewMode != "table" {
		viewMode = "cards"
	}
	prodLine := strings.ToUpper(strings.TrimSpace(q.Get("prod_line")))
	if !production.IsValidLine(prodLine) {
		prodLine = "ALL"
	}
	archived := q.Get("archived") == "1" || strings.EqualFold(q.Get("archived"), "true") || q.Get("archived") == "on"

	return views.ArticleFilter{
		Tab:          tab,
		Query:        strings.TrimSpace(q.Get("q")),
		ProductType:  pt,
		Line:         line,
		Brand:        brand,
		Status:       status,
		ShowArchived: archived,
		ViewMode:     viewMode,
		ProdLine:     prodLine,
	}
}

func defaultNewArticle() views.ArticleDetail {
	now := swedishNow()
	return views.ArticleDetail{
		ProductType:     "ALU",
		CompatibleLines: []string{"B01", "B02"},
		Status:          "Utkast",
		Active:          true,
		GTIN:            "0000000000000",
		BBDays:          production.DefaultBBDays,
		BBFPreview:      production.CalculateBBF(now, production.DefaultBBDays),
		JulianToday:     production.CalcJulianDate(now),
		ProductSizeML:   "330",
		CanType:         "Silver",
		DFPSize:         24,
		PalletType:      "EUR",
		PasteurTemp:     "72.0",
		LineSettings:    map[string]any{},
	}
}

func parseArticleForm(values url.Values, isUpdate bool, existingBancoArt string) (articleFormInput, error) {
	var in articleFormInput
	if isUpdate {
		in.BancoArt = strings.TrimSpace(existingBancoArt)
	} else {
		in.BancoArt = strings.TrimSpace(values.Get("banco_art"))
	}
	in.Name = strings.TrimSpace(values.Get("name"))
	in.NamePrint = strings.TrimSpace(values.Get("name_print"))
	if in.NamePrint == "" {
		in.NamePrint = in.Name
	}
	in.BatchPrefix = strings.TrimSpace(values.Get("batch_prefix"))
	if in.BatchPrefix == "" {
		in.BatchPrefix = in.BancoArt
	}
	in.CustomerArt = nullableStr(values.Get("customer_art"))
	in.Brand = nullableStr(values.Get("brand"))

	pt := strings.ToUpper(strings.TrimSpace(values.Get("product_type")))
	if pt == "PET" {
		in.ProductType = "PET"
	} else {
		in.ProductType = "ALU"
	}
	in.CompatibleLines = production.EffectiveCompatibleLines(in.ProductType, values["compatible_lines"])

	status := strings.TrimSpace(values.Get("status"))
	if !production.IsValidArticleStatus(status) {
		status = "Utkast"
	}
	in.Status = status

	gtin := strings.TrimSpace(values.Get("gtin"))
	if gtin == "" {
		gtin = "0000000000000"
	}
	in.GTIN = gtin
	in.GTINDfp = nullableStr(values.Get("gtin_dfp"))
	in.GTINPallet = nullableStr(values.Get("gtin_pallet"))

	in.BBDays = production.DefaultBBDays
	if rawBB := strings.TrimSpace(values.Get("bb_days")); rawBB != "" {
		n, err := strconv.Atoi(rawBB)
		if err != nil || n <= 0 {
			return in, fmt.Errorf("Bäst före (+dagar) måste vara ett positivt heltal: %q", rawBB)
		}
		in.BBDays = n
	}

	var err error
	if in.ProductSizeML, err = parseOptionalFloat(values.Get("product_size_ml"), "Produktstorlek (ml)"); err != nil {
		return in, err
	}
	if in.ProductSizeML == nil {
		def := 330.0
		in.ProductSizeML = &def
	}

	in.CanType = nullableStr(values.Get("can_type"))
	in.LidType = nullableStr(values.Get("lid_type"))
	in.DFPTray = nullableStr(values.Get("dfp_tray"))

	if rawDFP := strings.TrimSpace(values.Get("dfp_size")); rawDFP != "" {
		n, err := strconv.Atoi(rawDFP)
		if err != nil || n < 0 {
			return in, fmt.Errorf("Ogiltigt antal per tråg: %q", rawDFP)
		}
		in.DFPSize = &n
	}
	if rawPal := strings.TrimSpace(values.Get("dfps_per_pallet")); rawPal != "" {
		n, err := strconv.Atoi(rawPal)
		if err != nil || n < 0 {
			return in, fmt.Errorf("Ogiltigt antal tråg per pall: %q", rawPal)
		}
		in.DFPsPerPallet = &n
	}

	palletType := strings.TrimSpace(values.Get("pallet_type"))
	if palletType == "" {
		palletType = "EUR"
	}
	in.PalletType = palletType

	if in.CO2Nominal, err = parseOptionalFloat(values.Get("co2_nominal"), "Kolsyra riktvärde"); err != nil {
		return in, err
	}
	if in.BrixNominal, err = parseOptionalFloat(values.Get("brix_nominal"), "Brix riktvärde"); err != nil {
		return in, err
	}
	in.PasteurTemp = strings.TrimSpace(values.Get("pasteur_temp"))
	if in.PasteurTemp == "" {
		in.PasteurTemp = "72.0"
	}

	// Line settings (L1 / B01 and L2 / B02)
	lineSettings := map[string]any{}
	for _, pair := range []struct {
		formKey string
		jsonKey string
		label   string
	}{
		{"co2_setting_l1", "co2_setting_l1", "Kolsyrainställning B01"},
		{"mixer_setting_l1", "mixer_setting_l1", "Mixerinställning B01"},
		{"co2_setting_l2", "co2_setting_l2", "Kolsyrainställning B02"},
		{"mixer_setting_l2", "mixer_setting_l2", "Mixerinställning B02"},
		{"mixer_water_setting_l2", "mixer_water_setting_l2", "Vattenpumpinställning B02"},
	} {
		v, err := parseOptionalFloat(values.Get(pair.formKey), pair.label)
		if err != nil {
			return in, err
		}
		if v != nil {
			lineSettings[pair.jsonKey] = *v
		}
	}
	in.LineSettings = lineSettings

	// Quality spec min/max/target overrides
	qs := production.QualitySpecs{
		FillHeightUnit: strings.TrimSpace(values.Get("fill_height_unit")),
	}
	if qs.BrixMin, err = parseOptionalFloat(values.Get("brix_min"), "Brix min"); err != nil {
		return in, err
	}
	if qs.BrixMax, err = parseOptionalFloat(values.Get("brix_max"), "Brix max"); err != nil {
		return in, err
	}
	if qs.CO2Min, err = parseOptionalFloat(values.Get("co2_min"), "CO2 min"); err != nil {
		return in, err
	}
	if qs.CO2Max, err = parseOptionalFloat(values.Get("co2_max"), "CO2 max"); err != nil {
		return in, err
	}
	if qs.PasteurMin, err = parseOptionalFloat(values.Get("pasteur_min"), "Pastör min"); err != nil {
		return in, err
	}
	if qs.PasteurMax, err = parseOptionalFloat(values.Get("pasteur_max"), "Pastör max"); err != nil {
		return in, err
	}
	if qs.PHTarget, err = parseOptionalFloat(values.Get("ph_target"), "pH riktvärde"); err != nil {
		return in, err
	}
	if qs.PHMin, err = parseOptionalFloat(values.Get("ph_min"), "pH min"); err != nil {
		return in, err
	}
	if qs.PHMax, err = parseOptionalFloat(values.Get("ph_max"), "pH max"); err != nil {
		return in, err
	}
	if qs.FillHeightTarget, err = parseOptionalFloat(values.Get("fill_height_target"), "Fyllhöjd riktvärde"); err != nil {
		return in, err
	}
	if qs.FillHeightMin, err = parseOptionalFloat(values.Get("fill_height_min"), "Fyllhöjd min"); err != nil {
		return in, err
	}
	if qs.FillHeightMax, err = parseOptionalFloat(values.Get("fill_height_max"), "Fyllhöjd max"); err != nil {
		return in, err
	}
	in.QualitySpecs = qs

	in.RecipeFile = nullableStr(values.Get("recipe_file"))
	in.LogotypeImage = nullableStr(values.Get("logotype_image"))
	hasLabelRaw := strings.TrimSpace(values.Get("has_can_label"))
	in.HasCanLabel = hasLabelRaw == "1" || strings.EqualFold(hasLabelRaw, "true") || hasLabelRaw == "on"
	in.CanLabelName = nullableStr(values.Get("can_label_name"))
	in.CanLabelImage = nullableStr(values.Get("can_label_image"))
	in.Notes = nullableStr(values.Get("notes"))
	in.Editor = firstNonEmpty(strings.TrimSpace(values.Get("editor")), "Substrum")

	// Parse dynamic recipe/BOM component rows
	names := values["bom_name"]
	types := values["bom_type"]
	codes := values["bom_code"]
	qtys := values["bom_qty"]
	units := values["bom_unit"]
	notes := values["bom_notes"]
	for i := range names {
		nm := strings.TrimSpace(names[i])
		if nm == "" {
			continue
		}
		itemType := "ingredient"
		if i < len(types) && production.IsValidBomItemType(strings.TrimSpace(types[i])) {
			itemType = strings.TrimSpace(types[i])
		}
		item := production.BomItem{
			ItemType:  itemType,
			Name:      nm,
			SortOrder: len(in.BomItems),
		}
		if i < len(codes) {
			item.Code = strings.TrimSpace(codes[i])
		}
		if i < len(qtys) {
			item.Quantity = strings.TrimSpace(qtys[i])
		}
		if i < len(units) {
			item.Unit = strings.TrimSpace(units[i])
		}
		if i < len(notes) {
			item.Notes = strings.TrimSpace(notes[i])
		}
		in.BomItems = append(in.BomItems, item)
	}

	// Required & domain validations
	if in.BancoArt == "" || strings.Contains(in.BancoArt, "/") || in.BancoArt == "." || in.BancoArt == ".." {
		return in, errors.New("Giltigt artikelnummer (Banco_Art) krävs.")
	}
	if len(in.BancoArt) > 30 {
		return in, errors.New("Artikelnummer får vara max 30 tecken.")
	}
	if in.Name == "" {
		return in, errors.New("Benämning (Name) krävs.")
	}
	if !production.IsValidEAN13(in.GTIN) {
		return in, fmt.Errorf("Ogiltig EAN-13 streckkod på burk ('%s'). Måste vara 13 siffror med giltig checksiffra (eller 0000000000000).", in.GTIN)
	}
	if in.GTINDfp != nil && !production.IsValidGTIN13Or14(*in.GTINDfp) {
		return in, fmt.Errorf("Ogiltig kartong-streckkod GTIN_DFP ('%s'). Måste vara 13 eller 14 siffror med giltig checksiffra.", *in.GTINDfp)
	}
	if in.GTINPallet != nil && !production.IsValidGTIN13Or14(*in.GTINPallet) {
		return in, fmt.Errorf("Ogiltig pall-streckkod GTIN_Pallet ('%s'). Måste vara 13 eller 14 siffror med giltig checksiffra.", *in.GTINPallet)
	}
	if qs.BrixMin != nil && qs.BrixMax != nil && *qs.BrixMin > *qs.BrixMax {
		return in, errors.New("Brix min får inte vara större än Brix max.")
	}
	if qs.CO2Min != nil && qs.CO2Max != nil && *qs.CO2Min > *qs.CO2Max {
		return in, errors.New("CO2 min får inte vara större än CO2 max.")
	}
	if qs.PasteurMin != nil && qs.PasteurMax != nil && *qs.PasteurMin > *qs.PasteurMax {
		return in, errors.New("Pastör min får inte vara större än Pastör max.")
	}
	if qs.PHMin != nil && qs.PHMax != nil && *qs.PHMin > *qs.PHMax {
		return in, errors.New("pH min får inte vara större än pH max.")
	}
	if qs.FillHeightMin != nil && qs.FillHeightMax != nil && *qs.FillHeightMin > *qs.FillHeightMax {
		return in, errors.New("Fyllhöjd min får inte vara större än Fyllhöjd max.")
	}

	return in, nil
}

func articleDetailFromInput(in articleFormInput) views.ArticleDetail {
	now := swedishNow()
	d := views.ArticleDetail{
		BancoArt:        in.BancoArt,
		CustomerArt:     derefStr(in.CustomerArt),
		Name:            in.Name,
		NamePrint:       in.NamePrint,
		BatchPrefix:     in.BatchPrefix,
		Brand:           derefStr(in.Brand),
		ProductType:     in.ProductType,
		CompatibleLines: in.CompatibleLines,
		Status:          in.Status,
		Active:          true,
		GTIN:            in.GTIN,
		GTINDfp:         derefStr(in.GTINDfp),
		GTINPallet:      derefStr(in.GTINPallet),
		BBDays:          in.BBDays,
		BBFPreview:      production.CalculateBBF(now, in.BBDays),
		JulianToday:     production.CalcJulianDate(now),
		IsFazer:         strings.Contains(strings.ToLower(derefStr(in.Brand)), "fazer"),
		ProductSizeML:   derefFloatStr(in.ProductSizeML),
		CanType:         derefStr(in.CanType),
		LidType:         derefStr(in.LidType),
		DFPTray:         derefStr(in.DFPTray),
		DFPSize:         derefInt(in.DFPSize),
		DFPsPerPallet:   derefInt(in.DFPsPerPallet),
		PalletType:      in.PalletType,
		CO2Nominal:      derefFloatStr(in.CO2Nominal),
		BrixNominal:     derefFloatStr(in.BrixNominal),
		PasteurTemp:     in.PasteurTemp,
		LineSettings:    in.LineSettings,
		QualitySpecs:    in.QualitySpecs,
		RecipeItems:     in.BomItems,
		RecipeFile:      derefStr(in.RecipeFile),
		LogotypeImage:   derefStr(in.LogotypeImage),
		HasCanLabel:     in.HasCanLabel,
		CanLabelName:    derefStr(in.CanLabelName),
		CanLabelImage:   derefStr(in.CanLabelImage),
		Notes:           derefStr(in.Notes),
		Editor:          in.Editor,
	}
	enrichArticleDerived(&d, now)
	return d
}

func loadArticleListData(ctx context.Context, pool *pgxpool.Pool, filter views.ArticleFilter, flash, errMsg string) (views.ArticleListData, error) {
	now := swedishNow()
	year, week := now.ISOWeek()

	var totalActive, unvalidatedCount int
	if err := pool.QueryRow(
		ctx,
		`SELECT
			COUNT(*) FILTER (WHERE active = TRUE)::int,
			COUNT(*) FILTER (WHERE active = TRUE AND status <> 'Godkänd')::int
		 FROM articles`,
	).Scan(&totalActive, &unvalidatedCount); err != nil {
		return views.ArticleListData{}, fmt.Errorf("count articles: %w", err)
	}

	brands, err := queryDistinctArticleStrings(ctx, pool, `SELECT DISTINCT TRIM(brand) FROM articles WHERE brand IS NOT NULL AND TRIM(brand) <> '' ORDER BY 1`)
	if err != nil {
		return views.ArticleListData{}, err
	}

	out := views.ArticleListData{
		Filter:           filter,
		TotalActive:      totalActive,
		UnvalidatedCount: unvalidatedCount,
		Brands:           brands,
		CurrentWeek:      week,
		CurrentYear:      year,
		FlashMessage:     flash,
		ErrorMessage:     errMsg,
	}

	switch filter.Tab {
	case "production":
		orders, err := queryArticleWeekOrders(ctx, pool, year, week, filter.ProdLine)
		if err != nil {
			return out, err
		}
		out.WeekOrders = orders
		return out, nil
	case "changelog":
		logs, err := queryArticleChangeLogs(ctx, pool, "", 200)
		if err != nil {
			return out, err
		}
		out.ChangeLogs = logs
		return out, nil
	}

	articles, err := queryFilteredArticles(ctx, pool, filter, now)
	if err != nil {
		return out, err
	}
	out.Articles = articles
	out.Groups = groupArticlesByBrand(articles)
	return out, nil
}

func queryFilteredArticles(ctx context.Context, pool *pgxpool.Pool, f views.ArticleFilter, now time.Time) ([]views.ArticleDetail, error) {
	const sql = `
		SELECT
			id,
			banco_art,
			COALESCE(customer_art, ''),
			name,
			COALESCE(name_print, ''),
			COALESCE(batch_prefix, ''),
			COALESCE(brand, ''),
			COALESCE(product_type, ''),
			COALESCE(compatible_lines, '{}'::text[]),
			status,
			active,
			COALESCE(gtin, ''),
			COALESCE(gtin_dfp, ''),
			COALESCE(gtin_pallet, ''),
			COALESCE(bb_days, 546),
			COALESCE(product_size_ml::text, ''),
			COALESCE(can_type, ''),
			COALESCE(lid_type, ''),
			COALESCE(dfp_tray, ''),
			COALESCE(dfp_size, 0),
			COALESCE(dfps_per_pallet, 0),
			COALESCE(pallet_type, ''),
			COALESCE(co2_nominal::text, ''),
			COALESCE(brix_nominal::text, ''),
			COALESCE(pasteur_temp, ''),
			COALESCE(line_settings, '{}'::jsonb),
			COALESCE(quality_specs, '{}'::jsonb),
			COALESCE(recipe_file, ''),
			COALESCE(logotype_image, ''),
			has_can_label,
			COALESCE(can_label_name, ''),
			COALESCE(can_label_image, ''),
			COALESCE(notes, ''),
			COALESCE(editor, ''),
			to_char(created_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY'),
			to_char(updated_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')
		FROM articles
		WHERE (
			($1 = 'validate' AND active = TRUE AND status <> 'Godkänd')
			OR ($1 <> 'validate' AND ($2 = TRUE OR active = TRUE))
		)
		  AND ($3 = 'ALL' OR COALESCE(product_type, '') = $3)
		  AND ($4 = 'ALL' OR COALESCE(NULLIF(TRIM(brand), ''), 'Övrigt') = $4)
		  AND ($5 = 'ALL' OR status = $5)
		  AND (
			$6 = 'ALL'
			OR $6 = ANY(compatible_lines)
			OR (cardinality(compatible_lines) = 0 AND (
				($6 IN ('B01', 'B02') AND COALESCE(product_type, '') = 'ALU')
				OR ($6 = 'P01' AND COALESCE(product_type, '') = 'PET')
			))
		  )
		ORDER BY COALESCE(NULLIF(TRIM(brand), ''), 'Övrigt') ASC, banco_art ASC
	`

	rows, err := pool.Query(ctx, sql, f.Tab, f.ShowArchived, f.ProductType, f.Brand, f.Status, f.Line)
	if err != nil {
		return nil, fmt.Errorf("query articles: %w", err)
	}
	defer rows.Close()

	qLower := strings.ToLower(strings.TrimSpace(f.Query))
	var list []views.ArticleDetail
	for rows.Next() {
		a, err := scanArticleRow(rows, now)
		if err != nil {
			return nil, fmt.Errorf("scan article: %w", err)
		}
		if qLower != "" && !articleMatchesSearch(a, qLower) {
			continue
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func articleMatchesSearch(a views.ArticleDetail, qLower string) bool {
	return strings.Contains(strings.ToLower(a.BancoArt), qLower) ||
		strings.Contains(strings.ToLower(a.Name), qLower) ||
		strings.Contains(strings.ToLower(a.NamePrint), qLower) ||
		strings.Contains(strings.ToLower(a.CustomerArt), qLower) ||
		strings.Contains(strings.ToLower(a.Brand), qLower) ||
		strings.Contains(strings.ToLower(a.GTIN), qLower) ||
		strings.Contains(strings.ToLower(a.GTINDfp), qLower) ||
		strings.Contains(strings.ToLower(a.GTINPallet), qLower) ||
		strings.Contains(strings.ToLower(a.LidType), qLower) ||
		strings.Contains(strings.ToLower(a.Notes), qLower) ||
		production.BarcodeMatches(a.GTIN, qLower) ||
		production.BarcodeMatches(a.GTINDfp, qLower) ||
		production.BarcodeMatches(a.GTINPallet, qLower)
}

func lookupArticlesByBarcode(ctx context.Context, pool *pgxpool.Pool, code string) ([]views.ArticleDetail, error) {
	now := swedishNow()
	all, err := queryFilteredArticles(ctx, pool, views.ArticleFilter{
		Tab:          "all",
		ProductType:  "ALL",
		Line:         "ALL",
		Brand:        "ALL",
		Status:       "ALL",
		ShowArchived: true,
	}, now)
	if err != nil {
		return nil, err
	}

	var activeHits, archivedHits []views.ArticleDetail
	for _, a := range all {
		if production.BarcodeMatches(a.GTIN, code) ||
			production.BarcodeMatches(a.GTINDfp, code) ||
			production.BarcodeMatches(a.GTINPallet, code) ||
			strings.EqualFold(strings.TrimSpace(a.BancoArt), strings.TrimSpace(code)) ||
			(a.CustomerArt != "" && strings.EqualFold(strings.TrimSpace(a.CustomerArt), strings.TrimSpace(code))) {
			if a.Active {
				activeHits = append(activeHits, a)
			} else {
				archivedHits = append(archivedHits, a)
			}
		}
	}
	if len(activeHits) > 0 {
		return activeHits, nil
	}
	return archivedHits, nil
}

func groupArticlesByBrand(articles []views.ArticleDetail) []views.ArticleBrandGroup {
	byBrand := map[string][]views.ArticleDetail{}
	var order []string
	for _, a := range articles {
		key := strings.TrimSpace(a.Brand)
		if key == "" {
			key = "Övrigt"
		}
		if _, exists := byBrand[key]; !exists {
			order = append(order, key)
		}
		byBrand[key] = append(byBrand[key], a)
	}
	sort.Slice(order, func(i, j int) bool {
		return strings.ToLower(order[i]) < strings.ToLower(order[j])
	})
	groups := make([]views.ArticleBrandGroup, 0, len(order))
	for _, b := range order {
		groups = append(groups, views.ArticleBrandGroup{Brand: b, Articles: byBrand[b]})
	}
	return groups
}

func queryArticleDetail(ctx context.Context, pool *pgxpool.Pool, bancoArt string) (views.ArticleDetail, error) {
	now := swedishNow()
	const sql = `
		SELECT
			id,
			banco_art,
			COALESCE(customer_art, ''),
			name,
			COALESCE(name_print, ''),
			COALESCE(batch_prefix, ''),
			COALESCE(brand, ''),
			COALESCE(product_type, ''),
			COALESCE(compatible_lines, '{}'::text[]),
			status,
			active,
			COALESCE(gtin, ''),
			COALESCE(gtin_dfp, ''),
			COALESCE(gtin_pallet, ''),
			COALESCE(bb_days, 546),
			COALESCE(product_size_ml::text, ''),
			COALESCE(can_type, ''),
			COALESCE(lid_type, ''),
			COALESCE(dfp_tray, ''),
			COALESCE(dfp_size, 0),
			COALESCE(dfps_per_pallet, 0),
			COALESCE(pallet_type, ''),
			COALESCE(co2_nominal::text, ''),
			COALESCE(brix_nominal::text, ''),
			COALESCE(pasteur_temp, ''),
			COALESCE(line_settings, '{}'::jsonb),
			COALESCE(quality_specs, '{}'::jsonb),
			COALESCE(recipe_file, ''),
			COALESCE(logotype_image, ''),
			has_can_label,
			COALESCE(can_label_name, ''),
			COALESCE(can_label_image, ''),
			COALESCE(notes, ''),
			COALESCE(editor, ''),
			to_char(created_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY'),
			to_char(updated_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')
		FROM articles
		WHERE banco_art = $1
	`
	row := pool.QueryRow(ctx, sql, bancoArt)
	a, err := scanArticleRow(row, now)
	if err != nil {
		return a, err
	}

	items, err := queryArticleBomItems(ctx, pool, a.ID)
	if err != nil {
		return a, err
	}
	a.RecipeItems = items

	logs, err := queryArticleChangeLogs(ctx, pool, bancoArt, 30)
	if err == nil {
		a.ChangeLogs = logs
	}
	return a, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanArticleRow(s scanner, now time.Time) (views.ArticleDetail, error) {
	var a views.ArticleDetail
	var compatLines []string
	var lineSettingsRaw, qualitySpecsRaw []byte
	err := s.Scan(
		&a.ID,
		&a.BancoArt,
		&a.CustomerArt,
		&a.Name,
		&a.NamePrint,
		&a.BatchPrefix,
		&a.Brand,
		&a.ProductType,
		&compatLines,
		&a.Status,
		&a.Active,
		&a.GTIN,
		&a.GTINDfp,
		&a.GTINPallet,
		&a.BBDays,
		&a.ProductSizeML,
		&a.CanType,
		&a.LidType,
		&a.DFPTray,
		&a.DFPSize,
		&a.DFPsPerPallet,
		&a.PalletType,
		&a.CO2Nominal,
		&a.BrixNominal,
		&a.PasteurTemp,
		&lineSettingsRaw,
		&qualitySpecsRaw,
		&a.RecipeFile,
		&a.LogotypeImage,
		&a.HasCanLabel,
		&a.CanLabelName,
		&a.CanLabelImage,
		&a.Notes,
		&a.Editor,
		&a.CreatedAt,
		&a.UpdatedAt,
	)
	if err != nil {
		return a, err
	}
	a.CompatibleLines = production.EffectiveCompatibleLines(a.ProductType, compatLines)
	a.LineSettings = map[string]any{}
	if len(lineSettingsRaw) > 0 {
		_ = json.Unmarshal(lineSettingsRaw, &a.LineSettings)
	}
	if len(qualitySpecsRaw) > 0 {
		_ = json.Unmarshal(qualitySpecsRaw, &a.QualitySpecs)
	}
	enrichArticleDerived(&a, now)
	return a, nil
}

func enrichArticleDerived(a *views.ArticleDetail, now time.Time) {
	if a.BBDays <= 0 {
		a.BBDays = production.DefaultBBDays
	}
	a.BBFPreview = format.FormatDateString(production.CalculateBBF(now, a.BBDays))
	a.JulianToday = production.CalcJulianDate(now)
	a.IsFazer = strings.Contains(strings.ToLower(a.Brand), "fazer")
	if a.DFPSize > 0 && a.DFPsPerPallet > 0 {
		a.UnitsPerPal = a.DFPSize * a.DFPsPerPallet
	}
	a.ProductSizeML = trimTrailingNumericZeros(a.ProductSizeML)
	a.L1CO2 = jsonNumStr(a.LineSettings, "co2_setting_l1")
	a.L1Mixer = jsonNumStr(a.LineSettings, "mixer_setting_l1")
	a.L2CO2 = jsonNumStr(a.LineSettings, "co2_setting_l2")
	a.L2Mixer = jsonNumStr(a.LineSettings, "mixer_setting_l2")
	a.L2Water = jsonNumStr(a.LineSettings, "mixer_water_setting_l2")
	a.RecipeLink = production.ResolveDriveRecipeLinks(a.RecipeFile)

	snap := production.BomSnapshot{
		BrixNominal:  a.BrixNominal,
		CO2Nominal:   a.CO2Nominal,
		PasteurTemp:  a.PasteurTemp,
		QualitySpecs: a.QualitySpecs,
	}
	tol := production.EvaluateControlTolerances(snap, nil, nil, nil, nil)
	a.BrixSpec = tol.BrixSpec
	a.CO2Spec = tol.CO2Spec
	a.PasteurSpec = tol.PasteurSpec
	a.PHSpec = tol.PHSpec
	a.FillHeightSpec = tol.FillHeightSpec
}

func queryArticleBomItems(ctx context.Context, pool *pgxpool.Pool, articleID int64) ([]production.BomItem, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id, item_type, code, name, quantity, unit, notes, sort_order
		 FROM article_bom_items
		 WHERE article_id = $1
		 ORDER BY sort_order ASC, id ASC`,
		articleID,
	)
	if err != nil {
		return nil, fmt.Errorf("query bom items: %w", err)
	}
	defer rows.Close()

	var items []production.BomItem
	for rows.Next() {
		var it production.BomItem
		if err := rows.Scan(&it.ID, &it.ItemType, &it.Code, &it.Name, &it.Quantity, &it.Unit, &it.Notes, &it.SortOrder); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func queryArticleWeekOrders(ctx context.Context, pool *pgxpool.Pool, year, week int, lineFilter string) ([]views.ArticleWeekOrder, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id, banco_art, name, COALESCE(comment, ''), amount, result, line, status, COALESCE(week, 0), COALESCE(year, 0)
		 FROM production_orders
		 WHERE year = $1 AND week = $2
		   AND line IN ('B01', 'B02', 'P01')
		   AND ($3 = 'ALL' OR line = $3)
		 ORDER BY line ASC, sort_order ASC, id ASC`,
		year,
		week,
		lineFilter,
	)
	if err != nil {
		return nil, fmt.Errorf("query week orders: %w", err)
	}
	defer rows.Close()

	var list []views.ArticleWeekOrder
	for rows.Next() {
		var o views.ArticleWeekOrder
		if err := rows.Scan(&o.ID, &o.BancoArt, &o.Name, &o.Comment, &o.Amount, &o.Result, &o.Line, &o.Status, &o.Week, &o.Year); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

func queryArticleChangeLogs(ctx context.Context, pool *pgxpool.Pool, bancoArt string, limit int) ([]views.ArticleChangeLogRow, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			id,
			table_name,
			record_id,
			action,
			COALESCE(old_value, ''),
			COALESCE(new_value, ''),
			COALESCE(changed_by, ''),
			to_char(changed_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')
		 FROM change_log
		 WHERE ($1 = '' OR record_id = $1)
		 ORDER BY changed_at DESC, id DESC
		 LIMIT $2`,
		bancoArt,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query change_log: %w", err)
	}
	defer rows.Close()

	var list []views.ArticleChangeLogRow
	for rows.Next() {
		var l views.ArticleChangeLogRow
		if err := rows.Scan(&l.ID, &l.TableName, &l.RecordID, &l.Action, &l.OldValue, &l.NewValue, &l.ChangedBy, &l.ChangedAt); err != nil {
			return nil, err
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

func loadArticleFormData(ctx context.Context, pool *pgxpool.Pool, mode string, article views.ArticleDetail, sourceArt, errMsg string) (views.ArticleFormData, error) {
	brands, _ := queryDistinctArticleStrings(ctx, pool, `SELECT DISTINCT TRIM(brand) FROM articles WHERE brand IS NOT NULL AND TRIM(brand) <> '' ORDER BY 1`)
	lids, _ := queryDistinctArticleStrings(ctx, pool, `SELECT DISTINCT TRIM(lid_type) FROM articles WHERE lid_type IS NOT NULL AND TRIM(lid_type) <> '' ORDER BY 1`)
	trays, _ := queryDistinctArticleStrings(ctx, pool, `SELECT DISTINCT TRIM(dfp_tray) FROM articles WHERE dfp_tray IS NOT NULL AND TRIM(dfp_tray) <> '' ORDER BY 1`)
	dfpSizes, _ := queryDistinctArticleInts(ctx, pool, `SELECT DISTINCT dfp_size FROM articles WHERE dfp_size IS NOT NULL AND dfp_size > 0 ORDER BY 1`)

	title := "Skapa ny artikel"
	switch mode {
	case "update":
		title = fmt.Sprintf("Redigera artikel %s", article.BancoArt)
	case "clone":
		title = fmt.Sprintf("Redigera kopia (baserad på %s)", sourceArt)
	}

	return views.ArticleFormData{
		Mode:         mode,
		SourceArt:    sourceArt,
		Title:        title,
		Article:      article,
		Brands:       brands,
		Lids:         lids,
		DFPTrays:     trays,
		DFPSizes:     dfpSizes,
		CanOptions:   production.DefaultCanOptions,
		ErrorMessage: errMsg,
	}, nil
}

func queryDistinctArticleStrings(ctx context.Context, pool *pgxpool.Pool, sql string) ([]string, error) {
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err == nil && s != "" {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

func queryDistinctArticleInts(ctx context.Context, pool *pgxpool.Pool, sql string) ([]int, error) {
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err == nil {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

func createArticle(ctx context.Context, pool *pgxpool.Pool, in articleFormInput) error {
	lineJSON, err := json.Marshal(in.LineSettings)
	if err != nil {
		return fmt.Errorf("encode line_settings: %w", err)
	}
	qsJSON, err := json.Marshal(in.QualitySpecs)
	if err != nil {
		return fmt.Errorf("encode quality_specs: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var articleID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO articles (
			banco_art, customer_art, name, name_print, batch_prefix,
			brand, product_type, compatible_lines, status, active,
			gtin, gtin_dfp, gtin_pallet, bb_days, product_size_ml,
			can_type, lid_type, dfp_tray, dfp_size, dfps_per_pallet, pallet_type,
			co2_nominal, brix_nominal, pasteur_temp, line_settings, quality_specs,
			recipe_file, logotype_image, has_can_label, can_label_name, can_label_image,
			notes, editor
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, TRUE,
			$10, $11, $12, $13, $14,
			$15, $16, $17, $18, $19, $20,
			$21, $22, $23, $24::jsonb, $25::jsonb,
			$26, $27, $28, $29, $30,
			$31, $32
		) RETURNING id`,
		in.BancoArt, in.CustomerArt, in.Name, nullableStr(in.NamePrint), nullableStr(in.BatchPrefix),
		in.Brand, in.ProductType, in.CompatibleLines, in.Status,
		in.GTIN, in.GTINDfp, in.GTINPallet, in.BBDays, in.ProductSizeML,
		in.CanType, in.LidType, in.DFPTray, in.DFPSize, in.DFPsPerPallet, in.PalletType,
		in.CO2Nominal, in.BrixNominal, in.PasteurTemp, string(lineJSON), string(qsJSON),
		in.RecipeFile, in.LogotypeImage, in.HasCanLabel, in.CanLabelName, in.CanLabelImage,
		in.Notes, in.Editor,
	).Scan(&articleID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return fmt.Errorf("Artikelnummer '%s' finns redan. Välj ett annat artikelnummer.", in.BancoArt)
		}
		return fmt.Errorf("skapa artikel: %w", err)
	}

	if err := replaceArticleBomItemsTx(ctx, tx, articleID, in.BomItems); err != nil {
		return err
	}

	if _, err := tx.Exec(
		ctx,
		`INSERT INTO change_log (table_name, record_id, action, old_value, new_value, changed_by)
		 VALUES ('articles', $1, 'INSERT', '', $2, $3)`,
		in.BancoArt,
		fmt.Sprintf("Ny artikel: %s – %s", in.BancoArt, in.Name),
		in.Editor,
	); err != nil {
		return fmt.Errorf("log insert: %w", err)
	}

	return tx.Commit(ctx)
}

func updateArticle(ctx context.Context, pool *pgxpool.Pool, bancoArt string, in articleFormInput) error {
	prev, err := queryArticleDetail(ctx, pool, bancoArt)
	if err != nil {
		return err
	}

	lineJSON, err := json.Marshal(in.LineSettings)
	if err != nil {
		return fmt.Errorf("encode line_settings: %w", err)
	}
	qsJSON, err := json.Marshal(in.QualitySpecs)
	if err != nil {
		return fmt.Errorf("encode quality_specs: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var articleID int64
	err = tx.QueryRow(
		ctx,
		`UPDATE articles
		 SET customer_art = $2,
		     name = $3,
		     name_print = $4,
		     batch_prefix = $5,
		     brand = $6,
		     product_type = $7,
		     compatible_lines = $8,
		     status = $9,
		     gtin = $10,
		     gtin_dfp = $11,
		     gtin_pallet = $12,
		     bb_days = $13,
		     product_size_ml = $14,
		     can_type = $15,
		     lid_type = $16,
		     dfp_tray = $17,
		     dfp_size = $18,
		     dfps_per_pallet = $19,
		     pallet_type = $20,
		     co2_nominal = $21,
		     brix_nominal = $22,
		     pasteur_temp = $23,
		     line_settings = $24::jsonb,
		     quality_specs = $25::jsonb,
		     recipe_file = $26,
		     logotype_image = $27,
		     has_can_label = $28,
		     can_label_name = $29,
		     can_label_image = $30,
		     notes = $31,
		     editor = $32,
		     updated_at = NOW()
		 WHERE banco_art = $1
		 RETURNING id`,
		bancoArt,
		in.CustomerArt, in.Name, nullableStr(in.NamePrint), nullableStr(in.BatchPrefix),
		in.Brand, in.ProductType, in.CompatibleLines, in.Status,
		in.GTIN, in.GTINDfp, in.GTINPallet, in.BBDays, in.ProductSizeML,
		in.CanType, in.LidType, in.DFPTray, in.DFPSize, in.DFPsPerPallet, in.PalletType,
		in.CO2Nominal, in.BrixNominal, in.PasteurTemp, string(lineJSON), string(qsJSON),
		in.RecipeFile, in.LogotypeImage, in.HasCanLabel, in.CanLabelName, in.CanLabelImage,
		in.Notes, in.Editor,
	).Scan(&articleID)
	if err != nil {
		return fmt.Errorf("uppdatera artikel: %w", err)
	}

	if err := replaceArticleBomItemsTx(ctx, tx, articleID, in.BomItems); err != nil {
		return err
	}

	next := articleDetailFromInput(in)
	oldDiff, newDiff := diffArticleChanges(prev, next)
	if oldDiff != "" || newDiff != "" {
		if _, err := tx.Exec(
			ctx,
			`INSERT INTO change_log (table_name, record_id, action, old_value, new_value, changed_by)
			 VALUES ('articles', $1, 'UPDATE', $2, $3, $4)`,
			bancoArt,
			oldDiff,
			newDiff,
			in.Editor,
		); err != nil {
			return fmt.Errorf("log update: %w", err)
		}
	}

	return tx.Commit(ctx)
}

func replaceArticleBomItemsTx(ctx context.Context, tx pgx.Tx, articleID int64, items []production.BomItem) error {
	if _, err := tx.Exec(ctx, `DELETE FROM article_bom_items WHERE article_id = $1`, articleID); err != nil {
		return fmt.Errorf("clear bom items: %w", err)
	}
	for idx, it := range items {
		if strings.TrimSpace(it.Name) == "" {
			continue
		}
		if _, err := tx.Exec(
			ctx,
			`INSERT INTO article_bom_items (article_id, item_type, code, name, quantity, unit, notes, sort_order)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			articleID, it.ItemType, it.Code, it.Name, it.Quantity, it.Unit, it.Notes, idx,
		); err != nil {
			return fmt.Errorf("insert bom item %q: %w", it.Name, err)
		}
	}
	return nil
}

func addArticleBomItem(ctx context.Context, pool *pgxpool.Pool, bancoArt string, item production.BomItem) error {
	var articleID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM articles WHERE banco_art = $1`, bancoArt).Scan(&articleID); err != nil {
		return err
	}
	var nextSort int
	_ = pool.QueryRow(ctx, `SELECT COALESCE(MAX(sort_order), -1) + 1 FROM article_bom_items WHERE article_id = $1`, articleID).Scan(&nextSort)

	_, err := pool.Exec(
		ctx,
		`INSERT INTO article_bom_items (article_id, item_type, code, name, quantity, unit, notes, sort_order)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		articleID, item.ItemType, item.Code, item.Name, item.Quantity, item.Unit, item.Notes, nextSort,
	)
	return err
}

func setArticleStatus(ctx context.Context, pool *pgxpool.Pool, bancoArt, nextStatus, editor string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var prevStatus string
	if err := tx.QueryRow(ctx, `SELECT status FROM articles WHERE banco_art = $1`, bancoArt).Scan(&prevStatus); err != nil {
		return err
	}
	if _, err := tx.Exec(
		ctx,
		`UPDATE articles SET status = $2, editor = $3, updated_at = NOW() WHERE banco_art = $1`,
		bancoArt, nextStatus, editor,
	); err != nil {
		return err
	}
	if prevStatus != nextStatus {
		_, err = tx.Exec(
			ctx,
			`INSERT INTO change_log (table_name, record_id, action, old_value, new_value, changed_by)
			 VALUES ('articles', $1, 'UPDATE', $2, $3, $4)`,
			bancoArt,
			"status: "+prevStatus,
			"status: "+nextStatus,
			editor,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func setArticleActive(ctx context.Context, pool *pgxpool.Pool, bancoArt string, nextActive bool, editor string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var prevActive bool
	if err := tx.QueryRow(ctx, `SELECT active FROM articles WHERE banco_art = $1`, bancoArt).Scan(&prevActive); err != nil {
		return err
	}
	if _, err := tx.Exec(
		ctx,
		`UPDATE articles SET active = $2, editor = $3, updated_at = NOW() WHERE banco_art = $1`,
		bancoArt, nextActive, editor,
	); err != nil {
		return err
	}
	action := "ARCHIVE"
	oldVal := "active: 1"
	newVal := "active: 0"
	if nextActive {
		action = "RESTORE"
		oldVal = "active: 0"
		newVal = "active: 1"
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO change_log (table_name, record_id, action, old_value, new_value, changed_by)
		 VALUES ('articles', $1, $2, $3, $4, $5)`,
		bancoArt, action, oldVal, newVal, editor,
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func exportNiceLabelCSV(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			banco_art,
			COALESCE(customer_art, ''),
			name,
			COALESCE(name_print, ''),
			COALESCE(gtin, ''),
			COALESCE(gtin_dfp, ''),
			COALESCE(gtin_pallet, ''),
			COALESCE(bb_days::text, ''),
			COALESCE(batch_prefix, ''),
			COALESCE(brand, ''),
			COALESCE(product_size_ml::text, ''),
			COALESCE(product_type, ''),
			COALESCE(dfp_tray, ''),
			COALESCE(dfp_size, 0),
			COALESCE(dfps_per_pallet, 0),
			COALESCE(pallet_type, ''),
			COALESCE(lid_type, ''),
			COALESCE(can_type, ''),
			has_can_label,
			COALESCE(can_label_name, ''),
			COALESCE(pasteur_temp, ''),
			COALESCE(brix_nominal::text, ''),
			COALESCE(co2_nominal::text, ''),
			COALESCE(notes, ''),
			status,
			to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
		 FROM articles
		 WHERE active = TRUE
		 ORDER BY banco_art ASC`,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var csvRows []production.NiceLabelRow
	for rows.Next() {
		var r production.NiceLabelRow
		if err := rows.Scan(
			&r.BancoArt, &r.CustomerArt, &r.Name, &r.NamePrint,
			&r.GTIN, &r.GTINDfp, &r.GTINPallet, &r.BBDays,
			&r.BatchPrefix, &r.Brand, &r.ProductSizeML, &r.ProductType,
			&r.DFPTray, &r.DFPSize, &r.DFPsPerPallet, &r.PalletType,
			&r.LidType, &r.CanType, &r.HasCanLabel, &r.CanLabelName,
			&r.PasteurTemp, &r.BrixNominal, &r.CO2Nominal, &r.Notes,
			&r.Status, &r.UpdatedAt,
		); err != nil {
			return "", err
		}
		r.ProductSizeML = trimTrailingNumericZeros(r.ProductSizeML)
		csvRows = append(csvRows, r)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return production.BuildNiceLabelCSV(csvRows), nil
}

func diffArticleChanges(prev, next views.ArticleDetail) (string, string) {
	type fieldPair struct {
		name string
		old  string
		new  string
	}
	pairs := []fieldPair{
		{"Customer_Art", prev.CustomerArt, next.CustomerArt},
		{"Name", prev.Name, next.Name},
		{"Name_Print", prev.NamePrint, next.NamePrint},
		{"Batch", prev.BatchPrefix, next.BatchPrefix},
		{"Brand", prev.Brand, next.Brand},
		{"Product_Type", prev.ProductType, next.ProductType},
		{"Lines", strings.Join(prev.CompatibleLines, ","), strings.Join(next.CompatibleLines, ",")},
		{"status", prev.Status, next.Status},
		{"GTIN", prev.GTIN, next.GTIN},
		{"GTIN_DFP", prev.GTINDfp, next.GTINDfp},
		{"GTIN_Pallet", prev.GTINPallet, next.GTINPallet},
		{"BB", strconv.Itoa(prev.BBDays), strconv.Itoa(next.BBDays)},
		{"Product_Size", prev.ProductSizeML, next.ProductSizeML},
		{"Can", prev.CanType, next.CanType},
		{"Lid", prev.LidType, next.LidType},
		{"DFP_Tray", prev.DFPTray, next.DFPTray},
		{"DFP_Size", strconv.Itoa(prev.DFPSize), strconv.Itoa(next.DFPSize)},
		{"DFPs_Per_Pallet", strconv.Itoa(prev.DFPsPerPallet), strconv.Itoa(next.DFPsPerPallet)},
		{"Pallet_Type", prev.PalletType, next.PalletType},
		{"co2_Nominal", trimTrailingNumericZeros(prev.CO2Nominal), trimTrailingNumericZeros(next.CO2Nominal)},
		{"Brix_Nominal", trimTrailingNumericZeros(prev.BrixNominal), trimTrailingNumericZeros(next.BrixNominal)},
		{"Pasteur_Temp", prev.PasteurTemp, next.PasteurTemp},
		{"co2_Setting_L1", prev.L1CO2, next.L1CO2},
		{"Mixer_Setting_L1", prev.L1Mixer, next.L1Mixer},
		{"co2_Setting_L2", prev.L2CO2, next.L2CO2},
		{"Mixer_Setting_L2", prev.L2Mixer, next.L2Mixer},
		{"Mixer_Water_Setting_L2", prev.L2Water, next.L2Water},
		{"Recepie_file", prev.RecipeFile, next.RecipeFile},
		{"Has_Can_Label", strconv.FormatBool(prev.HasCanLabel), strconv.FormatBool(next.HasCanLabel)},
		{"Can_Label_Name", prev.CanLabelName, next.CanLabelName},
		{"Notes", prev.Notes, next.Notes},
	}

	prevQS, _ := json.Marshal(prev.QualitySpecs)
	nextQS, _ := json.Marshal(next.QualitySpecs)
	if string(prevQS) != string(nextQS) {
		pairs = append(pairs, fieldPair{"Quality_Specs", string(prevQS), string(nextQS)})
	}
	if len(prev.RecipeItems) != len(next.RecipeItems) {
		pairs = append(pairs, fieldPair{"BOM_Items", strconv.Itoa(len(prev.RecipeItems)), strconv.Itoa(len(next.RecipeItems))})
	}

	var olds, news []string
	for _, p := range pairs {
		o := strings.TrimSpace(p.old)
		n := strings.TrimSpace(p.new)
		if o != n {
			if o == "" {
				o = "–"
			}
			if n == "" {
				n = "–"
			}
			olds = append(olds, fmt.Sprintf("%s: %s", p.name, o))
			news = append(news, fmt.Sprintf("%s: %s", p.name, n))
		}
	}
	return strings.Join(olds, " | "), strings.Join(news, " | ")
}

func safeArticleRedirect(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return s
	}
	return fallback
}

func jsonNumStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch n := v.(type) {
	case float64:
		s := strconv.FormatFloat(n, 'f', 2, 64)
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
		return s
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}

func trimTrailingNumericZeros(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func derefFloatStr(p *float64) string {
	if p == nil {
		return ""
	}
	s := strconv.FormatFloat(*p, 'f', 2, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}
