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
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

const planningLineCookieName = "substrum_planning_line"

func registerPlanningRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub) {
	// Main single-column Produktionsplanering page
	mux.HandleFunc("GET /planning", func(w http.ResponseWriter, r *http.Request) {
		line := resolvePlanningLine(r, w)
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		showCompleted := r.URL.Query().Get("completed") == "1"
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))
		errMsg := strings.TrimSpace(r.URL.Query().Get("err"))

		data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, showCompleted, flash, errMsg)
		if err != nil {
			log.Printf("load planning (%s): %v", line, err)
			http.Error(w, "Databasfel vid laddning av Produktionsplanering", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.PlanningPage(data).Render(r.Context(), w); err != nil {
			log.Printf("render planning page: %v", err)
		}
	})

	// HTMX partial for single-column queue (also SSE refresh target)
	mux.HandleFunc("GET /planning/queue", func(w http.ResponseWriter, r *http.Request) {
		line := resolvePlanningLine(r, w)
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		showCompleted := r.URL.Query().Get("completed") == "1"

		data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, showCompleted, "", "")
		if err != nil {
			log.Printf("load planning queue (%s): %v", line, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.PlanningQueueColumn(data).Render(r.Context(), w)
	})

	// SSE stream for real-time order queue updates (consumed by /planning and /batches)
	mux.HandleFunc("GET /planning/events", makeOrdersEventsHandler(hub, 25*time.Second))

	// HTMX modal for "+ Lägg till artikel" at bottom of queue
	mux.HandleFunc("GET /planning/add-modal", func(w http.ResponseWriter, r *http.Request) {
		line := resolvePlanningLine(r, w)
		year, week := resolveISOWeek(strings.TrimSpace(r.URL.Query().Get("week")))
		weekKey := production.FormatISOWeekKey(year, week)

		articles, err := queryPlanningArticleBank(r.Context(), pool, line)
		if err != nil {
			log.Printf("query planning articles: %v", err)
			http.Error(w, "Databasfel vid hämtning av artiklar", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.PlanningAddOrderModal(views.PlanningAddModalData{
			Line:     line,
			WeekKey:  weekKey,
			Articles: articles,
		}).Render(r.Context(), w)
	})

	// Create a new planned order at the bottom of the line's queue
	mux.HandleFunc("POST /planning/orders", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.TrimSpace(r.PostForm.Get("line"))
		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		year, week := resolveISOWeek(strings.TrimSpace(r.PostForm.Get("week")))
		weekKey := production.FormatISOWeekKey(year, week)
		bancoArt := strings.TrimSpace(r.PostForm.Get("banco_art"))
		amount, err := parsePlanningAmount(r.PostForm.Get("amount"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		comment := strings.TrimSpace(r.PostForm.Get("comment"))
		showCompleted := r.PostForm.Get("completed") == "1"

		if _, err := createPlannedOrder(r.Context(), pool, line, year, week, bancoArt, amount, comment); err != nil {
			log.Printf("create planned order (%s %s): %v", line, bancoArt, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if r.Header.Get("HX-Request") == "true" {
			data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, showCompleted, fmt.Sprintf("Order tillagd i %s-kön", line), "")
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = views.PlanningQueueColumn(data).Render(r.Context(), w)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/planning?line=%s&week=%s&msg=%s", url.QueryEscape(line), url.QueryEscape(weekKey), url.QueryEscape("Order tillagd")), http.StatusSeeOther)
	})

	// HTMX edit modal for an existing order's quantity & comment
	mux.HandleFunc("GET /planning/orders/{id}/edit", func(w http.ResponseWriter, r *http.Request) {
		orderID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt order-ID", http.StatusBadRequest)
			return
		}
		order, err := queryPlanningOrderByID(r.Context(), pool, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Order hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		if weekKey == "" && order.Year > 0 && order.Week > 0 {
			weekKey = production.FormatISOWeekKey(order.Year, order.Week)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.PlanningEditOrderModal(views.PlanningEditModalData{
			WeekKey: weekKey,
			Order:   order,
		}).Render(r.Context(), w)
	})

	// Update order quantity & comment
	mux.HandleFunc("POST /planning/orders/{id}/update", func(w http.ResponseWriter, r *http.Request) {
		orderID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt order-ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		amount, err := parsePlanningAmount(r.PostForm.Get("amount"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		comment := strings.TrimSpace(r.PostForm.Get("comment"))
		line, year, week, err := updatePlannedOrder(r.Context(), pool, orderID, amount, comment)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Order hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("update order %d: %v", orderID, err)
			http.Error(w, "Kunde inte uppdatera order", http.StatusInternalServerError)
			return
		}
		weekKey := production.FormatISOWeekKey(year, week)
		if wk := strings.TrimSpace(r.PostForm.Get("week")); wk != "" {
			weekKey = wk
		}

		if r.Header.Get("HX-Request") == "true" {
			data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, false, "Order uppdaterad", "")
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = views.PlanningQueueColumn(data).Render(r.Context(), w)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/planning?line=%s&week=%s&msg=%s", url.QueryEscape(line), url.QueryEscape(weekKey), url.QueryEscape("Order uppdaterad")), http.StatusSeeOther)
	})

	// Delete a planned order (protects Pågående / Klar / Utförd)
	mux.HandleFunc("POST /planning/orders/{id}/delete", func(w http.ResponseWriter, r *http.Request) {
		orderID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt order-ID", http.StatusBadRequest)
			return
		}
		_ = r.ParseForm()
		line, year, week, err := deletePlannedOrder(r.Context(), pool, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Order hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		weekKey := production.FormatISOWeekKey(year, week)
		if wk := strings.TrimSpace(r.PostForm.Get("week")); wk != "" {
			weekKey = wk
		}

		if r.Header.Get("HX-Request") == "true" {
			data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, false, "Planerad order borttagen", "")
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = views.PlanningQueueColumn(data).Render(r.Context(), w)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/planning?line=%s&week=%s&msg=%s", url.QueryEscape(line), url.QueryEscape(weekKey), url.QueryEscape("Planerad order borttagen")), http.StatusSeeOther)
	})

	// Atomic drag-and-drop reorder endpoint (accepts JSON or form-encoded order_ids)
	mux.HandleFunc("POST /planning/reorder", func(w http.ResponseWriter, r *http.Request) {
		var line, weekKey string
		var orderedIDs []int64
		var showCompleted bool

		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if strings.HasPrefix(ct, "application/json") {
			var payload struct {
				Line          string  `json:"line"`
				Week          string  `json:"week"`
				OrderIDs      []int64 `json:"order_ids"`
				ShowCompleted bool    `json:"completed"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, "Ogiltig JSON", http.StatusBadRequest)
				return
			}
			line = strings.TrimSpace(payload.Line)
			weekKey = strings.TrimSpace(payload.Week)
			orderedIDs = payload.OrderIDs
			showCompleted = payload.ShowCompleted
		} else {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
				return
			}
			line = strings.TrimSpace(r.PostForm.Get("line"))
			weekKey = strings.TrimSpace(r.PostForm.Get("week"))
			showCompleted = r.PostForm.Get("completed") == "1"
			for _, raw := range r.PostForm["order_id"] {
				if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
					orderedIDs = append(orderedIDs, id)
				}
			}
		}

		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		year, week := resolveISOWeek(weekKey)
		weekKey = production.FormatISOWeekKey(year, week)

		if err := reorderPlannedOrders(r.Context(), pool, line, year, week, orderedIDs); err != nil {
			log.Printf("reorder orders (%s %s): %v", line, weekKey, err)
			http.Error(w, "Kunde inte spara ny turordning", http.StatusInternalServerError)
			return
		}

		// If JSON caller wants JSON or HTMX wants refreshed HTML fragment
		if strings.Contains(r.Header.Get("Accept"), "application/json") && r.Header.Get("HX-Request") != "true" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"ok":true}`)
			return
		}

		data, err := loadPlanningPageData(r.Context(), pool, line, weekKey, showCompleted, "", "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.PlanningQueueColumn(data).Render(r.Context(), w)
	})
}

func makeOrdersEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "SSE stöds inte", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsubscribe := hub.SubscribeOrders()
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
				if _, err := fmt.Fprint(w, "event: orders-updated\ndata: refresh\n\n"); err != nil {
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

func resolvePlanningLine(r *http.Request, w http.ResponseWriter) string {
	qLine := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("line")))
	if production.IsValidLine(qLine) {
		if w != nil {
			http.SetCookie(w, &http.Cookie{
				Name:     planningLineCookieName,
				Value:    qLine,
				Path:     "/",
				MaxAge:   60 * 60 * 24 * 30,
				SameSite: http.SameSiteLaxMode,
			})
		}
		return qLine
	}
	if c, err := r.Cookie(planningLineCookieName); err == nil && production.IsValidLine(c.Value) {
		return c.Value
	}
	return "B02"
}

func parsePlanningAmount(raw string) (int, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, " ", ""))
	if s == "" {
		return 0, errors.New("Antal krävs.")
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("Ogiltigt antal: %q (måste vara större än 0)", raw)
	}
	return v, nil
}

func loadPlanningPageData(ctx context.Context, pool *pgxpool.Pool, line, weekKey string, showCompleted bool, flash, errMsg string) (views.PlanningPageData, error) {
	year, week := resolveISOWeek(weekKey)
	curKey := production.FormatISOWeekKey(year, week)
	py, pw := production.ShiftWeek(year, week, -1)
	ny, nw := production.ShiftWeek(year, week, 1)

	nowY, nowW := swedishNow().ISOWeek()
	var opts []views.WeekOption
	seenCur := false
	for i := -2; i <= 8; i++ {
		oy, ow := production.ShiftWeek(nowY, nowW, i)
		k := production.FormatISOWeekKey(oy, ow)
		if k == curKey {
			seenCur = true
		}
		opts = append(opts, views.WeekOption{Key: k, Label: fmt.Sprintf("%d – Vecka %d", oy, ow)})
	}
	if !seenCur {
		opts = append(opts, views.WeekOption{Key: curKey, Label: fmt.Sprintf("%d – Vecka %d", year, week)})
		sort.Slice(opts, func(i, j int) bool { return opts[i].Key < opts[j].Key })
	}

	lineLabels := map[string]string{"B01": "Aluburk 1", "B02": "Aluburk 2", "P01": "PET 1"}
	var tabs []views.PlanningLineTab
	for _, ln := range production.ValidLines {
		var qCnt int
		var hasAct bool
		_ = pool.QueryRow(
			ctx,
			`SELECT
				COUNT(*) FILTER (WHERE lower(status) NOT IN ('klar', 'utförd', 'utford', 'raderad'))::int,
				BOOL_OR(status = 'Pågående')
			 FROM production_orders
			 WHERE line = $1 AND ((year = $2 AND week = $3) OR status = 'Pågående')`,
			ln, year, week,
		).Scan(&qCnt, &hasAct)
		tabs = append(tabs, views.PlanningLineTab{
			Line:        ln,
			Label:       lineLabels[ln],
			QueuedCount: qCnt,
			HasActive:   hasAct,
		})
	}

	const sql = `
		SELECT
			po.id,
			COALESCE(po.article_id, 0),
			po.banco_art,
			po.name,
			COALESCE(a.brand, ''),
			COALESCE(a.product_type, ''),
			COALESCE(a.lid_type, ''),
			po.amount,
			po.result,
			po.line,
			po.status,
			COALESCE(po.week, $2),
			COALESCE(po.year, $3),
			po.sort_order,
			COALESCE(po.comment, '')
		FROM production_orders po
		LEFT JOIN articles a ON a.banco_art = po.banco_art
		WHERE po.line = $1
		  AND lower(po.status) <> 'raderad'
		  AND ((po.year = $3 AND po.week = $2) OR po.status = 'Pågående')
		ORDER BY (po.status = 'Pågående') DESC, po.sort_order ASC, po.id ASC
	`
	rows, err := pool.Query(ctx, sql, line, week, year)
	if err != nil {
		return views.PlanningPageData{}, fmt.Errorf("query planning orders: %w", err)
	}
	defer rows.Close()

	var activeOrders, plannedOrders, completedOrders []views.PlanningOrderCard
	totalPlanned := 0
	for rows.Next() {
		var o views.PlanningOrderCard
		if err := rows.Scan(
			&o.ID, &o.ArticleID, &o.BancoArt, &o.Name, &o.Brand,
			&o.ProductType, &o.LidType, &o.Amount, &o.Result, &o.Line,
			&o.Status, &o.Week, &o.Year, &o.SortOrder, &o.Comment,
		); err != nil {
			return views.PlanningPageData{}, fmt.Errorf("scan planning order: %w", err)
		}
		lowStatus := strings.ToLower(strings.TrimSpace(o.Status))
		switch lowStatus {
		case "pågående":
			activeOrders = append(activeOrders, o)
			totalPlanned += o.Amount
		case "klar", "utförd", "utford":
			completedOrders = append(completedOrders, o)
		default:
			plannedOrders = append(plannedOrders, o)
			totalPlanned += o.Amount
		}
	}
	if err := rows.Err(); err != nil {
		return views.PlanningPageData{}, err
	}

	return views.PlanningPageData{
		SelectedLine:      line,
		WeekKey:           curKey,
		PrevWeekKey:       production.FormatISOWeekKey(py, pw),
		NextWeekKey:       production.FormatISOWeekKey(ny, nw),
		WeekOptions:       opts,
		CurrentYear:       year,
		CurrentWeek:       week,
		Lines:             tabs,
		ActiveOrders:      activeOrders,
		PlannedOrders:     plannedOrders,
		CompletedOrders:   completedOrders,
		ShowCompleted:     showCompleted,
		TotalPlannedUnits: totalPlanned,
		FlashMessage:      flash,
		ErrorMessage:      errMsg,
	}, nil
}

func queryPlanningOrderByID(ctx context.Context, pool *pgxpool.Pool, orderID int64) (views.PlanningOrderCard, error) {
	var o views.PlanningOrderCard
	err := pool.QueryRow(
		ctx,
		`SELECT
			po.id, COALESCE(po.article_id, 0), po.banco_art, po.name,
			COALESCE(a.brand, ''), COALESCE(a.product_type, ''), COALESCE(a.lid_type, ''),
			po.amount, po.result, po.line, po.status,
			COALESCE(po.week, 0), COALESCE(po.year, 0), po.sort_order, COALESCE(po.comment, '')
		 FROM production_orders po
		 LEFT JOIN articles a ON a.banco_art = po.banco_art
		 WHERE po.id = $1`,
		orderID,
	).Scan(
		&o.ID, &o.ArticleID, &o.BancoArt, &o.Name,
		&o.Brand, &o.ProductType, &o.LidType,
		&o.Amount, &o.Result, &o.Line, &o.Status,
		&o.Week, &o.Year, &o.SortOrder, &o.Comment,
	)
	return o, err
}

func queryPlanningArticleBank(ctx context.Context, pool *pgxpool.Pool, line string) ([]views.PlanningArticleOption, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			id,
			banco_art,
			name,
			COALESCE(brand, ''),
			COALESCE(product_type, ''),
			COALESCE(lid_type, ''),
			COALESCE(compatible_lines, '{}'::text[])
		 FROM articles
		 WHERE active = TRUE
		 ORDER BY name ASC, banco_art ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var compatList, otherList []views.PlanningArticleOption
	for rows.Next() {
		var a views.PlanningArticleOption
		var compatLines []string
		if err := rows.Scan(&a.ID, &a.BancoArt, &a.Name, &a.Brand, &a.ProductType, &a.LidType, &compatLines); err != nil {
			return nil, err
		}
		eff := production.EffectiveCompatibleLines(a.ProductType, compatLines)
		if len(eff) == 0 {
			a.Compatible = true
		} else {
			for _, ln := range eff {
				if ln == line {
					a.Compatible = true
					break
				}
			}
		}
		if a.Compatible {
			compatList = append(compatList, a)
		} else {
			otherList = append(otherList, a)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return append(compatList, otherList...), nil
}

func createPlannedOrder(ctx context.Context, pool *pgxpool.Pool, line string, year, week int, bancoArt string, amount int, comment string) (int64, error) {
	if !production.IsValidLine(line) {
		return 0, errors.New("Ogiltig linje.")
	}
	if strings.TrimSpace(bancoArt) == "" {
		return 0, errors.New("Välj en artikel.")
	}
	if amount <= 0 {
		return 0, errors.New("Antal måste vara större än 0.")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var articleID int64
	var name string
	err = tx.QueryRow(
		ctx,
		`SELECT id, name FROM articles WHERE banco_art = $1`,
		bancoArt,
	).Scan(&articleID, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("Artikel %s hittades inte.", bancoArt)
	}
	if err != nil {
		return 0, fmt.Errorf("lookup article: %w", err)
	}

	var maxSort int
	if err := tx.QueryRow(
		ctx,
		`SELECT COALESCE(MAX(sort_order), 0)::int
		 FROM production_orders
		 WHERE line = $1 AND year = $2 AND week = $3`,
		line, year, week,
	).Scan(&maxSort); err != nil {
		return 0, fmt.Errorf("max sort_order: %w", err)
	}

	var newID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO production_orders (
			article_id, banco_art, name, amount, result, line, status,
			week, year, sort_order, comment, updated_at
		) VALUES (
			$1, $2, $3, $4, 0, $5, 'Planerad',
			$6, $7, $8, $9, NOW()
		) RETURNING id`,
		articleID, bancoArt, name, amount, line,
		week, year, maxSort+1, nullableStr(comment),
	).Scan(&newID)
	if err != nil {
		return 0, fmt.Errorf("insert order: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit order: %w", err)
	}
	return newID, nil
}

func updatePlannedOrder(ctx context.Context, pool *pgxpool.Pool, orderID int64, amount int, comment string) (line string, year int, week int, err error) {
	err = pool.QueryRow(
		ctx,
		`UPDATE production_orders
		 SET amount = $2,
		     comment = $3,
		     updated_at = NOW()
		 WHERE id = $1
		 RETURNING line, COALESCE(year, EXTRACT(ISOYEAR FROM NOW())::int), COALESCE(week, EXTRACT(WEEK FROM NOW())::int)`,
		orderID, amount, nullableStr(comment),
	).Scan(&line, &year, &week)
	return line, year, week, err
}

func deletePlannedOrder(ctx context.Context, pool *pgxpool.Pool, orderID int64) (line string, year int, week int, err error) {
	var status string
	err = pool.QueryRow(
		ctx,
		`SELECT line, status, COALESCE(year, EXTRACT(ISOYEAR FROM NOW())::int), COALESCE(week, EXTRACT(WEEK FROM NOW())::int)
		 FROM production_orders WHERE id = $1`,
		orderID,
	).Scan(&line, &status, &year, &week)
	if err != nil {
		return "", 0, 0, err
	}
	if status == "Pågående" {
		return line, year, week, errors.New("En pågående order kan inte tas bort.")
	}
	low := strings.ToLower(strings.TrimSpace(status))
	if low == "klar" || low == "utförd" || low == "utford" {
		return line, year, week, errors.New("En slutförd order kan inte tas bort.")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM production_orders WHERE id = $1`, orderID); err != nil {
		return line, year, week, fmt.Errorf("delete order: %w", err)
	}
	return line, year, week, nil
}

// reorderPlannedOrders atomically updates sort_order for all planned orders on (line, year, week),
// keeping active ('Pågående') orders strictly locked at the top of the sequence.
func reorderPlannedOrders(ctx context.Context, pool *pgxpool.Pool, line string, year, week int, orderedIDs []int64) error {
	if !production.IsValidLine(line) {
		return errors.New("ogiltig linje")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin reorder tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock active orders at sort_order 1..k
	activeRows, err := tx.Query(
		ctx,
		`SELECT id FROM production_orders
		 WHERE line = $1 AND status = 'Pågående'
		 ORDER BY sort_order ASC, id ASC`,
		line,
	)
	if err != nil {
		return err
	}
	var activeIDs []int64
	for activeRows.Next() {
		var id int64
		if err := activeRows.Scan(&id); err != nil {
			activeRows.Close()
			return err
		}
		activeIDs = append(activeIDs, id)
	}
	activeRows.Close()

	seq := 1
	for _, aid := range activeIDs {
		if _, err := tx.Exec(ctx, `UPDATE production_orders SET sort_order = $2, updated_at = NOW() WHERE id = $1`, aid, seq); err != nil {
			return err
		}
		seq++
	}

	// Fetch all currently planned orders on (line, year, week)
	planRows, err := tx.Query(
		ctx,
		`SELECT id FROM production_orders
		 WHERE line = $1 AND year = $2 AND week = $3
		   AND lower(status) NOT IN ('pågående', 'klar', 'utförd', 'utford', 'raderad')
		 ORDER BY sort_order ASC, id ASC`,
		line, year, week,
	)
	if err != nil {
		return err
	}
	validPlanned := map[int64]bool{}
	var existingOrder []int64
	for planRows.Next() {
		var id int64
		if err := planRows.Scan(&id); err != nil {
			planRows.Close()
			return err
		}
		validPlanned[id] = true
		existingOrder = append(existingOrder, id)
	}
	planRows.Close()

	// Build final sequence: requested valid IDs first, then any remaining planned IDs
	seen := map[int64]bool{}
	var finalSeq []int64
	for _, id := range orderedIDs {
		if validPlanned[id] && !seen[id] {
			seen[id] = true
			finalSeq = append(finalSeq, id)
		}
	}
	for _, id := range existingOrder {
		if !seen[id] {
			seen[id] = true
			finalSeq = append(finalSeq, id)
		}
	}

	for _, id := range finalSeq {
		if _, err := tx.Exec(
			ctx,
			`UPDATE production_orders SET sort_order = $2, updated_at = NOW() WHERE id = $1`,
			id, seq,
		); err != nil {
			return fmt.Errorf("update sort_order %d: %w", id, err)
		}
		seq++
	}

	return tx.Commit(ctx)
}
