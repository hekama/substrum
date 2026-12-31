package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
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
	// Register between-batch downtime routes under /machines/{machine_id}/between-batch-stop/...
	registerBetweenBatchRoutes(mux, pool)

	// Unified Batchlogg (P01 Operator Workspace + History & Reports)
	mux.HandleFunc("GET /batches", func(w http.ResponseWriter, r *http.Request) {
		scope, err := resolveOperatorScope(r.Context(), pool, swedishNow())
		if err != nil {
			log.Printf("resolve operator scope: %v", err)
			http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
			return
		}

		line := strings.TrimSpace(r.URL.Query().Get("line"))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		tab := strings.TrimSpace(r.URL.Query().Get("tab"))
		if tab != "history" {
			tab = "operator"
		}
		if scope.Restricted {
			tab = "operator"
			if scope.HasAssignment {
				line = scope.Line
			}
		}
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))

		data, err := loadWorkspaceData(r.Context(), pool, line, tab, flash, scope)
		if err != nil {
			log.Printf("load workspace (%s): %v", line, err)
			http.Error(w, "Databasfel vid laddning av Batchlogg", http.StatusInternalServerError)
			return
		}
		if u, ok := auth.UserFromContext(r.Context()); ok && u.IsAdminUser() {
			if dbg, dbgErr := queryLatestMachineDebug(r.Context(), pool); dbgErr == nil {
				data.MachineDebug = dbg
			}
		}
		renderComponent(w, r, "workspace", views.BatchesWorkspace(data))
	})

	// Live HTMX partial for Batchlogg's Batchsekvens (auto-refreshed via SSE when /planning or batch status changes)
	// Also emits an OOB update for #active-batch-alerts so stopping a batch immediately deletes its Timkontroll timer.
	mux.HandleFunc("GET /batches/queue", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		data, err := loadBatchQueueData(r.Context(), pool, line, scope)
		if err != nil {
			log.Printf("load batch queue (%s): %v", line, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.BatchSequencePanel(data).Render(r.Context(), w); err != nil {
			log.Printf("render batch queue (%s): %v", line, err)
		}
		if err := views.ActiveBatchAlerts(data, true).Render(r.Context(), w); err != nil {
			log.Printf("render batch queue alerts (%s): %v", line, err)
		}
	})

	// Live HTMX partial for active batch alerts (Timkontroll timer & lid-change banner)
	mux.HandleFunc("GET /batches/alerts", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		data, err := loadBatchAlertsData(r.Context(), pool, line, scope)
		if err != nil {
			log.Printf("load batch alerts (%s): %v", line, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "batch alerts", views.ActiveBatchAlerts(data, false))
	})

	// Live HTMX partial for single-batch mobile Timkontroll timer (empties automatically when batch stops)
	mux.HandleFunc("GET /batches/{id}/timer", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err != nil {
			log.Printf("query batch timer %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.ControlTimerBanner(batch).Render(r.Context(), w)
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
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		if scope.Restricted {
			activeShift, sErr := queryActiveShiftForLine(r.Context(), pool, line, nil)
			if sErr != nil {
				http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
				return
			}
			if activeShift == nil || !scope.AllowsShiftSummary(activeShift) {
				http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
				return
			}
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
		if !requireOrderAccess(w, r, pool, orderID) {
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
		if !requireBatchAccess(w, r, pool, batchID) {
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

	// BOM & Recipe popup for a batch (strictly read-only; acknowledgement uses POST /batches/{id}/bom/acknowledge)
	mux.HandleFunc("GET /batches/{id}/bom", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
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

		modal := views.BomModalData{
			Title:              batch.ArticleName,
			Subtitle:           fmt.Sprintf("Batch %s · Linje %s (fryst BOM-snapshot)", batch.BatchNumber, batch.Line),
			BatchID:            batch.ID,
			MarkedProductSheet: batch.StartupChecks.ProductSheet == "OK",
			Bom:                batch.BomSnapshot,
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.BomModalFragment(modal).Render(r.Context(), w)
	})

	// Explicit acknowledgement of Produktblad (sets startup_checks.productSheet = "OK")
	mux.HandleFunc("POST /batches/{id}/bom/acknowledge", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load batch bom for acknowledge %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}

		if batch.StartupChecks.ProductSheet != "OK" {
			// Prefer updating the batch's batch_start checklist in checklists; fall back to legacy batches.startup_checks if none exists.
			tag, err := pool.Exec(
				r.Context(),
				`UPDATE checklists
				 SET responses = COALESCE(responses, '{}'::jsonb) || '{"product_sheet_checked":"OK"}'::jsonb,
				     updated_at = NOW()
				 WHERE batch_id = $1 AND category = 'batch_start'`,
				batchID,
			)
			if err != nil {
				log.Printf("mark product_sheet_checked OK on batch %d checklist: %v", batchID, err)
				http.Error(w, "Databasfel vid kvittering av produktblad", http.StatusInternalServerError)
				return
			}
			if tag.RowsAffected() == 0 {
				if _, err := pool.Exec(
					r.Context(),
					`UPDATE batches
					 SET startup_checks = jsonb_set(COALESCE(startup_checks, '{}'::jsonb), '{productSheet}', '"OK"'::jsonb, true),
					     updated_at = NOW()
					 WHERE id = $1`,
					batchID,
				); err != nil {
					log.Printf("mark productSheet OK on batch %d: %v", batchID, err)
					http.Error(w, "Databasfel vid kvittering av produktblad", http.StatusInternalServerError)
					return
				}
			}
		}

		modal := views.BomModalData{
			Title:              batch.ArticleName,
			Subtitle:           fmt.Sprintf("Batch %s · Linje %s (fryst BOM-snapshot)", batch.BatchNumber, batch.Line),
			BatchID:            batch.ID,
			MarkedProductSheet: true,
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
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if redir := safeRedirectPath(r.PostForm.Get("redirect"), ""); redir != "" {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Live odometer delta for a batch (used when reopening timkontroll form without full page reload)
	mux.HandleFunc("GET /batches/{id}/odometer", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
			return
		}
		var line string
		var startCount, endCount *int64
		var displayStartCount int64
		err = pool.QueryRow(
			r.Context(),
			`SELECT COALESCE(line, extra->>'Line', ''), start_count, end_count, display_start_count
			 FROM batches WHERE id = $1`,
			batchID,
		).Scan(&line, &startCount, &endCount, &displayStartCount)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query batch odometer %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		var latest *int64
		if endCount == nil {
			latest, err = GetLatestTotalCans(r.Context(), pool, line)
			if err != nil {
				log.Printf("get latest total_cans (%s): %v", line, err)
			}
		}
		odo := computeOdometer(displayStartCount, startCount, endCount, latest)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(odo)
	})

	// Live HTMX partial for active batch card (Antal + progress bar + live Brix from machine_events)
	mux.HandleFunc("GET /partials/batches/{id}/live-status", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query batch live status %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		status := loadBatchLiveStatus(r.Context(), pool, batch, nil)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ActiveBatchLiveStatusContent(status).Render(r.Context(), w); err != nil {
			log.Printf("render batch live status %d: %v", batchID, err)
		}
	})

	// Admin-only recovery: re-baseline batches.start_count to the machine's latest total_cans
	// after a PLC/Node-RED counter reset, preserving any already-logged display progress.
	mux.Handle("POST /batches/{id}/sync-odometer", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if err := syncBatchOdometerBaseline(r.Context(), pool, batchID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Batch hittades inte", http.StatusNotFound)
				return
			}
			if errors.Is(err, errNoOdometerTelemetry) {
				http.Error(w, "Ingen aktuell maskindata (total_cans) tillgänglig för linjen.", http.StatusConflict)
				return
			}
			log.Printf("sync odometer batch %d: %v", batchID, err)
			http.Error(w, "Kunde inte synka räkneverk", http.StatusInternalServerError)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if err != nil {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		status := loadBatchLiveStatus(r.Context(), pool, batch, nil)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.ActiveBatchLiveStatusContent(status).Render(r.Context(), w); err != nil {
			log.Printf("render synced batch live status %d: %v", batchID, err)
		}
	})))

	// Handover vs. Finish batch
	mux.HandleFunc("POST /batches/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if !requireBatchAccess(w, r, pool, batchID) {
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

	// Update an existing control row (on-blur in KVA-03-01 or inline edit form in Mobile/Batchlogg)
	mux.HandleFunc("POST /batches/{id}/controls/{controlId}", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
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
		if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("view")), "mobile") {
			batch, err := queryBatchDetail(r.Context(), pool, batchID)
			if err != nil {
				http.Error(w, "Batch hittades inte", http.StatusNotFound)
				return
			}
			controls, err := queryBatchControls(r.Context(), pool, batch, true)
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			renderControlsFragment(w, r, docs, batch, "mobile", controls)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Delete a control row (KVA-03-01 or Mobile/Batchlogg)
	mux.HandleFunc("POST /batches/{id}/controls/{controlId}/delete", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, pool, batchID) {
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
		viewMode := "a4"
		if rawView := strings.TrimSpace(r.URL.Query().Get("view")); rawView != "" {
			viewMode = normalizeViewMode(rawView)
		}
		newestFirst := viewMode != "a4"
		controls, err := queryBatchControls(r.Context(), pool, batch, newestFirst)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderControlsFragment(w, r, docs, batch, viewMode, controls)
	})

	// SSE stream for batch updates
	mux.HandleFunc("GET /batches/{id}/events", guardBatchAccess(pool, makeBatchEventsHandler(hub, 25*time.Second)))
}

func loadLineBadges(ctx context.Context, pool *pgxpool.Pool) []views.LineBadge {
	activeShifts := map[string]bool{}
	activeBatches := map[string]bool{}
	rows, err := pool.Query(
		ctx,
		`SELECT 'shift' AS kind, line FROM shifts WHERE status = 'active' AND line = ANY($1)
		 UNION ALL
		 SELECT 'batch' AS kind, line FROM batches WHERE status = 'active' AND line = ANY($1)`,
		production.ValidLines,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var kind, ln string
			if rows.Scan(&kind, &ln) == nil {
				if kind == "shift" {
					activeShifts[ln] = true
				} else {
					activeBatches[ln] = true
				}
			}
		}
	}
	badges := make([]views.LineBadge, 0, len(production.ValidLines))
	for _, ln := range production.ValidLines {
		badges = append(badges, views.LineBadge{
			Line:           ln,
			Label:          production.LineLabel(ln),
			HasActiveShift: activeShifts[ln],
			HasActiveBatch: activeBatches[ln],
		})
	}
	return badges
}

// loadBatchAlertsData loads only the minimal active batch + next queued order needed by GET /batches/alerts.
func loadBatchAlertsData(ctx context.Context, pool *pgxpool.Pool, selectedLine string, scope operatorScope) (views.WorkspaceData, error) {
	now := swedishNow()
	year, week := now.ISOWeek()
	out := views.WorkspaceData{
		SelectedLine:    selectedLine,
		ActiveTab:       "operator",
		ScopeRestricted: scope.Restricted,
		TodayDate:       now.Format("2006-01-02"),
		CurrentWeek:     week,
		CurrentYear:     year,
	}

	var activeBatchID int64
	err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active' LIMIT 1`, selectedLine).Scan(&activeBatchID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if allowed, aErr := scope.CanAccessBatch(ctx, pool, activeBatchID); aErr != nil {
		return out, aErr
	} else if !allowed {
		return out, nil
	}
	b, err := queryBatchDetail(ctx, pool, activeBatchID)
	if err != nil {
		return out, err
	}
	live := loadBatchLiveStatus(ctx, pool, b, nil)
	b.LiveStatus = live
	if live.Produced > 0 {
		b.ProducedUnits = strconv.Itoa(live.Produced)
	}
	out.ActiveBatch = &b

	queued, err := queryQueuedOrdersForLine(ctx, pool, selectedLine, year, week, now)
	if err != nil {
		return out, err
	}
	out.QueuedOrders = queued
	for i := range queued {
		if queued[i].ID != b.OrderID {
			out.LidReminder = production.EvaluateLidChange(
				b.BomSnapshot.LidType,
				queued[i].LidType,
				queued[i].BancoArt,
				queued[i].Name,
				b.OrderAmount,
				live.Produced,
				b.LidChangeAcknowledged,
			)
			break
		}
	}
	return out, nil
}

// loadBatchQueueData loads only the queue, finished batches, and active batch/alerts needed by GET /batches/queue.
func loadBatchQueueData(ctx context.Context, pool *pgxpool.Pool, selectedLine string, scope operatorScope) (views.WorkspaceData, error) {
	out, err := loadBatchAlertsData(ctx, pool, selectedLine, scope)
	if err != nil {
		return out, err
	}
	activeShift, sErr := queryActiveShiftForLine(ctx, pool, selectedLine, nil)
	if sErr == nil && activeShift != nil && scope.AllowsShiftSummary(activeShift) {
		out.ActiveShift = activeShift
	}
	if out.ActiveBatch == nil {
		now := swedishNow()
		year, week := now.ISOWeek()
		queued, qErr := queryQueuedOrdersForLine(ctx, pool, selectedLine, year, week, now)
		if qErr != nil {
			return out, qErr
		}
		out.QueuedOrders = queued
		if out.ActiveShift != nil {
			if phases, pErr := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchPhase); pErr == nil {
				out.BetweenBatchPhases = phases
			}
			if activities, aErr := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchActivity); aErr == nil {
				out.BetweenBatchActivities = activities
			}
			if bbStop, sErr := queryActiveBetweenBatchStop(ctx, pool, selectedLine); sErr == nil {
				out.ActiveBetweenBatchStop = bbStop
			}
		}
	}
	var shiftFilter *int64
	if scope.Restricted {
		if out.ActiveShift == nil {
			return out, nil
		}
		shiftFilter = &out.ActiveShift.ID
	}
	finished, totalFinished, fErr := queryRecentFinishedBatchesForLine(ctx, pool, selectedLine, shiftFilter, 20)
	if fErr == nil {
		out.FinishedBatches = finished
		out.TotalFinishedBatches = totalFinished
	}
	return out, nil
}

func loadWorkspaceData(ctx context.Context, pool *pgxpool.Pool, selectedLine, activeTab, flash string, scope operatorScope) (views.WorkspaceData, error) {
	now := swedishNow()
	year, week := now.ISOWeek()

	if scope.Restricted && !scope.HasAssignment {
		return views.WorkspaceData{
			ActiveTab:       "operator",
			ScopeRestricted: true,
			ScopeUnassigned: true,
			TodayDate:       now.Format("2006-01-02"),
			CurrentWeek:     week,
			CurrentYear:     year,
			FlashMessage:    flash,
		}, nil
	}

	staffMap, staffNames, err := queryStaffLookup(ctx, pool)
	if err != nil {
		return views.WorkspaceData{}, err
	}

	badges := loadLineBadges(ctx, pool)
	if scope.Restricted {
		filtered := make([]views.LineBadge, 0, 1)
		for _, lb := range badges {
			if scope.AllowsLine(lb.Line) {
				filtered = append(filtered, lb)
			}
		}
		badges = filtered
	}

	defaultShift := production.DefaultShiftType(now)
	if scope.Restricted && scope.ShiftType != "" {
		defaultShift = scope.ShiftType
	}

	out := views.WorkspaceData{
		SelectedLine:        selectedLine,
		ActiveTab:           activeTab,
		ScopeRestricted:     scope.Restricted,
		AssignedShiftType:   scope.ShiftType,
		AssignedStationRole: scope.StationRole,
		Lines:               badges,
		DefaultShiftType:    defaultShift,
		TodayDate:           now.Format("2006-01-02"),
		CurrentWeek:         week,
		CurrentYear:         year,
		StaffNames:          staffNames,
		FlashMessage:        flash,
	}

	if activeTab == "history" && !scope.Restricted {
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
	if activeShift != nil && !scope.AllowsShiftSummary(activeShift) {
		out.ScopeBlockedOtherShift = true
		return out, nil
	}
	out.ActiveShift = activeShift
	if activeShift == nil {
		// Pre-populate planned crew & absences from staff_roster in a single query.
		roster, err := queryPlannedRosterForShift(ctx, pool, out.TodayDate, selectedLine, out.DefaultShiftType)
		if err == nil {
			out.PlannedCrew = roster.Crew
			out.PlannedAbsences = roster.Absences
			out.PlannedTeamName = roster.TemplateName
			out.PlannedHasSchedule = roster.HasSchedule
		}
		plannedShifts, _ := queryPlannedShiftsForLineDate(ctx, pool, out.TodayDate, selectedLine)
		if scope.Restricted {
			var own []views.PlannedShiftPreview
			for _, ps := range plannedShifts {
				if strings.EqualFold(ps.ShiftType, scope.ShiftType) {
					own = append(own, ps)
				}
			}
			plannedShifts = own
		}
		out.TodayPlannedShifts = plannedShifts
		return out, nil
	}

	// Load active batch (at most 1 per line; for bound operators only if it belongs to their shift)
	var activeBatchID int64
	if scope.Restricted {
		err = pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND shift_id = $2 AND status = 'active' LIMIT 1`, selectedLine, activeShift.ID).Scan(&activeBatchID)
	} else {
		err = pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active' LIMIT 1`, selectedLine).Scan(&activeBatchID)
	}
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

	if out.ActiveBatch == nil {
		if phases, pErr := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchPhase); pErr == nil {
			out.BetweenBatchPhases = phases
		}
		if activities, aErr := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchActivity); aErr == nil {
			out.BetweenBatchActivities = activities
		}
		if bbStop, sErr := queryActiveBetweenBatchStop(ctx, pool, selectedLine); sErr == nil {
			out.ActiveBetweenBatchStop = bbStop
		}
	}

	// Load strict sequence queue for selectedLine
	queued, err := queryQueuedOrdersForLine(ctx, pool, selectedLine, year, week, now)
	if err != nil {
		return out, err
	}
	out.QueuedOrders = queued

	// Load recent finished batches on this line (for bound operators: strictly within their own shift)
	var shiftFilter *int64
	if scope.Restricted {
		shiftFilter = &activeShift.ID
	}
	finished, totalFinished, err := queryRecentFinishedBatchesForLine(ctx, pool, selectedLine, shiftFilter, 20)
	if err == nil {
		out.FinishedBatches = finished
		out.TotalFinishedBatches = totalFinished
	}

	// Keep live produced count & live Brix up to date from machine_events/controls and evaluate lid-change warning
	if out.ActiveBatch != nil {
		live := loadBatchLiveStatus(ctx, pool, *out.ActiveBatch, out.ActiveControls)
		out.ActiveBatch.LiveStatus = live
		if live.Produced > 0 {
			out.ActiveBatch.ProducedUnits = strconv.Itoa(live.Produced)
		}
		produced := live.Produced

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
	if openChks, cErr := queryOpenChecklistsForLine(ctx, pool, selectedLine, shiftFilter); cErr == nil {
		out.OpenChecklists = openChks
	}
	if manualTpls, mErr := listManualChecklistOptions(ctx, pool, selectedLine); mErr == nil {
		out.ManualChecklistTemplates = manualTpls
	}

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
	err = tx.QueryRow(
		ctx,
		`SELECT id, COALESCE(shift_ref, ''), COALESCE(shift_team, '')
		 FROM shifts WHERE line = $1 AND status = 'active'`,
		line,
	).Scan(&shiftID, &shiftRef, &shiftType)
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

	// 2b. Enforce blocking checklists gate in PostgreSQL before allowing a new batch to start
	var blockingTitle string
	err = tx.QueryRow(
		ctx,
		`SELECT COALESCE(template_snapshot->>'name', template_code)
		 FROM checklists
		 WHERE line = $1 AND status = 'open' AND is_blocking = TRUE
		 ORDER BY created_at ASC
		 LIMIT 1`,
		line,
	).Scan(&blockingTitle)
	if err == nil {
		return "", fmt.Errorf("kan inte starta ny batch på %s — slutför spärrande checklista först: %s", line, blockingTitle)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("kontrollera spärrande checklistor: %w", err)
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

	// Snapshot current machine odometer (total_cans) as batches.start_count (NULL if unavailable).
	// Operator-facing display_start_count always starts at 0 for Part 1 (unless explicitly specified).
	odometerStart, odoErr := GetLatestTotalCans(ctx, tx, line)
	if odoErr != nil {
		log.Printf("start batch odometer lookup (%s): %v", line, odoErr)
		odometerStart = nil
	}

	rawDispStart := strings.TrimSpace(values.Get("display_start_count"))
	if rawDispStart == "" {
		rawDispStart = strings.TrimSpace(values.Get("start_count"))
	}
	displayStartCount, _ := strconv.ParseInt(rawDispStart, 10, 64)
	if displayStartCount < 0 {
		displayStartCount = 0
	}
	lidBatchNo := strings.TrimSpace(values.Get("lid_batch_no"))

	// 5. Prepare frozen article snapshot & metadata (startup checks live in checklists/v_shift_startup_checklist — no duplication into batches.startup_checks).
	snapJSON, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	startupJSON := []byte("{}")
	extraJSON, err := json.Marshal(map[string]any{
		"Date":         todayDate,
		"Shift":        shiftType,
		"Start":        startHm,
		"Line":         line,
		"Banco_Art":    bancoArt,
		"Name":         snap.Name,
		"BB":           bbStr,
		"Start_Count":  displayStartCount,
		"Order_Amount": orderAmount,
		"Lid_Batch_No": lidBatchNo,
		"Pallet_Type":  firstNonEmpty(snap.PalletType, "EUR"),
	})
	if err != nil {
		return "", err
	}

	// 6. Close any open stop on the shift OR open between-batch stop on this line,
	//    otherwise auto-log Sortbyte gap from previous batch
	var openStopCount int
	_ = tx.QueryRow(
		ctx,
		`SELECT count(*) FROM stops
		 WHERE (shift_id = $1 OR (line = $2 AND batch_id IS NULL))
		   AND ended_at IS NULL
		   AND COALESCE(extra->>'Stop', '') = ''`,
		shiftID,
		line,
	).Scan(&openStopCount)

	var prevStopTime string
	if openStopCount > 0 {
		_, _ = tx.Exec(
			ctx,
			`UPDATE stops
			 SET ended_at = NOW(),
			     duration_min = GREATEST(0, ROUND(EXTRACT(EPOCH FROM (NOW() - started_at)) / 60.0))::int,
			     extra = COALESCE(extra, '{}'::jsonb) || jsonb_build_object('Stop', $3::text)
			 WHERE (shift_id = $1 OR (line = $2 AND batch_id IS NULL))
			   AND ended_at IS NULL
			   AND COALESCE(extra->>'Stop', '') = ''`,
			shiftID,
			line,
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
			started_at, best_before, produced_units, start_count, end_count, display_start_count,
			article_snapshot, startup_checks, extra
		) VALUES (
			$1, $2, $3, $4, $5, 'active',
			NOW(), $6::date, 0, $7, NULL, $8,
			$9::jsonb, $10::jsonb, $11::jsonb
		) RETURNING id`,
		batchNumber,
		orderID,
		articleID,
		shiftID,
		line,
		bbStr,
		odometerStart,
		displayStartCount,
		string(snapJSON),
		string(startupJSON),
		string(extraJSON),
	).Scan(&newBatchID)
	if err != nil {
		return "", fmt.Errorf("skapa batch: %w", err)
	}

	if rawImgID := strings.TrimSpace(values.Get("lid_batch_no_image_id")); rawImgID != "" {
		if imgID, parseErr := strconv.ParseInt(rawImgID, 10, 64); parseErr == nil && imgID > 0 {
			_, _ = tx.Exec(
				ctx,
				`UPDATE traceability_images SET batch_id = $1 WHERE id = $2 AND batch_id IS NULL`,
				newBatchID,
				imgID,
			)
		}
	}

	if orderID != nil {
		if _, err := tx.Exec(ctx, `UPDATE production_orders SET status = 'Pågående', updated_at = NOW() WHERE id = $1`, *orderID); err != nil {
			return "", fmt.Errorf("uppdatera orderstatus: %w", err)
		}
	}

	// Trigger event-driven checklists for batch_start (passes banco_art & brand for customer/article filters)
	if _, err := tx.Exec(
		ctx,
		`SELECT spawn_checklists_for_event('batch_start', $1, $2, $3, NULL, jsonb_build_object('banco_art', $4::text, 'brand', $5::text))`,
		line, shiftID, newBatchID, bancoArt, snap.Brand,
	); err != nil {
		return "", fmt.Errorf("skapa batchstart-checklistor: %w", err)
	}

	// Auto-Sortbyte stop for time gap between consecutive batches on same shift (fallback if no open between-batch stop existed)
	autoMsg := fmt.Sprintf("Batch %s startad", batchNumber)
	if prevStopTime != "" {
		if durStr, mins, ok := production.CalcHmDiff(prevStopTime, startHm); ok && mins >= 1 {
			defPhase, defAct := defaultBetweenBatchOptions(ctx, tx)
			defReason := formatBetweenBatchReason(defPhase.Label, defAct.Label)
			sortExtra, _ := json.Marshal(map[string]any{
				"Type":          defPhase.Label,
				"Start":         prevStopTime,
				"Stop":          startHm,
				"Duration":      durStr,
				"Banco_Art":     bancoArt,
				"Date":          todayDate,
				"Line":          line,
				"phase_code":    defPhase.Code,
				"activity_code": defAct.Code,
				"auto_logged":   true,
			})
			_, err = tx.Exec(
				ctx,
				`INSERT INTO stops (batch_id, shift_id, line, started_at, ended_at, duration_min, reason, stop_type, phase_code, activity_code, extra)
				 VALUES ($1, $2, $3, NOW() - ($4 * interval '1 minute'), NOW(), $4, $5, $6, $7, $8, $9::jsonb)`,
				newBatchID,
				shiftID,
				line,
				mins,
				defReason,
				defPhase.Label,
				defPhase.Code,
				defAct.Code,
				string(sortExtra),
			)
			if err == nil {
				autoMsg = fmt.Sprintf("Batch %s startad (%s %d min loggat)", batchNumber, defReason, mins)
			}
		}
	}

	// Notify open Batchlogg tabs so Batchsekvens and Timkontroll timer sync immediately
	_, _ = tx.Exec(ctx, `SELECT pg_notify('orders_updated', $1)`, line)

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

	var batchNumber, line, shiftType string
	var orderID, articleID, shiftID *int64
	var bestBefore *time.Time
	var existingProduced int
	var part1StartCount *int64
	var part1DisplayStart int64
	var articleSnapRaw, startupRaw, extraRaw []byte
	err = tx.QueryRow(
		ctx,
		`SELECT
			batch_number,
			order_id,
			article_id,
			shift_id,
			COALESCE(line, 'B02'),
			COALESCE(extra->>'Shift', ''),
			best_before,
			produced_units,
			start_count,
			display_start_count,
			COALESCE(article_snapshot, '{}'::jsonb),
			COALESCE(startup_checks, '{}'::jsonb),
			COALESCE(extra, '{}'::jsonb)
		 FROM batches WHERE id = $1`,
		batchID,
	).Scan(
		&batchNumber, &orderID, &articleID, &shiftID,
		&line, &shiftType, &bestBefore, &existingProduced,
		&part1StartCount, &part1DisplayStart,
		&articleSnapRaw, &startupRaw, &extraRaw,
	)
	if err != nil {
		return "B02", "", fmt.Errorf("batch hittades inte")
	}

	extra := map[string]any{}
	if len(extraRaw) > 0 {
		_ = json.Unmarshal(extraRaw, &extra)
	}

	handover := strings.EqualFold(strings.TrimSpace(values.Get("handover")), "true")
	latest, odoErr := GetLatestTotalCans(ctx, tx, line)
	if odoErr != nil {
		log.Printf("finish/handover odometer lookup (%s): %v", line, odoErr)
		latest = nil
	}

	var part1EndCount *int64
	var producedThisBatch int64
	var stopDisplay int64

	if latest != nil && part1StartCount != nil && *latest >= *part1StartCount {
		endVal := *latest
		part1EndCount = &endVal
		producedThisBatch = *latest - *part1StartCount
		stopDisplay = part1DisplayStart + producedThisBatch
	} else {
		// Fallback when telemetry is unavailable or counter reset: never block handover or completion.
		rawStop := strings.TrimSpace(values.Get("stop_count"))
		if rawStop != "" {
			manualStop, err := strconv.ParseInt(rawStop, 10, 64)
			if err != nil || manualStop < part1DisplayStart {
				return line, "", fmt.Errorf("stoppräkning måste vara >= starträkning (%d)", part1DisplayStart)
			}
			stopDisplay = manualStop
			producedThisBatch = stopDisplay - part1DisplayStart
		} else {
			bestKnown := int64(existingProduced)
			var maxCtrl int64
			if err := tx.QueryRow(
				ctx,
				`SELECT COALESCE(MAX((extra->>'Cur_Amount')::bigint), 0)
				 FROM batch_controls
				 WHERE batch_id = $1 AND (extra->>'Cur_Amount') ~ '^[0-9]+$'`,
				batchID,
			).Scan(&maxCtrl); err == nil && maxCtrl > bestKnown {
				bestKnown = maxCtrl
			}
			if bestKnown >= part1DisplayStart {
				stopDisplay = bestKnown
				producedThisBatch = stopDisplay - part1DisplayStart
			} else {
				producedThisBatch = bestKnown
				stopDisplay = part1DisplayStart + producedThisBatch
			}
		}
	}

	now := swedishNow()
	stopHm := strings.TrimSpace(values.Get("stop_time"))
	if stopHm == "" {
		if handover && shiftType == "FM" {
			stopHm = "14:30"
		} else {
			stopHm = now.Format("15:04")
		}
	}

	orderFinished := !handover && strings.EqualFold(strings.TrimSpace(values.Get("order_finished")), "true")

	extra["Stop"] = stopHm
	extra["Start_Count"] = part1DisplayStart
	extra["Stop_Count"] = stopDisplay
	extra["Order_Result"] = producedThisBatch
	extra["Order_Finished"] = orderFinished
	extra["handoverToNextShift"] = handover
	if c := strings.TrimSpace(values.Get("comment")); c != "" {
		extra["Comment"] = c
	}
	var fullgodsPallets, fullgodsSurplus *int
	if !handover {
		setIntExtra(extra, "Empties_Pallets", values.Get("empties_pallets"))
		setIntExtra(extra, "Empties_Layers", values.Get("empties_layers"))
		if raw := strings.TrimSpace(values.Get("product_pallets")); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
				fullgodsPallets = &v
			}
		}
		if raw := strings.TrimSpace(values.Get("product_dfps")); raw != "" {
			if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
				fullgodsSurplus = &v
			}
		}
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
		     end_count = $2,
		     produced_units = $3,
		     extra = $4::jsonb,
		     fullgods_pallets = COALESCE($5, fullgods_pallets),
		     fullgods_surplus_trays = COALESCE($6, fullgods_surplus_trays),
		     updated_at = NOW()
		 WHERE id = $1`,
		batchID,
		part1EndCount,
		int(producedThisBatch),
		string(extraJSON),
		fullgodsPallets,
		fullgodsSurplus,
	); err != nil {
		return line, "", fmt.Errorf("avsluta batch: %w", err)
	}

	// On handover ("Överlämna"), seamlessly create Part 2 in the same DB transaction
	if handover {
		part2Extra := map[string]any{
			"Date":                now.Format("2006-01-02"),
			"Shift":               shiftType,
			"Start":               stopHm,
			"Line":                line,
			"Banco_Art":           strField(extra, "Banco_Art"),
			"Name":                strField(extra, "Name"),
			"BB":                  strField(extra, "BB"),
			"Start_Count":         stopDisplay,
			"Order_Amount":        extra["Order_Amount"],
			"Lid_Batch_No":        strField(extra, "Lid_Batch_No"),
			"Pallet_Type":         firstNonEmpty(strField(extra, "Pallet_Type"), "EUR"),
			"handoverFromBatchId": batchID,
		}
		part2ExtraJSON, err := json.Marshal(part2Extra)
		if err != nil {
			return line, "", err
		}

		var part2ID int64
		err = tx.QueryRow(
			ctx,
			`INSERT INTO batches (
				batch_number, order_id, article_id, shift_id, line, status,
				started_at, best_before, produced_units, start_count, end_count, display_start_count,
				article_snapshot, startup_checks, extra
			) VALUES (
				$1, $2, $3, $4, $5, 'active',
				NOW(), $6, 0, $7, NULL, $8,
				$9::jsonb, $10::jsonb, $11::jsonb
			) RETURNING id`,
			batchNumber,
			orderID,
			articleID,
			shiftID,
			line,
			bestBefore,
			latest,
			stopDisplay,
			string(articleSnapRaw),
			string(startupRaw),
			string(part2ExtraJSON),
		).Scan(&part2ID)
		if err != nil {
			return line, "", fmt.Errorf("skapa del 2 vid överlämning: %w", err)
		}

		// Trigger event-driven handover checklists
		if _, err := tx.Exec(
			ctx,
			`SELECT spawn_checklists_for_event('handover', $1, $2, $3, NULL, jsonb_build_object('shift_type', $4::text, 'banco_art', $5::text))`,
			line, shiftID, part2ID, shiftType, strField(extra, "Banco_Art"),
		); err != nil {
			return line, "", fmt.Errorf("skapa överlämningschecklistor: %w", err)
		}
	} else {
		// Automatically open a between-batch stop with default lookup options (e.g. "Sortbyte - Sköljning")
		if _, err := createAutoBetweenBatchStopTx(ctx, tx, line, shiftID, stopHm, now.Format("2006-01-02")); err != nil {
			return line, "", fmt.Errorf("öppna automatiskt stopp mellan batcher: %w", err)
		}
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
		totalResult := otherSum + int(producedThisBatch)
		if int(stopDisplay) > totalResult {
			totalResult = int(stopDisplay)
		}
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

	// Notify open Batchlogg tabs so Batchsekvens and Timkontroll timer immediately clear/update
	_, _ = tx.Exec(ctx, `SELECT pg_notify('orders_updated', $1)`, line)

	if err := tx.Commit(ctx); err != nil {
		return line, "", err
	}

	if handover {
		return line, fmt.Sprintf("Batch överlämnad — nästa del startad från %d st", stopDisplay), nil
	}
	return line, "Batch slutförd", nil
}

func patchBatchFields(ctx context.Context, pool *pgxpool.Pool, batchID int64, values url.Values) error {
	var extraRaw, scRaw []byte
	var bestBefore *time.Time
	var produced int
	var displayStartCol int64
	var fullgodsPallets, fullgodsSurplus *int
	err := pool.QueryRow(
		ctx,
		`SELECT COALESCE(extra, '{}'::jsonb), COALESCE(startup_checks, '{}'::jsonb), best_before, produced_units, display_start_count, fullgods_pallets, fullgods_surplus_trays
		 FROM batches WHERE id = $1`,
		batchID,
	).Scan(&extraRaw, &scRaw, &bestBefore, &produced, &displayStartCol, &fullgodsPallets, &fullgodsSurplus)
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
	if values.Has("display_start_count") || values.Has("start_count") {
		rawDSC := strings.TrimSpace(values.Get("display_start_count"))
		if !values.Has("display_start_count") {
			rawDSC = strings.TrimSpace(values.Get("start_count"))
		}
		if rawDSC == "" {
			displayStartCol = 0
			extra["Start_Count"] = 0
		} else if v, err := strconv.ParseInt(rawDSC, 10, 64); err == nil && v >= 0 {
			displayStartCol = v
			extra["Start_Count"] = v
		}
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
		raw := strings.TrimSpace(values.Get("product_pallets"))
		if raw == "" {
			fullgodsPallets = nil
		} else if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			fullgodsPallets = &v
		}
	}
	if values.Has("product_dfps") {
		raw := strings.TrimSpace(values.Get("product_dfps"))
		if raw == "" {
			fullgodsSurplus = nil
		} else if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			fullgodsSurplus = &v
		}
	}
	if values.Has("pallet_type") {
		extra["Pallet_Type"] = strings.TrimSpace(values.Get("pallet_type"))
	}
	if values.Has("liquid_amount") {
		extra["Liquid_Amount"] = strings.ReplaceAll(strings.TrimSpace(values.Get("liquid_amount")), ",", ".")
	}

	// Startup checks fields (inline KVA-03-01 edits write to batch_start checklist in checklists when present;
	// fall back to legacy batches.startup_checks only for historical batches without a batch_start checklist row).
	scPatch := map[string]string{}
	if values.Has("sc_cip_control") {
		scPatch["cipCheck"] = normalizeOkValue(values.Get("sc_cip_control"))
	}
	if values.Has("sc_product_sheet") {
		scPatch["product_sheet_checked"] = normalizeOkValue(values.Get("sc_product_sheet"))
	}
	if values.Has("sc_foaming") {
		scPatch["desFiller"] = normalizeOkValue(values.Get("sc_foaming"))
	}
	if values.Has("sc_fill_level") {
		scPatch["fillLevel"] = normalizeOkValue(values.Get("sc_fill_level"))
	}
	if values.Has("sc_date_check") {
		scPatch["dateMarker"] = normalizeOkValue(values.Get("sc_date_check"))
	}
	if values.Has("sc_rinse_water") {
		scPatch["rinserType"] = normalizeOkValue(values.Get("sc_rinse_water"))
	}
	if values.Has("sc_operator_sign") {
		scPatch["operatorSign"] = strings.TrimSpace(values.Get("sc_operator_sign"))
	}
	if values.Has("sc_verified_by") {
		scPatch["verifiedBy"] = strings.TrimSpace(values.Get("sc_verified_by"))
	}

	if len(scPatch) > 0 {
		scPatchJSON, mErr := json.Marshal(scPatch)
		if mErr != nil {
			return mErr
		}
		tag, err := pool.Exec(
			ctx,
			`UPDATE checklists
			 SET responses = COALESCE(responses, '{}'::jsonb) || $2::jsonb,
			     updated_at = NOW()
			 WHERE batch_id = $1 AND category = 'batch_start'`,
			batchID, string(scPatchJSON),
		)
		if err != nil {
			return fmt.Errorf("update batch_start checklist: %w", err)
		}
		if tag.RowsAffected() == 0 {
			if v, ok := scPatch["cipCheck"]; ok {
				sc.CIPControl = v
			}
			if v, ok := scPatch["product_sheet_checked"]; ok {
				sc.ProductSheet = v
			}
			if v, ok := scPatch["desFiller"]; ok {
				sc.Foaming = v
			}
			if v, ok := scPatch["fillLevel"]; ok {
				sc.FillLevelCheck = v
			}
			if v, ok := scPatch["dateMarker"]; ok {
				sc.DateCheck = v
			}
			if v, ok := scPatch["rinserType"]; ok {
				sc.RinseWater = v
			}
			if v, ok := scPatch["operatorSign"]; ok {
				sc.OperatorSign = v
			}
			if v, ok := scPatch["verifiedBy"]; ok {
				sc.VerifiedBy = v
			}
		}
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
		     display_start_count = $6,
		     fullgods_pallets = $7,
		     fullgods_surplus_trays = $8,
		     updated_at = NOW()
		 WHERE id = $1`,
		batchID,
		bestBefore,
		produced,
		string(newExtra),
		string(newSC),
		displayStartCol,
		fullgodsPallets,
		fullgodsSurplus,
	)
	return err
}

func patchControlRow(ctx context.Context, pool *pgxpool.Pool, batchID, controlID int64, values url.Values) error {
	var brix, co2, temp *float64
	var seamOK *bool
	var opName, comment *string
	var extraRaw []byte
	err := pool.QueryRow(
		ctx,
		`SELECT brix, co2, temperature, seam_ok, operator_name, comment, COALESCE(extra, '{}'::jsonb)
		 FROM batch_controls WHERE id = $1 AND batch_id = $2`,
		controlID,
		batchID,
	).Scan(&brix, &co2, &temp, &seamOK, &opName, &comment, &extraRaw)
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
		rawAmt := strings.TrimSpace(values.Get("cur_amount"))
		if rawAmt == "" {
			delete(extra, "Cur_Amount")
		} else {
			v, err := strconv.Atoi(rawAmt)
			if err != nil || v < 0 {
				return fmt.Errorf("Ogiltigt antal burkar: %q", rawAmt)
			}
			extra["Cur_Amount"] = v
		}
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
			if *v < production.PHMin || *v > production.PHMax {
				return errors.New("pH måste ligga mellan 0.0 och 13.0.")
			}
			extra["pH"] = *v
		}
	}
	if values.Has("seam_ok") {
		v, err := parseOptionalBool(values.Get("seam_ok"))
		if err != nil {
			return err
		}
		seamOK = v
	}
	if values.Has("operator_name") {
		opName = nullableStr(values.Get("operator_name"))
	}
	if values.Has("comment") {
		comment = nullableStr(values.Get("comment"))
	}
	if values.Get("clear_signature") == "1" || strings.EqualFold(values.Get("clear_signature"), "true") {
		delete(extra, "signature")
	}
	if sig := strings.TrimSpace(values.Get("signature")); sig != "" {
		if !strings.HasPrefix(sig, "data:image/svg+xml;") {
			return errors.New("Ogiltigt signaturformat.")
		}
		if len(sig) > 256*1024 {
			return errors.New("Signaturen är för stor.")
		}
		extra["signature"] = sig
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
		     seam_ok = $6,
		     operator_name = $7,
		     comment = $8,
		     extra = $9::jsonb,
		     updated_at = NOW()
		 WHERE id = $1 AND batch_id = $2`,
		controlID,
		batchID,
		brix,
		co2,
		temp,
		seamOK,
		opName,
		comment,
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
		serveSSETopic(w, r, "batch-updated", heartbeat, func() (<-chan struct{}, func()) {
			return hub.Subscribe(batchID)
		})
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
	if err := views.MobileControlCards(batch, controls).Render(r.Context(), w); err != nil {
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

func buildBatchLiveStatus(batch views.BatchDetail, fallbackProduced int, latestCans *int64, latestBrix *float64) views.BatchLiveStatus {
	produced := fallbackProduced
	if produced < 0 {
		produced = 0
	}
	odo := computeOdometer(batch.DisplayStartCount, batch.OdometerStartCount, batch.OdometerEndCount, latestCans)
	if odo.DisplayTotal != nil {
		produced = int(*odo.DisplayTotal)
	}

	pct := 0
	if batch.OrderAmount > 0 && produced > 0 {
		pct = int(math.Round(float64(produced) * 100.0 / float64(batch.OrderAmount)))
		if pct > 100 {
			pct = 100
		}
	}

	status := views.BatchLiveStatus{
		BatchID:      batch.ID,
		MachineID:    batch.Line,
		OrderAmount:  batch.OrderAmount,
		Produced:     produced,
		Percent:      pct,
		BrixSpecHint: batch.BrixSpec.Hint,
		CounterReset: odo.CounterReset,
		OdometerHint: odo.Hint,
	}
	if latestBrix != nil && !math.IsNaN(*latestBrix) {
		status.HasLiveBrix = true
		status.LiveBrixText = fmt.Sprintf("%.2f", *latestBrix)
		status.BrixOut = batch.BrixSpec.IsOutOfRange(latestBrix)
	}
	return status
}

func loadBatchLiveStatus(ctx context.Context, pool *pgxpool.Pool, batch views.BatchDetail, controls []views.ControlRow) views.BatchLiveStatus {
	fallbackProduced := int(batch.DisplayStartCount)
	if p, _ := strconv.Atoi(strings.TrimSpace(batch.ProducedUnits)); p > fallbackProduced {
		fallbackProduced = p
	}
	if sc, _ := strconv.Atoi(strings.TrimSpace(batch.StopCount)); sc > fallbackProduced {
		fallbackProduced = sc
	}
	if controls != nil {
		for _, c := range controls {
			if ca, _ := strconv.Atoi(strings.TrimSpace(c.CurAmount)); ca > fallbackProduced {
				fallbackProduced = ca
			}
		}
	} else {
		var maxCtrl int
		if err := pool.QueryRow(
			ctx,
			`SELECT COALESCE(MAX((extra->>'Cur_Amount')::int), 0)
			 FROM batch_controls
			 WHERE batch_id = $1 AND (extra->>'Cur_Amount') ~ '^[0-9]+$'`,
			batch.ID,
		).Scan(&maxCtrl); err == nil && maxCtrl > fallbackProduced {
			fallbackProduced = maxCtrl
		}
	}

	var latestCans *int64
	var latestBrix *float64
	if batch.OdometerEndCount == nil {
		if batch.Status == "active" {
			var mErr error
			latestCans, latestBrix, mErr = GetLatestMachineMetrics(ctx, pool, batch.Line)
			if mErr != nil {
				log.Printf("live status latest machine metrics (%s): %v", batch.Line, mErr)
			}
		} else {
			var cansErr error
			latestCans, cansErr = GetLatestTotalCans(ctx, pool, batch.Line)
			if cansErr != nil {
				log.Printf("live status latest total_cans (%s): %v", batch.Line, cansErr)
			}
		}
	}
	return buildBatchLiveStatus(batch, fallbackProduced, latestCans, latestBrix)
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

func queryRecentFinishedBatchesForLine(ctx context.Context, pool *pgxpool.Pool, line string, shiftID *int64, limit int) ([]views.FinishedBatchItem, int, error) {
	if limit <= 0 {
		limit = 20
	}
	var total int
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM batches WHERE line = $1 AND status <> 'active' AND ($2::bigint IS NULL OR shift_id = $2)`,
		line, shiftID,
	).Scan(&total); err != nil {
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
			COALESCE(
				CASE
					WHEN b.end_count IS NOT NULL AND b.start_count IS NOT NULL AND b.end_count >= b.start_count
					THEN (b.display_start_count + (b.end_count - b.start_count))::text
				END,
				NULLIF(b.extra->>'Stop_Count', ''),
				NULLIF(b.produced_units, 0)::text,
				b.extra->>'Product_Count',
				''
			),
			COALESCE(po.amount, COALESCE(NULLIF(b.extra->>'Order_Amount', '')::int, 0))
		FROM batches b
		LEFT JOIN articles a ON a.id = b.article_id
		LEFT JOIN production_orders po ON po.id = b.order_id
		WHERE b.line = $1
		  AND b.status <> 'active'
		  AND ($2::bigint IS NULL OR b.shift_id = $2)
		ORDER BY COALESCE(b.ended_at, b.started_at) DESC, b.id DESC
		LIMIT $3
	`
	rows, err := pool.Query(ctx, sql, line, shiftID, limit)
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
			COALESCE(NULLIF(b.article_snapshot->>'brix_nominal', ''), a.brix_nominal::text, ''),
			COALESCE(NULLIF(b.article_snapshot->>'co2_nominal', ''), a.co2_nominal::text, ''),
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

const batchDetailSelectSQL = `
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
		b.display_start_count::int,
		b.display_start_count,
		b.start_count,
		b.end_count,
		COALESCE(b.extra->>'Stop_Count', ''),
		COALESCE(
			CASE
				WHEN b.end_count IS NOT NULL AND b.start_count IS NOT NULL AND b.end_count >= b.start_count
				THEN (b.display_start_count + (b.end_count - b.start_count))::text
			END,
			NULLIF(b.extra->>'Stop_Count', ''),
			NULLIF(b.produced_units, 0)::text,
			b.extra->>'Product_Count',
			''
		),
		COALESCE(NULLIF(b.extra->>'Pallet_Type', ''), a.pallet_type, 'EUR'),
		COALESCE(b.extra->>'Lid_Batch_No', ''),
		COALESCE(b.extra->>'Comment', ''),
		COALESCE(b.extra->>'Empties_Pallets', ''),
		COALESCE(b.extra->>'Empties_Layers', ''),
		COALESCE(b.fullgods_pallets::text, ''),
		COALESCE(b.fullgods_surplus_trays::text, ''),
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
		COALESCE(b.article_snapshot, '{}'::jsonb),
		COALESCE(b.startup_checks, '{}'::jsonb),
		COALESCE(s.data, '{}'::jsonb),
		sc_shift.responses,
		COALESCE(sc_shift.completed_by, ''),
		sc_batch.responses,
		COALESCE(sc_batch.completed_by, ''),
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
	LEFT JOIN LATERAL (
		SELECT responses, completed_by
		FROM v_shift_startup_checklist
		WHERE shift_id = b.shift_id
		ORDER BY checklist_id DESC
		LIMIT 1
	) sc_shift ON TRUE
	LEFT JOIN LATERAL (
		SELECT responses, completed_by
		FROM checklists
		WHERE batch_id = b.id AND category = 'batch_start'
		ORDER BY id DESC
		LIMIT 1
	) sc_batch ON TRUE
`

func scanBatchDetail(row pgx.Row) (views.BatchDetail, error) {
	var b views.BatchDetail
	var artBrix, artCO2, artPasteur, artCan, artLid, artTray, artRecipe string
	var artDfpSize, artDfpsPerPal, artBBDays int
	var artLineSettingsRaw, artQualitySpecsRaw, bomRaw, scRaw, shiftDataRaw, scShiftResp, scBatchResp []byte
	var scShiftBy, scBatchBy string

	err := row.Scan(
		&b.ID, &b.ShiftID, &b.ShiftRef, &b.OrderID, &b.BatchNumber,
		&b.BancoArt, &b.ArticleName, &b.Brand, &b.GTIN, &b.Line,
		&b.Status, &b.BatchDate, &b.Shift, &b.StartTime, &b.StopTime,
		&b.StartedAtMs, &b.LastControlMs, &b.BestBefore, &b.OrderAmount,
		&b.StartCount, &b.DisplayStartCount, &b.OdometerStartCount, &b.OdometerEndCount, &b.StopCount, &b.ProducedUnits, &b.PalletType,
		&b.LidBatchNo, &b.Comment, &b.EmptiesPallets, &b.EmptiesLayers,
		&b.ProductPallets, &b.ProductDfps, &b.LiquidAmount, &b.LidChangeAcknowledged,
		&artBrix, &artCO2, &artPasteur, &artCan, &artLid, &artTray,
		&artDfpSize, &artDfpsPerPal, &artBBDays, &artRecipe, &artLineSettingsRaw, &artQualitySpecsRaw,
		&bomRaw, &scRaw, &shiftDataRaw, &scShiftResp, &scShiftBy, &scBatchResp, &scBatchBy, &b.FirstQualitySummary,
	)
	if err != nil {
		return b, err
	}

	// Prefer frozen article_snapshot; backfill from live article ONLY for pre-Phase-1 migrated rows without a snapshot.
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
		b.BrixNominal = firstNonEmpty(snap.BrixNominal, artBrix)
		b.CO2Nominal = firstNonEmpty(snap.CO2Nominal, artCO2)
		b.PasteurTemp = firstNonEmpty(snap.PasteurTemp, artPasteur)
	} else {
		// Ensure historical batch metadata reflects the frozen snapshot rather than later live article edits.
		b.BancoArt = firstNonEmpty(snap.BancoArt, b.BancoArt)
		b.ArticleName = firstNonEmpty(snap.Name, b.ArticleName)
		b.Brand = firstNonEmpty(snap.Brand, b.Brand)
		b.GTIN = firstNonEmpty(snap.GTIN, b.GTIN)
		b.BrixNominal = snap.BrixNominal
		b.CO2Nominal = snap.CO2Nominal
		b.PasteurTemp = snap.PasteurTemp
	}
	b.BomSnapshot = snap

	tol := production.EvaluateControlTolerances(snap, nil, nil, nil, nil)
	b.BrixSpec = tol.BrixSpec
	b.CO2Spec = tol.CO2Spec
	b.PasteurSpec = tol.PasteurSpec
	b.PHSpec = tol.PHSpec
	b.FillHeightSpec = tol.FillHeightSpec

	// Startup checks for KVA-03-01:
	// Priority: 1) batch's batch_start checklist in checklists, 2) shift's shift_start checklist
	// (v_shift_startup_checklist), 3) legacy batches.startup_checks / shifts.data->'checklist'.
	var legacySC production.StartupChecks
	if len(scRaw) > 2 {
		_ = json.Unmarshal(scRaw, &legacySC)
	}
	shiftMap := map[string]any{}
	if len(shiftDataRaw) > 2 {
		_ = json.Unmarshal(shiftDataRaw, &shiftMap)
	}
	sChk := extractShiftChecklistWithFallback(scShiftResp, shiftMap)
	shiftCrew := extractShiftCrew(shiftMap, nil)

	batchResp := map[string]any{}
	if len(scBatchResp) > 2 {
		_ = json.Unmarshal(scBatchResp, &batchResp)
	}

	b.StartupChecks = production.StartupChecks{
		CIPControl:     firstNonEmpty(checklistRespLookup(batchResp, "cipCheck", "cipControl"), sChk.CIPCheck, legacySC.CIPControl),
		ProductSheet:   firstNonEmpty(checklistRespLookup(batchResp, "product_sheet_checked", "productSheet"), legacySC.ProductSheet),
		Foaming:        firstNonEmpty(checklistRespLookup(batchResp, "desFiller", "foaming"), sChk.DesFiller, legacySC.Foaming),
		FillLevelCheck: firstNonEmpty(checklistRespLookup(batchResp, "fillLevel", "fillLevelCheck"), sChk.FillLevel, legacySC.FillLevelCheck),
		DateCheck:      firstNonEmpty(checklistRespLookup(batchResp, "dateMarker", "dateCheck"), sChk.DateMarker, legacySC.DateCheck),
		RinseWater:     firstNonEmpty(checklistRespLookup(batchResp, "rinserType", "rinseWater"), sChk.RinserType, legacySC.RinseWater),
		OperatorSign:   firstNonEmpty(checklistRespLookup(batchResp, "operatorSign"), legacySC.OperatorSign, scShiftBy, scBatchBy, shiftCrew.P01),
		VerifiedBy:     firstNonEmpty(checklistRespLookup(batchResp, "verifiedBy"), legacySC.VerifiedBy),
	}
	return b, nil
}

func queryBatchesForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64) ([]views.BatchDetail, error) {
	rows, err := pool.Query(ctx, batchDetailSelectSQL+` WHERE b.shift_id = $1 ORDER BY b.started_at ASC, b.id ASC`, shiftID)
	if err != nil {
		return nil, fmt.Errorf("query batches for shift %d: %w", shiftID, err)
	}
	defer rows.Close()

	var list []views.BatchDetail
	for rows.Next() {
		b, err := scanBatchDetail(rows)
		if err != nil {
			return nil, fmt.Errorf("scan batch for shift %d: %w", shiftID, err)
		}
		list = append(list, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fetch latest odometer at most once per distinct line for open batches.
	latestByLine := map[string]*int64{}
	fetchedLine := map[string]bool{}
	for i := range list {
		var latestCans *int64
		if list[i].OdometerEndCount == nil {
			ln := list[i].Line
			if !fetchedLine[ln] {
				fetchedLine[ln] = true
				cans, odoErr := GetLatestTotalCans(ctx, pool, ln)
				if odoErr != nil {
					log.Printf("query latest total_cans for shift %d line %s: %v", shiftID, ln, odoErr)
				}
				latestByLine[ln] = cans
			}
			latestCans = latestByLine[ln]
		}
		odo := computeOdometer(list[i].DisplayStartCount, list[i].OdometerStartCount, list[i].OdometerEndCount, latestCans)
		list[i].SuggestedProduced = odo.Produced
		list[i].OdometerHint = odo.Hint
	}
	return list, nil
}

func queryBatchDetail(ctx context.Context, pool *pgxpool.Pool, batchID int64) (views.BatchDetail, error) {
	b, err := scanBatchDetail(pool.QueryRow(ctx, batchDetailSelectSQL+` WHERE b.id = $1`, batchID))
	if err != nil {
		return b, err
	}
	var latestCans *int64
	if b.OdometerEndCount == nil {
		var odoErr error
		latestCans, odoErr = GetLatestTotalCans(ctx, pool, b.Line)
		if odoErr != nil {
			log.Printf("query latest total_cans for batch %d (%s): %v", b.ID, b.Line, odoErr)
		}
	}
	odo := computeOdometer(b.DisplayStartCount, b.OdometerStartCount, b.OdometerEndCount, latestCans)
	b.SuggestedProduced = odo.Produced
	b.OdometerHint = odo.Hint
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
			to_char(c.logged_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI'),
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

		// Reuse pre-computed target specs on batch instead of re-parsing regexes per row.
		brixF, _ := parseOptionalFloat(c.Brix, "brix")
		co2F, _ := parseOptionalFloat(c.CO2, "co2")
		tempF, _ := parseOptionalFloat(c.Temperature, "temp")
		phF, _ := parseOptionalFloat(c.PH, "ph")
		c.BrixOut = batch.BrixSpec.IsOutOfRange(brixF)
		c.CO2Out = batch.CO2Spec.IsOutOfRange(co2F)
		c.PasteurOut = batch.PasteurSpec.IsOutOfRange(tempF)
		c.PHOut = batch.PHSpec.IsOutOfRange(phF)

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

	// Note: trg_batch_controls_notify in PostgreSQL already emits pg_notify('batch_updated', ...).
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
