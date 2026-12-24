package main

import (
	"context"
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
	"substrum/internal/production"
	"substrum/views"
)

func registerStaffRoutes(mux *http.ServeMux, pool *pgxpool.Pool, hub *events.Hub) {
	// Main Schema, Skiftlagsbyggare & Personalregister page
	mux.HandleFunc("GET /staff", func(w http.ResponseWriter, r *http.Request) {
		tab := strings.TrimSpace(r.URL.Query().Get("tab"))
		if tab != "directory" && tab != "builder" {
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

		data, err := loadStaffPlannerData(r.Context(), pool, tab, weekKey, q, statusFilter, flash, warn, builderDate, builderLine, builderShift)
		if err != nil {
			log.Printf("load staff planner: %v", err)
			http.Error(w, "Databasfel vid laddning av Schema", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.StaffPage(data).Render(r.Context(), w); err != nil {
			log.Printf("render staff page: %v", err)
		}
	})

	// SSE stream for schedule updates
	mux.HandleFunc("GET /staff/events", makeScheduleEventsHandler(hub, 25*time.Second))

	// HTMX partial refresh for weekly grid
	mux.HandleFunc("GET /staff/schedule/grid", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		data, err := loadStaffPlannerData(r.Context(), pool, "schedule", weekKey, "", "active", "", "", "", "", "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.StaffScheduleGrid(data).Render(r.Context(), w)
	})

	// HTMX partial for inline Skiftlagsbyggare panel (date + line + shift selector)
	mux.HandleFunc("GET /staff/builder/panel", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		if !production.IsValidLine(line) {
			line = "B02"
		}
		if !production.IsValidShift(shiftType) {
			shiftType = "FM"
		}
		if len(dateStr) != 10 {
			dateStr = swedishNow().Format("2006-01-02")
		}
		modal, err := buildScheduleCellModalData(r.Context(), pool, weekKey, dateStr, line, shiftType, "#crew-builder-panel", "", "")
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.CrewBuilderPanel(modal).Render(r.Context(), w)
	})

	// HTMX day/line/shift assignment modal
	mux.HandleFunc("GET /staff/schedule/cell", func(w http.ResponseWriter, r *http.Request) {
		weekKey := strings.TrimSpace(r.URL.Query().Get("week"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, "#modal-root", "", "")
	})

	// HTMX slot-based assign / swap / clear for a single OP position (no DnD)
	mux.HandleFunc("POST /staff/schedule/slot", func(w http.ResponseWriter, r *http.Request) {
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

		successMsg, err := assignSlotMember(r.Context(), pool, dateStr, line, shiftType, stationRole, staffID)
		warnMsg := ""
		if err != nil {
			warnMsg = err.Error()
			successMsg = ""
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, warnMsg, successMsg)
	})

	// Assign a team + its active members to a single day/line/shift slot
	mux.HandleFunc("POST /staff/schedule/assign-team", func(w http.ResponseWriter, r *http.Request) {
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

		skipped, err := assignTeamToSlot(r.Context(), pool, dateStr, line, shiftType, teamCode)
		warn := ""
		okMsg := ""
		if err != nil {
			warn = err.Error()
		} else if len(skipped) > 0 {
			warn = "Dubbelbokning stoppad för: " + strings.Join(skipped, ", ")
		} else {
			okMsg = fmt.Sprintf("Skiftlag %s tilldelat", teamCode)
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, warn, okMsg)
	})

	// Quick-fill Mon–Fri for (line, shift) with a team
	mux.HandleFunc("POST /staff/schedule/fill-week", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		teamCode := strings.TrimSpace(r.PostForm.Get("team_code"))

		year, week := resolveISOWeek(weekKey)
		days := production.WeekDays(year, week)[:5] // Mon..Fri

		var warnings []string
		filled := 0
		for _, d := range days {
			skipped, err := assignTeamToSlot(r.Context(), pool, d.ISO, line, shiftType, teamCode)
			if err != nil {
				warnings = append(warnings, d.ShortLabel+": "+err.Error())
				continue
			}
			filled++
			if len(skipped) > 0 {
				warnings = append(warnings, fmt.Sprintf("%s (%s)", d.ShortLabel, strings.Join(skipped, ", ")))
			}
		}

		params := url.Values{"tab": {"schedule"}, "week": {production.FormatISOWeekKey(year, week)}}
		params.Set("msg", fmt.Sprintf("Fyllde %d pass (%s %s)", filled, line, shiftType))
		if len(warnings) > 0 {
			params.Set("warn", "Dubbelbokning stoppad: "+strings.Join(warnings, " · "))
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})

	// Copy previous week's schedule into target week (defaulting to alternating FM <-> EM rotation)
	mux.HandleFunc("POST /staff/schedule/copy-week", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		srcKey := strings.TrimSpace(r.PostForm.Get("source_week"))
		dstKey := strings.TrimSpace(r.PostForm.Get("target_week"))
		rotateShifts := !strings.EqualFold(strings.TrimSpace(r.PostForm.Get("rotate_shifts")), "false")

		copied, skippedCount, err := copyWeekSchedule(r.Context(), pool, srcKey, dstKey, rotateShifts)
		if err != nil {
			http.Error(w, "Kunde inte kopiera vecka: "+err.Error(), http.StatusBadRequest)
			return
		}

		params := url.Values{"tab": {"schedule"}, "week": {dstKey}}
		if rotateShifts {
			params.Set("msg", fmt.Sprintf("Kopierade %d skiftpass från %s till %s (FM ↔ EM växlat)", copied, srcKey, dstKey))
		} else {
			params.Set("msg", fmt.Sprintf("Kopierade %d skiftpass från %s till %s", copied, srcKey, dstKey))
		}
		if skippedCount > 0 {
			params.Set("warn", fmt.Sprintf("%d personbokningar hoppades över p.g.a. dubbelbokning", skippedCount))
		}
		http.Redirect(w, r, "/staff?"+params.Encode(), http.StatusSeeOther)
	})

	// Clear entire shift slot
	mux.HandleFunc("POST /staff/schedule/clear", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		schedID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("schedule_id")), 10, 64)
		if err != nil || schedID <= 0 {
			http.Error(w, "Ogiltigt schema-ID", http.StatusBadRequest)
			return
		}
		if _, err := pool.Exec(r.Context(), `DELETE FROM staff_schedule WHERE id = $1`, schedID); err != nil {
			http.Error(w, "Kunde inte rensa passet", http.StatusInternalServerError)
			return
		}
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target == "#crew-builder-panel" {
			renderScheduleCellModal(
				w, r, pool,
				strings.TrimSpace(r.PostForm.Get("week")),
				strings.TrimSpace(r.PostForm.Get("date")),
				strings.TrimSpace(r.PostForm.Get("line")),
				strings.TrimSpace(r.PostForm.Get("shift_type")),
				"#crew-builder-panel",
				"",
				"Skiftpasset rensat",
			)
			return
		}
		// Close modal cleanly
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, "")
	})

	// Add individual member to shift slot
	mux.HandleFunc("POST /staff/schedule/member/add", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))
		dateStr := strings.TrimSpace(r.PostForm.Get("date"))
		line := strings.TrimSpace(r.PostForm.Get("line"))
		shiftType := strings.TrimSpace(r.PostForm.Get("shift_type"))
		staffID, err := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("staff_id")), 10, 64)
		role := strings.TrimSpace(r.PostForm.Get("station_role"))
		target := strings.TrimSpace(r.PostForm.Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}

		warn := ""
		if err != nil || staffID <= 0 {
			warn = "Välj en giltig anställd."
		} else if err := addMemberToSlot(r.Context(), pool, dateStr, line, shiftType, staffID, role); err != nil {
			warn = err.Error()
		}
		renderScheduleCellModal(w, r, pool, weekKey, dateStr, line, shiftType, target, warn, "")
	})

	// Update assigned member's station role (handles OP slot conflict gracefully)
	mux.HandleFunc("POST /staff/schedule/member/{id}/role", func(w http.ResponseWriter, r *http.Request) {
		memberRowID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		_ = r.ParseForm()
		role := strings.TrimSpace(r.PostForm.Get("station_role"))
		if !production.IsValidStationRole(role) {
			http.Error(w, "Ogiltig stationsroll", http.StatusBadRequest)
			return
		}
		target := strings.TrimSpace(r.URL.Query().Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}
		warn := ""
		if _, err := pool.Exec(
			r.Context(),
			`UPDATE staff_schedule_members SET station_role = $2 WHERE id = $1`,
			memberRowID,
			nullableStr(role),
		); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				warn = fmt.Sprintf("Positionen %s är redan upptagen i detta pass. Rensa eller byt den platsen först.", production.StationRoleDisplay(role))
			} else {
				warn = "Kunde inte uppdatera roll."
			}
		}
		renderScheduleCellModal(
			w, r, pool,
			r.URL.Query().Get("week"),
			r.URL.Query().Get("date"),
			r.URL.Query().Get("line"),
			r.URL.Query().Get("shift"),
			target,
			warn,
			"",
		)
	})

	// Remove assigned member from shift slot
	mux.HandleFunc("POST /staff/schedule/member/{id}/remove", func(w http.ResponseWriter, r *http.Request) {
		memberRowID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		if _, err := pool.Exec(r.Context(), `DELETE FROM staff_schedule_members WHERE id = $1`, memberRowID); err != nil {
			http.Error(w, "Kunde inte ta bort personal", http.StatusInternalServerError)
			return
		}
		target := strings.TrimSpace(r.URL.Query().Get("target"))
		if target != "#crew-builder-panel" {
			target = "#modal-root"
		}
		renderScheduleCellModal(
			w, r, pool,
			r.URL.Query().Get("week"),
			r.URL.Query().Get("date"),
			r.URL.Query().Get("line"),
			r.URL.Query().Get("shift"),
			target,
			"",
			"",
		)
	})

	// HTMX Team Template Slot Builder (assign/clear OP position in a reusable Skiftlag without DnD)
	mux.HandleFunc("POST /staff/teams/{code}/slot", func(w http.ResponseWriter, r *http.Request) {
		teamCode := strings.TrimSpace(r.PathValue("code"))
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		role := strings.TrimSpace(r.PostForm.Get("station_role"))
		if role == "" || !production.IsValidStationRole(role) {
			http.Error(w, "Ogiltig OP-position", http.StatusBadRequest)
			return
		}
		var staffID int64
		if rawID := strings.TrimSpace(r.PostForm.Get("staff_id")); rawID != "" {
			if parsed, err := strconv.ParseInt(rawID, 10, 64); err == nil && parsed > 0 {
				staffID = parsed
			}
		}

		if err := assignTeamTemplateSlot(r.Context(), pool, teamCode, role, staffID); err != nil {
			log.Printf("assign team template slot %s %s: %v", teamCode, role, err)
			http.Error(w, "Kunde inte uppdatera skiftlagsmall", http.StatusInternalServerError)
			return
		}

		cards, unassigned, err := loadTeamBuilderCards(r.Context(), pool)
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		activeStaff, _ := queryStaffDirectory(r.Context(), pool, "", "active")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.TeamBuildersSection(cards, unassigned, activeStaff).Render(r.Context(), w)
	})

	// Teams CRUD
	mux.HandleFunc("POST /staff/teams", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("code")))
		name := strings.TrimSpace(r.PostForm.Get("name"))
		color := strings.TrimSpace(r.PostForm.Get("color"))
		cat := strings.TrimSpace(r.PostForm.Get("category"))
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))

		if code == "" || len(code) > 20 {
			http.Error(w, "Ogiltig lagkod (1–20 tecken)", http.StatusBadRequest)
			return
		}
		if name == "" {
			name = "Lag " + code
		}
		if !strings.HasPrefix(color, "#") || len(color) != 7 {
			color = "#2563eb"
		}
		if cat != "fast" {
			cat = "linje"
		}

		_, err := pool.Exec(
			r.Context(),
			`INSERT INTO staff_teams (code, name, color, category)
			 VALUES ($1, $2, $3, $4)
			 ON CONFLICT (code) DO UPDATE SET name = EXCLUDED.name, color = EXCLUDED.color, category = EXCLUDED.category`,
			code, name, color, cat,
		)
		if err != nil {
			http.Error(w, "Kunde inte skapa lag: "+err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/staff?tab=schedule&week=%s&msg=%s", url.QueryEscape(weekKey), url.QueryEscape("Skiftlag sparat")), http.StatusSeeOther)
	})

	mux.HandleFunc("POST /staff/teams/{code}/delete", func(w http.ResponseWriter, r *http.Request) {
		code := strings.TrimSpace(r.PathValue("code"))
		_ = r.ParseForm()
		weekKey := strings.TrimSpace(r.PostForm.Get("week"))

		tx, err := pool.Begin(r.Context())
		if err == nil {
			_, _ = tx.Exec(r.Context(), `UPDATE staff SET shift_team = NULL WHERE shift_team = $1`, code)
			_, _ = tx.Exec(r.Context(), `DELETE FROM staff_teams WHERE code = $1`, code)
			_ = tx.Commit(r.Context())
		}
		http.Redirect(w, r, fmt.Sprintf("/staff?tab=schedule&week=%s&msg=%s", url.QueryEscape(weekKey), url.QueryEscape("Skiftlag borttaget")), http.StatusSeeOther)
	})

	// Staff Directory CRUD
	mux.HandleFunc("POST /staff/members", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Ogiltigt formulär", http.StatusBadRequest)
			return
		}
		in, err := parseStaffForm(r.PostForm)
		if err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		if err := createStaffMember(r.Context(), pool, in); err != nil {
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape("Anställd tillagd"), http.StatusSeeOther)
	})

	mux.HandleFunc("GET /staff/members/{id}/edit", func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		m, err := queryStaffMemberByID(r.Context(), pool, id)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Personal hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		teams, _ := queryStaffTeams(r.Context(), pool)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.StaffEditModal(m, teams).Render(r.Context(), w)
	})

	mux.HandleFunc("POST /staff/members/{id}/update", func(w http.ResponseWriter, r *http.Request) {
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
			http.Redirect(w, r, "/staff?tab=directory&warn="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape("Uppgifter uppdaterade"), http.StatusSeeOther)
	})

	mux.HandleFunc("POST /staff/members/{id}/toggle-active", func(w http.ResponseWriter, r *http.Request) {
		id, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt ID", http.StatusBadRequest)
			return
		}
		if _, err := pool.Exec(r.Context(), `UPDATE staff SET active = NOT active WHERE id = $1`, id); err != nil {
			http.Error(w, "Kunde inte ändra status", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/staff?tab=directory&msg="+url.QueryEscape("Status uppdaterad"), http.StatusSeeOther)
	})

	// Batchlogg Shift-Start Integration endpoint (pre-populates crew inputs on FM/DAG/EM click)
	mux.HandleFunc("GET /batches/planned-crew", func(w http.ResponseWriter, r *http.Request) {
		line := strings.TrimSpace(r.URL.Query().Get("line"))
		shiftType := strings.TrimSpace(r.URL.Query().Get("shift"))
		dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
		if dateStr == "" {
			dateStr = swedishNow().Format("2006-01-02")
		}
		crew, teamName, hasSched, err := queryPlannedCrewForShift(r.Context(), pool, dateStr, line, shiftType)
		if err != nil {
			log.Printf("query planned crew (%s %s %s): %v", dateStr, line, shiftType, err)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.ShiftCrewInputs(crew, teamName, hasSched).Render(r.Context(), w)
	})
}

func makeScheduleEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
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

		ch, unsubscribe := hub.SubscribeSchedule()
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
				if _, err := fmt.Fprint(w, "event: schedule-updated\ndata: refresh\n\n"); err != nil {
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

type staffFormInput struct {
	PersonalID         string
	Name               string
	Email              *string
	Phone              *string
	AppRole            string
	ShiftTeam          *string
	DefaultStationRole *string
	Competencies       string
	IsAdmin            bool
}

func parseStaffForm(values url.Values) (staffFormInput, error) {
	var in staffFormInput
	in.PersonalID = strings.TrimSpace(values.Get("personal_id"))
	in.Name = strings.TrimSpace(values.Get("name"))
	if in.PersonalID == "" || in.Name == "" {
		return in, errors.New("Anställningsnummer och namn krävs.")
	}
	in.Email = nullableStr(values.Get("email"))
	in.Phone = nullableStr(values.Get("phone"))

	role := strings.TrimSpace(values.Get("app_role"))
	if !production.IsValidAppRole(role) {
		role = "op1"
	}
	in.AppRole = role
	in.IsAdmin = role == "admin"

	team := strings.TrimSpace(values.Get("shift_team"))
	if len(team) > 40 {
		return in, errors.New("Lagkod får max vara 40 tecken.")
	}
	in.ShiftTeam = nullableStr(team)

	stRole := strings.TrimSpace(values.Get("default_station_role"))
	if !production.IsValidStationRole(stRole) {
		return in, fmt.Errorf("Ogiltig stationsroll: %q", stRole)
	}
	in.DefaultStationRole = nullableStr(stRole)
	in.Competencies = strings.TrimSpace(values.Get("competencies"))
	return in, nil
}

func createStaffMember(ctx context.Context, pool *pgxpool.Pool, in staffFormInput) error {
	_, err := pool.Exec(
		ctx,
		`INSERT INTO staff (personal_id, name, email, phone, app_role, shift_team, default_station_role, competencies, is_admin, active)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, TRUE)`,
		in.PersonalID, in.Name, in.Email, in.Phone, in.AppRole, in.ShiftTeam, in.DefaultStationRole, in.Competencies, in.IsAdmin,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return errors.New("Anställningsnummer eller e-post används redan.")
		}
		return fmt.Errorf("skapa anställd: %w", err)
	}
	return nil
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
		     shift_team = $7,
		     default_station_role = $8,
		     competencies = $9,
		     is_admin = $10
		 WHERE id = $1`,
		id, in.PersonalID, in.Name, in.Email, in.Phone, in.AppRole, in.ShiftTeam, in.DefaultStationRole, in.Competencies, in.IsAdmin,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return errors.New("Anställningsnummer eller e-post används redan.")
		}
		return fmt.Errorf("uppdatera anställd: %w", err)
	}
	return nil
}

func resolveISOWeek(weekKey string) (int, int) {
	if y, w, ok := production.ParseISOWeekKey(weekKey); ok {
		return y, w
	}
	return swedishNow().ISOWeek()
}

func loadStaffPlannerData(ctx context.Context, pool *pgxpool.Pool, tab, weekKey, q, statusFilter, flash, warn, builderDate, builderLine, builderShift string) (views.StaffPlannerData, error) {
	year, week := resolveISOWeek(weekKey)
	curKey := production.FormatISOWeekKey(year, week)
	py, pw := production.ShiftWeek(year, week, -1)
	ny, nw := production.ShiftWeek(year, week, 1)

	nowY, nowW := swedishNow().ISOWeek()
	var opts []views.WeekOption
	seenCur := false
	for i := -2; i <= 10; i++ {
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

	teams, err := queryStaffTeams(ctx, pool)
	if err != nil {
		return views.StaffPlannerData{}, err
	}

	staffList, err := queryStaffDirectory(ctx, pool, q, statusFilter)
	if err != nil {
		return views.StaffPlannerData{}, err
	}

	days := production.WeekDays(year, week)
	cells, err := queryWeekScheduleCells(ctx, pool, days[0].ISO, days[6].ISO)
	if err != nil {
		return views.StaffPlannerData{}, err
	}

	out := views.StaffPlannerData{
		ActiveTab:    tab,
		WeekKey:      curKey,
		PrevWeekKey:  production.FormatISOWeekKey(py, pw),
		NextWeekKey:  production.FormatISOWeekKey(ny, nw),
		WeekOptions:  opts,
		Days:         days,
		Teams:        teams,
		Cells:        cells,
		Staff:        staffList,
		SearchQuery:  q,
		StatusFilter: statusFilter,
		FlashMessage: flash,
		WarningMsg:   warn,
	}

	if tab == "builder" {
		if len(builderDate) != 10 {
			today := swedishNow().Format("2006-01-02")
			if today >= days[0].ISO && today <= days[6].ISO {
				builderDate = today
			} else {
				builderDate = days[0].ISO
			}
		}
		if !production.IsValidLine(builderLine) {
			builderLine = "B02"
		}
		if !production.IsValidShift(builderShift) {
			builderShift = "FM"
		}
		builderData, err := buildScheduleCellModalData(ctx, pool, curKey, builderDate, builderLine, builderShift, "#crew-builder-panel", "", "")
		if err != nil {
			return out, err
		}
		out.Builder = &builderData

		teamCards, unassigned, err := loadTeamBuilderCards(ctx, pool)
		if err != nil {
			return out, err
		}
		out.TeamBuilders = teamCards
		out.Unassigned = unassigned
	}

	return out, nil
}

func buildScheduleCellModalData(ctx context.Context, pool *pgxpool.Pool, weekKey, dateStr, line, shiftType, target, warn, okMsg string) (views.ScheduleCellModalData, error) {
	cells, err := queryWeekScheduleCells(ctx, pool, dateStr, dateStr)
	if err != nil {
		return views.ScheduleCellModalData{}, err
	}

	cellKey := fmt.Sprintf("%s_%s_%s", dateStr, line, shiftType)
	cell := cells[cellKey]
	cell.Date = dateStr
	cell.Line = line
	cell.ShiftType = shiftType

	teams, _ := queryStaffTeams(ctx, pool)
	activeStaff, _ := queryStaffDirectory(ctx, pool, "", "active")

	// Map currently assigned members by OP station_role and collect any without a role
	byRole := map[string]*views.ScheduleCellMember{}
	sameShiftRole := map[int64]string{}
	var unassigned []views.ScheduleCellMember
	for i := range cell.Members {
		m := cell.Members[i]
		if m.StationRole != "" {
			if _, exists := byRole[m.StationRole]; !exists {
				mc := m
				byRole[m.StationRole] = &mc
			}
			sameShiftRole[m.StaffID] = production.StationRoleShortOp(m.StationRole)
		} else {
			unassigned = append(unassigned, m)
			sameShiftRole[m.StaffID] = "Utan OP"
		}
	}

	positions := production.PositionsForLine(line)
	slots := make([]views.OpSlotView, 0, len(positions))
	for _, pos := range positions {
		slots = append(slots, views.OpSlotView{
			Position: pos,
			Member:   byRole[pos.Code],
		})
	}

	// Build conflict map for other lines/shifts on the same date (including OP label!)
	otherBookings := map[int64]string{}
	for k, c := range cells {
		if k == cellKey {
			continue
		}
		for _, m := range c.Members {
			label := fmt.Sprintf("%s %s", c.Line, c.ShiftType)
			if m.StationRole != "" {
				label = fmt.Sprintf("%s %s – %s", c.Line, c.ShiftType, production.StationRoleShortOp(m.StationRole))
			}
			otherBookings[m.StaffID] = label
		}
	}

	var available []views.StaffOptionWithConflict
	for _, s := range activeStaff {
		available = append(available, views.StaffOptionWithConflict{
			Member:      s,
			Conflict:    otherBookings[s.ID],
			SameShiftOp: sameShiftRole[s.ID],
		})
	}

	return views.ScheduleCellModalData{
		WeekKey:      weekKey,
		Date:         dateStr,
		Line:         line,
		ShiftType:    shiftType,
		Cell:         cell,
		Slots:        slots,
		Unassigned:   unassigned,
		Teams:        teams,
		Available:    available,
		InlineTarget: target,
		WarningMsg:   warn,
		SuccessMsg:   okMsg,
	}, nil
}

func renderScheduleCellModal(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, weekKey, dateStr, line, shiftType, target, warn, okMsg string) {
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) || len(dateStr) != 10 {
		http.Error(w, "Ogiltig schemacell", http.StatusBadRequest)
		return
	}

	modal, err := buildScheduleCellModalData(r.Context(), pool, weekKey, dateStr, line, shiftType, target, warn, okMsg)
	if err != nil {
		http.Error(w, "Databasfel", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if target == "#crew-builder-panel" {
		_ = views.CrewBuilderPanel(modal).Render(r.Context(), w)
		return
	}
	_ = views.ScheduleCellModal(modal).Render(r.Context(), w)
}

// assignSlotMember atomically assigns, moves/swaps, or clears a single OP position in a shift slot.
// Strictly enforces PostgreSQL unique constraints (no double-booking, one person per OP position).
func assignSlotMember(ctx context.Context, pool *pgxpool.Pool, dateStr, line, shiftType, stationRole string, staffID int64) (string, error) {
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) || len(dateStr) != 10 {
		return "", errors.New("Ogiltig linje, datum eller skift.")
	}
	if stationRole == "" || !production.IsValidStationRole(stationRole) {
		return "", fmt.Errorf("Ogiltig OP-position: %q", stationRole)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Clearing the slot
	if staffID <= 0 {
		_, err := tx.Exec(
			ctx,
			`DELETE FROM staff_schedule_members
			 WHERE work_date = $1::date AND line = $2 AND shift_type = $3 AND station_role = $4`,
			dateStr, line, shiftType, stationRole,
		)
		if err != nil {
			return "", fmt.Errorf("rensa position: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s rensad", production.StationRoleDisplay(stationRole)), nil
	}

	var staffName string
	if err := tx.QueryRow(ctx, `SELECT name FROM staff WHERE id = $1`, staffID).Scan(&staffName); err != nil {
		return "", errors.New("Anställd hittades inte.")
	}

	// Pre-check double-booking on ANOTHER line or shift on the same date
	var cLine, cShift, cRole string
	err = tx.QueryRow(
		ctx,
		`SELECT sc.line, sc.shift_type, COALESCE(sm.station_role, '')
		 FROM staff_schedule_members sm
		 JOIN staff_schedule sc ON sc.id = sm.schedule_id
		 WHERE sm.work_date = $1::date
		   AND sm.staff_id = $2
		   AND NOT (sc.line = $3 AND sc.shift_type = $4)
		 LIMIT 1`,
		dateStr, staffID, line, shiftType,
	).Scan(&cLine, &cShift, &cRole)
	if err == nil {
		if cRole != "" {
			return "", fmt.Errorf("Dubbelbokning stoppad – %s är redan bokad på %s %s (%s) den %s.",
				staffName, cLine, cShift, production.StationRoleDisplay(cRole), dateStr)
		}
		return "", fmt.Errorf("Dubbelbokning stoppad – %s är redan bokad på %s %s den %s.",
			staffName, cLine, cShift, dateStr)
	}

	var scheduleID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO staff_schedule (work_date, line, shift_type, updated_at)
		 VALUES ($1::date, $2, $3, NOW())
		 ON CONFLICT (work_date, line, shift_type)
		 DO UPDATE SET updated_at = NOW()
		 RETURNING id`,
		dateStr, line, shiftType,
	).Scan(&scheduleID)
	if err != nil {
		return "", fmt.Errorf("skapa schemapass: %w", err)
	}

	// Check if staffID is already in THIS schedule slot (moving or swapping OP positions)
	var selfRowID int64
	var selfPrevRole string
	inSameShift := tx.QueryRow(
		ctx,
		`SELECT id, COALESCE(station_role, '') FROM staff_schedule_members WHERE schedule_id = $1 AND staff_id = $2`,
		scheduleID, staffID,
	).Scan(&selfRowID, &selfPrevRole) == nil

	// Check if someone currently occupies target stationRole in THIS schedule slot
	var occRowID, occStaffID int64
	hasOccupant := tx.QueryRow(
		ctx,
		`SELECT id, staff_id FROM staff_schedule_members WHERE schedule_id = $1 AND station_role = $2`,
		scheduleID, stationRole,
	).Scan(&occRowID, &occStaffID) == nil

	if inSameShift {
		if hasOccupant && occRowID == selfRowID {
			_ = tx.Commit(ctx)
			return fmt.Sprintf("%s är redan på %s", staffName, production.StationRoleDisplay(stationRole)), nil
		}
		if hasOccupant {
			// Atomic swap between selfPrevRole and stationRole
			if _, err := tx.Exec(ctx, `UPDATE staff_schedule_members SET station_role = NULL WHERE id IN ($1, $2)`, selfRowID, occRowID); err != nil {
				return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
			}
			if _, err := tx.Exec(ctx, `UPDATE staff_schedule_members SET station_role = $2 WHERE id = $1`, selfRowID, stationRole); err != nil {
				return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
			}
			if _, err := tx.Exec(ctx, `UPDATE staff_schedule_members SET station_role = $2 WHERE id = $1`, occRowID, nullableStr(selfPrevRole)); err != nil {
				return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
			}
		} else {
			if _, err := tx.Exec(ctx, `UPDATE staff_schedule_members SET station_role = $2 WHERE id = $1`, selfRowID, stationRole); err != nil {
				return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
			}
		}
	} else {
		if hasOccupant {
			if _, err := tx.Exec(ctx, `DELETE FROM staff_schedule_members WHERE id = $1`, occRowID); err != nil {
				return "", err
			}
		}
		if _, err := tx.Exec(
			ctx,
			`INSERT INTO staff_schedule_members (schedule_id, work_date, line, shift_type, staff_id, station_role)
			 VALUES ($1, $2::date, $3, $4, $5, $6)`,
			scheduleID, dateStr, line, shiftType, staffID, stationRole,
		); err != nil {
			return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return "", mapScheduleUniqueErr(err, staffName, line, shiftType, stationRole)
	}
	return fmt.Sprintf("%s tilldelad som %s", staffName, production.StationRoleDisplay(stationRole)), nil
}

func mapScheduleUniqueErr(err error, staffName, line, shiftType, stationRole string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == "idx_schedule_members_one_per_op_slot" {
			return fmt.Errorf("Positionen %s är redan upptagen på %s %s.", production.StationRoleDisplay(stationRole), line, shiftType)
		}
		return fmt.Errorf("Dubbelbokning stoppad – %s är redan bokad detta datum/skift.", staffName)
	}
	return err
}

func assignTeamTemplateSlot(ctx context.Context, pool *pgxpool.Pool, teamCode, stationRole string, staffID int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Clear existing occupant of (teamCode, stationRole)
	if _, err := tx.Exec(
		ctx,
		`UPDATE staff SET default_station_role = NULL WHERE shift_team = $1 AND default_station_role = $2`,
		teamCode, stationRole,
	); err != nil {
		return err
	}

	if staffID > 0 {
		if _, err := tx.Exec(
			ctx,
			`UPDATE staff SET shift_team = $2, default_station_role = $3 WHERE id = $1`,
			staffID, teamCode, stationRole,
		); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func loadTeamBuilderCards(ctx context.Context, pool *pgxpool.Pool) ([]views.TeamBuilderCard, []views.StaffMemberRow, error) {
	teams, err := queryStaffTeams(ctx, pool)
	if err != nil {
		return nil, nil, err
	}
	staffList, err := queryStaffDirectory(ctx, pool, "", "active")
	if err != nil {
		return nil, nil, err
	}

	byTeam := map[string][]views.StaffMemberRow{}
	var unassigned []views.StaffMemberRow
	for _, s := range staffList {
		if strings.TrimSpace(s.ShiftTeam) == "" {
			unassigned = append(unassigned, s)
			continue
		}
		byTeam[s.ShiftTeam] = append(byTeam[s.ShiftTeam], s)
	}

	cards := make([]views.TeamBuilderCard, 0, len(teams))
	for _, t := range teams {
		members := byTeam[t.Code]
		roleMap := map[string]*views.StaffMemberRow{}
		var extra []views.StaffMemberRow
		for i := range members {
			m := members[i]
			if m.DefaultStationRole != "" {
				if _, exists := roleMap[m.DefaultStationRole]; !exists {
					mc := m
					roleMap[m.DefaultStationRole] = &mc
					continue
				}
			}
			extra = append(extra, m)
		}
		slots := make([]views.TeamSlotView, 0, len(production.AllOpPositions))
		for _, pos := range production.AllOpPositions {
			slots = append(slots, views.TeamSlotView{
				Position: pos,
				Member:   roleMap[pos.Code],
			})
		}
		cards = append(cards, views.TeamBuilderCard{
			Team:       t,
			Slots:      slots,
			Unassigned: extra,
		})
	}
	return cards, unassigned, nil
}

func assignTeamToSlot(ctx context.Context, pool *pgxpool.Pool, dateStr, line, shiftType, teamCode string) ([]string, error) {
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) {
		return nil, errors.New("Ogiltig linje eller skift.")
	}
	if teamCode == "" {
		return nil, errors.New("Välj ett skiftlag.")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var scheduleID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO staff_schedule (work_date, line, shift_type, team_code, updated_at)
		 VALUES ($1::date, $2, $3, $4, NOW())
		 ON CONFLICT (work_date, line, shift_type)
		 DO UPDATE SET team_code = EXCLUDED.team_code, updated_at = NOW()
		 RETURNING id`,
		dateStr, line, shiftType, teamCode,
	).Scan(&scheduleID)
	if err != nil {
		return nil, fmt.Errorf("spara schemapass: %w", err)
	}

	// Replace members in this slot with the team's active members (respecting date uniqueness)
	if _, err := tx.Exec(ctx, `DELETE FROM staff_schedule_members WHERE schedule_id = $1`, scheduleID); err != nil {
		return nil, err
	}

	rows, err := tx.Query(
		ctx,
		`SELECT id, name, COALESCE(default_station_role, '')
		 FROM staff
		 WHERE active = TRUE AND shift_team = $1
		 ORDER BY name`,
		teamCode,
	)
	if err != nil {
		return nil, err
	}
	type teamMem struct {
		id   int64
		name string
		role string
	}
	var members []teamMem
	for rows.Next() {
		var m teamMem
		if err := rows.Scan(&m.id, &m.name, &m.role); err != nil {
			rows.Close()
			return nil, err
		}
		members = append(members, m)
	}
	rows.Close()

	var skipped []string
	usedRoles := map[string]bool{}
	for _, m := range members {
		var conflictLine, conflictShift string
		err := tx.QueryRow(
			ctx,
			`SELECT sc.line, sc.shift_type
			 FROM staff_schedule_members sm
			 JOIN staff_schedule sc ON sc.id = sm.schedule_id
			 WHERE sm.work_date = $1::date AND sm.staff_id = $2 AND sm.schedule_id <> $3
			 LIMIT 1`,
			dateStr, m.id, scheduleID,
		).Scan(&conflictLine, &conflictShift)
		if err == nil {
			skipped = append(skipped, fmt.Sprintf("%s (%s %s)", m.name, conflictLine, conflictShift))
			continue
		}

		roleToSet := m.role
		if roleToSet != "" {
			if usedRoles[roleToSet] {
				roleToSet = ""
			} else {
				usedRoles[roleToSet] = true
			}
		}

		if _, err := tx.Exec(
			ctx,
			`INSERT INTO staff_schedule_members (schedule_id, work_date, line, shift_type, staff_id, station_role)
			 VALUES ($1, $2::date, $3, $4, $5, $6)`,
			scheduleID, dateStr, line, shiftType, m.id, nullableStr(roleToSet),
		); err != nil {
			skipped = append(skipped, m.name)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return skipped, nil
}

func addMemberToSlot(ctx context.Context, pool *pgxpool.Pool, dateStr, line, shiftType string, staffID int64, role string) error {
	if !production.IsValidLine(line) || !production.IsValidShift(shiftType) {
		return errors.New("Ogiltig linje eller skift.")
	}
	if !production.IsValidStationRole(role) {
		return errors.New("Ogiltig stationsroll.")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Friendly pre-check for double-booking on same date
	var cLine, cShift, sName, defaultRole string
	_ = tx.QueryRow(ctx, `SELECT name, COALESCE(default_station_role, '') FROM staff WHERE id = $1`, staffID).Scan(&sName, &defaultRole)
	if role == "" {
		role = defaultRole
	}

	err = tx.QueryRow(
		ctx,
		`SELECT sc.line, sc.shift_type
		 FROM staff_schedule_members sm
		 JOIN staff_schedule sc ON sc.id = sm.schedule_id
		 WHERE sm.work_date = $1::date AND sm.staff_id = $2
		 LIMIT 1`,
		dateStr, staffID,
	).Scan(&cLine, &cShift)
	if err == nil {
		return fmt.Errorf("Dubbelbokning stoppad – %s är redan bokad på %s %s (%s).", sName, cLine, cShift, dateStr)
	}

	var scheduleID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO staff_schedule (work_date, line, shift_type, updated_at)
		 VALUES ($1::date, $2, $3, NOW())
		 ON CONFLICT (work_date, line, shift_type)
		 DO UPDATE SET updated_at = NOW()
		 RETURNING id`,
		dateStr, line, shiftType,
	).Scan(&scheduleID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(
		ctx,
		`INSERT INTO staff_schedule_members (schedule_id, work_date, line, shift_type, staff_id, station_role)
		 VALUES ($1, $2::date, $3, $4, $5, $6)`,
		scheduleID, dateStr, line, shiftType, staffID, nullableStr(role),
	)
	if err != nil {
		return mapScheduleUniqueErr(err, sName, line, shiftType, role)
	}
	return tx.Commit(ctx)
}

func copyWeekSchedule(ctx context.Context, pool *pgxpool.Pool, srcWeekKey, dstWeekKey string, rotateShifts bool) (copiedSlots int, skippedMembers int, err error) {
	sy, sw, ok1 := production.ParseISOWeekKey(srcWeekKey)
	dy, dw, ok2 := production.ParseISOWeekKey(dstWeekKey)
	if !ok1 || !ok2 {
		return 0, 0, errors.New("ogiltiga veckonycklar")
	}

	srcDays := production.WeekDays(sy, sw)
	dstDays := production.WeekDays(dy, dw)
	srcCells, err := queryWeekScheduleCells(ctx, pool, srcDays[0].ISO, srcDays[6].ISO)
	if err != nil {
		return 0, 0, err
	}

	dayOffset := map[string]string{}
	for i := 0; i < 7; i++ {
		dayOffset[srcDays[i].ISO] = dstDays[i].ISO
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, c := range srcCells {
		targetDate, ok := dayOffset[c.Date]
		if !ok {
			continue
		}
		targetShift := c.ShiftType
		if rotateShifts {
			targetShift = production.AlternateShiftType(c.ShiftType)
		}
		var newSchedID int64
		err := tx.QueryRow(
			ctx,
			`INSERT INTO staff_schedule (work_date, line, shift_type, team_code, notes, updated_at)
			 VALUES ($1::date, $2, $3, $4, $5, NOW())
			 ON CONFLICT (work_date, line, shift_type)
			 DO UPDATE SET team_code = EXCLUDED.team_code, notes = EXCLUDED.notes, updated_at = NOW()
			 RETURNING id`,
			targetDate, c.Line, targetShift, nullableStr(c.TeamCode), c.Notes,
		).Scan(&newSchedID)
		if err != nil {
			return 0, 0, err
		}
		copiedSlots++

		for _, m := range c.Members {
			tag, err := tx.Exec(
				ctx,
				`INSERT INTO staff_schedule_members (schedule_id, work_date, line, shift_type, staff_id, station_role)
				 VALUES ($1, $2::date, $3, $4, $5, $6)
				 ON CONFLICT DO NOTHING`,
				newSchedID, targetDate, c.Line, targetShift, m.StaffID, nullableStr(m.StationRole),
			)
			if err != nil {
				return 0, 0, err
			}
			if tag.RowsAffected() == 0 {
				skippedMembers++
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return copiedSlots, skippedMembers, nil
}

func queryStaffTeams(ctx context.Context, pool *pgxpool.Pool) ([]views.TeamRow, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT t.code, t.name, t.color, t.category, COUNT(s.id) FILTER (WHERE s.active = TRUE)::int
		 FROM staff_teams t
		 LEFT JOIN staff s ON s.shift_team = t.code
		 GROUP BY t.code
		 ORDER BY (t.category = 'fast'), t.name`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.TeamRow
	for rows.Next() {
		var t views.TeamRow
		if err := rows.Scan(&t.Code, &t.Name, &t.Color, &t.Category, &t.MemberCount); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func queryStaffDirectory(ctx context.Context, pool *pgxpool.Pool, q, statusFilter string) ([]views.StaffMemberRow, error) {
	const sql = `
		SELECT
			id,
			personal_id,
			name,
			COALESCE(email, ''),
			COALESCE(phone, ''),
			app_role,
			COALESCE(shift_team, ''),
			COALESCE(default_station_role, ''),
			COALESCE(competencies, ''),
			is_admin,
			active
		FROM staff
		WHERE (
			$1 = ''
			OR name ILIKE '%' || $1 || '%'
			OR personal_id ILIKE '%' || $1 || '%'
			OR COALESCE(email, '') ILIKE '%' || $1 || '%'
			OR COALESCE(shift_team, '') ILIKE '%' || $1 || '%'
			OR COALESCE(competencies, '') ILIKE '%' || $1 || '%'
		)
		  AND (
			$2 = 'all'
			OR ($2 = 'active' AND active = TRUE)
			OR ($2 = 'inactive' AND active = FALSE)
		)
		ORDER BY active DESC, name ASC
	`
	rows, err := pool.Query(ctx, sql, q, statusFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.StaffMemberRow
	for rows.Next() {
		var m views.StaffMemberRow
		if err := rows.Scan(
			&m.ID, &m.PersonalID, &m.Name, &m.Email, &m.Phone,
			&m.AppRole, &m.ShiftTeam, &m.DefaultStationRole,
			&m.Competencies, &m.IsAdmin, &m.Active,
		); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

func queryStaffMemberByID(ctx context.Context, pool *pgxpool.Pool, id int64) (views.StaffMemberRow, error) {
	var m views.StaffMemberRow
	err := pool.QueryRow(
		ctx,
		`SELECT
			id, personal_id, name, COALESCE(email, ''), COALESCE(phone, ''),
			app_role, COALESCE(shift_team, ''), COALESCE(default_station_role, ''),
			COALESCE(competencies, ''), is_admin, active
		 FROM staff WHERE id = $1`,
		id,
	).Scan(
		&m.ID, &m.PersonalID, &m.Name, &m.Email, &m.Phone,
		&m.AppRole, &m.ShiftTeam, &m.DefaultStationRole,
		&m.Competencies, &m.IsAdmin, &m.Active,
	)
	return m, err
}

func queryWeekScheduleCells(ctx context.Context, pool *pgxpool.Pool, startISO, endISO string) (map[string]views.ScheduleCell, error) {
	cells := make(map[string]views.ScheduleCell)
	byID := make(map[int64]string)

	rows, err := pool.Query(
		ctx,
		`SELECT
			sc.id,
			to_char(sc.work_date, 'YYYY-MM-DD'),
			sc.line,
			sc.shift_type,
			COALESCE(sc.team_code, ''),
			COALESCE(t.name, COALESCE(sc.team_code, 'Anpassat')),
			COALESCE(t.color, '#334155'),
			COALESCE(sc.notes, '')
		 FROM staff_schedule sc
		 LEFT JOIN staff_teams t ON t.code = sc.team_code
		 WHERE sc.work_date BETWEEN $1::date AND $2::date`,
		startISO, endISO,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c views.ScheduleCell
		if err := rows.Scan(&c.ScheduleID, &c.Date, &c.Line, &c.ShiftType, &c.TeamCode, &c.TeamName, &c.TeamColor, &c.Notes); err != nil {
			rows.Close()
			return nil, err
		}
		key := fmt.Sprintf("%s_%s_%s", c.Date, c.Line, c.ShiftType)
		cells[key] = c
		byID[c.ScheduleID] = key
	}
	rows.Close()

	mRows, err := pool.Query(
		ctx,
		`SELECT sm.id, sm.schedule_id, sm.staff_id, s.personal_id, s.name, COALESCE(sm.station_role, '')
		 FROM staff_schedule_members sm
		 JOIN staff s ON s.id = sm.staff_id
		 WHERE sm.work_date BETWEEN $1::date AND $2::date
		 ORDER BY s.name ASC`,
		startISO, endISO,
	)
	if err != nil {
		return nil, err
	}
	defer mRows.Close()

	for mRows.Next() {
		var m views.ScheduleCellMember
		var schedID int64
		if err := mRows.Scan(&m.ID, &schedID, &m.StaffID, &m.PersonalID, &m.Name, &m.StationRole); err != nil {
			return nil, err
		}
		key, ok := byID[schedID]
		if !ok {
			continue
		}
		c := cells[key]
		c.Members = append(c.Members, m)
		cells[key] = c
	}
	if err := mRows.Err(); err != nil {
		return nil, err
	}

	// Sort each cell's members by canonical station role order (P01..P04, Blandare, Truck)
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

	return cells, nil
}

// queryPlannedCrewForShift fetches the scheduled crew for (date, line, shiftType) to pre-populate Batchlogg's shift start wizard.
func queryPlannedCrewForShift(ctx context.Context, pool *pgxpool.Pool, dateStr, line, shiftType string) (production.ShiftCrew, string, bool, error) {
	var scheduleID int64
	var teamName string
	err := pool.QueryRow(
		ctx,
		`SELECT sc.id, COALESCE(t.name, COALESCE(sc.team_code, ''))
		 FROM staff_schedule sc
		 LEFT JOIN staff_teams t ON t.code = sc.team_code
		 WHERE sc.work_date = $1::date AND sc.line = $2 AND sc.shift_type = $3`,
		dateStr, line, shiftType,
	).Scan(&scheduleID, &teamName)
	if errors.Is(err, pgx.ErrNoRows) {
		return production.ShiftCrew{}, "", false, nil
	}
	if err != nil {
		return production.ShiftCrew{}, "", false, err
	}

	rows, err := pool.Query(
		ctx,
		`SELECT sm.staff_id, s.personal_id, s.name, COALESCE(s.email, ''), COALESCE(sm.station_role, '')
		 FROM staff_schedule_members sm
		 JOIN staff s ON s.id = sm.staff_id
		 WHERE sm.schedule_id = $1
		 ORDER BY s.name`,
		scheduleID,
	)
	if err != nil {
		return production.ShiftCrew{}, teamName, true, err
	}
	defer rows.Close()

	var members []production.PlannedMember
	for rows.Next() {
		var m production.PlannedMember
		if err := rows.Scan(&m.StaffID, &m.PersonalID, &m.Name, &m.Email, &m.StationRole); err != nil {
			return production.ShiftCrew{}, teamName, true, err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return production.ShiftCrew{}, teamName, true, err
	}

	return production.BuildShiftCrewFromMembers(members), teamName, true, nil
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
			if m.StationRole == "P01" {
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
