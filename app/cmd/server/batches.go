package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

type controlInput struct {
	Time         string
	CurAmount    *int
	Taste        string
	Aroma        string
	Appearance   string
	FillLevel    string
	Brix         *float64
	CO2          *float64
	Temperature  *float64
	PH           *float64
	SeamOK       *bool
	OperatorName *string
	Comment      *string
	Signature    *string
	ClientID     *string
	ExtraJSON    []byte
}

func registerBatchRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub, docs *documentRenderer) {
	if docs == nil {
		docs = newDocumentRenderer("")
	}
	// Register shift, stop, deviation, and Tappningsrapport routes under /batches/shifts/...
	registerShiftRoutes(mux, pool, hub, docs)

	// Unified Batchlogg (P01 Operator Workspace + History & Reports)
	mux.HandleFunc("GET /batches", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		if !production.IsValidLine(line) {
			line = "B02"
		}
		tab := strings.TrimSpace(r.URL.Query().Get("tab"))
		if tab != "history" {
			tab = "operator"
		}
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))

		data, err := loadWorkspaceData(r.Context(), pool, line, tab, flash)
		if err != nil {
			log.Printf("load workspace (%s): %v", line, err)
			http.Error(w, "Databasfel vid laddning av Batchlogg", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.BatchesWorkspace(data).Render(r.Context(), w); err != nil {
			log.Printf("render workspace: %v", err)
		}
	})

	// Live HTMX partial for Batchlogg's Batchsekvens (auto-refreshed via SSE when /planning changes)
	mux.HandleFunc("GET /batches/queue", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		if !production.IsValidLine(line) {
			line = "B02"
		}
		data, err := loadWorkspaceData(r.Context(), pool, line, "operator", "")
		if err != nil {
			log.Printf("load batch queue (%s): %v", line, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.BatchSequencePanel(data).Render(r.Context(), w)
	})

	// Start a new batch from the strict sequence queue
	mux.HandleFunc("POST /batches/start", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.TrimSpace(r.PostForm.Get("line"))
		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		msg, err := startBatchFromForm(r.Context(), pool, line, r.PostForm)
		if err != nil {
			log.Printf("start batch on %s: %v", line, err)
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape(msg)), http.StatusSeeOther)
	})

	// Read-only BOM popup for a queued production order
	mux.HandleFunc("GET /orders/{orderId}/bom", func(w http.ResponseWriter, r *http.Request) {
		orderID, err := parsePathInt64(r, "orderId")
		if err != nil {
			http.Error(w, "Ogiltigt order-ID", http.StatusBadRequest)
			return
		}
		modal, err := loadOrderBomModal(r.Context(), pool, orderID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Order hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load order bom %d: %v", orderID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.BomModalFragment(modal).Render(r.Context(), w)
	})

	// Mirrored Batch Page (?view=mobile | ?view=a4 for KVA-03-01)
	mux.HandleFunc("GET /batches/{id}", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}

		viewMode := normalizeViewMode(r.URL.Query().Get("view"))

		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query batch %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av batch", http.StatusInternalServerError)
			return
		}

		newestFirst := viewMode != "a4"
		controls, err := queryBatchControls(r.Context(), pool, batch, newestFirst)
		if err != nil {
			log.Printf("query controls for batch %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av kontroller", http.StatusInternalServerError)
			return
		}

		staffNames, err := queryActiveStaffNames(r.Context(), pool)
		if err != nil {
			log.Printf("query staff names: %v", err)
			staffNames = nil
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.BatchPage(batch, controls, staffNames, viewMode).Render(r.Context(), w); err != nil {
			log.Printf("render batch page %d: %v", batchID, err)
		}
	})

	// Partial refresh for KVA-03-01 header block (SSE sync)
	mux.HandleFunc("GET /batches/{id}/kva-header", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if err != nil {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err := docs.renderKvaHeader(w, kvaDocumentData{Batch: batch}); err != nil {
			log.Printf("render kva header %d: %v", batchID, err)
			http.Error(w, "Kunde inte rendera dokumenthuvud", http.StatusInternalServerError)
		}
	})

	// BOM & Recipe popup for a batch — automatically marks startup_checks.productSheet = "OK"
	mux.HandleFunc("GET /batches/{id}/bom", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load batch bom %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}

		marked := false
		if batch.StartupChecks.ProductSheet != "OK" {
			if _, err := pool.Exec(
				r.Context(),
				`UPDATE batches
				 SET startup_checks = jsonb_set(COALESCE(startup_checks, '{}'::jsonb), '{productSheet}', '"OK"'::jsonb, true),
				     updated_at = NOW()
				 WHERE id = $1`,
				batchID,
			); err != nil {
				log.Printf("mark productSheet OK on batch %d: %v", batchID, err)
			} else {
				marked = true
			}
		} else {
			marked = true
		}

		modal := views.BomModalData{
			Title:              batch.ArticleName,
			Subtitle:           fmt.Sprintf("Batch %s · Linje %s (fryst BOM-snapshot)", batch.BatchNumber, batch.Line),
			BatchID:            batch.ID,
			MarkedProductSheet: marked,
			Bom:                batch.BomSnapshot,
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.BomModalFragment(modal).Render(r.Context(), w)
	})

	// Acknowledge lid-change warning
	mux.HandleFunc("POST /batches/{id}/ack-lid-change", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		var line string
		err = pool.QueryRow(
			r.Context(),
			`UPDATE batches
			 SET extra = COALESCE(extra, '{}'::jsonb) || '{"lidChangeAcknowledged": true}'::jsonb,
			     updated_at = NOW()
			 WHERE id = $1
			 RETURNING COALESCE(line, 'B02')`,
			batchID,
		).Scan(&line)
		if err != nil {
			http.Error(w, "Kunde inte bekräfta lockbyte", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape("Lockbyte bekräftat")), http.StatusSeeOther)
	})

	// On-blur HTMX update for batch metadata & startup checks (KVA-03-01 & Tappningsrapport)
	mux.HandleFunc("POST /batches/{id}/update", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		if err := patchBatchFields(r.Context(), pool, batchID, r.PostForm); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Batch hittades inte", http.StatusNotFound)
				return
			}
			log.Printf("update batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte spara ändring", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Handover vs. Finish batch
	mux.HandleFunc("POST /batches/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line, msg, err := finishOrHandoverBatch(r.Context(), pool, batchID, r.PostForm)
		if err != nil {
			log.Printf("finish batch %d: %v", batchID, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape(msg)), http.StatusSeeOther)
	})

	// Controls list partial (SSE target for both Mobile and KVA-03-01)
	mux.HandleFunc("GET /batches/{id}/controls", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}

		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if err != nil {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}

		viewMode := normalizeViewMode(r.URL.Query().Get("view"))
		newestFirst := viewMode != "a4"

		controls, err := queryBatchControls(r.Context(), pool, batch, newestFirst)
		if err != nil {
			log.Printf("query controls for batch %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av kontroller", http.StatusInternalServerError)
			return
		}

		renderControlsFragment(w, r, docs, batch, viewMode, controls)
	})

	// Create new control (Mobile form)
	mux.HandleFunc("POST /batches/{id}/controls", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}

		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}

		input, err := parseControlForm(r.PostForm)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}

		if err := insertBatchControl(r.Context(), pool, batchID, input); err != nil {
			log.Printf("insert control for batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte spara kontrollen", http.StatusInternalServerError)
			return
		}

		viewMode := normalizeViewMode(r.URL.Query().Get("view"))
		newestFirst := viewMode != "a4"

		controls, err := queryBatchControls(r.Context(), pool, batch, newestFirst)
		if err != nil {
			log.Printf("reload controls for batch %d: %v", batchID, err)
			http.Error(w, "Kontrollen sparades men listan kunde inte laddas om", http.StatusInternalServerError)
			return
		}

		renderControlsFragment(w, r, docs, batch, viewMode, controls)
	})

	// Quick-add blank timestamped control row from KVA-03-01 "+" button
	mux.HandleFunc("POST /batches/{id}/controls/quick-add", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}

		nowHm := swedishNow().Format("15:04")
		extraJSON, _ := json.Marshal(map[string]any{"Time": nowHm})
		in := controlInput{
			Time:         nowHm,
			OperatorName: nullableStr(batch.StartupChecks.OperatorSign),
			ExtraJSON:    extraJSON,
		}
		if err := insertBatchControl(r.Context(), pool, batchID, in); err != nil {
			log.Printf("quick-add control for batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte lägga till kontrollrad", http.StatusInternalServerError)
			return
		}

		controls, err := queryBatchControls(r.Context(), pool, batch, false)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderControlsFragment(w, r, docs, batch, "a4", controls)
	})

	// On-blur HTMX update of an existing control row in KVA-03-01
	mux.HandleFunc("POST /batches/{id}/controls/{controlId}", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		controlID, err := parsePathInt64(r, "controlId")
		if err != nil {
			http.Error(w, "Ogiltigt kontroll-ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		if err := patchControlRow(r.Context(), pool, batchID, controlID, r.PostForm); err != nil {
			log.Printf("patch control %d on batch %d: %v", controlID, batchID, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Delete a control row from KVA-03-01
	mux.HandleFunc("POST /batches/{id}/controls/{controlId}/delete", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		controlID, err := parsePathInt64(r, "controlId")
		if err != nil {
			http.Error(w, "Ogiltigt kontroll-ID", http.StatusBadRequest)
			return
		}
		if _, err := pool.Exec(r.Context(), `DELETE FROM batch_controls WHERE id = $1 AND batch_id = $2`, controlID, batchID); err != nil {
			log.Printf("delete control %d: %v", controlID, err)
			http.Error(w, "Kunde inte ta bort raden", http.StatusInternalServerError)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		controls, err := queryBatchControls(r.Context(), pool, batch, false)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderControlsFragment(w, r, docs, batch, "a4", controls)
	})

	// SSE stream for batch updates
	mux.HandleFunc("GET /batches/{id}/events", makeBatchEventsHandler(hub, 25*time.Second))
}

func loadWorkspaceData(ctx context.Context, pool *pgxpool.Pool, selectedLine, activeTab, flash string) (views.WorkspaceData, error) {
	now := swedishNow()
	year, week := now.ISOWeek()

	staffMap, staffNames, err := queryStaffLookup(ctx, pool)
	if err != nil {
		return views.WorkspaceData{}, err
	}

	lineLabels := map[string]string{"B01": "Aluburk 1", "B02": "Aluburk 2", "P01": "PET 1"}
	var badges []views.LineBadge
	for _, ln := range production.ValidLines {
		var hasShift, hasBatch bool
		_ = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM shifts WHERE line = $1 AND status = 'active')`, ln).Scan(&hasShift)
		_ = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM batches WHERE line = $1 AND status = 'active')`, ln).Scan(&hasBatch)
		badges = append(badges, views.LineBadge{
			Line:           ln,
			Label:          lineLabels[ln],
			HasActiveShift: hasShift,
			HasActiveBatch: hasBatch,
		})
	}

	out := views.WorkspaceData{
		SelectedLine:     selectedLine,
		ActiveTab:        activeTab,
		Lines:            badges,
		DefaultShiftType: production.DefaultShiftType(now),
		TodayDate:        now.Format("2006-01-02"),
		CurrentWeek:      week,
		CurrentYear:      year,
		StaffNames:       staffNames,
		FlashMessage:     flash,
	}

	if activeTab == "history" {
		batches, err := queryBatches(ctx, pool)
		if err != nil {
			return out, err
		}
		shifts, err := queryRecentShifts(ctx, pool, staffMap)
		if err != nil {
			return out, err
		}
		out.RecentBatches = batches
		out.RecentShifts = shifts
		return out, nil
	}

	activeShift, err := queryActiveShiftForLine(ctx, pool, selectedLine, staffMap)
	if err != nil {
		return out, err
	}
	out.ActiveShift = activeShift
	if activeShift == nil {
		// Pre-populate planned crew from Personalplanering for today's date, selected line, and default shift.
		crew, teamName, hasSched, err := queryPlannedCrewForShift(ctx, pool, out.TodayDate, selectedLine, out.DefaultShiftType)
		if err == nil {
			out.PlannedCrew = crew
			out.PlannedTeamName = teamName
			out.PlannedHasSchedule = hasSched
		}
		out.TodayPlannedShifts, _ = queryPlannedShiftsForLineDate(ctx, pool, out.TodayDate, selectedLine)
		return out, nil
	}

	// Load active batch (at most 1 per line)
	var activeBatchID int64
	err = pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active' LIMIT 1`, selectedLine).Scan(&activeBatchID)
	if err == nil {
		b, err := queryBatchDetail(ctx, pool, activeBatchID)
		if err != nil {
			return out, err
		}
		ctrls, err := queryBatchControls(ctx, pool, b, true)
		if err != nil {
			return out, err
		}
		out.ActiveBatch = &b
		out.ActiveControls = ctrls
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	// Load strict sequence queue for selectedLine
	queued, err := queryQueuedOrdersForLine(ctx, pool, selectedLine, year, week, now)
	if err != nil {
		return out, err
	}
	out.QueuedOrders = queued

	// Load recent finished batches on this line (oldest -> newest) for upward history in Batchsekvens
	finished, totalFinished, err := queryRecentFinishedBatchesForLine(ctx, pool, selectedLine, 20)
	if err == nil {
		out.FinishedBatches = finished
		out.TotalFinishedBatches = totalFinished
	}

	// Keep live produced count up to date from controls and evaluate lid-change warning
	if out.ActiveBatch != nil {
		produced := out.ActiveBatch.StartCount
		if p, _ := strconv.Atoi(strings.TrimSpace(out.ActiveBatch.ProducedUnits)); p > produced {
			produced = p
		}
		for _, c := range out.ActiveControls {
			if ca, _ := strconv.Atoi(strings.TrimSpace(c.CurAmount)); ca > produced {
				produced = ca
			}
		}
		if produced > 0 {
			out.ActiveBatch.ProducedUnits = strconv.Itoa(produced)
		}

		var nextOrder *views.OrderRow
		for i := range queued {
			if queued[i].ID != out.ActiveBatch.OrderID {
				nextOrder = &queued[i]
				break
			}
		}
		if nextOrder != nil {
			out.LidReminder = production.EvaluateLidChange(
				out.ActiveBatch.BomSnapshot.LidType,
				nextOrder.LidType,
				nextOrder.BancoArt,
				nextOrder.Name,
				out.ActiveBatch.OrderAmount,
				produced,
				out.ActiveBatch.LidChangeAcknowledged,
			)
		}
	}

	// Shift batches, stops, deviations, line machines
	out.ShiftBatches, _ = queryBatchesForShift(ctx, pool, activeShift.ID)
	out.ShiftStops, _ = queryStopsForShift(ctx, pool, activeShift.ID)
	for i := range out.ShiftStops {
		if out.ShiftStops[i].Active {
			s := out.ShiftStops[i]
			out.ActiveStop = &s
			break
		}
	}
	out.ShiftDeviations, _ = queryDeviationsForShift(ctx, pool, activeShift.ID)
	out.LineMachines, _ = queryLineMachines(ctx, pool, selectedLine)

	return out, nil
}

func startBatchFromForm(ctx context.Context, pool *pgxpool.Pool, line string, values url.Values) (string, error) {
	now := swedishNow()
	todayDate := now.Format("2006-01-02")
	startHm := now.Format("15:04")

	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. Verify active shift exists on line
	var shiftID int64
	var shiftRef, shiftType string
	var shiftDataRaw []byte
	err = tx.QueryRow(
		ctx,
		`SELECT id, COALESCE(shift_ref, ''), COALESCE(shift_team, ''), data
		 FROM shifts WHERE line = $1 AND status = 'active'`,
		line,
	).Scan(&shiftID, &shiftRef, &shiftType, &shiftDataRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("inget aktivt skift på linje %s — starta ett skift först", line)
	}
	if err != nil {
		return "", fmt.Errorf("query active shift: %w", err)
	}

	// 2. Enforce strict single active batch per line
	var existingBatch string
	err = tx.QueryRow(ctx, `SELECT batch_number FROM batches WHERE line = $1 AND status = 'active' LIMIT 1`, line).Scan(&existingBatch)
	if err == nil {
		return "", fmt.Errorf("linje %s har redan en pågående batch (%s)", line, existingBatch)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("check active batch: %w", err)
	}

	// 3. Validate strict order sequence if order_id supplied
	var orderID *int64
	var orderAmount int
	bancoArt := strings.TrimSpace(values.Get("banco_art"))

	if rawOID := strings.TrimSpace(values.Get("order_id")); rawOID != "" {
		oid, err := strconv.ParseInt(rawOID, 10, 64)
		if err != nil || oid <= 0 {
			return "", errors.New("ogiltigt order-ID")
		}
		// Ensure this is the first queued order on the line
		year, week := now.ISOWeek()
		var firstOrderID int64
		err = tx.QueryRow(
			ctx,
			`SELECT id FROM production_orders
			 WHERE line = $1
			   AND lower(status) NOT IN ('klar', 'utförd', 'utford', 'raderad')
			   AND ((year = $2 AND week = $3) OR status = 'Pågående')
			 ORDER BY (status = 'Pågående') DESC, sort_order ASC, id ASC
			 LIMIT 1`,
			line, year, week,
		).Scan(&firstOrderID)
		if err == nil && firstOrderID != oid {
			return "", errors.New("endast nästa order i turordningen kan startas")
		}

		var oBanco string
		err = tx.QueryRow(ctx, `SELECT banco_art, amount FROM production_orders WHERE id = $1`, oid).Scan(&oBanco, &orderAmount)
		if err != nil {
			return "", fmt.Errorf("order %d hittades inte", oid)
		}
		if bancoArt == "" {
			bancoArt = oBanco
		}
		orderID = &oid
	}

	if bancoArt == "" {
		return "", errors.New("artikelnummer saknas")
	}

	// 4. Load article & freeze BOM snapshot
	articleID, snap, err := loadArticleBomSnapshot(ctx, tx, bancoArt, now)
	if err != nil {
		return "", err
	}

	// Optional GTIN check when scanned
	if scanned := strings.TrimSpace(values.Get("gtin")); scanned != "" && snap.GTIN != "" {
		if scanned != snap.GTIN && scanned != "0000" {
			return "", fmt.Errorf("GTIN stämmer inte! Ska vara %s (eller 0000)", snap.GTIN)
		}
	}

	batchNumber := strings.TrimSpace(values.Get("batch_number"))
	if batchNumber == "" {
		batchNumber = production.BuildBatchNumber(firstNonEmpty(snap.BatchPrefix, bancoArt), now)
	}

	bbStr := strings.TrimSpace(values.Get("best_before"))
	if bbStr == "" {
		bbStr = production.CalculateBBF(now, snap.BBDays)
	}

	startCount, _ := strconv.Atoi(strings.TrimSpace(values.Get("start_count")))
	if startCount < 0 {
		startCount = 0
	}
	lidBatchNo := strings.TrimSpace(values.Get("lid_batch_no"))

	// 5. Inherit shift startup checks
	shiftData := map[string]any{}
	if len(shiftDataRaw) > 0 {
		_ = json.Unmarshal(shiftDataRaw, &shiftData)
	}
	shiftCrew := extractShiftCrew(shiftData, nil)
	shiftChecklist := extractShiftChecklist(shiftData)
	startupChecks := production.InheritStartupChecks(shiftChecklist, shiftCrew.P01)

	snapJSON, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	startupJSON, err := json.Marshal(startupChecks)
	if err != nil {
		return "", err
	}
	extraJSON, err := json.Marshal(map[string]any{
		"Date":         todayDate,
		"Shift":        shiftType,
		"Start":        startHm,
		"Line":         line,
		"Banco_Art":    bancoArt,
		"Name":         snap.Name,
		"BB":           bbStr,
		"Start_Count":  startCount,
		"Order_Amount": orderAmount,
		"Lid_Batch_No": lidBatchNo,
		"Pallet_Type":  firstNonEmpty(snap.PalletType, "EUR"),
	})
	if err != nil {
		return "", err
	}

	// 6. Close any open stop on the shift OR auto-log Sortbyte gap from previous batch
	var openStopCount int
	_ = tx.QueryRow(
		ctx,
		`SELECT count(*) FROM stops WHERE shift_id = $1 AND ended_at IS NULL AND COALESCE(extra->>'Stop', '') = ''`,
		shiftID,
	).Scan(&openStopCount)

	var prevStopTime string
	if openStopCount > 0 {
		_, _ = tx.Exec(
			ctx,
			`UPDATE stops
			 SET ended_at = NOW(),
			     duration_min = GREATEST(0, ROUND(EXTRACT(EPOCH FROM (NOW() - started_at)) / 60.0))::int,
			     extra = extra || jsonb_build_object('Stop', $2::text)
			 WHERE shift_id = $1 AND ended_at IS NULL AND COALESCE(extra->>'Stop', '') = ''`,
			shiftID,
			startHm,
		)
	} else {
		_ = tx.QueryRow(
			ctx,
			`SELECT COALESCE(NULLIF(LEFT(extra->>'Stop', 5), ''), to_char(ended_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI'))
			 FROM batches
			 WHERE shift_id = $1 AND status IN ('completed', 'archived')
			 ORDER BY ended_at DESC NULLS LAST, id DESC
			 LIMIT 1`,
			shiftID,
		).Scan(&prevStopTime)
	}

	var newBatchID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO batches (
			batch_number, order_id, article_id, shift_id, line, status,
			started_at, best_before, produced_units,
			article_snapshot, recept_bom_snapshot, startup_checks, extra
		) VALUES (
			$1, $2, $3, $4, $5, 'active',
			NOW(), $6::date, 0,
			$7::jsonb, $7::jsonb, $8::jsonb, $9::jsonb
		) RETURNING id`,
		batchNumber,
		orderID,
		articleID,
		shiftID,
		line,
		bbStr,
		string(snapJSON),
		string(startupJSON),
		string(extraJSON),
	).Scan(&newBatchID)
	if err != nil {
		return "", fmt.Errorf("skapa batch: %w", err)
	}

	if orderID != nil {
		if _, err := tx.Exec(ctx, `UPDATE production_orders SET status = 'Pågående', updated_at = NOW() WHERE id = $1`, *orderID); err != nil {
			return "", fmt.Errorf("uppdatera orderstatus: %w", err)
		}
	}

	// Auto-Sortbyte stop for time gap between consecutive batches on same shift
	autoMsg := fmt.Sprintf("Batch %s startad", batchNumber)
	if prevStopTime != "" {
		if durStr, mins, ok := production.CalcHmDiff(prevStopTime, startHm); ok && mins >= 1 {
			sortExtra, _ := json.Marshal(map[string]any{
				"Type":        "Sortbyte",
				"Start":       prevStopTime,
				"Stop":        startHm,
				"Duration":    durStr,
				"Banco_Art":   bancoArt,
				"Date":        todayDate,
				"auto_logged": true,
			})
			_, err = tx.Exec(
				ctx,
				`INSERT INTO stops (batch_id, shift_id, started_at, ended_at, duration_min, reason, stop_type, extra)
				 VALUES ($1, $2, NOW() - ($3 * interval '1 minute'), NOW(), $3, 'Automatiskt sortbyte mellan batcher', 'Sortbyte', $4::jsonb)`,
				newBatchID,
				shiftID,
				mins,
				string(sortExtra),
			)
			if err == nil {
				autoMsg = fmt.Sprintf("Batch %s startad (Sortbyte %d min loggat)", batchNumber, mins)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit batch start: %w", err)
	}
	return autoMsg, nil
}

func finishOrHandoverBatch(ctx context.Context, pool *pgxpool.Pool, batchID int64, values url.Values) (string, string, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "B02", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var line, shiftType string
	var orderID *int64
	var extraRaw []byte
	err = tx.QueryRow(
		ctx,
		`SELECT COALESCE(line, 'B02'), order_id, COALESCE(extra->>'Shift', ''), COALESCE(extra, '{}'::jsonb)
		 FROM batches WHERE id = $1`,
		batchID,
	).Scan(&line, &orderID, &shiftType, &extraRaw)
	if err != nil {
		return "B02", "", fmt.Errorf("batch hittades inte")
	}

	extra := map[string]any{}
	if len(extraRaw) > 0 {
		_ = json.Unmarshal(extraRaw, &extra)
	}

	handover := strings.EqualFold(strings.TrimSpace(values.Get("handover")), "true")
	startCount := 0
	if sc, err := strconv.Atoi(strField(extra, "Start_Count")); err == nil {
		startCount = sc
	}
	stopCount, err := strconv.Atoi(strings.TrimSpace(values.Get("stop_count")))
	if err != nil || stopCount < startCount {
		return line, "", fmt.Errorf("stoppräkning måste vara >= starträkning (%d)", startCount)
	}
	producedThisBatch := stopCount - startCount

	stopHm := strings.TrimSpace(values.Get("stop_time"))
	if stopHm == "" {
		if handover && shiftType == "FM" {
			stopHm = "14:30"
		} else {
			stopHm = swedishNow().Format("15:04")
		}
	}

	orderFinished := !handover && strings.EqualFold(strings.TrimSpace(values.Get("order_finished")), "true")

	extra["Stop"] = stopHm
	extra["Stop_Count"] = stopCount
	extra["Order_Result"] = producedThisBatch
	extra["Order_Finished"] = orderFinished
	extra["handoverToNextShift"] = handover
	if c := strings.TrimSpace(values.Get("comment")); c != "" {
		extra["Comment"] = c
	}
	if !handover {
		setIntExtra(extra, "Empties_Pallets", values.Get("empties_pallets"))
		setIntExtra(extra, "Empties_Layers", values.Get("empties_layers"))
		setIntExtra(extra, "Product_Pallets", values.Get("product_pallets"))
		setIntExtra(extra, "Product_DFPs", values.Get("product_dfps"))
		if lid := strings.TrimSpace(values.Get("lid_batch_no")); lid != "" {
			extra["Lid_Batch_No"] = lid
		}
		if liq := strings.TrimSpace(values.Get("liquid_amount")); liq != "" {
			extra["Liquid_Amount"] = strings.ReplaceAll(liq, ",", ".")
		}
	}

	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return line, "", err
	}

	if _, err := tx.Exec(
		ctx,
		`UPDATE batches
		 SET status = 'completed',
		     ended_at = NOW(),
		     produced_units = $2,
		     extra = $3::jsonb,
		     updated_at = NOW()
		 WHERE id = $1`,
		batchID,
		producedThisBatch,
		string(extraJSON),
	); err != nil {
		return line, "", fmt.Errorf("avsluta batch: %w", err)
	}

	// Update production_orders cumulative result & status (Pågående on handover, Klar/Pågående on finish)
	if orderID != nil {
		var otherSum int
		_ = tx.QueryRow(
			ctx,
			`SELECT COALESCE(SUM(produced_units), 0)::int FROM batches WHERE order_id = $1 AND id <> $2`,
			*orderID,
			batchID,
		).Scan(&otherSum)
		totalResult := otherSum + producedThisBatch
		nextStatus := "Pågående"
		if orderFinished {
			nextStatus = "Klar"
		}
		if _, err := tx.Exec(
			ctx,
			`UPDATE production_orders SET result = $2, status = $3, updated_at = NOW() WHERE id = $1`,
			*orderID,
			totalResult,
			nextStatus,
		); err != nil {
			return line, "", fmt.Errorf("uppdatera order: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return line, "", err
	}

	if handover {
		return line, "Batch överlämnad till nästa skift (order fortsatt Pågående)", nil
	}
	return line, "Batch slutförd", nil
}

func patchBatchFields(ctx context.Context, pool *pgxpool.Pool, batchID int64, values url.Values) error {
	var extraRaw, scRaw []byte
	var bestBefore *time.Time
	var produced int
	err := pool.QueryRow(
		ctx,
		`SELECT COALESCE(extra, '{}'::jsonb), COALESCE(startup_checks, '{}'::jsonb), best_before, produced_units
		 FROM batches WHERE id = $1`,
		batchID,
	).Scan(&extraRaw, &scRaw, &bestBefore, &produced)
	if err != nil {
		return err
	}

	extra := map[string]any{}
	if len(extraRaw) > 0 {
		_ = json.Unmarshal(extraRaw, &extra)
	}
	sc := production.StartupChecks{}
	if len(scRaw) > 0 {
		_ = json.Unmarshal(scRaw, &sc)
	}

	if values.Has("date") {
		extra["Date"] = strings.TrimSpace(values.Get("date"))
	}
	if values.Has("start_time") {
		extra["Start"] = strings.TrimSpace(values.Get("start_time"))
	}
	if values.Has("stop_time") {
		extra["Stop"] = strings.TrimSpace(values.Get("stop_time"))
	}
	if values.Has("best_before") {
		rawBB := strings.TrimSpace(values.Get("best_before"))
		extra["BB"] = rawBB
		if rawBB == "" {
			bestBefore = nil
		} else if parsed, err := time.Parse("2006-01-02", rawBB); err == nil {
			bestBefore = &parsed
		}
	}
	if values.Has("lid_batch_no") {
		extra["Lid_Batch_No"] = strings.TrimSpace(values.Get("lid_batch_no"))
	}
	if values.Has("start_count") {
		setIntExtra(extra, "Start_Count", values.Get("start_count"))
	}
	if values.Has("stop_count") {
		setIntExtra(extra, "Stop_Count", values.Get("stop_count"))
		if stopV, err := strconv.Atoi(strings.TrimSpace(values.Get("stop_count"))); err == nil {
			startV, _ := strconv.Atoi(strField(extra, "Start_Count"))
			if stopV >= startV {
				produced = stopV - startV
			}
		}
	}
	if values.Has("empties_pallets") {
		setIntExtra(extra, "Empties_Pallets", values.Get("empties_pallets"))
	}
	if values.Has("empties_layers") {
		setIntExtra(extra, "Empties_Layers", values.Get("empties_layers"))
	}
	if values.Has("product_pallets") {
		setIntExtra(extra, "Product_Pallets", values.Get("product_pallets"))
	}
	if values.Has("product_dfps") {
		setIntExtra(extra, "Product_DFPs", values.Get("product_dfps"))
	}
	if values.Has("pallet_type") {
		extra["Pallet_Type"] = strings.TrimSpace(values.Get("pallet_type"))
	}
	if values.Has("liquid_amount") {
		extra["Liquid_Amount"] = strings.ReplaceAll(strings.TrimSpace(values.Get("liquid_amount")), ",", ".")
	}

	// Startup checks fields
	if values.Has("sc_cip_control") {
		sc.CIPControl = normalizeOkValue(values.Get("sc_cip_control"))
	}
	if values.Has("sc_product_sheet") {
		sc.ProductSheet = normalizeOkValue(values.Get("sc_product_sheet"))
	}
	if values.Has("sc_foaming") {
		sc.Foaming = normalizeOkValue(values.Get("sc_foaming"))
	}
	if values.Has("sc_fill_level") {
		sc.FillLevelCheck = normalizeOkValue(values.Get("sc_fill_level"))
	}
	if values.Has("sc_date_check") {
		sc.DateCheck = normalizeOkValue(values.Get("sc_date_check"))
	}
	if values.Has("sc_rinse_water") {
		sc.RinseWater = normalizeOkValue(values.Get("sc_rinse_water"))
	}
	if values.Has("sc_operator_sign") {
		sc.OperatorSign = strings.TrimSpace(values.Get("sc_operator_sign"))
	}
	if values.Has("sc_verified_by") {
		sc.VerifiedBy = strings.TrimSpace(values.Get("sc_verified_by"))
	}

	newExtra, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	newSC, err := json.Marshal(sc)
	if err != nil {
		return err
	}

	_, err = pool.Exec(
		ctx,
		`UPDATE batches
		 SET best_before = $2,
		     produced_units = $3,
		     extra = $4::jsonb,
		     startup_checks = $5::jsonb,
		     updated_at = NOW()
		 WHERE id = $1`,
		batchID,
		bestBefore,
		produced,
		string(newExtra),
		string(newSC),
	)
	return err
}

func patchControlRow(ctx context.Context, pool *pgxpool.Pool, batchID, controlID int64, values url.Values) error {
	var brix, co2, temp *float64
	var opName *string
	var extraRaw []byte
	err := pool.QueryRow(
		ctx,
		`SELECT brix, co2, temperature, operator_name, COALESCE(extra, '{}'::jsonb)
		 FROM batch_controls WHERE id = $1 AND batch_id = $2`,
		controlID,
		batchID,
	).Scan(&brix, &co2, &temp, &opName, &extraRaw)
	if err != nil {
		return errors.New("kontrollrad hittades inte")
	}

	extra := map[string]any{}
	if len(extraRaw) > 0 {
		_ = json.Unmarshal(extraRaw, &extra)
	}

	if values.Has("time") {
		extra["Time"] = strings.TrimSpace(values.Get("time"))
	}
	if values.Has("cur_amount") {
		setIntExtra(extra, "Cur_Amount", values.Get("cur_amount"))
	}
	if values.Has("taste") {
		extra["Taste"] = normalizeOkValue(values.Get("taste"))
	}
	if values.Has("aroma") {
		extra["Aroma"] = normalizeOkValue(values.Get("aroma"))
	}
	if values.Has("appearance") {
		extra["Appearence"] = normalizeOkValue(values.Get("appearance"))
	}
	if values.Has("fill_level") {
		extra["Fill_Level"] = normalizeOkValue(values.Get("fill_level"))
	}
	if values.Has("brix") {
		v, err := parseOptionalFloat(values.Get("brix"), "Brix")
		if err != nil {
			return err
		}
		brix = v
	}
	if values.Has("co2") {
		v, err := parseOptionalFloat(values.Get("co2"), "CO2")
		if err != nil {
			return err
		}
		co2 = v
	}
	if values.Has("temperature") {
		v, err := parseOptionalFloat(values.Get("temperature"), "Pastör temp")
		if err != nil {
			return err
		}
		temp = v
	}
	if values.Has("ph") {
		v, err := parseOptionalFloat(values.Get("ph"), "pH")
		if err != nil {
			return err
		}
		if v == nil {
			delete(extra, "pH")
		} else {
			extra["pH"] = *v
		}
	}
	if values.Has("operator_name") {
		opName = nullableStr(values.Get("operator_name"))
	}

	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return err
	}

	_, err = pool.Exec(
		ctx,
		`UPDATE batch_controls
		 SET brix = $3,
		     co2 = $4,
		     temperature = $5,
		     operator_name = $6,
		     extra = $7::jsonb,
		     updated_at = NOW()
		 WHERE id = $1 AND batch_id = $2`,
		controlID,
		batchID,
		brix,
		co2,
		temp,
		opName,
		string(extraJSON),
	)
	return err
}

func makeBatchEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "SSE stöds inte av servern", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsubscribe := hub.Subscribe(batchID)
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
				if _, err := fmt.Fprint(w, "event: batch-updated\ndata: refresh\n\n"); err != nil {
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

func renderControlsFragment(w http.ResponseWriter, r *http.Request, docs *documentRenderer, batch views.BatchDetail, viewMode string, controls []views.ControlRow) {
	if viewMode == "a4" {
		if err := docs.renderKvaControls(w, kvaDocumentData{Batch: batch, Controls: controls}); err != nil {
			log.Printf("render controls (a4): %v", err)
			http.Error(w, "Kunde inte rendera kontrollrader", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.MobileControlCards(controls).Render(r.Context(), w); err != nil {
		log.Printf("render controls (%s): %v", viewMode, err)
	}
}

func parseBatchIDPath(r *http.Request) (int64, error) {
	return parsePathInt64(r, "id")
}

func normalizeViewMode(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "a4" || s == "kva" {
		return "a4"
	}
	return "mobile"
}

func parseControlForm(values url.Values) (controlInput, error) {
	return parseControlFormAt(values, swedishNow())
}

func parseControlFormAt(values url.Values, now time.Time) (controlInput, error) {
	var in controlInput
	var err error

	in.Time = strings.TrimSpace(values.Get("time"))
	if in.Time == "" {
		in.Time = now.Format("15:04")
	}
	if rawAmt := strings.TrimSpace(values.Get("cur_amount")); rawAmt != "" {
		v, err := strconv.Atoi(rawAmt)
		if err != nil || v < 0 {
			return in, fmt.Errorf("Ogiltigt antal burkar: %q", rawAmt)
		}
		in.CurAmount = &v
	}

	in.Taste = normalizeOkValue(values.Get("taste"))
	in.Aroma = normalizeOkValue(values.Get("aroma"))
	in.Appearance = normalizeOkValue(values.Get("appearance"))
	in.FillLevel = normalizeOkValue(values.Get("fill_level"))

	if in.Brix, err = parseOptionalFloat(values.Get("brix"), "Brix"); err != nil {
		return in, err
	}
	if in.CO2, err = parseOptionalFloat(values.Get("co2"), "CO2"); err != nil {
		return in, err
	}
	if in.Temperature, err = parseOptionalFloat(values.Get("temperature"), "Temperatur"); err != nil {
		return in, err
	}
	if in.PH, err = parseOptionalFloat(values.Get("ph"), "pH"); err != nil {
		return in, err
	}
	if in.PH != nil && (*in.PH < production.PHMin || *in.PH > production.PHMax) {
		return in, errors.New("pH måste ligga mellan 0.0 och 13.0.")
	}

	if in.SeamOK, err = parseOptionalBool(values.Get("seam_ok")); err != nil {
		return in, err
	}

	if op := strings.TrimSpace(values.Get("operator_name")); op != "" {
		in.OperatorName = &op
	}
	if comment := strings.TrimSpace(values.Get("comment")); comment != "" {
		in.Comment = &comment
	}
	if cid := strings.TrimSpace(values.Get("client_id")); cid != "" && len(cid) <= 128 {
		in.ClientID = &cid
	}
	if sig := strings.TrimSpace(values.Get("signature")); sig != "" {
		if !strings.HasPrefix(sig, "data:image/svg+xml;") {
			return in, errors.New("Ogiltigt signaturformat.")
		}
		if len(sig) > 256*1024 {
			return in, errors.New("Signaturen är för stor.")
		}
		in.Signature = &sig
	}

	if in.Brix == nil && in.CO2 == nil && in.Temperature == nil && in.PH == nil &&
		in.SeamOK == nil && in.Comment == nil && in.Signature == nil &&
		in.CurAmount == nil && in.Taste == "" && in.Aroma == "" && in.Appearance == "" && in.FillLevel == "" {
		return in, errors.New("Ange minst ett mätvärde, sensorik, falskontroll, signatur eller kommentar.")
	}

	extra := map[string]any{}
	if in.Time != "" {
		extra["Time"] = in.Time
	}
	if in.CurAmount != nil {
		extra["Cur_Amount"] = *in.CurAmount
	}
	if in.Taste != "" {
		extra["Taste"] = in.Taste
	}
	if in.Aroma != "" {
		extra["Aroma"] = in.Aroma
	}
	if in.Appearance != "" {
		extra["Appearence"] = in.Appearance
	}
	if in.FillLevel != "" {
		extra["Fill_Level"] = in.FillLevel
	}
	if in.PH != nil {
		extra["pH"] = *in.PH
	}
	if in.Signature != nil {
		extra["signature"] = *in.Signature
	}
	in.ExtraJSON, err = json.Marshal(extra)
	if err != nil {
		return in, fmt.Errorf("encode extra json: %w", err)
	}

	return in, nil
}

func parseOptionalFloat(raw, label string) (*float64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	s = strings.ReplaceAll(s, ",", ".")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, fmt.Errorf("Ogiltigt talvärde för %s: %q", label, raw)
	}
	return &v, nil
}

func parseOptionalBool(raw string) (*bool, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "":
		return nil, nil
	case "true", "ok", "1", "ja":
		v := true
		return &v, nil
	case "false", "ej_ok", "0", "nej":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("Ogiltigt värde för falskontroll: %q", raw)
	}
}

func setIntExtra(extra map[string]any, key, raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		delete(extra, key)
		return
	}
	if n, err := strconv.Atoi(s); err == nil {
		extra[key] = n
	}
}

type dbQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func loadArticleBomSnapshot(ctx context.Context, q dbQuerier, bancoArt string, now time.Time) (int64, production.BomSnapshot, error) {
	var id int64
	var snap production.BomSnapshot
	var lineSettingsRaw, qualitySpecsRaw []byte
	var compatLines []string
	err := q.QueryRow(
		ctx,
		`SELECT
			id,
			banco_art,
			COALESCE(customer_art, ''),
			name,
			COALESCE(name_print, ''),
			COALESCE(batch_prefix, ''),
			COALESCE(brand, ''),
			COALESCE(product_type, ''),
			COALESCE(compatible_lines, '{}'::text[]),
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
			COALESCE(brix_nominal::text, ''),
			COALESCE(co2_nominal::text, ''),
			COALESCE(pasteur_temp, ''),
			COALESCE(line_settings, '{}'::jsonb),
			COALESCE(quality_specs, '{}'::jsonb),
			COALESCE(recipe_file, ''),
			COALESCE(logotype_image, ''),
			has_can_label,
			COALESCE(can_label_name, ''),
			COALESCE(notes, '')
		 FROM articles WHERE banco_art = $1`,
		bancoArt,
	).Scan(
		&id,
		&snap.BancoArt,
		&snap.CustomerArt,
		&snap.Name,
		&snap.NamePrint,
		&snap.BatchPrefix,
		&snap.Brand,
		&snap.ProductType,
		&compatLines,
		&snap.GTIN,
		&snap.GTINDfp,
		&snap.GTINPallet,
		&snap.BBDays,
		&snap.ProductSizeML,
		&snap.CanType,
		&snap.LidType,
		&snap.DFPTray,
		&snap.DFPSize,
		&snap.DFPsPerPallet,
		&snap.PalletType,
		&snap.BrixNominal,
		&snap.CO2Nominal,
		&snap.PasteurTemp,
		&lineSettingsRaw,
		&qualitySpecsRaw,
		&snap.RecipeFile,
		&snap.LogotypeImage,
		&snap.HasCanLabel,
		&snap.CanLabelName,
		&snap.Notes,
	)
	if err != nil {
		return 0, snap, fmt.Errorf("artikel %s hittades inte", bancoArt)
	}
	snap.CompatibleLines = production.EffectiveCompatibleLines(snap.ProductType, compatLines)
	if len(lineSettingsRaw) > 0 {
		_ = json.Unmarshal(lineSettingsRaw, &snap.LineSettings)
	}
	if len(qualitySpecsRaw) > 0 {
		_ = json.Unmarshal(qualitySpecsRaw, &snap.QualitySpecs)
	}

	// Freeze recipe/BOM component rows into the snapshot
	if itemRows, qErr := q.Query(
		ctx,
		`SELECT id, item_type, code, name, quantity, unit, notes, sort_order
		 FROM article_bom_items
		 WHERE article_id = $1
		 ORDER BY sort_order ASC, id ASC`,
		id,
	); qErr == nil {
		defer itemRows.Close()
		for itemRows.Next() {
			var it production.BomItem
			if scanErr := itemRows.Scan(&it.ID, &it.ItemType, &it.Code, &it.Name, &it.Quantity, &it.Unit, &it.Notes, &it.SortOrder); scanErr == nil {
				snap.RecipeItems = append(snap.RecipeItems, it)
			}
		}
	}

	snap.SnapshotTaken = now.Format("2006-01-02 15:04:05")
	return id, snap, nil
}

func loadOrderBomModal(ctx context.Context, pool *pgxpool.Pool, orderID int64) (views.BomModalData, error) {
	var bancoArt, name, comment string
	err := pool.QueryRow(
		ctx,
		`SELECT banco_art, name, COALESCE(comment, '') FROM production_orders WHERE id = $1`,
		orderID,
	).Scan(&bancoArt, &name, &comment)
	if err != nil {
		return views.BomModalData{}, err
	}
	_, snap, err := loadArticleBomSnapshot(ctx, pool, bancoArt, swedishNow())
	if err != nil {
		snap = production.BomSnapshot{BancoArt: bancoArt, Name: name}
	}
	return views.BomModalData{
		Title:          firstNonEmpty(snap.Name, name),
		Subtitle:       fmt.Sprintf("Planerad order #%d", orderID),
		PlannerComment: comment,
		Bom:            snap,
	}, nil
}

func queryQueuedOrdersForLine(ctx context.Context, pool *pgxpool.Pool, line string, year, week int, now time.Time) ([]views.OrderRow, error) {
	const sql = `
		SELECT
			po.id,
			COALESCE(po.article_id, 0),
			po.banco_art,
			po.name,
			COALESCE(a.brand, ''),
			po.amount,
			po.result,
			po.line,
			po.status,
			COALESCE(po.week, 0),
			COALESCE(po.year, 0),
			po.sort_order,
			COALESCE(po.comment, ''),
			COALESCE(a.lid_type, ''),
			COALESCE(a.can_type, ''),
			COALESCE(a.gtin, ''),
			COALESCE(a.bb_days, 546),
			COALESCE(NULLIF(a.batch_prefix, ''), po.banco_art)
		FROM production_orders po
		LEFT JOIN articles a ON a.banco_art = po.banco_art
		WHERE po.line = $1
		  AND lower(po.status) NOT IN ('klar', 'utförd', 'utford', 'raderad')
		  AND ((po.year = $2 AND po.week = $3) OR po.status = 'Pågående')
		ORDER BY (po.status = 'Pågående') DESC, po.sort_order ASC, po.id ASC
		LIMIT 30
	`
	rows, err := pool.Query(ctx, sql, line, year, week)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.OrderRow
	for rows.Next() {
		var o views.OrderRow
		var batchPrefix string
		if err := rows.Scan(
			&o.ID, &o.ArticleID, &o.BancoArt, &o.Name, &o.Brand,
			&o.Amount, &o.Result, &o.Line, &o.Status,
			&o.Week, &o.Year, &o.SortOrder, &o.Comment,
			&o.LidType, &o.CanType, &o.GTIN, &o.BBDays,
			&batchPrefix,
		); err != nil {
			return nil, err
		}
		o.SuggestedBB = production.CalculateBBF(now, o.BBDays)
		o.SuggestedCode = production.BuildBatchNumber(firstNonEmpty(batchPrefix, o.BancoArt), now)
		o.StartCount = o.Result
		list = append(list, o)
	}
	return list, rows.Err()
}

func queryRecentFinishedBatchesForLine(ctx context.Context, pool *pgxpool.Pool, line string, limit int) ([]views.FinishedBatchItem, int, error) {
	if limit <= 0 {
		limit = 20
	}
	var total int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM batches WHERE line = $1 AND status <> 'active'`, line).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count finished batches: %w", err)
	}
	if total == 0 {
		return nil, 0, nil
	}

	const sql = `
		SELECT
			b.id,
			b.batch_number,
			COALESCE(a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(a.name, b.extra->>'Name', ''),
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
			COALESCE(NULLIF(LEFT(b.extra->>'Start', 5), ''), to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')),
			COALESCE(NULLIF(LEFT(b.extra->>'Stop', 5), ''), COALESCE(to_char(b.ended_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI'), '')),
			COALESCE(NULLIF(b.produced_units, 0)::text, b.extra->>'Product_Count', ''),
			COALESCE(po.amount, COALESCE(NULLIF(b.extra->>'Order_Amount', '')::int, 0))
		FROM batches b
		LEFT JOIN articles a ON a.id = b.article_id
		LEFT JOIN production_orders po ON po.id = b.order_id
		WHERE b.line = $1
		  AND b.status <> 'active'
		ORDER BY COALESCE(b.ended_at, b.started_at) DESC, b.id DESC
		LIMIT $2
	`
	rows, err := pool.Query(ctx, sql, line, limit)
	if err != nil {
		return nil, total, fmt.Errorf("query recent finished batches: %w", err)
	}
	defer rows.Close()

	var list []views.FinishedBatchItem
	for rows.Next() {
		var item views.FinishedBatchItem
		if err := rows.Scan(
			&item.ID, &item.BatchNumber, &item.BancoArt, &item.ArticleName,
			&item.BatchDate, &item.StartTime, &item.StopTime,
			&item.ProducedUnits, &item.OrderAmount,
		); err != nil {
			return nil, total, fmt.Errorf("scan finished batch: %w", err)
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, total, err
	}

	// Reverse into chronological order (oldest -> newest) so the latest finished sits directly above the active batch.
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list, total, nil
}

func queryBatches(ctx context.Context, pool *pgxpool.Pool) ([]views.BatchSummary, error) {
	const sql = `
		SELECT
			b.id,
			COALESCE(b.shift_id, 0),
			b.batch_number,
			COALESCE(a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(a.name, b.extra->>'Name', ''),
			COALESCE(a.brand, ''),
			COALESCE(b.line, b.extra->>'Line', ''),
			b.status,
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
			COALESCE(b.extra->>'Shift', ''),
			COALESCE(NULLIF(b.recept_bom_snapshot->>'brix_nominal', ''), a.brix_nominal::text, ''),
			COALESCE(NULLIF(b.recept_bom_snapshot->>'co2_nominal', ''), a.co2_nominal::text, ''),
			COUNT(c.id)::int
		FROM batches b
		LEFT JOIN articles a ON a.id = b.article_id
		LEFT JOIN batch_controls c ON c.batch_id = b.id
		GROUP BY b.id, a.id
		ORDER BY (b.status = 'active') DESC, b.started_at DESC, COALESCE(b.extra->>'Date', '') DESC, b.id DESC
		LIMIT 50
	`

	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("query batches: %w", err)
	}
	defer rows.Close()

	var list []views.BatchSummary
	for rows.Next() {
		var b views.BatchSummary
		if err := rows.Scan(
			&b.ID, &b.ShiftID, &b.BatchNumber, &b.BancoArt, &b.ArticleName,
			&b.Brand, &b.Line, &b.Status, &b.BatchDate, &b.Shift,
			&b.BrixNominal, &b.CO2Nominal, &b.ControlCount,
		); err != nil {
			return nil, fmt.Errorf("scan batch summary: %w", err)
		}
		list = append(list, b)
	}
	return list, rows.Err()
}

func queryBatchesForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64) ([]views.BatchDetail, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id FROM batches WHERE shift_id = $1 ORDER BY started_at ASC, id ASC`,
		shiftID,
	)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()

	var list []views.BatchDetail
	for _, id := range ids {
		b, err := queryBatchDetail(ctx, pool, id)
		if err != nil {
			continue
		}
		list = append(list, b)
	}
	return list, nil
}

func queryBatchDetail(ctx context.Context, pool *pgxpool.Pool, batchID int64) (views.BatchDetail, error) {
	const sql = `
		SELECT
			b.id,
			COALESCE(b.shift_id, 0),
			COALESCE(s.shift_ref, b.extra->>'Shift_Ref', ''),
			COALESCE(b.order_id, 0),
			b.batch_number,
			COALESCE(a.banco_art, b.extra->>'Banco_Art', ''),
			COALESCE(a.name, b.extra->>'Name', ''),
			COALESCE(a.brand, ''),
			COALESCE(a.gtin, b.extra->>'GTIN', ''),
			COALESCE(b.line, b.extra->>'Line', ''),
			b.status,
			COALESCE(b.extra->>'Date', to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')),
			COALESCE(NULLIF(b.extra->>'Shift', ''), s.shift_team, po.shift, ''),
			COALESCE(NULLIF(LEFT(b.extra->>'Start', 5), ''), to_char(b.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')),
			COALESCE(NULLIF(LEFT(b.extra->>'Stop', 5), ''), COALESCE(to_char(b.ended_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI'), '')),
			(EXTRACT(EPOCH FROM b.started_at) * 1000)::bigint,
			COALESCE((SELECT (EXTRACT(EPOCH FROM MAX(logged_at)) * 1000)::bigint FROM batch_controls WHERE batch_id = b.id), 0),
			COALESCE(b.best_before::text, b.extra->>'BB', ''),
			COALESCE(po.amount, COALESCE(NULLIF(b.extra->>'Order_Amount', '')::int, 0)),
			COALESCE(NULLIF(b.extra->>'Start_Count', '')::int, 0),
			COALESCE(b.extra->>'Stop_Count', ''),
			COALESCE(NULLIF(b.produced_units, 0)::text, b.extra->>'Product_Count', ''),
			COALESCE(NULLIF(b.extra->>'Pallet_Type', ''), a.pallet_type, 'EUR'),
			COALESCE(b.extra->>'Lid_Batch_No', ''),
			COALESCE(b.extra->>'Comment', ''),
			COALESCE(b.extra->>'Empties_Pallets', ''),
			COALESCE(b.extra->>'Empties_Layers', ''),
			COALESCE(b.extra->>'Product_Pallets', ''),
			COALESCE(b.extra->>'Product_DFPs', ''),
			COALESCE(b.extra->>'Liquid_Amount', ''),
			COALESCE((b.extra->>'lidChangeAcknowledged')::boolean, FALSE),
			COALESCE(a.brix_nominal::text, ''),
			COALESCE(a.co2_nominal::text, ''),
			COALESCE(a.pasteur_temp, ''),
			COALESCE(a.can_type, ''),
			COALESCE(a.lid_type, ''),
			COALESCE(a.dfp_tray, ''),
			COALESCE(a.dfp_size, 0),
			COALESCE(a.dfps_per_pallet, 0),
			COALESCE(a.bb_days, 546),
			COALESCE(a.recipe_file, ''),
			COALESCE(a.line_settings, '{}'::jsonb),
			COALESCE(a.quality_specs, '{}'::jsonb),
			COALESCE(b.recept_bom_snapshot, '{}'::jsonb),
			COALESCE(b.startup_checks, '{}'::jsonb),
			COALESCE(s.data, '{}'::jsonb),
			COALESCE((
				SELECT CONCAT_WS(', ', NULLIF(extra->>'Taste', ''), NULLIF(extra->>'Aroma', ''), NULLIF(extra->>'Appearence', ''))
				FROM batch_controls
				WHERE batch_id = b.id
				ORDER BY logged_at ASC, id ASC
				LIMIT 1
			), '')
		FROM batches b
		LEFT JOIN articles a ON a.id = b.article_id
		LEFT JOIN production_orders po ON po.id = b.order_id
		LEFT JOIN shifts s ON s.id = b.shift_id
		WHERE b.id = $1
	`

	var b views.BatchDetail
	var artBrix, artCO2, artPasteur, artCan, artLid, artTray, artRecipe string
	var artDfpSize, artDfpsPerPal, artBBDays int
	var artLineSettingsRaw, artQualitySpecsRaw, bomRaw, scRaw, shiftDataRaw []byte

	err := pool.QueryRow(ctx, sql, batchID).Scan(
		&b.ID, &b.ShiftID, &b.ShiftRef, &b.OrderID, &b.BatchNumber,
		&b.BancoArt, &b.ArticleName, &b.Brand, &b.GTIN, &b.Line,
		&b.Status, &b.BatchDate, &b.Shift, &b.StartTime, &b.StopTime,
		&b.StartedAtMs, &b.LastControlMs, &b.BestBefore, &b.OrderAmount,
		&b.StartCount, &b.StopCount, &b.ProducedUnits, &b.PalletType,
		&b.LidBatchNo, &b.Comment, &b.EmptiesPallets, &b.EmptiesLayers,
		&b.ProductPallets, &b.ProductDfps, &b.LiquidAmount, &b.LidChangeAcknowledged,
		&artBrix, &artCO2, &artPasteur, &artCan, &artLid, &artTray,
		&artDfpSize, &artDfpsPerPal, &artBBDays, &artRecipe, &artLineSettingsRaw, &artQualitySpecsRaw,
		&bomRaw, &scRaw, &shiftDataRaw, &b.FirstQualitySummary,
	)
	if err != nil {
		return b, err
	}

	// Prefer frozen recept_bom_snapshot; backfill from live article ONLY for pre-Phase-1 migrated rows without a snapshot.
	var snap production.BomSnapshot
	hasFrozen := false
	if len(bomRaw) > 2 {
		if json.Unmarshal(bomRaw, &snap) == nil && snap.BancoArt != "" {
			hasFrozen = true
		}
	}
	if !hasFrozen {
		snap.BancoArt = b.BancoArt
		snap.Name = b.ArticleName
		snap.Brand = b.Brand
		snap.GTIN = b.GTIN
		snap.BrixNominal = artBrix
		snap.CO2Nominal = artCO2
		snap.PasteurTemp = artPasteur
		snap.CanType = artCan
		snap.LidType = artLid
		snap.DFPTray = artTray
		snap.DFPSize = artDfpSize
		snap.DFPsPerPallet = artDfpsPerPal
		snap.PalletType = b.PalletType
		snap.BBDays = artBBDays
		snap.RecipeFile = artRecipe
		if len(artLineSettingsRaw) > 0 {
			_ = json.Unmarshal(artLineSettingsRaw, &snap.LineSettings)
		}
		if len(artQualitySpecsRaw) > 0 {
			_ = json.Unmarshal(artQualitySpecsRaw, &snap.QualitySpecs)
		}
	} else {
		// Ensure historical batch metadata reflects the frozen snapshot rather than later live article edits.
		b.BancoArt = firstNonEmpty(snap.BancoArt, b.BancoArt)
		b.ArticleName = firstNonEmpty(snap.Name, b.ArticleName)
		b.Brand = firstNonEmpty(snap.Brand, b.Brand)
		b.GTIN = firstNonEmpty(snap.GTIN, b.GTIN)
	}
	b.BomSnapshot = snap
	if hasFrozen {
		b.BrixNominal = snap.BrixNominal
		b.CO2Nominal = snap.CO2Nominal
		b.PasteurTemp = snap.PasteurTemp
	} else {
		b.BrixNominal = firstNonEmpty(snap.BrixNominal, artBrix)
		b.CO2Nominal = firstNonEmpty(snap.CO2Nominal, artCO2)
		b.PasteurTemp = firstNonEmpty(snap.PasteurTemp, artPasteur)
	}

	tol := production.EvaluateControlTolerances(snap, nil, nil, nil, nil)
	b.BrixSpec = tol.BrixSpec
	b.CO2Spec = tol.CO2Spec
	b.PasteurSpec = tol.PasteurSpec
	b.PHSpec = tol.PHSpec
	b.FillHeightSpec = tol.FillHeightSpec

	// Startup checks: decode batch checks and inherit any missing shift startup checks automatically.
	if len(scRaw) > 2 {
		_ = json.Unmarshal(scRaw, &b.StartupChecks)
	}
	if len(shiftDataRaw) > 2 {
		shiftMap := map[string]any{}
		if json.Unmarshal(shiftDataRaw, &shiftMap) == nil {
			sChk := extractShiftChecklist(shiftMap)
			if b.StartupChecks.CIPControl == "" {
				b.StartupChecks.CIPControl = sChk.CIPCheck
			}
			if b.StartupChecks.Foaming == "" {
				b.StartupChecks.Foaming = sChk.DesFiller
			}
			if b.StartupChecks.FillLevelCheck == "" {
				b.StartupChecks.FillLevelCheck = sChk.FillLevel
			}
			if b.StartupChecks.DateCheck == "" {
				b.StartupChecks.DateCheck = sChk.DateMarker
			}
			if b.StartupChecks.RinseWater == "" {
				b.StartupChecks.RinseWater = sChk.RinserType
			}
		}
	}

	return b, nil
}

func queryBatchControls(ctx context.Context, pool *pgxpool.Pool, batch views.BatchDetail, newestFirst bool) ([]views.ControlRow, error) {
	orderClause := "ORDER BY c.logged_at ASC, c.id ASC"
	if newestFirst {
		orderClause = "ORDER BY c.logged_at DESC, c.id DESC"
	}

	sql := `
		SELECT
			c.id,
			to_char(c.logged_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD HH24:MI'),
			COALESCE(
				NULLIF(LEFT(c.extra->>'Time', 5), ''),
				to_char(c.logged_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')
			),
			COALESCE(c.extra->>'Cur_Amount', ''),
			COALESCE(c.extra->>'Taste', ''),
			COALESCE(c.extra->>'Aroma', ''),
			COALESCE(c.extra->>'Appearence', ''),
			COALESCE(c.extra->>'Fill_Level', ''),
			COALESCE(NULLIF(c.operator_name, ''), s.name, ''),
			COALESCE(c.brix::text, ''),
			COALESCE(c.co2::text, ''),
			COALESCE(c.temperature::text, c.extra->>'Pasteur_Reading', ''),
			COALESCE(c.extra->>'pH', ''),
			CASE
				WHEN c.seam_ok IS TRUE THEN 'OK'
				WHEN c.seam_ok IS FALSE THEN 'Ej OK'
				ELSE ''
			END,
			COALESCE(c.comment, ''),
			COALESCE(c.extra->>'signature', '')
		FROM batch_controls c
		LEFT JOIN staff s ON s.id = c.operator_id
		WHERE c.batch_id = $1
		` + orderClause

	rows, err := pool.Query(ctx, sql, batch.ID)
	if err != nil {
		return nil, fmt.Errorf("query batch controls: %w", err)
	}
	defer rows.Close()

	var controls []views.ControlRow
	for rows.Next() {
		var c views.ControlRow
		if err := rows.Scan(
			&c.ID, &c.LoggedAt, &c.TimeLabel, &c.CurAmount,
			&c.Taste, &c.Aroma, &c.Appearance, &c.FillLevel,
			&c.OperatorName, &c.Brix, &c.CO2, &c.Temperature,
			&c.PH, &c.SeamOK, &c.Comment, &c.Signature,
		); err != nil {
			return nil, fmt.Errorf("scan batch control: %w", err)
		}

		// Evaluate tolerances against the batch's frozen BOM snapshot.
		brixF, _ := parseOptionalFloat(c.Brix, "brix")
		co2F, _ := parseOptionalFloat(c.CO2, "co2")
		tempF, _ := parseOptionalFloat(c.Temperature, "temp")
		phF, _ := parseOptionalFloat(c.PH, "ph")
		tol := production.EvaluateControlTolerances(batch.BomSnapshot, brixF, co2F, tempF, phF)
		c.BrixOut = tol.BrixOut
		c.CO2Out = tol.CO2Out
		c.PasteurOut = tol.PasteurOut
		c.PHOut = tol.PHOut

		controls = append(controls, c)
	}
	return controls, rows.Err()
}

func queryActiveStaffNames(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT name FROM staff WHERE active = TRUE ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("query active staff: %w", err)
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan staff name: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func insertBatchControl(ctx context.Context, pool *pgxpool.Pool, batchID int64, in controlInput) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const insertSQL = `
		INSERT INTO batch_controls (
			batch_id,
			operator_name,
			brix,
			co2,
			temperature,
			seam_ok,
			comment,
			extra,
			client_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)
		ON CONFLICT (client_id) DO NOTHING
	`
	if _, err := tx.Exec(
		ctx,
		insertSQL,
		batchID,
		in.OperatorName,
		in.Brix,
		in.CO2,
		in.Temperature,
		in.SeamOK,
		in.Comment,
		string(in.ExtraJSON),
		in.ClientID,
	); err != nil {
		return fmt.Errorf("insert batch control: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify('batch_updated', $1)`, strconv.FormatInt(batchID, 10)); err != nil {
		return fmt.Errorf("pg_notify batch_updated: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
