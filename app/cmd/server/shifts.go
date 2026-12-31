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

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func registerShiftRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub, docs *documentRenderer) {
	if docs == nil {
		docs = newDocumentRenderer("")
	}
	mux.HandleFunc("POST /shifts/start", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.TrimSpace(r.PostForm.Get("line"))
		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		if !production.IsValidShift(shiftType) {
			shiftType = production.DefaultShiftType(swedishNow())
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		if scope.Restricted && !strings.EqualFold(shiftType, scope.ShiftType) {
			http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
			return
		}

		crew := production.ShiftCrew{
			P01:       strings.TrimSpace(r.PostForm.Get("crew_p01")),
			P02:       strings.TrimSpace(r.PostForm.Get("crew_p02")),
			P03:       strings.TrimSpace(r.PostForm.Get("crew_p03")),
			P04:       strings.TrimSpace(r.PostForm.Get("crew_p04")),
			Mixer:     strings.TrimSpace(r.PostForm.Get("crew_mixer")),
			Warehouse: strings.TrimSpace(r.PostForm.Get("crew_warehouse")),
			Absent:    strings.TrimSpace(r.PostForm.Get("crew_absent")),
		}
		// Pre-fill & freeze absences from form payload or staff_roster for today's (line, shift_type).
		var absences []production.ShiftAbsence
		if rawAbs := strings.TrimSpace(r.PostForm.Get("absences_json")); rawAbs != "" {
			_ = json.Unmarshal([]byte(rawAbs), &absences)
		} else {
			todayISO := swedishNow().Format("2006-01-02")
			if roster, err := queryPlannedRosterForShift(r.Context(), pool, todayISO, line, shiftType); err == nil {
				absences = roster.Absences
				if crew.Absent == "" && roster.Crew.Absent != "" {
					crew.Absent = roster.Crew.Absent
				}
			}
		}

		if _, err := createActiveShift(r.Context(), pool, line, shiftType, crew, absences); err != nil {
			log.Printf("start shift on %s: %v", line, err)
			http.Error(w, "Kunde inte starta skiftet: "+err.Error(), http.StatusConflict)
			return
		}

		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape("Skift startat — slutför uppstartskontrollen i Checklistor innan första batch")), http.StatusSeeOther)
	})

	mux.HandleFunc("GET /shifts/{shiftId}", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		data, err := loadTappningsRapportData(r.Context(), pool, shiftID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Skift hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load tappningsrapport %d: %v", shiftID, err)
			http.Error(w, "Databasfel vid laddning av Tappningsrapport", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.TappningsRapportPage(data).Render(r.Context(), w); err != nil {
			log.Printf("render tappningsrapport %d: %v", shiftID, err)
		}
	})

	mux.HandleFunc("POST /shifts/{shiftId}/update", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		if err := patchShiftData(r.Context(), pool, shiftID, r.PostForm); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				http.Error(w, "Skift hittades inte", http.StatusNotFound)
				return
			}
			log.Printf("patch shift %d: %v", shiftID, err)
			http.Error(w, "Kunde inte uppdatera skift", http.StatusInternalServerError)
			return
		}

		if redir := safeRedirectPath(r.PostForm.Get("redirect"), ""); strings.HasPrefix(redir, "/batches") {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /shifts/{shiftId}/end", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.TrimSpace(r.PostForm.Get("line"))
		comment := strings.TrimSpace(r.PostForm.Get("comment"))

		if err := closeShift(r.Context(), pool, shiftID, comment); err != nil {
			log.Printf("end shift %d: %v", shiftID, err)
			http.Error(w, "Kunde inte avsluta skiftet", http.StatusInternalServerError)
			return
		}
		if !production.IsValidLine(line) {
			line = "B01"
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape("Skift avslutat")), http.StatusSeeOther)
	})

	mux.HandleFunc("POST /shifts/{shiftId}/stops", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.TrimSpace(r.PostForm.Get("line"))
		if err := createStopForShift(r.Context(), pool, shiftID, r.PostForm); err != nil {
			log.Printf("create stop for shift %d: %v", shiftID, err)
			http.Error(w, "Kunde inte spara stopp: "+err.Error(), http.StatusBadRequest)
			return
		}
		respondStopMutation(w, r, line)
	})

	mux.HandleFunc("POST /shifts/{shiftId}/stops/{stopId}/end", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		stopID, err := parsePathInt64(r, "stopId")
		if err != nil {
			http.Error(w, "Ogiltigt stopp-ID", http.StatusBadRequest)
			return
		}
		_ = r.ParseForm()
		reason := strings.TrimSpace(r.PostForm.Get("reason"))

		line, err := closeStop(r.Context(), pool, shiftID, stopID, reason)
		if err != nil {
			log.Printf("end stop %d: %v", stopID, err)
			http.Error(w, "Kunde inte avsluta stopp", http.StatusInternalServerError)
			return
		}
		respondStopMutation(w, r, line)
	})

	mux.HandleFunc("POST /shifts/{shiftId}/stops/{stopId}/delete", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		stopID, err := parsePathInt64(r, "stopId")
		if err != nil {
			http.Error(w, "Ogiltigt stopp-ID", http.StatusBadRequest)
			return
		}
		line, err := deleteStop(r.Context(), pool, shiftID, stopID)
		if err != nil {
			log.Printf("delete stop %d: %v", stopID, err)
			http.Error(w, "Kunde inte ta bort stopp", http.StatusInternalServerError)
			return
		}
		respondStopMutation(w, r, line)
	})

	mux.HandleFunc("POST /shifts/{shiftId}/deviations", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		if err := createDeviationForShift(r.Context(), pool, shiftID, r.PostForm); err != nil {
			log.Printf("create deviation for shift %d: %v", shiftID, err)
			http.Error(w, "Kunde inte spara avvikelse: "+err.Error(), http.StatusBadRequest)
			return
		}

		if redir := safeRedirectPath(r.PostForm.Get("redirect"), ""); strings.HasPrefix(redir, "/batches") {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}

		data, err := loadTappningsRapportData(r.Context(), pool, shiftID)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if err := docs.renderTapprapportBody(w, data); err != nil {
			log.Printf("render tapprapport after deviation change %d: %v", shiftID, err)
			http.Error(w, "Kunde inte rendera dokumentinnehåll", http.StatusInternalServerError)
		}
	})

	mux.HandleFunc("POST /shifts/{shiftId}/deviations/{devId}/delete", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		devID, err := parsePathInt64(r, "devId")
		if err != nil {
			http.Error(w, "Ogiltigt avvikelse-ID", http.StatusBadRequest)
			return
		}
		_ = r.ParseForm()
		if _, err := pool.Exec(r.Context(), `DELETE FROM deviations WHERE id = $1 AND shift_id = $2`, devID, shiftID); err != nil {
			log.Printf("delete deviation %d: %v", devID, err)
			http.Error(w, "Kunde inte ta bort avvikelse", http.StatusInternalServerError)
			return
		}
		if redir := safeRedirectPath(r.PostForm.Get("redirect"), ""); strings.HasPrefix(redir, "/batches") {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}
		data, err := loadTappningsRapportData(r.Context(), pool, shiftID)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if err := docs.renderTapprapportBody(w, data); err != nil {
			log.Printf("render tapprapport after deviation change %d: %v", shiftID, err)
			http.Error(w, "Kunde inte rendera dokumentinnehåll", http.StatusInternalServerError)
		}
	})

	// Active shift absences (Op1 or admin): add/update or remove entries in shifts.data.absences
	mux.HandleFunc("POST /shifts/{shiftId}/absences", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !canManageShiftAbsences(r) {
			http.Error(w, "Åtkomst nekad — endast Op1 eller administratör kan ändra frånvaro på skift.", http.StatusForbidden)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		var payload struct {
			StaffID int64  `json:"staff_id"`
			Name    string `json:"name"`
			Reason  string `json:"reason"`
			Note    string `json:"note"`
		}
		var redirectTarget string
		if isJSONRequest(r) {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltig JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
				return
			}
			if rawID := strings.TrimSpace(r.PostForm.Get("staff_id")); rawID != "" {
				parsed, err := strconv.ParseInt(rawID, 10, 64)
				if err != nil || parsed <= 0 {
					http.Error(w, "Ogiltigt staff_id", http.StatusBadRequest)
					return
				}
				payload.StaffID = parsed
			}
			payload.Name = strings.TrimSpace(r.PostForm.Get("name"))
			payload.Reason = firstNonEmpty(r.PostForm.Get("reason"), r.PostForm.Get("absence_reason"))
			payload.Note = strings.TrimSpace(r.PostForm.Get("note"))
			redirectTarget = r.PostForm.Get("redirect")
		}

		updated, statusCode, err := upsertActiveShiftAbsence(r.Context(), pool, shiftID, production.ShiftAbsence{
			StaffID: payload.StaffID,
			Name:    payload.Name,
			Reason:  payload.Reason,
			Note:    payload.Note,
		})
		if err != nil {
			if isJSONRequest(r) || strings.Contains(r.Header.Get("Accept"), "application/json") {
				writeJSONError(w, statusCode, err.Error())
				return
			}
			http.Error(w, err.Error(), statusCode)
			return
		}
		if isJSONRequest(r) || strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeJSON(w, http.StatusOK, map[string]any{"absences": updated})
			return
		}
		if redir := safeRedirectPath(redirectTarget, ""); strings.HasPrefix(redir, "/batches") || strings.HasPrefix(redir, "/shifts") {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	handleDeleteShiftAbsence := func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		staffID, err := parsePathInt64(r, "staffId")
		if err != nil {
			http.Error(w, "Ogiltigt personal-ID", http.StatusBadRequest)
			return
		}
		if !canManageShiftAbsences(r) {
			http.Error(w, "Åtkomst nekad — endast Op1 eller administratör kan ändra frånvaro på skift.", http.StatusForbidden)
			return
		}
		if !requireShiftAccess(w, r, pool, shiftID) {
			return
		}
		_ = r.ParseForm()
		updated, statusCode, err := removeActiveShiftAbsence(r.Context(), pool, shiftID, staffID)
		if err != nil {
			if isJSONRequest(r) || strings.Contains(r.Header.Get("Accept"), "application/json") {
				writeJSONError(w, statusCode, err.Error())
				return
			}
			http.Error(w, err.Error(), statusCode)
			return
		}
		if isJSONRequest(r) || strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeJSON(w, http.StatusOK, map[string]any{"absences": updated})
			return
		}
		if redir := safeRedirectPath(r.PostForm.Get("redirect"), ""); strings.HasPrefix(redir, "/batches") || strings.HasPrefix(redir, "/shifts") {
			http.Redirect(w, r, redir, http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("DELETE /shifts/{shiftId}/absences/{staffId}", handleDeleteShiftAbsence)
	mux.HandleFunc("POST /shifts/{shiftId}/absences/{staffId}/delete", handleDeleteShiftAbsence)

	mux.HandleFunc("GET /shifts/{shiftId}/events", guardShiftAccess(pool, makeShiftEventsHandler(hub, 25*time.Second)))
}

func respondStopMutation(w http.ResponseWriter, r *http.Request, line string) {
	if !production.IsValidLine(line) {
		line = production.DefaultLine
	}
	if r.Header.Get("X-Offline-Replay") == "true" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	target := fmt.Sprintf("/batches?line=%s", url.QueryEscape(line))
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func makeShiftEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		serveSSETopic(w, r, "shift-updated", heartbeat, func() (<-chan struct{}, func()) {
			return hub.SubscribeShift(shiftID)
		})
	}
}

func createActiveShift(ctx context.Context, pool *pgxpool.Pool, line, shiftType string, crew production.ShiftCrew, absences []production.ShiftAbsence) (int64, error) {
	now := swedishNow()
	dateStr := now.Format("2006-01-02")
	shiftRef := production.BuildShiftRef(line, shiftType, now)

	if absences == nil {
		absences = []production.ShiftAbsence{}
	}

	payload := map[string]any{
		"date":       dateStr,
		"shift_type": shiftType,
		"crew":       crew,
		"absences":   absences,
		"comment":    "",
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("marshal shift data: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingID int64
	err = tx.QueryRow(ctx, `SELECT id FROM shifts WHERE line = $1 AND status = 'active'`, line).Scan(&existingID)
	if err == nil {
		return 0, fmt.Errorf("linje %s har redan ett aktivt skift (#%d)", line, existingID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("check active shift: %w", err)
	}

	var shiftID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO shifts (line, shift_team, status, shift_ref, started_at, data)
		 VALUES ($1, $2, 'active', $3, NOW(), $4::jsonb)
		 RETURNING id`,
		line,
		shiftType,
		shiftRef,
		string(rawJSON),
	).Scan(&shiftID)
	if err != nil {
		return 0, fmt.Errorf("insert shift: %w", err)
	}

	// Spawn blocking shift_start checklist(s) in PostgreSQL (incl. any shift_type-specific templates).
	if _, err := tx.Exec(
		ctx,
		`SELECT spawn_checklists_for_event('shift_start', $1, $2, NULL, NULL, jsonb_build_object('shift_type', $3::text))`,
		line, shiftID, shiftType,
	); err != nil {
		return 0, fmt.Errorf("spawn shift_start checklists: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit shift: %w", err)
	}
	return shiftID, nil
}

func patchShiftData(ctx context.Context, pool *pgxpool.Pool, shiftID int64, values url.Values) error {
	var raw []byte
	err := pool.QueryRow(ctx, `SELECT data FROM shifts WHERE id = $1`, shiftID).Scan(&raw)
	if err != nil {
		return err
	}

	data := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &data)
	}

	crew := extractShiftCrew(data, nil)
	if values.Has("crew_p01") {
		crew.P01 = strings.TrimSpace(values.Get("crew_p01"))
	}
	if values.Has("crew_p02") {
		crew.P02 = strings.TrimSpace(values.Get("crew_p02"))
	}
	if values.Has("crew_p03") {
		crew.P03 = strings.TrimSpace(values.Get("crew_p03"))
	}
	if values.Has("crew_p04") {
		crew.P04 = strings.TrimSpace(values.Get("crew_p04"))
	}
	if values.Has("crew_mixer") {
		crew.Mixer = strings.TrimSpace(values.Get("crew_mixer"))
	}
	if values.Has("crew_warehouse") {
		crew.Warehouse = strings.TrimSpace(values.Get("crew_warehouse"))
	}
	if values.Has("crew_absent") {
		crew.Absent = strings.TrimSpace(values.Get("crew_absent"))
	}
	data["crew"] = crew

	// Startup check inline edits from tapprapport.html write directly to checklists (only falling back to
	// legacy shifts.data->'checklist' for historical pre-migration shifts without a shift_start checklist row).
	chkPatch := map[string]string{}
	if values.Has("chk_cip") {
		chkPatch["cipCheck"] = normalizeOkValue(values.Get("chk_cip"))
	}
	if values.Has("chk_des_filler") {
		chkPatch["desFiller"] = normalizeOkValue(values.Get("chk_des_filler"))
	}
	if values.Has("chk_fill_level") {
		chkPatch["fillLevel"] = normalizeOkValue(values.Get("chk_fill_level"))
	}
	if values.Has("chk_date_marker") {
		chkPatch["dateMarker"] = normalizeOkValue(values.Get("chk_date_marker"))
	}
	if values.Has("chk_rinser_type") {
		chkPatch["rinserType"] = normalizeOkValue(values.Get("chk_rinser_type"))
	}
	if values.Has("chk_refractometer") {
		chkPatch["refractometer"] = normalizeOkValue(values.Get("chk_refractometer"))
	}

	if len(chkPatch) > 0 {
		patchJSON, mErr := json.Marshal(chkPatch)
		if mErr != nil {
			return fmt.Errorf("marshal checklist patch: %w", mErr)
		}
		tag, err := pool.Exec(
			ctx,
			`UPDATE checklists
			 SET responses = COALESCE(responses, '{}'::jsonb) || $2::jsonb,
			     updated_at = NOW()
			 WHERE shift_id = $1 AND category = 'shift_start'`,
			shiftID, string(patchJSON),
		)
		if err != nil {
			return fmt.Errorf("update shift_start checklist: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// Historical shift without a checklists row: keep inline A4 editing working via legacy shifts.data->'checklist'.
			chk := extractShiftChecklist(data)
			if v, ok := chkPatch["cipCheck"]; ok {
				chk.CIPCheck = v
			}
			if v, ok := chkPatch["desFiller"]; ok {
				chk.DesFiller = v
			}
			if v, ok := chkPatch["fillLevel"]; ok {
				chk.FillLevel = v
			}
			if v, ok := chkPatch["dateMarker"]; ok {
				chk.DateMarker = v
			}
			if v, ok := chkPatch["rinserType"]; ok {
				chk.RinserType = v
			}
			if v, ok := chkPatch["refractometer"]; ok {
				chk.Refractometer = v
			}
			data["checklist"] = chk
		}
	}

	if values.Has("brix_cal_status") || values.Has("brix_cal_sign") {
		brixCal := extractBrixCal(data, crew.P01)
		if values.Has("brix_cal_status") {
			brixCal.Status = normalizeOkValue(values.Get("brix_cal_status"))
		}
		if values.Has("brix_cal_sign") {
			brixCal.Signature = strings.TrimSpace(values.Get("brix_cal_sign"))
		}
		data["brixCalibration"] = brixCal
	}

	updated, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal shift patch: %w", err)
	}
	_, err = pool.Exec(ctx, `UPDATE shifts SET data = $2::jsonb WHERE id = $1`, shiftID, string(updated))
	return err
}

func closeShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64, comment string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Close any active open stop on this shift first.
	nowHm := swedishNow().Format("15:04")
	_, err = tx.Exec(
		ctx,
		`UPDATE stops
		 SET ended_at = NOW(),
		     duration_min = GREATEST(0, ROUND(EXTRACT(EPOCH FROM (NOW() - started_at)) / 60.0))::int,
		     extra = extra || jsonb_build_object('Stop', $2::text)
		 WHERE shift_id = $1 AND ended_at IS NULL AND COALESCE(extra->>'Stop', '') = ''`,
		shiftID,
		nowHm,
	)
	if err != nil {
		return fmt.Errorf("close active shift stops: %w", err)
	}

	_, err = tx.Exec(
		ctx,
		`UPDATE shifts
		 SET status = 'closed',
		     ended_at = NOW(),
		     data = CASE WHEN $2 <> '' THEN data || jsonb_build_object('comment', $2::text) ELSE data END
		 WHERE id = $1`,
		shiftID,
		comment,
	)
	if err != nil {
		return fmt.Errorf("close shift: %w", err)
	}

	return tx.Commit(ctx)
}

type stopInput struct {
	BatchID     *int64
	MachineID   *int64
	StopType    string
	Reason      string
	StartTime   string
	EndedAt     *time.Time
	DurationMin *int
	ClientID    *string
	ExtraJSON   []byte
}

func buildStopInput(values url.Values, now time.Time) (stopInput, error) {
	stopType := strings.TrimSpace(values.Get("stop_type"))
	if stopType == "" {
		stopType = "Tekniskt"
	}
	reason := strings.TrimSpace(values.Get("reason"))
	bancoArt := strings.TrimSpace(values.Get("banco_art"))
	startHm := strings.TrimSpace(values.Get("start_time"))
	stopHm := strings.TrimSpace(values.Get("stop_time"))

	if startHm == "" {
		startHm = now.Format("15:04")
	}

	var batchID *int64
	if raw := strings.TrimSpace(values.Get("batch_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			batchID = &id
		}
	}
	var machineID *int64
	if raw := strings.TrimSpace(values.Get("machine_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			machineID = &id
		}
	}

	var endedAt *time.Time
	var durationMin *int
	extra := map[string]any{
		"Type":      stopType,
		"Start":     startHm,
		"Banco_Art": bancoArt,
		"Date":      now.Format("2006-01-02"),
	}

	if stopHm != "" {
		t := now
		endedAt = &t
		extra["Stop"] = stopHm
		if durStr, mins, ok := production.CalcHmDiff(startHm, stopHm); ok {
			durationMin = &mins
			extra["Duration"] = durStr
		} else {
			zero := 0
			durationMin = &zero
		}
	}

	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return stopInput{}, fmt.Errorf("marshal stop extra: %w", err)
	}

	var clientID *string
	if cid := strings.TrimSpace(values.Get("client_id")); cid != "" && len(cid) <= 128 {
		clientID = &cid
	}

	return stopInput{
		BatchID:     batchID,
		MachineID:   machineID,
		StopType:    stopType,
		Reason:      reason,
		StartTime:   startHm,
		EndedAt:     endedAt,
		DurationMin: durationMin,
		ClientID:    clientID,
		ExtraJSON:   extraJSON,
	}, nil
}

func createStopForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64, values url.Values) error {
	in, err := buildStopInput(values, swedishNow())
	if err != nil {
		return err
	}

	_, err = pool.Exec(
		ctx,
		`INSERT INTO stops (batch_id, shift_id, machine_id, started_at, ended_at, duration_min, reason, stop_type, extra, client_id)
		 VALUES ($1, $2, $3, NOW(), $4, $5, $6, $7, $8::jsonb, $9)
		 ON CONFLICT (client_id) DO NOTHING`,
		in.BatchID,
		shiftID,
		in.MachineID,
		in.EndedAt,
		in.DurationMin,
		nullableStr(in.Reason),
		in.StopType,
		string(in.ExtraJSON),
		in.ClientID,
	)
	if err != nil {
		return fmt.Errorf("insert stop: %w", err)
	}
	return nil
}

func closeStop(ctx context.Context, pool *pgxpool.Pool, shiftID, stopID int64, reason string) (string, error) {
	nowHm := swedishNow().Format("15:04")
	var startHm string
	var line string
	err := pool.QueryRow(
		ctx,
		`SELECT COALESCE(NULLIF(LEFT(st.extra->>'Start', 5), ''), to_char(st.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')),
		        COALESCE(s.line, 'B01')
		 FROM stops st
		 JOIN shifts s ON s.id = st.shift_id
		 WHERE st.id = $1 AND st.shift_id = $2`,
		stopID,
		shiftID,
	).Scan(&startHm, &line)
	if err != nil {
		return "B01", err
	}

	durMin := 0
	if _, mins, ok := production.CalcHmDiff(startHm, nowHm); ok {
		durMin = mins
	}

	_, err = pool.Exec(
		ctx,
		`UPDATE stops
		 SET ended_at = NOW(),
		     duration_min = $3,
		     reason = COALESCE(NULLIF($4, ''), reason),
		     extra = extra || jsonb_build_object('Stop', $5::text)
		 WHERE id = $1 AND shift_id = $2`,
		stopID,
		shiftID,
		durMin,
		reason,
		nowHm,
	)
	return line, err
}

func deleteStop(ctx context.Context, pool *pgxpool.Pool, shiftID, stopID int64) (string, error) {
	var line string
	_ = pool.QueryRow(ctx, `SELECT COALESCE(line, 'B01') FROM shifts WHERE id = $1`, shiftID).Scan(&line)
	_, err := pool.Exec(ctx, `DELETE FROM stops WHERE id = $1 AND shift_id = $2`, stopID, shiftID)
	return line, err
}

func createDeviationForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64, values url.Values) error {
	desc := strings.TrimSpace(values.Get("description"))
	if desc == "" {
		return errors.New("Beskrivning krävs.")
	}
	bancoArt := strings.TrimSpace(values.Get("banco_art"))
	signedBy := strings.TrimSpace(values.Get("signed_by"))
	extra := map[string]any{
		"Banco_Art": bancoArt,
		"Fault":     desc,
		"Signed_By": signedBy,
	}
	if amtRaw := strings.TrimSpace(values.Get("amount")); amtRaw != "" {
		if amt, err := strconv.Atoi(amtRaw); err == nil {
			extra["Amount"] = amt
		}
	}
	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	_, err = pool.Exec(
		ctx,
		`INSERT INTO deviations (shift_id, reported_by, description, status, extra)
		 VALUES ($1, $2, $3, 'open', $4::jsonb)`,
		shiftID,
		nullableStr(signedBy),
		desc,
		string(extraJSON),
	)
	return err
}

func loadTappningsRapportData(ctx context.Context, pool *pgxpool.Pool, shiftID int64) (views.TappningsRapportData, error) {
	var out views.TappningsRapportData

	staffMap, staffNames, err := queryStaffLookup(ctx, pool)
	if err != nil {
		return out, err
	}
	out.StaffNames = staffNames

	shift, err := queryShiftByID(ctx, pool, shiftID, staffMap)
	if err != nil {
		return out, err
	}
	out.Shift = shift

	batches, err := queryBatchesForShift(ctx, pool, shiftID)
	if err != nil {
		return out, err
	}
	out.Batches = batches

	total := 0
	for _, b := range batches {
		sc := b.StartCount
		ec, _ := strconv.Atoi(strings.TrimSpace(b.StopCount))
		if ec == 0 {
			ec, _ = strconv.Atoi(strings.TrimSpace(b.ProducedUnits))
		}
		if ec > sc {
			total += ec - sc
		}
	}
	out.TotalProduced = total

	stops, err := queryStopsForShift(ctx, pool, shiftID)
	if err != nil {
		return out, err
	}
	out.Stops = stops

	devs, err := queryDeviationsForShift(ctx, pool, shiftID)
	if err != nil {
		return out, err
	}
	out.Deviations = devs

	return out, nil
}

func queryStaffLookup(ctx context.Context, pool *pgxpool.Pool) (map[string]string, []string, error) {
	rows, err := pool.Query(ctx, `SELECT id, personal_id, name, active FROM staff ORDER BY name`)
	if err != nil {
		return nil, nil, fmt.Errorf("query staff: %w", err)
	}
	defer rows.Close()

	lookup := make(map[string]string)
	var activeNames []string
	for rows.Next() {
		var id int64
		var pid, name string
		var active bool
		if err := rows.Scan(&id, &pid, &name, &active); err != nil {
			return nil, nil, err
		}
		lookup[strconv.FormatInt(id, 10)] = name
		if pid != "" {
			lookup[pid] = name
		}
		if active {
			activeNames = append(activeNames, name)
		}
	}
	return lookup, activeNames, rows.Err()
}

const shiftSelectSQL = `
	SELECT
		s.id,
		COALESCE(NULLIF(s.shift_ref, ''), COALESCE(s.legacy_id, s.id::text)),
		COALESCE(s.line, ''),
		COALESCE(s.shift_team, ''),
		s.status,
		to_char(s.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'),
		s.data,
		sc.responses,
		COALESCE(sc.completed_by, '')
	FROM shifts s
	LEFT JOIN LATERAL (
		SELECT responses, completed_by
		FROM v_shift_startup_checklist
		WHERE shift_id = s.id
		ORDER BY checklist_id DESC
		LIMIT 1
	) sc ON TRUE
`

func queryActiveShiftForLine(ctx context.Context, pool *pgxpool.Pool, line string, staffMap map[string]string) (*views.ShiftSummary, error) {
	var s views.ShiftSummary
	var rawData, startupResp []byte
	var startedDate, startupBy string
	err := pool.QueryRow(ctx, shiftSelectSQL+` WHERE s.line = $1 AND s.status = 'active' LIMIT 1`, line).Scan(
		&s.ID, &s.ShiftRef, &s.Line, &s.ShiftType, &s.Status, &startedDate, &rawData, &startupResp, &startupBy,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	populateShiftFromJSON(&s, startedDate, rawData, startupResp, startupBy, staffMap)
	return &s, nil
}

func queryShiftByID(ctx context.Context, pool *pgxpool.Pool, shiftID int64, staffMap map[string]string) (views.ShiftSummary, error) {
	var s views.ShiftSummary
	var rawData, startupResp []byte
	var startedDate, startupBy string
	err := pool.QueryRow(ctx, shiftSelectSQL+` WHERE s.id = $1`, shiftID).Scan(
		&s.ID, &s.ShiftRef, &s.Line, &s.ShiftType, &s.Status, &startedDate, &rawData, &startupResp, &startupBy,
	)
	if err != nil {
		return s, err
	}

	populateShiftFromJSON(&s, startedDate, rawData, startupResp, startupBy, staffMap)
	return s, nil
}

func populateShiftFromJSON(s *views.ShiftSummary, startedDate string, rawData, startupChecklistResp []byte, startupCompletedBy string, staffMap map[string]string) {
	data := map[string]any{}
	if len(rawData) > 0 {
		_ = json.Unmarshal(rawData, &data)
	}
	s.Date = firstNonEmpty(strField(data, "date"), strField(data, "Date"), startedDate)
	if s.ShiftType == "" {
		s.ShiftType = firstNonEmpty(strField(data, "shift_type"), strField(data, "Shift_Type"))
	}
	if s.Line == "" {
		s.Line = strField(data, "Line")
	}
	s.Crew = extractShiftCrew(data, staffMap)
	s.Absences = extractShiftAbsences(data)
	s.Checklist = extractShiftChecklistWithFallback(startupChecklistResp, data)
	s.BrixCal = extractBrixCal(data, firstNonEmpty(startupCompletedBy, s.Crew.P01))
	if s.BrixCal.Status == "" && s.Checklist.Refractometer != "" {
		s.BrixCal.Status = s.Checklist.Refractometer
	}
	s.Comment = strField(data, "comment")
}

// checklistRespLookup reads a value from a checklist responses map using exact key first, then case-insensitive fallback.
func checklistRespLookup(resp map[string]any, keys ...string) string {
	if len(resp) == 0 {
		return ""
	}
	for _, k := range keys {
		if v := strField(resp, k); v != "" {
			return v
		}
	}
	for _, k := range keys {
		lk := strings.ToLower(k)
		for rk, rv := range resp {
			if strings.ToLower(rk) == lk {
				if s := strings.TrimSpace(fmt.Sprintf("%v", rv)); s != "" && s != "<nil>" {
					return s
				}
			}
		}
	}
	return ""
}

// extractShiftChecklistWithFallback reads startup checks from v_shift_startup_checklist.responses
// first, falling back to legacy shifts.data->'checklist' for historical shifts.
func extractShiftChecklistWithFallback(startupResp []byte, shiftData map[string]any) production.ShiftChecklist {
	legacy := extractShiftChecklist(shiftData)
	if len(startupResp) <= 2 {
		return legacy
	}
	var resp map[string]any
	if err := json.Unmarshal(startupResp, &resp); err != nil || len(resp) == 0 {
		return legacy
	}
	return production.ShiftChecklist{
		CIPCheck:      firstNonEmpty(checklistRespLookup(resp, "cipCheck"), legacy.CIPCheck),
		DesFiller:     firstNonEmpty(checklistRespLookup(resp, "desFiller"), legacy.DesFiller),
		FillLevel:     firstNonEmpty(checklistRespLookup(resp, "fillLevel"), legacy.FillLevel),
		DateMarker:    firstNonEmpty(checklistRespLookup(resp, "dateMarker"), legacy.DateMarker),
		RinserType:    firstNonEmpty(checklistRespLookup(resp, "rinserType"), legacy.RinserType),
		Refractometer: firstNonEmpty(checklistRespLookup(resp, "refractometer"), legacy.Refractometer),
	}
}

func queryRecentShifts(ctx context.Context, pool *pgxpool.Pool, staffMap map[string]string) ([]views.ShiftSummary, error) {
	rows, err := pool.Query(
		ctx,
		shiftSelectSQL+` ORDER BY (s.status = 'active') DESC, s.started_at DESC, COALESCE(s.data->>'Date', '') DESC, s.id DESC LIMIT 20`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.ShiftSummary
	for rows.Next() {
		var s views.ShiftSummary
		var rawData, startupResp []byte
		var startedDate, startupBy string
		if err := rows.Scan(&s.ID, &s.ShiftRef, &s.Line, &s.ShiftType, &s.Status, &startedDate, &rawData, &startupResp, &startupBy); err != nil {
			return nil, err
		}
		populateShiftFromJSON(&s, startedDate, rawData, startupResp, startupBy, staffMap)
		list = append(list, s)
	}
	return list, rows.Err()
}

func queryStopsForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64) ([]views.StopRow, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			st.id,
			COALESCE(st.shift_id, 0),
			COALESCE(st.batch_id, 0),
			COALESCE(st.machine_id, 0),
			COALESCE(m.name, st.extra->>'Machine', ''),
			COALESCE(st.extra->>'Banco_Art', ''),
			COALESCE(NULLIF(st.stop_type, ''), st.extra->>'Type', ''),
			COALESCE(NULLIF(st.reason, ''), st.extra->>'Cause', ''),
			COALESCE(st.comment, ''),
			COALESCE(NULLIF(LEFT(st.extra->>'Start', 5), ''), to_char(st.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')),
			COALESCE(NULLIF(LEFT(st.extra->>'Stop', 5), ''), COALESCE(to_char(st.ended_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI'), '')),
			COALESCE(st.duration_min::text, ''),
			(st.ended_at IS NULL AND COALESCE(st.extra->>'Stop', '') = ''),
			COALESCE((st.extra->>'auto_logged')::boolean, FALSE),
			COALESCE(st.extra->>'Duration', '')
		 FROM stops st
		 LEFT JOIN machines m ON m.id = st.machine_id
		 WHERE st.shift_id = $1
		 ORDER BY st.started_at DESC, st.id DESC`,
		shiftID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.StopRow
	for rows.Next() {
		var s views.StopRow
		var rawDur string
		if err := rows.Scan(
			&s.ID,
			&s.ShiftID,
			&s.BatchID,
			&s.MachineID,
			&s.MachineName,
			&s.BancoArt,
			&s.StopType,
			&s.Reason,
			&s.Comment,
			&s.StartTime,
			&s.StopTime,
			&s.DurationMin,
			&s.Active,
			&s.AutoLogged,
			&rawDur,
		); err != nil {
			return nil, err
		}
		if s.DurationMin == "" && rawDur != "" {
			if _, mins, ok := production.CalcHmDiff("00:00", rawDur); ok {
				s.DurationMin = strconv.Itoa(mins)
			}
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

func queryDeviationsForShift(ctx context.Context, pool *pgxpool.Pool, shiftID int64) ([]views.DeviationRow, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			id,
			COALESCE(shift_id, 0),
			COALESCE(extra->>'Banco_Art', ''),
			COALESCE(NULLIF(description, ''), extra->>'Fault', ''),
			COALESCE(extra->>'Amount', ''),
			COALESCE(NULLIF(reported_by, ''), extra->>'Signed_By', ''),
			COALESCE(extra->>'signature', ''),
			COALESCE(status, 'open')
		 FROM deviations
		 WHERE shift_id = $1
		 ORDER BY reported_at ASC, id ASC`,
		shiftID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.DeviationRow
	for rows.Next() {
		var d views.DeviationRow
		if err := rows.Scan(
			&d.ID,
			&d.ShiftID,
			&d.BancoArt,
			&d.Description,
			&d.Amount,
			&d.SignedBy,
			&d.Signature,
			&d.Status,
		); err != nil {
			return nil, err
		}
		if strings.HasPrefix(d.SignedBy, "data:image/") && d.Signature == "" {
			d.Signature = d.SignedBy
			d.SignedBy = ""
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func queryLineMachines(ctx context.Context, pool *pgxpool.Pool, line string) ([]views.MachineOption, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id, maskin_id, name FROM machines WHERE line = $1 ORDER BY name`,
		line,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.MachineOption
	for rows.Next() {
		var m views.MachineOption
		if err := rows.Scan(&m.ID, &m.MaskinID, &m.Name); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

func extractShiftCrew(data map[string]any, staffMap map[string]string) production.ShiftCrew {
	resolve := func(raw string) string {
		s := strings.TrimSpace(raw)
		if s == "" || staffMap == nil {
			return s
		}
		if name, ok := staffMap[s]; ok {
			return name
		}
		return s
	}

	if sub, ok := data["crew"].(map[string]any); ok {
		return production.ShiftCrew{
			P01:       resolve(strField(sub, "p01")),
			P02:       resolve(strField(sub, "p02")),
			P03:       resolve(strField(sub, "p03")),
			P04:       resolve(strField(sub, "p04")),
			Mixer:     resolve(strField(sub, "mixer")),
			Warehouse: resolve(strField(sub, "warehouse")),
			Absent:    resolve(strField(sub, "absent")),
		}
	}

	// Fallback to migrated legacy keys (P01, P02, P03, P04, Mixer, Warehouse)
	return production.ShiftCrew{
		P01:       resolve(strField(data, "P01")),
		P02:       resolve(strField(data, "P02")),
		P03:       resolve(strField(data, "P03")),
		P04:       resolve(strField(data, "P04")),
		Mixer:     resolve(strField(data, "Mixer")),
		Warehouse: resolve(strField(data, "Warehouse")),
	}
}

func extractShiftChecklist(data map[string]any) production.ShiftChecklist {
	if sub, ok := data["checklist"].(map[string]any); ok {
		return production.ShiftChecklist{
			CIPCheck:      normalizeOkValue(strField(sub, "cipCheck")),
			DesFiller:     normalizeOkValue(strField(sub, "desFiller")),
			FillLevel:     normalizeOkValue(strField(sub, "fillLevel")),
			DateMarker:    normalizeOkValue(strField(sub, "dateMarker")),
			RinserType:    normalizeOkValue(strField(sub, "rinserType")),
			Refractometer: normalizeOkValue(strField(sub, "refractometer")),
		}
	}

	// Fallback to migrated legacy keys (CIP_Check, Des_Filler, Fill_Level, Date_Marker, RinserType, Refractometer)
	return production.ShiftChecklist{
		CIPCheck:      normalizeOkValue(strField(data, "CIP_Check")),
		DesFiller:     normalizeOkValue(strField(data, "Des_Filler")),
		FillLevel:     normalizeOkValue(strField(data, "Fill_Level")),
		DateMarker:    normalizeOkValue(strField(data, "Date_Marker")),
		RinserType:    normalizeOkValue(strField(data, "RinserType")),
		Refractometer: normalizeOkValue(strField(data, "Refractometer")),
	}
}

func extractBrixCal(data map[string]any, fallbackSign string) views.BrixCalibration {
	if sub, ok := data["brixCalibration"].(map[string]any); ok {
		return views.BrixCalibration{
			Status:    firstNonEmpty(normalizeOkValue(strField(sub, "status")), "OK"),
			Signature: firstNonEmpty(strField(sub, "signature"), fallbackSign),
		}
	}
	return views.BrixCalibration{
		Status:    firstNonEmpty(normalizeOkValue(strField(data, "Refractometer")), "OK"),
		Signature: fallbackSign,
	}
}

func extractShiftAbsences(data map[string]any) []production.ShiftAbsence {
	raw, ok := data["absences"]
	if !ok || raw == nil {
		return []production.ShiftAbsence{}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return []production.ShiftAbsence{}
	}
	var out []production.ShiftAbsence
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return []production.ShiftAbsence{}
	}
	return out
}

func canManageShiftAbsences(r *http.Request) bool {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		return false
	}
	return u.IsAdminUser() || strings.EqualFold(strings.TrimSpace(u.Role), "op1")
}

func formatAbsencesSummary(ctx context.Context, q dbQuerier, absences []production.ShiftAbsence) string {
	if len(absences) == 0 {
		return ""
	}
	labels := map[string]string{}
	if opts, err := ListLookupOptions(ctx, q, lookupCategoryAbsenceReason); err == nil {
		for _, o := range opts {
			labels[o.Code] = o.Label
		}
	}
	parts := make([]string, 0, len(absences))
	for _, a := range absences {
		lbl := firstNonEmpty(labels[a.Reason], a.Reason)
		if lbl != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", a.Name, lbl))
		} else {
			parts = append(parts, a.Name)
		}
	}
	return strings.Join(parts, ", ")
}

func upsertActiveShiftAbsence(ctx context.Context, pool *pgxpool.Pool, shiftID int64, entry production.ShiftAbsence) ([]production.ShiftAbsence, int, error) {
	entry.Reason = strings.ToLower(strings.TrimSpace(entry.Reason))
	entry.Note = strings.TrimSpace(entry.Note)
	entry.Name = strings.TrimSpace(entry.Name)
	if entry.Reason == "" {
		return nil, http.StatusBadRequest, errors.New("frånvaroorsak krävs")
	}
	if _, err := lookupOptionLabel(ctx, pool, lookupCategoryAbsenceReason, entry.Reason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, http.StatusBadRequest, fmt.Errorf("ogiltig frånvaroorsak: %q", entry.Reason)
		}
		return nil, http.StatusInternalServerError, fmt.Errorf("validate absence reason: %w", err)
	}
	if entry.StaffID > 0 && entry.Name == "" {
		if err := pool.QueryRow(ctx, `SELECT name FROM staff WHERE id = $1`, entry.StaffID).Scan(&entry.Name); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, http.StatusNotFound, errors.New("anställd hittades inte")
			}
			return nil, http.StatusInternalServerError, fmt.Errorf("lookup staff %d: %w", entry.StaffID, err)
		}
	}
	if entry.Name == "" {
		return nil, http.StatusBadRequest, errors.New("staff_id eller namn krävs")
	}

	var status string
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT status, data FROM shifts WHERE id = $1`, shiftID).Scan(&status, &raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, http.StatusNotFound, errors.New("skift hittades inte")
		}
		return nil, http.StatusInternalServerError, err
	}
	if status != "active" {
		return nil, http.StatusConflict, errors.New("kan endast ändra frånvaro på ett aktivt skift")
	}

	data := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &data)
	}
	absences := extractShiftAbsences(data)
	replaced := false
	for i := range absences {
		if entry.StaffID > 0 && absences[i].StaffID == entry.StaffID {
			absences[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		absences = append(absences, entry)
	}
	data["absences"] = absences

	crew := extractShiftCrew(data, nil)
	crew.Absent = formatAbsencesSummary(ctx, pool, absences)
	data["crew"] = crew

	updatedJSON, err := json.Marshal(data)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("marshal shift absences: %w", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE shifts SET data = $2::jsonb WHERE id = $1`, shiftID, string(updatedJSON)); err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("save shift absences: %w", err)
	}
	return absences, http.StatusOK, nil
}

func removeActiveShiftAbsence(ctx context.Context, pool *pgxpool.Pool, shiftID, staffID int64) ([]production.ShiftAbsence, int, error) {
	var status string
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT status, data FROM shifts WHERE id = $1`, shiftID).Scan(&status, &raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, http.StatusNotFound, errors.New("skift hittades inte")
		}
		return nil, http.StatusInternalServerError, err
	}
	if status != "active" {
		return nil, http.StatusConflict, errors.New("kan endast ändra frånvaro på ett aktivt skift")
	}

	data := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &data)
	}
	existing := extractShiftAbsences(data)
	filtered := make([]production.ShiftAbsence, 0, len(existing))
	for _, a := range existing {
		if a.StaffID == staffID {
			continue
		}
		filtered = append(filtered, a)
	}
	data["absences"] = filtered

	crew := extractShiftCrew(data, nil)
	crew.Absent = formatAbsencesSummary(ctx, pool, filtered)
	data["crew"] = crew

	updatedJSON, err := json.Marshal(data)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("marshal shift absences: %w", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE shifts SET data = $2::jsonb WHERE id = $1`, shiftID, string(updatedJSON)); err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("save shift absences: %w", err)
	}
	return filtered, http.StatusOK, nil
}
