package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/format"
	"substrum/internal/production"
	"substrum/views"
)

const lookupCategoryAbsenceReason = "absence_reason"

// ShiftTemplate mirrors a row in PostgreSQL shift_templates.
type ShiftTemplate struct {
	Code  string           `json:"code"`
	Name  string           `json:"name"`
	Color string           `json:"color"`
	Slots map[string]int64 `json:"slots"`
}

// StampPeriodRequest configures multi-week Mon–Fri shift stamping from shift_templates.
type StampPeriodRequest struct {
	Line            string `json:"line"`
	StartWeek       string `json:"start_week"` // YYYY-Www or Monday YYYY-MM-DD
	Weeks           int    `json:"weeks"`      // 1..8
	FMTemplate      string `json:"fm_template"`
	EMTemplate      string `json:"em_template"`
	AlternateWeekly bool   `json:"alternate_weekly"`
	DAGTemplate     string `json:"dag_template"`
}

// StampVacantSlot reports a slot that StampPeriod left vacant due to an existing absence or conflict.
type StampVacantSlot struct {
	WorkDate    string `json:"work_date"`
	Line        string `json:"line"`
	ShiftType   string `json:"shift_type"`
	StationRole string `json:"station_role"`
	StaffID     int64  `json:"staff_id"`
	Reason      string `json:"reason"` // "absent" | "conflict"
}

// StampPeriodResult summarizes created, skipped, and vacant slots from StampPeriod.
type StampPeriodResult struct {
	CreatedCount int               `json:"created_count"`
	SkippedCount int               `json:"skipped_count"`
	VacantSlots  []StampVacantSlot `json:"vacant_slots"`
}

// AvailabilityStaffEntry represents one staff member in a grouped availability response.
type AvailabilityStaffEntry struct {
	StaffID      int64    `json:"staff_id"`
	PersonalID   string   `json:"personal_id"`
	Name         string   `json:"name"`
	Competencies []string `json:"competencies"`
	Status       string   `json:"status"`       // "available" | "scheduled" | "absent"
	StatusLabel  string   `json:"status_label"` // e.g. "B02 EM – Op1" or "Frånvarande: Sjuk"
}

// StaffAvailabilityResult groups active staff for a specific (work_date, station_role).
type StaffAvailabilityResult struct {
	WorkDate           string                   `json:"work_date"`
	StationRole        string                   `json:"station_role"`
	MatchingCompetency []AvailabilityStaffEntry `json:"matching_competency"`
	OtherAvailable     []AvailabilityStaffEntry `json:"other_available"`
	Unavailable        []AvailabilityStaffEntry `json:"unavailable"`
}

// PlannedShiftRoster is the single-query pre-fill payload loaded from staff_roster for Batchlogg.
type PlannedShiftRoster struct {
	Crew         production.ShiftCrew
	Absences     []production.ShiftAbsence
	TemplateCode string
	TemplateName string
	HasSchedule  bool
}

func registerStaffRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub) {
	// =========================================================================
	// Read-only views, SSE & queries (authenticated)
	// =========================================================================

	mux.HandleFunc("GET /staff", func(w http.ResponseWriter, r *http.Request) {
		tab := strings.TrimSpace(r.URL.Query().Get("tab"))
		switch tab {
		case "directory":
		case "templates", "builder":
			tab = "templates"
		default:
			tab = "schedule"
		}
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		if statusFilter != "all" && statusFilter != "inactive" {
			statusFilter = "active"
		}
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))
		warn := strings.TrimSpace(r.URL.Query().Get("warn"))
		builderDate := strings.TrimSpace(r.URL.Query().Get("date"))
		builderLine := strings.TrimSpace(r.URL.Query().Get("line"))
		builderShift := strings.TrimSpace(r.URL.Query().Get("shift"))

		data, err := loadStaffPlannerData(r.Context(), pool, tab, weekKey, q, statusFilter, flash, warn, builderDate, builderLine, builderShift, isRequestAdmin(r))
		if err != nil {
			log.Printf("load staff planner: %v", err)
			http.Error(w, "Databasfel vid laddning av Schema", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "staff-schedule-view" {
			renderComponent(w, r, "staff schedule content", views.StaffScheduleContent(data))
			return
		}
		renderComponent(w, r, "staff page", views.StaffPage(data))
	})

	mux.HandleFunc("GET /staff/events", makeScheduleEventsHandler(hub, 25*time.Second))

	mux.HandleFunc("GET /staff/schedule/grid", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		data, err := loadStaffPlannerData(r.Context(), pool, "schedule", weekKey, "", "active", "", "", "", "", "", isRequestAdmin(r))
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "staff schedule grid", views.StaffScheduleGrid(data))
	})

	mux.HandleFunc("GET /staff/builder/panel", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		if !production.IsValidShift(shiftType) {
			shiftType = "FM"
		}
		if len(dateStr) != 10 {
			dateStr = swedishNow().Format(format.ISOInputLayout)
		}
		modal, err := buildScheduleCellModalData(r.Context(), pool, weekKey, dateStr, line, shiftType, "#crew-builder-panel", "", "", isRequestAdmin(r))
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "crew builder panel", views.CrewBuilderPanel(modal))
	})

	mux.HandleFunc("GET /staff/schedule/cell", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, "#modal-root", "", "")
	})

	// HTMX partial used by Batchlogg ShiftStartWizard when switching FM/DAG/EM
	mux.HandleFunc("GET /batches/planned-crew", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		if !production.IsValidShift(shiftType) {
			shiftType = production.DefaultShiftType(swedishNow())
		}
		if scope.Restricted && scope.ShiftType != "" && !strings.EqualFold(shiftType, scope.ShiftType) {
			http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
			return
		}
		if len(dateStr) != 10 {
			dateStr = swedishNow().Format(format.ISOInputLayout)
		}
		roster, err := queryPlannedRosterForShift(r.Context(), pool, dateStr, line, shiftType)
		if err != nil {
			log.Printf("query planned roster (%s %s %s): %v", dateStr, line, shiftType, err)
		}
		renderComponent(w, r, "shift crew inputs", views.ShiftCrewInputs(roster.Crew, roster.Absences, roster.TemplateName, roster.HasSchedule))
	})

	// List shift_templates as JSON
	mux.HandleFunc("GET /staff/templates", func(w http.ResponseWriter, r *http.Request) {
		templates, err := listShiftTemplates(r.Context(), pool)
		if err != nil {
			log.Printf("list shift templates: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "Databasfel vid hämtning av skiftmallar")
			return
		}
		writeJSON(w, http.StatusOK, templates)
	})

	// Grouped availability query for (work_date, station_role)
	mux.HandleFunc("GET /staff/roster/availability", func(w http.ResponseWriter, r *http.Request) {
		workDate := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("work_date"), r.URL.Query().Get("date")))
		if _, err := time.Parse(format.ISOInputLayout, workDate); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Ogiltigt datum (förväntar YYYY-MM-DD)")
			return
		}
		roleRaw := strings.TrimSpace(r.URL.Query().Get("station_role"))
		role := ""
		if roleRaw != "" {
			norm, ok := production.NormalizeStationRole(roleRaw)
			if !ok {
				writeJSONError(w, http.StatusBadRequest, "Ogiltig roll")
				return
			}
			role = norm
		}
		res, err := queryStaffAvailability(r.Context(), pool, workDate, role)
		if err != nil {
			log.Printf("query staff availability (%s %s): %v", workDate, role, err)
			writeJSONError(w, http.StatusInternalServerError, "Databasfel vid tillgänglighetskontroll")
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	// =========================================================================
	// Admin-only: Shift Templates CRUD (never mutates existing staff_roster)
	// =========================================================================

	mux.Handle("POST /staff/templates", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tpl, err := parseShiftTemplateRequest(r, "")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := upsertShiftTemplate(r.Context(), pool, tpl)
		if err != nil {
			log.Printf("upsert shift template %q: %v", tpl.Code, err)
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
	})))

	mux.Handle("PUT /staff/templates/{code}", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		tpl, err := parseShiftTemplateRequest(r, code)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := upsertShiftTemplate(r.Context(), pool, tpl)
		if err != nil {
			log.Printf("update shift template %q: %v", code, err)
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
	})))

	mux.Handle("DELETE /staff/templates/{code}", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		if code == "" {
			writeJSONError(w, http.StatusBadRequest, "Mallkod saknas")
			return
		}
		tag, err := pool.Exec(r.Context(), `DELETE FROM shift_templates WHERE code = $1`, code)
		if err != nil {
			log.Printf("delete shift template %q: %v", code, err)
			writeJSONError(w, http.StatusInternalServerError, "Kunde inte ta bort skiftmall")
			return
		}
		if tag.RowsAffected() == 0 {
			writeJSONError(w, http.StatusNotFound, "Skiftmall hittades inte")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))

	// =========================================================================
	// Admin-only: Period Stamping (StampPeriod)
	// =========================================================================

	mux.Handle("POST /staff/roster/stamp", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := parseStampPeriodRequest(r)
		if err != nil {
			if wantsJSONResponse(r) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			params := url.Values{"tab": {"schedule"}, "warn": {err.Error()}}
			if wk := strings.TrimSpace(r.PostForm.Get("start_week")); wk != "" {
				params.Set("week", wk)
			}
			http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
			return
		}
		res, err := StampPeriod(r.Context(), pool, req)
		if err != nil {
			log.Printf("stamp period (%+v): %v", req, err)
			if wantsJSONResponse(r) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			params := url.Values{"tab": {"schedule"}, "week": {req.StartWeek}, "warn": {err.Error()}}
			http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
			return
		}
		if wantsJSONResponse(r) {
			writeJSON(w, http.StatusOK, res)
			return
		}
		y, wk := resolveISOWeek(req.StartWeek)
		params := url.Values{
			"tab":  {"schedule"},
			"week": {production.FormatISOWeekKey(y, wk)},
			"msg":  {fmt.Sprintf("Stämplade %d pass på %s (%d veckor, %d överhoppade)", res.CreatedCount, req.Line, req.Weeks, res.SkippedCount)},
		}
		if len(res.VacantSlots) > 0 {
			params.Set("warn", fmt.Sprintf("%d vakanta platser p.g.a. frånvaro eller konflikt", len(res.VacantSlots)))
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	// =========================================================================
	// Admin-only: Daily Slot Overrides & Absences
	// =========================================================================

	handleRosterSlot := auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			WorkDate    string `json:"work_date"`
			Date        string `json:"date"`
			Line        string `json:"line"`
			ShiftType   string `json:"shift_type"`
			StationRole string `json:"station_role"`
			StaffID     int64  `json:"staff_id"`
			Note        string `json:"note"`
		}
		if isJSONRequest(r) {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltig JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltigt formulär")
				return
			}
			payload.WorkDate = firstNonEmpty(r.PostForm.Get("work_date"), r.PostForm.Get("date"))
			payload.Line = r.PostForm.Get("line")
			payload.ShiftType = r.PostForm.Get("shift_type")
			payload.StationRole = r.PostForm.Get("station_role")
			payload.Note = r.PostForm.Get("note")
			if rawID := strings.TrimSpace(r.PostForm.Get("staff_id")); rawID != "" {
				parsed, err := strconv.ParseInt(rawID, 10, 64)
				if err != nil || parsed < 0 {
					writeJSONError(w, http.StatusBadRequest, "Ogiltigt staff_id")
					return
				}
				payload.StaffID = parsed
			}
		}
		workDate := firstNonEmpty(payload.WorkDate, payload.Date)
		msg, err := assignRosterSlotOverride(r.Context(), pool, workDate, payload.Line, payload.ShiftType, payload.StationRole, payload.StaffID, payload.Note)
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
	}))
	mux.Handle("PUT /staff/roster/slot", handleRosterSlot)
	mux.Handle("POST /staff/roster/slot", handleRosterSlot)

	mux.Handle("POST /staff/roster/absence", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			WorkDate      string `json:"work_date"`
			StaffID       int64  `json:"staff_id"`
			AbsenceReason string `json:"absence_reason"`
			Reason        string `json:"reason"`
			Note          string `json:"note"`
		}
		var weekKey, line, shiftType, target string
		if isJSONRequest(r) {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltig JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltigt formulär")
				return
			}
			payload.WorkDate = firstNonEmpty(r.PostForm.Get("work_date"), r.PostForm.Get("date"))
			payload.AbsenceReason = firstNonEmpty(r.PostForm.Get("absence_reason"), r.PostForm.Get("reason"))
			payload.Note = r.PostForm.Get("note")
			weekKey = strings.TrimSpace(r.PostForm.Get("week"))
			line = strings.TrimSpace(r.PostForm.Get("line"))
			shiftType = strings.TrimSpace(r.PostForm.Get("shift_type"))
			target = strings.TrimSpace(r.PostForm.Get("target"))
			parsed, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("staff_id")), 10, 64)
			if err != nil || parsed <= 0 {
				if wantsJSONResponse(r) {
					writeJSONError(w, http.StatusBadRequest, "Ogiltigt staff_id")
					return
				}
				http.Redirect(w, r, "/staff?tab=schedule&warn="+url.QueryEscape("Välj en anställd"), http.StatusSeeOther)
				return
			}
			payload.StaffID = parsed
		}
		reason := firstNonEmpty(payload.AbsenceReason, payload.Reason)
		rosterID, err := markStaffAbsent(r.Context(), pool, payload.WorkDate, payload.StaffID, reason, payload.Note)
		if err != nil {
			if wantsJSONResponse(r) {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if r.Header.Get("HX-Request") == "true" && target != "" && line != "" && shiftType != "" {
				renderScheduleCellModal(w, r, pool, weekKey, payload.WorkDate, line, shiftType, target, err.Error(), "")
				return
			}
			params := url.Values{"tab": {"schedule"}, "warn": {err.Error()}}
			if weekKey != "" {
				params.Set("week", weekKey)
			}
			http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
			return
		}
		if wantsJSONResponse(r) {
			writeJSON(w, http.StatusOK, map[string]any{"id": rosterID, "status": "absent"})
			return
		}
		if r.Header.Get("HX-Request") == "true" && target != "" && line != "" && shiftType != "" {
			renderScheduleCellModal(w, r, pool, weekKey, payload.WorkDate, line, shiftType, target, "", "Frånvaro registrerad och plats frigjord")
			return
		}
		params := url.Values{"tab": {"schedule"}, "msg": {"Frånvaro registrerad"}}
		if weekKey != "" {
			params.Set("week", weekKey)
		} else if d, err := time.Parse(format.ISOInputLayout, payload.WorkDate); err == nil {
			y, wk := d.ISOWeek()
			params.Set("week", production.FormatISOWeekKey(y, wk))
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	handleDeleteAbsence := auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Ogiltigt frånvaro-ID")
			return
		}
		_ = r.ParseForm()
		weekKey := strings.TrimSpace(firstNonEmpty(r.PostForm.Get("week"), r.URL.Query().Get("week")))
		dateStr := strings.TrimSpace(firstNonEmpty(r.PostForm.Get("date"), r.URL.Query().Get("date")))
		line := strings.TrimSpace(firstNonEmpty(r.PostForm.Get("line"), r.URL.Query().Get("line")))
		shiftType := strings.TrimSpace(firstNonEmpty(r.PostForm.Get("shift_type"), r.URL.Query().Get("shift_type")))
		target := strings.TrimSpace(firstNonEmpty(r.PostForm.Get("target"), r.URL.Query().Get("target")))

		if err := deleteRosterAbsence(r.Context(), pool, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, http.StatusNotFound, "Frånvaro hittades inte")
				return
			}
			log.Printf("delete roster absence %d: %v", id, err)
			writeJSONError(w, http.StatusInternalServerError, "Kunde inte ta bort frånvaro")
			return
		}
		if r.Header.Get("HX-Request") == "true" && target != "" && dateStr != "" && line != "" && shiftType != "" {
			renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, "", "Frånvaro borttagen")
			return
		}
		if r.Method == http.MethodPost && !wantsJSONResponse(r) {
			params := url.Values{"tab": {"schedule"}, "msg": {"Frånvaro borttagen"}}
			if weekKey != "" {
				params.Set("week", weekKey)
			}
			http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.Handle("DELETE /staff/roster/absence/{id}", handleDeleteAbsence)
	mux.Handle("POST /staff/roster/absence/{id}/delete", handleDeleteAbsence)

	// =========================================================================
	// Admin-only: Staff Competencies & Directory CRUD
	// =========================================================================

	handleUpdateCompetencies := auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Ogiltigt personal-ID")
			return
		}
		var payload struct {
			Competencies []string `json:"competencies"`
			Active       *bool    `json:"active"`
			AppRole      string   `json:"app_role"`
		}
		if isJSONRequest(r) {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltig JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Ogiltigt formulär")
				return
			}
			payload.Competencies = parseCompetenciesSlice(r.PostForm["competencies"])
			payload.AppRole = strings.TrimSpace(r.PostForm.Get("app_role"))
			if r.PostForm.Has("active") {
				v := parseBoolFlag(r.PostForm.Get("active"))
				payload.Active = &v
			}
		}
		updated, err := updateStaffCompetencies(r.Context(), pool, id, payload.Competencies, payload.Active, payload.AppRole)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, http.StatusNotFound, "Anställd hittades inte")
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, updated)
	}))
	mux.Handle("PUT /staff/members/{id}/competencies", handleUpdateCompetencies)
	mux.Handle("POST /staff/members/{id}/competencies", handleUpdateCompetencies)

	// =========================================================================
	// Admin-only: Compatibility HTMX/Form routes for existing /staff UI (Step 1)
	// =========================================================================

	mux.Handle("POST /staff/schedule/slot", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		dateStr := strings.TrimSpace(r.PostForm.Get("date"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		stationRole := strings.TrimSpace(r.PostForm.Get("station_role"))
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}

		var staffID int64
		if rawID := strings.TrimSpace(r.PostForm.Get("staff_id")); rawID != "" {
			parsed, err := strconv.ParseInt(rawID, 10, 64)
			if err != nil || parsed < 0 {
				renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, "Ogiltig anställd.", "")
				return
			}
			staffID = parsed
		}

		successMsg, err := assignRosterSlotOverride(r.Context(), pool, dateStr, line, shiftType, stationRole, staffID, "")
		warnMsg := ""
		if err != nil {
			warnMsg = err.Error()
			successMsg = ""
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, warnMsg, successMsg)
	})))

	mux.Handle("POST /staff/schedule/assign-team", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		dateStr := strings.TrimSpace(r.PostForm.Get("date"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		teamCode := strings.TrimSpace(r.PostForm.Get("team_code"))
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}

		skipped, err := applyTemplateToSingleShift(r.Context(), pool, dateStr, line, shiftType, teamCode)
		warn := ""
		okMsg := ""
		if err != nil {
			warn = err.Error()
		} else if len(skipped) > 0 {
			warn = "Hoppade över upptagna/frånvarande: " + strings.Join(skipped, ", ")
		} else {
			okMsg = fmt.Sprintf("Skiftmall %s tilldelad", teamCode)
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, warn, okMsg)
	})))

	mux.Handle("POST /staff/schedule/fill-week", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		teamCode := strings.TrimSpace(r.PostForm.Get("team_code"))
		year, week := resolveISOWeek(weekKey)
		normWeek := production.FormatISOWeekKey(year, week)

		req := StampPeriodRequest{Line: line, StartWeek: normWeek, Weeks: 1}
		switch strings.ToUpper(shiftType) {
		case "FM":
			req.FMTemplate = teamCode
		case "EM":
			req.EMTemplate = teamCode
		case "DAG":
			req.DAGTemplate = teamCode
		}
		res, err := StampPeriod(r.Context(), pool, req)
		params := url.Values{"tab": {"schedule"}, "week": {normWeek}}
		if err != nil {
			params.Set("warn", err.Error())
		} else {
			params.Set("msg", fmt.Sprintf("Skapade %d pass (%s %s)", res.CreatedCount, line, shiftType))
			if len(res.VacantSlots) > 0 {
				params.Set("warn", fmt.Sprintf("%d vakanta platser (frånvaro/konflikt)", len(res.VacantSlots)))
			}
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	mux.Handle("POST /staff/schedule/copy-week", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		targetKey := strings.TrimSpace(r.PostForm.Get("target_week"))
		sourceKey := strings.TrimSpace(r.PostForm.Get("source_week"))
		rotate := parseBoolFlag(r.PostForm.Get("rotate_shifts"))
		ty, tw := resolveISOWeek(targetKey)
		sy, sw := production.ShiftWeek(ty, tw, -1)
		if py, pw, ok := production.ParseISOWeekKey(sourceKey); ok {
			sy, sw = py, pw
		}

		copied, skipped, err := copyWeekRoster(r.Context(), pool, sy, sw, ty, tw, rotate)
		params := url.Values{"tab": {"schedule"}, "week": {production.FormatISOWeekKey(ty, tw)}}
		if err != nil {
			params.Set("warn", "Kunde inte kopiera vecka: "+err.Error())
		} else {
			params.Set("msg", fmt.Sprintf("Kopierade %d pass från %s", copied, production.FormatISOWeekKey(sy, sw)))
			if skipped > 0 {
				params.Set("warn", fmt.Sprintf("Hoppade över %d upptagna/konflikterande pass", skipped))
			}
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	mux.Handle("POST /staff/schedule/member/remove", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		dateStr := strings.TrimSpace(r.PostForm.Get("date"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}
		staffID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("staff_id")), 10, 64)
		if err == nil && staffID > 0 {
			_, _ = pool.Exec(
				r.Context(),
				`DELETE FROM staff_roster
				 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND staff_id = $4 AND status = 'scheduled'`,
				dateStr, line, shiftType, staffID,
			)
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, "", "")
	})))

	handleClearCell := auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		dateStr := strings.TrimSpace(r.PostForm.Get("date"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}
		_, _ = pool.Exec(
			r.Context(),
			`DELETE FROM staff_roster WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND status = 'scheduled'`,
			dateStr, line, shiftType,
		)
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, "", "Pass rensat")
	}))
	mux.Handle("POST /staff/schedule/cell/clear", handleClearCell)
	mux.Handle("POST /staff/schedule/clear", handleClearCell)

	mux.Handle("POST /staff/teams", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("code")))
		name := strings.TrimSpace(r.PostForm.Get("name"))
		color := strings.TrimSpace(r.PostForm.Get("color"))
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		if code == "" || name == "" {
			http.Error(w, "Kod och namn krävs", http.StatusBadRequest)
			return
		}
		if color == "" {
			color = production.TeamPalette[0]
		}
		if _, err := upsertShiftTemplate(r.Context(), pool, ShiftTemplate{
			Code:  code,
			Name:  name,
			Color: color,
		}); err != nil {
			log.Printf("upsert shift template %s: %v", code, err)
			http.Error(w, "Kunde inte spara skiftmall", http.StatusInternalServerError)
			return
		}
		params := url.Values{"tab": {"templates"}, "msg": {fmt.Sprintf("Skiftmall %s sparad", name)}}
		if weekKey != "" {
			params.Set("week", weekKey)
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	mux.Handle("POST /staff/teams/{code}/slot", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		teamCode := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		stationRole := strings.TrimSpace(r.PostForm.Get("station_role"))
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		var staffID int64
		if raw := strings.TrimSpace(r.PostForm.Get("staff_id")); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 0 {
				http.Error(w, "Ogiltig anställd", http.StatusBadRequest)
				return
			}
			staffID = parsed
		}
		if err := setTemplateSlot(r.Context(), pool, teamCode, stationRole, staffID); err != nil {
			log.Printf("set template slot (%s %s): %v", teamCode, stationRole, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Header.Get("HX-Request") == "true" {
			data, err := loadStaffPlannerData(r.Context(), pool, "templates", weekKey, "", "active", "", "", "", "", "", true)
			if err != nil {
				http.Error(w, "Databasfel", http.StatusInternalServerError)
				return
			}
			renderComponent(w, r, "team builders section", views.TeamBuildersSection(data.TeamBuilders, data.Unassigned, data.ActiveStaff, data.WeekKey, data.IsAdmin))
			return
		}
		params := url.Values{"tab": {"templates"}, "msg": {"Skiftmall uppdaterad"}}
		if weekKey != "" {
			params.Set("week", weekKey)
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	mux.Handle("POST /staff/teams/{code}/delete", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
		_ = r.ParseForm()
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		if code != "" {
			_, _ = pool.Exec(r.Context(), `DELETE FROM shift_templates WHERE code = $1`, code)
		}
		params := url.Values{"tab": {"templates"}, "msg": {fmt.Sprintf("Skiftmall %s borttagen", code)}}
		if weekKey != "" {
			params.Set("week", weekKey)
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})))

	mux.Handle("POST /staff/members", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		in, err := parseStaffForm(r.PostForm)
		if err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		if _, err := createStaffMember(r.Context(), pool, in); err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(formatStaffDBErr(err)), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape(fmt.Sprintf("%s tillagd i personalregistret", in.Name)), http.StatusSeeOther)
	})))

	mux.HandleFunc("GET /staff/members/{id}/edit", func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		var m views.StaffMemberRow
		err = pool.QueryRow(
			r.Context(),
			`SELECT id, personal_id, name, COALESCE(email, ''), COALESCE(phone, ''),
			        app_role, COALESCE(competencies, '{}'::text[]), is_admin, active
			 FROM staff WHERE id = $1`,
			id,
		).Scan(&m.ID, &m.PersonalID, &m.Name, &m.Email, &m.Phone, &m.AppRole, &m.Competencies, &m.IsAdmin, &m.Active)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Anställd hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "staff edit modal", views.StaffEditModal(m, nil))
	})

	handleUpdateStaffMember := auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		in, err := parseStaffForm(r.PostForm)
		if err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		if err := updateStaffMember(r.Context(), pool, id, in); err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(formatStaffDBErr(err)), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape(fmt.Sprintf("%s uppdaterad", in.Name)), http.StatusSeeOther)
	}))
	mux.Handle("POST /staff/members/{id}", handleUpdateStaffMember)
	mux.Handle("POST /staff/members/{id}/update", handleUpdateStaffMember)

	mux.Handle("POST /staff/members/{id}/toggle-active", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		var name string
		var active bool
		err = pool.QueryRow(
			r.Context(),
			`UPDATE staff SET active = NOT active WHERE id = $1 RETURNING name, active`,
			id,
		).Scan(&name, &active)
		if err != nil {
			http.Error(w, "Kunde inte ändra status", http.StatusInternalServerError)
			return
		}
		msg := fmt.Sprintf("%s avaktiverad", name)
		if active {
			msg = fmt.Sprintf("%s återaktiverad", name)
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape(msg), http.StatusSeeOther)
	})))
}

// =============================================================================
// JSON & Request Helpers
// =============================================================================

func isJSONRequest(r *http.Request) bool {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return strings.HasPrefix(ct, "application/json")
}

func wantsJSONResponse(r *http.Request) bool {
	return isJSONRequest(r) || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func makeScheduleEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveSSETopic(w, r, "schedule-updated", heartbeat, hub.SubscribeSchedule)
	}
}

// =============================================================================
// Shift Templates Repository (shift_templates)
// =============================================================================

func normalizeTemplateSlots(raw map[string]int64) (map[string]int64, error) {
	clean := make(map[string]int64, len(raw))
	for k, v := range raw {
		if v <= 0 {
			continue
		}
		norm, ok := production.NormalizeStationRole(k)
		if !ok {
			return nil, fmt.Errorf("ogiltig roll i skiftmall: %q", k)
		}
		clean[norm] = v
	}
	return clean, nil
}

func parseShiftTemplateRequest(r *http.Request, pathCode string) (ShiftTemplate, error) {
	var tpl ShiftTemplate
	if isJSONRequest(r) {
		if err := json.NewDecoder(r.Body).Decode(&tpl); err != nil {
			return ShiftTemplate{}, errors.New("ogiltig JSON för skiftmall")
		}
	} else {
		if err := r.ParseForm(); err != nil {
			return ShiftTemplate{}, errors.New("kunde inte läsa formulärdata")
		}
		tpl.Code = r.PostForm.Get("code")
		tpl.Name = r.PostForm.Get("name")
		tpl.Color = r.PostForm.Get("color")
		if rawSlots := strings.TrimSpace(r.PostForm.Get("slots")); rawSlots != "" {
			if err := json.Unmarshal([]byte(rawSlots), &tpl.Slots); err != nil {
				return ShiftTemplate{}, errors.New("ogiltig slots JSON")
			}
		}
	}
	if pathCode != "" {
		tpl.Code = pathCode
	}
	tpl.Code = strings.ToUpper(strings.TrimSpace(tpl.Code))
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.Color = strings.TrimSpace(tpl.Color)
	if tpl.Code == "" || tpl.Name == "" {
		return ShiftTemplate{}, errors.New("kod och namn krävs")
	}
	if tpl.Color == "" {
		tpl.Color = production.TeamPalette[0]
	}
	cleanSlots, err := normalizeTemplateSlots(tpl.Slots)
	if err != nil {
		return ShiftTemplate{}, err
	}
	tpl.Slots = cleanSlots
	return tpl, nil
}

func listShiftTemplates(ctx context.Context, q dbQuerier) ([]ShiftTemplate, error) {
	rows, err := q.Query(
		ctx,
		`SELECT code, name, color, COALESCE(slots, '{}'::jsonb)
		 FROM shift_templates
		 ORDER BY code ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list shift_templates: %w", err)
	}
	defer rows.Close()

	var out []ShiftTemplate
	for rows.Next() {
		var t ShiftTemplate
		var rawSlots []byte
		if err := rows.Scan(&t.Code, &t.Name, &t.Color, &rawSlots); err != nil {
			return nil, fmt.Errorf("scan shift_template: %w", err)
		}
		t.Slots = map[string]int64{}
		if len(rawSlots) > 0 {
			_ = json.Unmarshal(rawSlots, &t.Slots)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func getShiftTemplate(ctx context.Context, q dbQuerier, code string) (ShiftTemplate, error) {
	var t ShiftTemplate
	var rawSlots []byte
	err := q.QueryRow(
		ctx,
		`SELECT code, name, color, COALESCE(slots, '{}'::jsonb)
		 FROM shift_templates
		 WHERE code = $1`,
		strings.ToUpper(strings.TrimSpace(code)),
	).Scan(&t.Code, &t.Name, &t.Color, &rawSlots)
	if err != nil {
		return ShiftTemplate{}, err
	}
	t.Slots = map[string]int64{}
	if len(rawSlots) > 0 {
		_ = json.Unmarshal(rawSlots, &t.Slots)
	}
	return t, nil
}

// upsertShiftTemplate creates or updates a shift_template ONLY — never modifies staff_roster.
func upsertShiftTemplate(ctx context.Context, pool *pgxpool.Pool, tpl ShiftTemplate) (ShiftTemplate, error) {
	code := strings.ToUpper(strings.TrimSpace(tpl.Code))
	name := strings.TrimSpace(tpl.Name)
	color := strings.TrimSpace(tpl.Color)
	if code == "" || name == "" {
		return ShiftTemplate{}, errors.New("kod och namn krävs")
	}
	if color == "" {
		color = production.TeamPalette[0]
	}

	var slotsJSON []byte
	var hasSlots bool
	if tpl.Slots != nil {
		clean, err := normalizeTemplateSlots(tpl.Slots)
		if err != nil {
			return ShiftTemplate{}, err
		}
		slotsJSON, err = json.Marshal(clean)
		if err != nil {
			return ShiftTemplate{}, fmt.Errorf("marshal template slots: %w", err)
		}
		hasSlots = true
	} else {
		slotsJSON = []byte("{}")
	}

	var rawOut []byte
	var saved ShiftTemplate
	var err error
	if hasSlots {
		err = pool.QueryRow(
			ctx,
			`INSERT INTO shift_templates (code, name, color, slots, updated_at)
			 VALUES ($1, $2, $3, $4::jsonb, NOW())
			 ON CONFLICT (code) DO UPDATE SET
				name = EXCLUDED.name,
				color = EXCLUDED.color,
				slots = EXCLUDED.slots,
				updated_at = NOW()
			 RETURNING code, name, color, slots`,
			code, name, color, string(slotsJSON),
		).Scan(&saved.Code, &saved.Name, &saved.Color, &rawOut)
	} else {
		err = pool.QueryRow(
			ctx,
			`INSERT INTO shift_templates (code, name, color, slots, updated_at)
			 VALUES ($1, $2, $3, '{}'::jsonb, NOW())
			 ON CONFLICT (code) DO UPDATE SET
				name = EXCLUDED.name,
				color = EXCLUDED.color,
				updated_at = NOW()
			 RETURNING code, name, color, slots`,
			code, name, color,
		).Scan(&saved.Code, &saved.Name, &saved.Color, &rawOut)
	}
	if err != nil {
		return ShiftTemplate{}, fmt.Errorf("upsert shift_template %q: %w", code, err)
	}
	saved.Slots = map[string]int64{}
	if len(rawOut) > 0 {
		_ = json.Unmarshal(rawOut, &saved.Slots)
	}
	return saved, nil
}

// setTemplateSlot updates a single role inside shift_templates.slots without touching staff_roster.
func setTemplateSlot(ctx context.Context, pool *pgxpool.Pool, code, stationRole string, staffID int64) error {
	normRole, ok := production.NormalizeStationRole(stationRole)
	if !ok {
		return fmt.Errorf("ogiltig position: %q", stationRole)
	}
	tpl, err := getShiftTemplate(ctx, pool, code)
	if err != nil {
		return fmt.Errorf("skiftmall %q hittades inte", code)
	}
	if tpl.Slots == nil {
		tpl.Slots = map[string]int64{}
	}
	// Remove this staff member from any other slot in the same template first.
	if staffID > 0 {
		for r, sid := range tpl.Slots {
			if sid == staffID {
				delete(tpl.Slots, r)
			}
		}
		tpl.Slots[normRole] = staffID
	} else {
		delete(tpl.Slots, normRole)
	}
	_, err = upsertShiftTemplate(ctx, pool, tpl)
	return err
}

// =============================================================================
// Period Stamping (StampPeriod)
// =============================================================================

func parseStampPeriodRequest(r *http.Request) (StampPeriodRequest, error) {
	var req StampPeriodRequest
	if isJSONRequest(r) {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return StampPeriodRequest{}, errors.New("ogiltig JSON")
		}
	} else {
		if err := r.ParseForm(); err != nil {
			return StampPeriodRequest{}, errors.New("kunde inte läsa formulärdata")
		}
		req.Line = r.PostForm.Get("line")
		req.StartWeek = firstNonEmpty(r.PostForm.Get("start_week"), r.PostForm.Get("week"))
		req.FMTemplate = r.PostForm.Get("fm_template")
		req.EMTemplate = r.PostForm.Get("em_template")
		req.DAGTemplate = r.PostForm.Get("dag_template")
		req.AlternateWeekly = parseBoolFlag(r.PostForm.Get("alternate_weekly"))
		if rawW := strings.TrimSpace(r.PostForm.Get("weeks")); rawW != "" {
			w, err := strconv.Atoi(rawW)
			if err != nil {
				return StampPeriodRequest{}, errors.New("ogiltigt antal veckor")
			}
			req.Weeks = w
		}
	}
	if req.Weeks == 0 {
		req.Weeks = 1
	}
	return req, nil
}

func resolveStampStartMonday(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		y, w := swedishNow().ISOWeek()
		return production.MondayOfISOWeek(y, w), nil
	}
	if y, w, ok := production.ParseISOWeekKey(s); ok {
		return production.MondayOfISOWeek(y, w), nil
	}
	if t, err := time.Parse(format.ISOInputLayout, s); err == nil {
		y, w := t.ISOWeek()
		return production.MondayOfISOWeek(y, w), nil
	}
	return time.Time{}, fmt.Errorf("ogiltig start_week %q (använd YYYY-Www eller YYYY-MM-DD)", raw)
}

// StampPeriod stamps shift templates across Monday–Friday for 1..8 weeks on a line.
// It never overwrites existing scheduled slots or is_manual_override = true rows, preserves
// pre-existing absent rows (attaching line/shift_type/source_template when line IS NULL),
// and skips members already scheduled elsewhere on the same day.
func StampPeriod(ctx context.Context, pool *pgxpool.Pool, req StampPeriodRequest) (StampPeriodResult, error) {
	line := strings.ToUpper(strings.TrimSpace(req.Line))
	if !production.IsValidLine(line) {
		return StampPeriodResult{}, fmt.Errorf("ogiltig linje: %q", req.Line)
	}
	if req.Weeks < 1 || req.Weeks > 8 {
		return StampPeriodResult{}, errors.New("antal veckor måste vara mellan 1 och 8")
	}
	startMonday, err := resolveStampStartMonday(req.StartWeek)
	if err != nil {
		return StampPeriodResult{}, err
	}

	fmCode := strings.ToUpper(strings.TrimSpace(req.FMTemplate))
	emCode := strings.ToUpper(strings.TrimSpace(req.EMTemplate))
	dagCode := strings.ToUpper(strings.TrimSpace(req.DAGTemplate))
	if dagCode == "" && fmCode == "" && emCode == "" {
		return StampPeriodResult{}, errors.New("minst en skiftmall (fm_template, em_template eller dag_template) krävs")
	}

	// Load needed templates once
	templatesByCode := map[string]ShiftTemplate{}
	for _, code := range []string{fmCode, emCode, dagCode} {
		if code == "" {
			continue
		}
		if _, ok := templatesByCode[code]; ok {
			continue
		}
		tpl, err := getShiftTemplate(ctx, pool, code)
		if err != nil {
			return StampPeriodResult{}, fmt.Errorf("skiftmall %q hittades inte", code)
		}
		templatesByCode[code] = tpl
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return StampPeriodResult{}, fmt.Errorf("begin stamp tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	result := StampPeriodResult{VacantSlots: []StampVacantSlot{}}

	type shiftAssign struct {
		shiftType string
		tplCode   string
	}

	for w := 0; w < req.Weeks; w++ {
		var shifts []shiftAssign
		if dagCode != "" {
			shifts = append(shifts, shiftAssign{shiftType: "DAG", tplCode: dagCode})
		} else {
			fm, em := fmCode, emCode
			if req.AlternateWeekly && w%2 == 1 {
				fm, em = em, fm
			}
			if fm != "" {
				shifts = append(shifts, shiftAssign{shiftType: "FM", tplCode: fm})
			}
			if em != "" {
				shifts = append(shifts, shiftAssign{shiftType: "EM", tplCode: em})
			}
		}

		for d := 0; d < 5; d++ { // Monday..Friday
			workDate := startMonday.AddDate(0, 0, w*7+d).Format(format.ISOInputLayout)

			for _, sh := range shifts {
				tpl := templatesByCode[sh.tplCode]
				for _, role := range production.StationRoles {
					staffID := tpl.Slots[role]
					if staffID <= 0 {
						continue
					}

					// 1. Do not overwrite an existing scheduled occupant of this exact slot.
					var existingSlotID int64
					err := tx.QueryRow(
						ctx,
						`SELECT id FROM staff_roster
						 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND station_role = $4 AND status = 'scheduled'`,
						workDate, line, sh.shiftType, role,
					).Scan(&existingSlotID)
					if err == nil {
						result.SkippedCount++
						continue
					}
					if !errors.Is(err, pgx.ErrNoRows) {
						return StampPeriodResult{}, fmt.Errorf("check slot %s %s %s %s: %w", workDate, line, sh.shiftType, role, err)
					}

					// 2. Check if this staff member already has a row on work_date (absent or scheduled elsewhere).
					var (
						existingPersonID int64
						existingStatus   string
						existingLine     *string
						existingOverride bool
					)
					err = tx.QueryRow(
						ctx,
						`SELECT id, status, line, is_manual_override
						 FROM staff_roster
						 WHERE work_date = $1::date AND staff_id = $2`,
						workDate, staffID,
					).Scan(&existingPersonID, &existingStatus, &existingLine, &existingOverride)
					if err == nil {
						if existingStatus == "absent" {
							// Keep status = 'absent' and leave the station slot visibly vacant;
							// attach line/shift_type/source_template when line IS NULL so the shift knows they're absent.
							if existingLine == nil || strings.TrimSpace(*existingLine) == "" {
								if _, err := tx.Exec(
									ctx,
									`UPDATE staff_roster
									 SET line = $2,
									     shift_type = $3,
									     source_template = $4,
									     updated_at = NOW()
									 WHERE id = $1 AND status = 'absent' AND line IS NULL`,
									existingPersonID, line, sh.shiftType, sh.tplCode,
								); err != nil {
									return StampPeriodResult{}, fmt.Errorf("attach shift to absent row %d: %w", existingPersonID, err)
								}
							}
							result.SkippedCount++
							result.VacantSlots = append(result.VacantSlots, StampVacantSlot{
								WorkDate:    workDate,
								Line:        line,
								ShiftType:   sh.shiftType,
								StationRole: role,
								StaffID:     staffID,
								Reason:      "absent",
							})
							continue
						}
						// Already scheduled elsewhere (or manual override) on this day -> skip.
						result.SkippedCount++
						result.VacantSlots = append(result.VacantSlots, StampVacantSlot{
							WorkDate:    workDate,
							Line:        line,
							ShiftType:   sh.shiftType,
							StationRole: role,
							StaffID:     staffID,
							Reason:      "conflict",
						})
						continue
					}
					if !errors.Is(err, pgx.ErrNoRows) {
						return StampPeriodResult{}, fmt.Errorf("check person %d on %s: %w", staffID, workDate, err)
					}

					// 3. Insert new scheduled slot.
					tag, err := tx.Exec(
						ctx,
						`INSERT INTO staff_roster (
							work_date, staff_id, status, line, shift_type, station_role,
							absence_reason, source_template, is_manual_override, note
						)
						VALUES ($1::date, $2, 'scheduled', $3, $4, $5, NULL, $6, FALSE, '')
						ON CONFLICT DO NOTHING`,
						workDate, staffID, line, sh.shiftType, role, sh.tplCode,
					)
					if err != nil {
						return StampPeriodResult{}, fmt.Errorf("insert roster %s %s %s %s: %w", workDate, line, sh.shiftType, role, err)
					}
					if tag.RowsAffected() > 0 {
						result.CreatedCount++
					} else {
						result.SkippedCount++
					}
				}
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return StampPeriodResult{}, fmt.Errorf("commit stamp tx: %w", err)
	}
	return result, nil
}

// =============================================================================
// Daily Overrides, Absences & Availability
// =============================================================================

func assignRosterSlotOverride(ctx context.Context, pool *pgxpool.Pool, workDate, line, shiftType, stationRole string, staffID int64, note string) (string, error) {
	if _, err := time.Parse(format.ISOInputLayout, workDate); err != nil {
		return "", errors.New("ogiltigt datum")
	}
	line = strings.ToUpper(strings.TrimSpace(line))
	shiftType = strings.ToUpper(strings.TrimSpace(shiftType))
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) {
		return "", errors.New("ogiltig linje eller skift")
	}
	normRole, ok := production.NormalizeStationRole(stationRole)
	if !ok {
		return "", fmt.Errorf("ogiltig position: %q", stationRole)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Clear existing scheduled occupant of this slot (leaves absent rows untouched).
	if staffID <= 0 {
		if _, err := tx.Exec(
			ctx,
			`DELETE FROM staff_roster
			 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND station_role = $4 AND status = 'scheduled'`,
			workDate, line, shiftType, normRole,
		); err != nil {
			return "", fmt.Errorf("clear slot: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s frigjord", production.StationRoleDisplay(normRole)), nil
	}

	// Check if staff member already has a row on workDate.
	var (
		existID     int64
		existStatus string
		existLine   *string
		existShift  *string
		existRole   *string
		existReason *string
	)
	err = tx.QueryRow(
		ctx,
		`SELECT id, status, line, shift_type, station_role, absence_reason
		 FROM staff_roster
		 WHERE work_date = $1::date AND staff_id = $2`,
		workDate, staffID,
	).Scan(&existID, &existStatus, &existLine, &existShift, &existRole, &existReason)
	if err == nil {
		if existStatus == "absent" {
			reasonLabel := ""
			if existReason != nil {
				reasonLabel, _ = lookupOptionLabel(ctx, tx, lookupCategoryAbsenceReason, *existReason)
				if reasonLabel == "" {
					reasonLabel = *existReason
				}
			}
			return "", fmt.Errorf("personen är registrerad som frånvarande (%s) denna dag", reasonLabel)
		}
		sameShift := existLine != nil && *existLine == line && existShift != nil && *existShift == shiftType
		if !sameShift {
			otherLine, otherShift, otherRole := "", "", ""
			if existLine != nil {
				otherLine = *existLine
			}
			if existShift != nil {
				otherShift = *existShift
			}
			if existRole != nil {
				otherRole = production.StationRoleShortOp(*existRole)
			}
			return "", fmt.Errorf("dubbelbokning stoppad: redan bokad på %s %s (%s)", otherLine, otherShift, otherRole)
		}
		// Moving within the same shift: clear any other occupant of target slot first.
		if _, err := tx.Exec(
			ctx,
			`DELETE FROM staff_roster
			 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND station_role = $4 AND status = 'scheduled' AND id <> $5`,
			workDate, line, shiftType, normRole, existID,
		); err != nil {
			return "", fmt.Errorf("clear target slot: %w", err)
		}
		if _, err := tx.Exec(
			ctx,
			`UPDATE staff_roster
			 SET station_role = $2,
			     is_manual_override = TRUE,
			     note = CASE WHEN $3 <> '' THEN $3 ELSE note END,
			     updated_at = NOW()
			 WHERE id = $1`,
			existID, normRole, strings.TrimSpace(note),
		); err != nil {
			return "", fmt.Errorf("move slot: %w", err)
		}
	} else if errors.Is(err, pgx.ErrNoRows) {
		// Clear any existing occupant of target slot, then insert new manual override.
		if _, err := tx.Exec(
			ctx,
			`DELETE FROM staff_roster
			 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND station_role = $4 AND status = 'scheduled'`,
			workDate, line, shiftType, normRole,
		); err != nil {
			return "", fmt.Errorf("clear target slot: %w", err)
		}
		if _, err := tx.Exec(
			ctx,
			`INSERT INTO staff_roster (
				work_date, staff_id, status, line, shift_type, station_role,
				absence_reason, source_template, is_manual_override, note
			)
			VALUES ($1::date, $2, 'scheduled', $3, $4, $5, NULL, NULL, TRUE, $6)`,
			workDate, staffID, line, shiftType, normRole, strings.TrimSpace(note),
		); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return "", errors.New("dubbelbokning stoppad av databasen")
			}
			return "", fmt.Errorf("assign slot: %w", err)
		}
	} else {
		return "", fmt.Errorf("lookup existing roster row: %w", err)
	}

	var staffName string
	_ = tx.QueryRow(ctx, `SELECT name FROM staff WHERE id = $1`, staffID).Scan(&staffName)

	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s → %s", staffName, production.StationRoleDisplay(normRole)), nil
}

// markStaffAbsent marks a staff member absent on workDate.
// If already scheduled on workDate, updates the row in place (status='absent', station_role=NULL,
// is_manual_override=TRUE) preserving line and shift_type so the slot opens while the shift sees the absence.
// Otherwise inserts a new absent row with line=NULL, shift_type=NULL.
func markStaffAbsent(ctx context.Context, pool *pgxpool.Pool, workDate string, staffID int64, absenceReason, note string) (int64, error) {
	if _, err := time.Parse(format.ISOInputLayout, workDate); err != nil {
		return 0, errors.New("ogiltigt datum (förväntar YYYY-MM-DD)")
	}
	if staffID <= 0 {
		return 0, errors.New("ogiltigt staff_id")
	}
	reason := strings.ToLower(strings.TrimSpace(absenceReason))
	if reason == "" {
		return 0, errors.New("frånvaroorsak krävs")
	}
	if _, err := lookupOptionLabel(ctx, pool, lookupCategoryAbsenceReason, reason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("ogiltig frånvaroorsak: %q", absenceReason)
		}
		return 0, fmt.Errorf("validate absence reason: %w", err)
	}

	var id int64
	err := pool.QueryRow(
		ctx,
		`INSERT INTO staff_roster (
			work_date, staff_id, status, line, shift_type, station_role,
			absence_reason, is_manual_override, note, updated_at
		)
		VALUES ($1::date, $2, 'absent', NULL, NULL, NULL, $3, TRUE, $4, NOW())
		ON CONFLICT (work_date, staff_id) DO UPDATE SET
			status = 'absent',
			station_role = NULL,
			absence_reason = EXCLUDED.absence_reason,
			is_manual_override = TRUE,
			note = EXCLUDED.note,
			updated_at = NOW()
		RETURNING id`,
		workDate, staffID, reason, strings.TrimSpace(note),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("mark staff absent: %w", err)
	}
	return id, nil
}

func deleteRosterAbsence(ctx context.Context, pool *pgxpool.Pool, rosterID int64) error {
	tag, err := pool.Exec(ctx, `DELETE FROM staff_roster WHERE id = $1 AND status = 'absent'`, rosterID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func queryStaffAvailability(ctx context.Context, q dbQuerier, workDate, stationRole string) (StaffAvailabilityResult, error) {
	res := StaffAvailabilityResult{
		WorkDate:           workDate,
		StationRole:        stationRole,
		MatchingCompetency: []AvailabilityStaffEntry{},
		OtherAvailable:     []AvailabilityStaffEntry{},
		Unavailable:        []AvailabilityStaffEntry{},
	}

	rows, err := q.Query(
		ctx,
		`SELECT
			s.id,
			s.personal_id,
			s.name,
			COALESCE(s.competencies, '{}'::text[]),
			COALESCE(sr.status, ''),
			COALESCE(sr.line, ''),
			COALESCE(sr.shift_type, ''),
			COALESCE(sr.station_role, ''),
			COALESCE(sr.absence_reason, ''),
			COALESCE(lo.label, COALESCE(sr.absence_reason, ''))
		 FROM staff s
		 LEFT JOIN staff_roster sr
		   ON sr.staff_id = s.id AND sr.work_date = $1::date
		 LEFT JOIN lookup_options lo
		   ON lo.category = 'absence_reason' AND lo.code = sr.absence_reason
		 WHERE s.active = TRUE
		 ORDER BY s.name ASC`,
		workDate,
	)
	if err != nil {
		return res, fmt.Errorf("query availability: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			entry       AvailabilityStaffEntry
			rosterStat  string
			line        string
			shiftType   string
			role        string
			absCode     string
			absLabel    string
		)
		if err := rows.Scan(
			&entry.StaffID,
			&entry.PersonalID,
			&entry.Name,
			&entry.Competencies,
			&rosterStat,
			&line,
			&shiftType,
			&role,
			&absCode,
			&absLabel,
		); err != nil {
			return res, fmt.Errorf("scan availability row: %w", err)
		}
		if entry.Competencies == nil {
			entry.Competencies = []string{}
		}

		switch rosterStat {
		case "scheduled":
			entry.Status = "scheduled"
			entry.StatusLabel = fmt.Sprintf("%s %s – %s", line, shiftType, production.StationRoleShortOp(role))
			res.Unavailable = append(res.Unavailable, entry)
		case "absent":
			entry.Status = "absent"
			entry.StatusLabel = "Frånvarande: " + firstNonEmpty(absLabel, absCode)
			res.Unavailable = append(res.Unavailable, entry)
		default:
			entry.Status = "available"
			entry.StatusLabel = "Tillgänglig"
			if stationRole != "" && slices.Contains(entry.Competencies, stationRole) {
				res.MatchingCompetency = append(res.MatchingCompetency, entry)
			} else {
				res.OtherAvailable = append(res.OtherAvailable, entry)
			}
		}
	}
	return res, rows.Err()
}

// =============================================================================
// Staff Directory & Competencies Repository
// =============================================================================

type staffFormInput struct {
	PersonalID   string
	Name         string
	Email        string
	Phone        string
	AppRole      string
	Competencies []string
	IsAdmin      bool
}

func parseCompetenciesSlice(rawValues []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, raw := range rawValues {
		for _, tok := range strings.Split(raw, ",") {
			t := strings.TrimSpace(tok)
			if t == "" {
				continue
			}
			if norm, ok := production.NormalizeStationRole(t); ok {
				t = norm
			}
			if _, exists := seen[t]; exists {
				continue
			}
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func parseStaffForm(v url.Values) (staffFormInput, error) {
	in := staffFormInput{
		PersonalID:   strings.TrimSpace(v.Get("personal_id")),
		Name:         strings.TrimSpace(v.Get("name")),
		Email:        strings.TrimSpace(v.Get("email")),
		Phone:        strings.TrimSpace(v.Get("phone")),
		AppRole:      strings.TrimSpace(v.Get("app_role")),
		Competencies: parseCompetenciesSlice(v["competencies"]),
	}
	if in.PersonalID == "" || in.Name == "" {
		return in, errors.New("anställningsnummer och namn är obligatoriska")
	}
	if in.AppRole == "" {
		in.AppRole = "op1"
	}
	if !production.IsValidAppRole(in.AppRole) {
		return in, fmt.Errorf("ogiltig systemroll: %s", in.AppRole)
	}
	in.IsAdmin = in.AppRole == "admin"
	return in, nil
}

func createStaffMember(ctx context.Context, pool *pgxpool.Pool, in staffFormInput) (int64, error) {
	var id int64
	err := pool.QueryRow(
		ctx,
		`INSERT INTO staff (personal_id, name, email, phone, app_role, competencies, is_admin, active)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, TRUE)
		 RETURNING id`,
		in.PersonalID, in.Name, nullableStr(in.Email), nullableStr(in.Phone),
		in.AppRole, in.Competencies, in.IsAdmin,
	).Scan(&id)
	return id, err
}

func updateStaffMember(ctx context.Context, pool *pgxpool.Pool, id int64, in staffFormInput) error {
	_, err := pool.Exec(
		ctx,
		`UPDATE staff
		 SET personal_id = $2,
		     name = $3,
		     email = $4,
		     phone = $5,
		     app_role = $6,
		     competencies = $7,
		     is_admin = $8
		 WHERE id = $1`,
		id, in.PersonalID, in.Name, nullableStr(in.Email), nullableStr(in.Phone),
		in.AppRole, in.Competencies, in.IsAdmin,
	)
	return err
}

func updateStaffCompetencies(ctx context.Context, pool *pgxpool.Pool, id int64, competencies []string, active *bool, appRole string) (views.StaffMemberRow, error) {
	cleanComp := parseCompetenciesSlice(competencies)
	if appRole != "" && !production.IsValidAppRole(appRole) {
		return views.StaffMemberRow{}, fmt.Errorf("ogiltig systemroll: %s", appRole)
	}

	var m views.StaffMemberRow
	err := pool.QueryRow(
		ctx,
		`UPDATE staff
		 SET competencies = $2,
		     active = COALESCE($3, active),
		     app_role = COALESCE(NULLIF($4, ''), app_role),
		     is_admin = CASE WHEN NULLIF($4, '') IS NOT NULL THEN ($4 = 'admin') ELSE is_admin END
		 WHERE id = $1
		 RETURNING id, personal_id, name, COALESCE(email, ''), COALESCE(phone, ''),
		           app_role, COALESCE(competencies, '{}'::text[]), is_admin, active`,
		id, cleanComp, active, strings.TrimSpace(appRole),
	).Scan(
		&m.ID, &m.PersonalID, &m.Name, &m.Email, &m.Phone,
		&m.AppRole, &m.Competencies, &m.IsAdmin, &m.Active,
	)
	return m, err
}

func formatStaffDBErr(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return "E-postadressen används redan av en annan anställd."
	}
	return "Databasfel: " + err.Error()
}

func queryStaffDirectory(ctx context.Context, pool dbQuerier, search, statusFilter string) ([]views.StaffMemberRow, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			id, personal_id, name, COALESCE(email, ''), COALESCE(phone, ''),
			app_role, COALESCE(competencies, '{}'::text[]), is_admin, active
		 FROM staff
		 WHERE ($1 = 'all' OR ($1 = 'active' AND active = TRUE) OR ($1 = 'inactive' AND active = FALSE))
		   AND ($2 = '' OR name ILIKE '%' || $2 || '%' OR personal_id ILIKE '%' || $2 || '%' OR COALESCE(email, '') ILIKE '%' || $2 || '%' OR array_to_string(competencies, ',') ILIKE '%' || $2 || '%')
		 ORDER BY active DESC, name ASC`,
		statusFilter, search,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.StaffMemberRow
	for rows.Next() {
		var m views.StaffMemberRow
		if err := rows.Scan(
			&m.ID, &m.PersonalID, &m.Name, &m.Email, &m.Phone,
			&m.AppRole, &m.Competencies, &m.IsAdmin, &m.Active,
		); err != nil {
			return nil, err
		}
		if m.Competencies == nil {
			m.Competencies = []string{}
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// =============================================================================
// Batchlogg Single-Query Pre-Fill (staff_roster JOIN staff)
// =============================================================================

// queryPlannedRosterForShift loads both scheduled crew and pre-planned/day-of absences
// for (dateStr, line, shiftType) in a single query against staff_roster JOIN staff.
func queryPlannedRosterForShift(ctx context.Context, q dbQuerier, dateStr, line, shiftType string) (PlannedShiftRoster, error) {
	rows, err := q.Query(
		ctx,
		`SELECT
			sr.staff_id,
			s.personal_id,
			s.name,
			COALESCE(s.email, ''),
			sr.status,
			COALESCE(sr.station_role, ''),
			COALESCE(sr.absence_reason, ''),
			COALESCE(lo.label, COALESCE(sr.absence_reason, '')),
			COALESCE(sr.note, ''),
			COALESCE(sr.source_template, ''),
			COALESCE(t.name, COALESCE(sr.source_template, ''))
		 FROM staff_roster sr
		 JOIN staff s ON s.id = sr.staff_id
		 LEFT JOIN shift_templates t ON t.code = sr.source_template
		 LEFT JOIN lookup_options lo ON lo.category = 'absence_reason' AND lo.code = sr.absence_reason
		 WHERE sr.work_date = $1::date
		   AND sr.line = $2
		   AND sr.shift_type = $3
		 ORDER BY s.name ASC`,
		dateStr, line, shiftType,
	)
	if err != nil {
		return PlannedShiftRoster{}, fmt.Errorf("query planned roster (%s %s %s): %w", dateStr, line, shiftType, err)
	}
	defer rows.Close()

	var (
		members    []production.PlannedMember
		absences   []production.ShiftAbsence
		absSummary []string
		tplCode    string
		tplName    string
		rowCount   int
	)

	for rows.Next() {
		var (
			staffID    int64
			personalID string
			name       string
			email      string
			status     string
			role       string
			absReason  string
			absLabel   string
			note       string
			srcTpl     string
			srcTplName string
		)
		if err := rows.Scan(
			&staffID, &personalID, &name, &email, &status,
			&role, &absReason, &absLabel, &note, &srcTpl, &srcTplName,
		); err != nil {
			return PlannedShiftRoster{}, fmt.Errorf("scan planned roster: %w", err)
		}
		rowCount++
		if tplCode == "" && srcTpl != "" {
			tplCode = srcTpl
			tplName = srcTplName
		}
		if status == "absent" {
			absences = append(absences, production.ShiftAbsence{
				StaffID: staffID,
				Name:    name,
				Reason:  absReason,
				Note:    note,
			})
			lbl := firstNonEmpty(absLabel, absReason)
			if lbl != "" {
				absSummary = append(absSummary, fmt.Sprintf("%s (%s)", name, lbl))
			} else {
				absSummary = append(absSummary, name)
			}
			continue
		}
		members = append(members, production.PlannedMember{
			StaffID:     staffID,
			PersonalID:  personalID,
			Name:        name,
			Email:       email,
			StationRole: role,
		})
	}
	if err := rows.Err(); err != nil {
		return PlannedShiftRoster{}, err
	}

	if absences == nil {
		absences = []production.ShiftAbsence{}
	}
	crew := production.BuildShiftCrewFromMembers(members)
	crew.Absent = strings.Join(absSummary, ", ")

	return PlannedShiftRoster{
		Crew:         crew,
		Absences:     absences,
		TemplateCode: tplCode,
		TemplateName: tplName,
		HasSchedule:  rowCount > 0,
	}, nil
}

// queryPlannedShiftsForLineDate returns a summary of all scheduled shifts for a line on a given date.
func queryPlannedShiftsForLineDate(ctx context.Context, pool *pgxpool.Pool, dateStr, line string) ([]views.PlannedShiftPreview, error) {
	cells, err := queryWeekScheduleCells(ctx, pool, dateStr, dateStr)
	if err != nil {
		return nil, err
	}
	var list []views.PlannedShiftPreview
	for _, sh := range production.ValidShifts {
		key := fmt.Sprintf("%s_%s_%s", dateStr, line, sh)
		c, ok := cells[key]
		if !ok {
			continue
		}
		var p01 []string
		for _, m := range c.Members {
			if production.IsShiftLeaderRole(m.StationRole) {
				p01 = append(p01, m.Name)
			}
		}
		list = append(list, views.PlannedShiftPreview{
			Line:      c.Line,
			ShiftType: c.ShiftType,
			TeamName:  c.TeamName,
			TeamColor: c.TeamColor,
			P01:       strings.Join(p01, ", "),
			MemberCnt: len(c.Members),
		})
	}
	return list, nil
}

// =============================================================================
// Compatibility Helpers for Existing /staff UI (until Step 2 UI rewrite)
// =============================================================================

func applyTemplateToSingleShift(ctx context.Context, pool *pgxpool.Pool, dateStr, line, shiftType, tplCode string) ([]string, error) {
	tpl, err := getShiftTemplate(ctx, pool, tplCode)
	if err != nil {
		return nil, fmt.Errorf("skiftmall %q hittades inte", tplCode)
	}
	line = strings.ToUpper(strings.TrimSpace(line))
	shiftType = strings.ToUpper(strings.TrimSpace(shiftType))
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) {
		return nil, errors.New("ogiltig linje eller skift")
	}

	var skipped []string
	for _, role := range production.StationRoles {
		staffID := tpl.Slots[role]
		if staffID <= 0 {
			continue
		}
		if _, err := assignRosterSlotOverride(ctx, pool, dateStr, line, shiftType, role, staffID, ""); err != nil {
			var name string
			_ = pool.QueryRow(ctx, `SELECT name FROM staff WHERE id = $1`, staffID).Scan(&name)
			if name == "" {
				name = fmt.Sprintf("#%d", staffID)
			}
			skipped = append(skipped, name)
		}
	}
	return skipped, nil
}

func copyWeekRoster(ctx context.Context, pool *pgxpool.Pool, srcYear, srcWeek, dstYear, dstWeek int, rotate bool) (int, int, error) {
	srcDays := production.WeekDays(srcYear, srcWeek)
	dstDays := production.WeekDays(dstYear, dstWeek)

	rows, err := pool.Query(
		ctx,
		`SELECT to_char(work_date, 'YYYY-MM-DD'), staff_id, line, shift_type, station_role, source_template
		 FROM staff_roster
		 WHERE work_date BETWEEN $1::date AND $2::date
		   AND status = 'scheduled'
		 ORDER BY work_date ASC, id ASC`,
		srcDays[0].ISO, srcDays[6].ISO,
	)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()

	srcIdx := map[string]int{}
	for i, d := range srcDays {
		srcIdx[d.ISO] = i
	}

	type copyItem struct {
		dstDate string
		staffID int64
		line    string
		shift   string
		role    string
		tpl     *string
	}
	var items []copyItem
	for rows.Next() {
		var (
			srcDate string
			it      copyItem
		)
		if err := rows.Scan(&srcDate, &it.staffID, &it.line, &it.shift, &it.role, &it.tpl); err != nil {
			return 0, 0, err
		}
		idx, ok := srcIdx[srcDate]
		if !ok {
			continue
		}
		it.dstDate = dstDays[idx].ISO
		if rotate {
			it.shift = production.AlternateShiftType(it.shift)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	copied, skipped := 0, 0
	for _, it := range items {
		tag, err := pool.Exec(
			ctx,
			`INSERT INTO staff_roster (
				work_date, staff_id, status, line, shift_type, station_role, source_template, is_manual_override
			)
			VALUES ($1::date, $2, 'scheduled', $3, $4, $5, $6, FALSE)
			ON CONFLICT DO NOTHING`,
			it.dstDate, it.staffID, it.line, it.shift, it.role, it.tpl,
		)
		if err != nil {
			return copied, skipped, err
		}
		if tag.RowsAffected() > 0 {
			copied++
		} else {
			skipped++
		}
	}
	return copied, skipped, nil
}

func loadStaffPlannerData(ctx context.Context, pool *pgxpool.Pool, activeTab, weekKey, search, statusFilter, flash, warn, builderDate, builderLine, builderShift string, isAdmin bool) (views.StaffPlannerData, error) {
	now := swedishNow()
	year, week := resolveISOWeek(weekKey)
	curKey := production.FormatISOWeekKey(year, week)
	py, pw := production.ShiftWeek(year, week, -1)
	ny, nw := production.ShiftWeek(year, week, 1)
	days := production.WeekDays(year, week)
	opts := buildWeekOptions(now, year, week, -4, 8)

	templates, err := listShiftTemplates(ctx, pool)
	if err != nil {
		return views.StaffPlannerData{}, err
	}
	teams := make([]views.TeamRow, 0, len(templates))
	for _, t := range templates {
		teams = append(teams, views.TeamRow{
			Code:        t.Code,
			Name:        t.Name,
			Color:       t.Color,
			Category:    "linje",
			MemberCount: len(t.Slots),
		})
	}

	cells, weekAbsences, err := queryWeekScheduleCellsAndAbsences(ctx, pool, days[0].ISO, days[6].ISO)
	if err != nil {
		return views.StaffPlannerData{}, err
	}

	absenceReasons, _ := ListLookupOptions(ctx, pool, lookupCategoryAbsenceReason)

	staffList, err := queryStaffDirectory(ctx, pool, search, statusFilter)
	if err != nil {
		return views.StaffPlannerData{}, err
	}
	activeStaff := staffList
	if search != "" || statusFilter != "active" {
		activeStaff, err = queryStaffDirectory(ctx, pool, "", "active")
		if err != nil {
			return views.StaffPlannerData{}, err
		}
	}

	data := views.StaffPlannerData{
		ActiveTab:      activeTab,
		IsAdmin:        isAdmin,
		WeekKey:        curKey,
		PrevWeekKey:    production.FormatISOWeekKey(py, pw),
		NextWeekKey:    production.FormatISOWeekKey(ny, nw),
		WeekOptions:    opts,
		Days:           days,
		Teams:          teams,
		Cells:          cells,
		WeekAbsences:   weekAbsences,
		AbsenceReasons: absenceReasons,
		Staff:          staffList,
		ActiveStaff:    activeStaff,
		SearchQuery:    search,
		StatusFilter:   statusFilter,
		FlashMessage:   flash,
		WarningMsg:     warn,
	}

	if activeTab == "templates" {
		byID := map[int64]views.StaffMemberRow{}
		for _, m := range activeStaff {
			byID[m.ID] = m
		}
		var cards []views.TeamBuilderCard
		for i, t := range templates {
			var slots []views.TeamSlotView
			for _, pos := range production.AllOpPositions {
				var member *views.StaffMemberRow
				if sid := t.Slots[pos.Code]; sid > 0 {
					if m, ok := byID[sid]; ok {
						mc := m
						member = &mc
					}
				}
				slots = append(slots, views.TeamSlotView{Position: pos, Member: member})
			}
			cards = append(cards, views.TeamBuilderCard{Team: teams[i], Slots: slots})
		}
		data.TeamBuilders = cards
	}

	return data, nil
}

func queryWeekScheduleCells(ctx context.Context, pool dbQuerier, startISO, endISO string) (map[string]views.ScheduleCell, error) {
	cells, _, err := queryWeekScheduleCellsAndAbsences(ctx, pool, startISO, endISO)
	return cells, err
}

func queryWeekScheduleCellsAndAbsences(ctx context.Context, pool dbQuerier, startISO, endISO string) (map[string]views.ScheduleCell, []views.RosterAbsenceRow, error) {
	cells := make(map[string]views.ScheduleCell)
	var weekAbsences []views.RosterAbsenceRow

	rows, err := pool.Query(
		ctx,
		`SELECT
			sr.id,
			to_char(sr.work_date, 'YYYY-MM-DD'),
			sr.status,
			COALESCE(sr.line, ''),
			COALESCE(sr.shift_type, ''),
			sr.staff_id,
			s.personal_id,
			s.name,
			COALESCE(sr.station_role, ''),
			COALESCE(sr.absence_reason, ''),
			COALESCE(lo.label, COALESCE(sr.absence_reason, '')),
			COALESCE(sr.note, ''),
			sr.is_manual_override,
			COALESCE(sr.source_template, ''),
			COALESCE(t.name, COALESCE(sr.source_template, 'Anpassat')),
			COALESCE(t.color, '#334155')
		 FROM staff_roster sr
		 JOIN staff s ON s.id = sr.staff_id
		 LEFT JOIN shift_templates t ON t.code = sr.source_template
		 LEFT JOIN lookup_options lo ON lo.category = 'absence_reason' AND lo.code = sr.absence_reason
		 WHERE sr.work_date BETWEEN $1::date AND $2::date
		 ORDER BY sr.work_date ASC, sr.line ASC NULLS LAST, sr.shift_type ASC NULLS LAST, s.name ASC`,
		startISO, endISO,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id         int64
			dateISO    string
			status     string
			line       string
			shift      string
			staffID    int64
			personalID string
			name       string
			role       string
			absCode    string
			absLabel   string
			note       string
			isManual   bool
			tplCode    string
			tplName    string
			tplColor   string
		)
		if err := rows.Scan(
			&id, &dateISO, &status, &line, &shift, &staffID, &personalID, &name,
			&role, &absCode, &absLabel, &note, &isManual, &tplCode, &tplName, &tplColor,
		); err != nil {
			return nil, nil, err
		}

		if status == "absent" {
			absRow := views.RosterAbsenceRow{
				ID:          id,
				WorkDate:    dateISO,
				StaffID:     staffID,
				StaffName:   name,
				Line:        line,
				ShiftType:   shift,
				ReasonCode:  absCode,
				ReasonLabel: absLabel,
				Note:        note,
			}
			weekAbsences = append(weekAbsences, absRow)
			if line != "" && shift != "" {
				key := fmt.Sprintf("%s_%s_%s", dateISO, line, shift)
				c, exists := cells[key]
				if !exists {
					c = views.ScheduleCell{
						Date:      dateISO,
						Line:      line,
						ShiftType: shift,
						TeamCode:  tplCode,
						TeamName:  tplName,
						TeamColor: tplColor,
					}
				}
				c.Absences = append(c.Absences, absRow)
				cells[key] = c
			}
			continue
		}

		m := views.ScheduleCellMember{
			ID:               id,
			StaffID:          staffID,
			PersonalID:       personalID,
			Name:             name,
			StationRole:      role,
			IsManualOverride: isManual,
		}
		key := fmt.Sprintf("%s_%s_%s", dateISO, line, shift)
		c, exists := cells[key]
		if !exists {
			c = views.ScheduleCell{
				Date:      dateISO,
				Line:      line,
				ShiftType: shift,
				TeamCode:  tplCode,
				TeamName:  tplName,
				TeamColor: tplColor,
			}
		} else if c.TeamCode == "" && tplCode != "" {
			c.TeamCode = tplCode
			c.TeamName = tplName
			c.TeamColor = tplColor
		}
		c.Members = append(c.Members, m)
		cells[key] = c
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	for k, c := range cells {
		sort.Slice(c.Members, func(i, j int) bool {
			ri := production.StationRoleOrder(c.Members[i].StationRole)
			rj := production.StationRoleOrder(c.Members[j].StationRole)
			if ri != rj {
				return ri < rj
			}
			return c.Members[i].Name < c.Members[j].Name
		})
		cells[k] = c
	}
	return cells, weekAbsences, nil
}

func buildScheduleCellModalData(ctx context.Context, pool *pgxpool.Pool, weekKey, dateStr, line, shiftType, inlineTarget, warnMsg, successMsg string, isAdmin bool) (views.ScheduleCellModalData, error) {
	cells, _, err := queryWeekScheduleCellsAndAbsences(ctx, pool, dateStr, dateStr)
	if err != nil {
		return views.ScheduleCellModalData{}, err
	}
	key := fmt.Sprintf("%s_%s_%s", dateStr, line, shiftType)
	cell, ok := cells[key]
	if !ok {
		cell = views.ScheduleCell{Date: dateStr, Line: line, ShiftType: shiftType}
	}

	templates, err := listShiftTemplates(ctx, pool)
	if err != nil {
		return views.ScheduleCellModalData{}, err
	}
	teams := make([]views.TeamRow, 0, len(templates))
	for _, t := range templates {
		teams = append(teams, views.TeamRow{Code: t.Code, Name: t.Name, Color: t.Color, Category: "linje", MemberCount: len(t.Slots)})
	}

	activeStaff, err := queryStaffDirectory(ctx, pool, "", "active")
	if err != nil {
		return views.ScheduleCellModalData{}, err
	}
	absenceReasons, _ := ListLookupOptions(ctx, pool, lookupCategoryAbsenceReason)

	// Build conflict map for workDate from staff_roster
	type dayRow struct {
		status string
		line   string
		shift  string
		role   string
		reason string
	}
	dayByStaff := map[int64]dayRow{}
	dRows, err := pool.Query(
		ctx,
		`SELECT sr.staff_id, sr.status, COALESCE(sr.line, ''), COALESCE(sr.shift_type, ''),
		        COALESCE(sr.station_role, ''), COALESCE(lo.label, COALESCE(sr.absence_reason, ''))
		 FROM staff_roster sr
		 LEFT JOIN lookup_options lo ON lo.category = 'absence_reason' AND lo.code = sr.absence_reason
		 WHERE sr.work_date = $1::date`,
		dateStr,
	)
	if err == nil {
		for dRows.Next() {
			var sid int64
			var dr dayRow
			if dRows.Scan(&sid, &dr.status, &dr.line, &dr.shift, &dr.role, &dr.reason) == nil {
				dayByStaff[sid] = dr
			}
		}
		dRows.Close()
	}

	available := make([]views.StaffOptionWithConflict, 0, len(activeStaff))
	for _, s := range activeStaff {
		opt := views.StaffOptionWithConflict{Member: s}
		if dr, exists := dayByStaff[s.ID]; exists {
			if dr.status == "absent" {
				opt.Conflict = "Frånvarande: " + dr.reason
			} else if dr.line == line && dr.shift == shiftType {
				opt.SameShiftOp = production.StationRoleShortOp(dr.role)
			} else {
				opt.Conflict = fmt.Sprintf("%s %s – %s", dr.line, dr.shift, production.StationRoleShortOp(dr.role))
			}
		}
		available = append(available, opt)
	}

	byRole := map[string]*views.ScheduleCellMember{}
	for i := range cell.Members {
		m := cell.Members[i]
		byRole[m.StationRole] = &m
	}
	positions := production.PositionsForLine(line)
	slots := make([]views.OpSlotView, 0, len(positions))
	for _, pos := range positions {
		slots = append(slots, views.OpSlotView{Position: pos, Member: byRole[pos.Code]})
	}

	return views.ScheduleCellModalData{
		WeekKey:        weekKey,
		Date:           dateStr,
		Line:           line,
		ShiftType:      shiftType,
		Cell:           cell,
		Slots:          slots,
		Teams:          teams,
		Available:      available,
		AbsenceReasons: absenceReasons,
		IsAdmin:        isAdmin,
		InlineTarget:   inlineTarget,
		WarningMsg:     warnMsg,
		SuccessMsg:     successMsg,
	}, nil
}

func renderScheduleCellModal(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, weekKey, dateStr, line, shiftType, inlineTarget, warnMsg, successMsg string) {
	modal, err := buildScheduleCellModalData(r.Context(), pool, weekKey, dateStr, line, shiftType, inlineTarget, warnMsg, successMsg, isRequestAdmin(r))
	if err != nil {
		log.Printf("build schedule modal (%s %s %s): %v", dateStr, line, shiftType, err)
		http.Error(w, "Databasfel", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if inlineTarget == "#crew-builder-panel" {
		_ = views.CrewBuilderPanel(modal).Render(r.Context(), w)
		return
	}
	_ = views.ScheduleCellModal(modal).Render(r.Context(), w)
}
