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
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/production"
	"substrum/views"
)

var (
	validChecklistTriggers = map[string]bool{
		"shift_start":         true,
		"batch_start":         true,
		"between_batch_phase": true,
		"handover":            true,
		"manual":              true,
	}
	validChecklistItemTypes = map[string]bool{
		"ok_nok":   true,
		"number":   true,
		"text":     true,
		"boolean":  true,
		"checkbox": true,
	}
	reChecklistSlugInvalid = regexp.MustCompile(`[^a-z0-9_]+`)
	reUUIDv4               = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

func registerChecklistRoutes(mux *http.ServeMux, pool *pgxpool.Pool) {
	// --- Operator-facing endpoints (Batchlogg, protected by requireLineScope / shift/batch scope) ---

	// HTMX fragment listing open checklists for a line from v_open_checklists
	mux.HandleFunc("GET /checklists/open", func(w http.ResponseWriter, r *http.Request) {
		line := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("line")))
		if !production.IsValidLine(line) {
			line = production.DefaultLine
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		var shiftID int64
		var shiftFilter *int64
		if activeShift, sErr := queryActiveShiftForLine(r.Context(), pool, line, nil); sErr == nil && activeShift != nil && scope.AllowsShiftSummary(activeShift) {
			shiftID = activeShift.ID
			if scope.Restricted {
				shiftFilter = &activeShift.ID
			}
		} else if scope.Restricted {
			// Restricted operator has no matching active shift on this line -> render empty panel
			renderComponent(w, r, "open checklists panel", views.OpenChecklistsPanel(line, 0, nil, nil))
			return
		}
		openItems, err := queryOpenChecklistsForLine(r.Context(), pool, line, shiftFilter)
		if err != nil {
			log.Printf("query open checklists (%s): %v", line, err)
			http.Error(w, "Databasfel vid laddning av checklistor", http.StatusInternalServerError)
			return
		}
		manualOpts, _ := listManualChecklistOptions(r.Context(), pool, line)
		renderComponent(w, r, "open checklists panel", views.OpenChecklistsPanel(line, shiftID, openItems, manualOpts))
	})

	// Operator modal to fill out a specific checklist instance
	mux.HandleFunc("GET /checklists/{id}", func(w http.ResponseWriter, r *http.Request) {
		instID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt checklist-ID", http.StatusBadRequest)
			return
		}
		inst, err := queryChecklistInstance(r.Context(), pool, instID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Checklista hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query operator checklist %d: %v", instID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if !requireChecklistAccess(w, r, pool, inst) {
			return
		}
		renderComponent(w, r, "operator checklist modal", views.ChecklistOperatorModal(inst))
	})

	// Operator submit endpoint (validates required + min/max + signature + client_id idempotency)
	mux.HandleFunc("POST /checklists/{id}/submit", func(w http.ResponseWriter, r *http.Request) {
		instID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt checklist-ID", http.StatusBadRequest)
			return
		}
		inst, err := queryChecklistInstance(r.Context(), pool, instID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Checklista hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query checklist before submit %d: %v", instID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if !requireChecklistAccess(w, r, pool, inst) {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		actor := actorName(r, "Operatör")
		if _, err := completeChecklistInstance(r.Context(), pool, instID, r.PostForm, actor); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-Offline-Replay") == "true" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Trigger", "checklists-updated")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(inst.Line), url.QueryEscape("Checklista sparad")), http.StatusSeeOther)
	})

	// Operator action: manually spawn an active checklist template (e.g. atp_swab or cleaning_daily) on active shift/batch
	mux.HandleFunc("POST /checklists/manual", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		line := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("line")))
		if !production.IsValidLine(line) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		scope, ok := requireLineScope(w, r, pool, line)
		if !ok {
			return
		}
		activeShift, err := queryActiveShiftForLine(r.Context(), pool, line, nil)
		if err != nil {
			http.Error(w, "Databasfel vid hämtning av aktivt skift", http.StatusInternalServerError)
			return
		}
		if activeShift == nil {
			http.Error(w, fmt.Sprintf("Inget aktivt skift på linje %s", line), http.StatusConflict)
			return
		}
		if !scope.AllowsShiftSummary(activeShift) {
			http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
			return
		}

		tplCode := strings.TrimSpace(r.PostForm.Get("template_code"))
		if tplCode == "" {
			http.Error(w, "Välj en checklistmall", http.StatusBadRequest)
			return
		}
		if _, err := startManualChecklistForShift(r.Context(), pool, line, activeShift.ID, tplCode); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if r.Header.Get("HX-Request") == "true" {
			var shiftFilter *int64
			if scope.Restricted {
				shiftFilter = &activeShift.ID
			}
			openItems, _ := queryOpenChecklistsForLine(r.Context(), pool, line, shiftFilter)
			manualOpts, _ := listManualChecklistOptions(r.Context(), pool, line)
			w.Header().Set("HX-Trigger", "checklists-updated")
			renderComponent(w, r, "open checklists panel", views.OpenChecklistsPanel(line, activeShift.ID, openItems, manualOpts))
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape("Checklista startad")), http.StatusSeeOther)
	})

	// --- Admin routes (/checklists) ---

	// Main Admin Page (/checklists)
	mux.Handle("GET /checklists", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tab := normalizeChecklistsTab(r.URL.Query().Get("tab"))
		flash := strings.TrimSpace(r.URL.Query().Get("msg"))
		errMsg := strings.TrimSpace(r.URL.Query().Get("err"))
		showNew := r.URL.Query().Get("new") == "1"

		var editID int64
		if raw := strings.TrimSpace(r.URL.Query().Get("edit")); raw != "" {
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
				editID = id
				tab = "templates"
			}
		}

		data, err := loadChecklistsAdminData(r.Context(), pool, tab, editID, showNew, flash, errMsg)
		if err != nil {
			log.Printf("load checklists admin: %v", err)
			http.Error(w, "Databasfel vid laddning av checklistor", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "checklists admin", views.ChecklistsAdminPage(data))
	})))

	// Create checklist template
	mux.Handle("POST /checklists/templates", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			redirectChecklists(w, r, "templates", "", "Kunde inte läsa formulärdata")
			return
		}
		in, err := parseChecklistTemplateForm(r.PostForm)
		if err != nil {
			redirectChecklists(w, r, "templates", "", err.Error())
			return
		}
		if _, err := createChecklistTemplate(r.Context(), pool, in); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				redirectChecklists(w, r, "templates", "", fmt.Sprintf("Mallkoden %q används redan — välj en unik kod.", in.Code))
				return
			}
			log.Printf("create checklist template: %v", err)
			redirectChecklists(w, r, "templates", "", "Kunde inte skapa checklistmall: "+err.Error())
			return
		}
		redirectChecklists(w, r, "templates", fmt.Sprintf("Checklistmall %q skapad (%d punkter)", in.Name, len(in.Items)), "")
	})))

	// Update checklist template
	mux.Handle("POST /checklists/templates/{id}/update", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tplID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "templates", "", "Ogiltigt mall-ID")
			return
		}
		if err := r.ParseForm(); err != nil {
			redirectChecklists(w, r, "templates", "", "Kunde inte läsa formulärdata")
			return
		}
		in, err := parseChecklistTemplateForm(r.PostForm)
		if err != nil {
			redirectChecklists(w, r, "templates", "", err.Error())
			return
		}
		if err := updateChecklistTemplate(r.Context(), pool, tplID, in); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				redirectChecklists(w, r, "templates", "", fmt.Sprintf("Mallkoden %q används redan av en annan mall.", in.Code))
				return
			}
			log.Printf("update checklist template %d: %v", tplID, err)
			redirectChecklists(w, r, "templates", "", "Kunde inte uppdatera checklistmall")
			return
		}
		redirectChecklists(w, r, "templates", fmt.Sprintf("Checklistmall %q uppdaterad (%d punkter)", in.Name, len(in.Items)), "")
	})))

	// Toggle template active/inactive
	mux.Handle("POST /checklists/templates/{id}/toggle", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tplID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "templates", "", "Ogiltigt mall-ID")
			return
		}
		var name string
		var active bool
		err = pool.QueryRow(
			r.Context(),
			`UPDATE checklist_templates
			 SET is_active = NOT is_active, updated_at = NOW()
			 WHERE id = $1
			 RETURNING name, is_active`,
			tplID,
		).Scan(&name, &active)
		if err != nil {
			redirectChecklists(w, r, "templates", "", "Checklistmall hittades inte")
			return
		}
		state := "inaktiverad"
		if active {
			state = "aktiverad"
		}
		redirectChecklists(w, r, "templates", fmt.Sprintf("Mall %q %s", name, state), "")
	})))

	// Duplicate template (handy for customer-specific variants)
	mux.Handle("POST /checklists/templates/{id}/duplicate", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tplID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "templates", "", "Ogiltigt mall-ID")
			return
		}
		newID, newName, err := duplicateChecklistTemplate(r.Context(), pool, tplID)
		if err != nil {
			log.Printf("duplicate checklist template %d: %v", tplID, err)
			redirectChecklists(w, r, "templates", "", "Kunde inte duplicera checklistmall")
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/checklists?tab=templates&edit=%d&msg=%s", newID, url.QueryEscape(fmt.Sprintf("Kopia %q skapad — anpassa och spara", newName))), http.StatusSeeOther)
	})))

	// Delete unused template
	mux.Handle("POST /checklists/templates/{id}/delete", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tplID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "templates", "", "Ogiltigt mall-ID")
			return
		}
		var name string
		err = pool.QueryRow(r.Context(), `DELETE FROM checklist_templates WHERE id = $1 RETURNING name`, tplID).Scan(&name)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				redirectChecklists(w, r, "templates", "", "Mallen används av sparade checklistor och kan inte raderas — inaktivera den i stället.")
				return
			}
			redirectChecklists(w, r, "templates", "", "Kunde inte radera checklistmall")
			return
		}
		redirectChecklists(w, r, "templates", fmt.Sprintf("Mall %q borttagen", name), "")
	})))

	// Dispatch a one-off (ad-hoc or template-based) checklist instance
	mux.Handle("POST /checklists/one-off", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			redirectChecklists(w, r, "oneoff", "", "Kunde inte läsa formulärdata")
			return
		}
		id, title, err := dispatchOneOffChecklist(r.Context(), pool, r.PostForm)
		if err != nil {
			redirectChecklists(w, r, "oneoff", "", err.Error())
			return
		}
		redirectChecklists(w, r, "instances", fmt.Sprintf("Engångschecklista %q (#%d) skapad och redo att fyllas i", title, id), "")
	})))

	// HTMX modal to view or test-fill/sign a checklist instance
	mux.Handle("GET /checklists/instances/{id}/modal", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		instID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt checklist-ID", http.StatusBadRequest)
			return
		}
		inst, err := queryChecklistInstance(r.Context(), pool, instID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Checklista hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query checklist instance %d: %v", instID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		renderComponent(w, r, "checklist instance modal", views.ChecklistInstanceModal(inst))
	})))

	// Complete or skip a checklist instance (with responses + optional SVG signature)
	mux.Handle("POST /checklists/instances/{id}/complete", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		instID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "instances", "", "Ogiltigt checklist-ID")
			return
		}
		if err := r.ParseForm(); err != nil {
			redirectChecklists(w, r, "instances", "", "Kunde inte läsa formulärdata")
			return
		}
		actor := actorName(r, "Admin")
		status, err := completeChecklistInstance(r.Context(), pool, instID, r.PostForm, actor)
		if err != nil {
			redirectChecklists(w, r, "instances", "", err.Error())
			return
		}
		redirectChecklists(w, r, "instances", fmt.Sprintf("Checklista #%d sparad med status: %s", instID, views.ChecklistStatusLabel(status)), "")
	})))

	// Delete a checklist instance (admin cleanup / test runs)
	mux.Handle("POST /checklists/instances/{id}/delete", auth.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		instID, err := parsePathInt64(r, "id")
		if err != nil {
			redirectChecklists(w, r, "instances", "", "Ogiltigt checklist-ID")
			return
		}
		if _, err := pool.Exec(r.Context(), `DELETE FROM checklists WHERE id = $1`, instID); err != nil {
			redirectChecklists(w, r, "instances", "", "Kunde inte radera checklista")
			return
		}
		redirectChecklists(w, r, "instances", fmt.Sprintf("Checklista #%d raderad", instID), "")
	})))
}

func normalizeChecklistsTab(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "oneoff":
		return "oneoff"
	case "instances":
		return "instances"
	default:
		return "templates"
	}
}

func redirectChecklists(w http.ResponseWriter, r *http.Request, tab, msg, errMsg string) {
	q := url.Values{}
	q.Set("tab", normalizeChecklistsTab(tab))
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	http.Redirect(w, r, "/checklists?"+q.Encode(), http.StatusSeeOther)
}

type checklistTemplateInput struct {
	Code            string
	Name            string
	Category        string
	TriggerEvent    string
	TriggerFilter   map[string]any
	ApplicableLines []string
	IsBlocking      bool
	RequiresSign    bool
	IsActive        bool
	Items           []views.ChecklistItemDef
}

func normalizeChecklistSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	repl := strings.NewReplacer("å", "a", "ä", "a", "ö", "o", "-", "_", " ", "_")
	s = repl.Replace(s)
	s = reChecklistSlugInvalid.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	return s
}

var canonicalA4ChecklistKeys = map[string]string{
	"cipcheck":              "cipCheck",
	"desfiller":             "desFiller",
	"filllevel":             "fillLevel",
	"datemarker":            "dateMarker",
	"rinsertype":            "rinserType",
	"refractometer":         "refractometer",
	"product_sheet_checked": "product_sheet_checked",
	"productsheet":          "productSheet",
}

func normalizeChecklistItemKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if canon, ok := canonicalA4ChecklistKeys[strings.ToLower(trimmed)]; ok {
		return canon
	}
	return normalizeChecklistSlug(trimmed)
}

func parseChecklistItemsJSON(raw string) ([]views.ChecklistItemDef, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("lägg till minst en kontrollpunkt i checklistan")
	}
	var parsed []views.ChecklistItemDef
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("ogiltigt format på kontrollpunkter: %w", err)
	}

	usedKeys := make(map[string]int, len(parsed))
	cleaned := make([]views.ChecklistItemDef, 0, len(parsed))
	for i, it := range parsed {
		it.Label = strings.TrimSpace(it.Label)
		if it.Label == "" {
			continue
		}
		it.Section = strings.TrimSpace(it.Section)
		it.Type = strings.ToLower(strings.TrimSpace(it.Type))
		if !validChecklistItemTypes[it.Type] {
			return nil, fmt.Errorf("punkt %d har ogiltig fälttyp %q", i+1, it.Type)
		}
		it.Unit = strings.TrimSpace(it.Unit)
		if it.Type != "number" {
			it.Unit = ""
			it.Min = nil
			it.Max = nil
		} else if it.Min != nil && it.Max != nil && *it.Min > *it.Max {
			return nil, fmt.Errorf("punkt %q: min-värde får inte vara större än max-värde", it.Label)
		}

		key := normalizeChecklistItemKey(it.Key)
		if key == "" {
			key = normalizeChecklistSlug(it.Label)
		}
		if key == "" {
			key = fmt.Sprintf("item_%d", i+1)
		}
		if cnt := usedKeys[key]; cnt > 0 {
			usedKeys[key] = cnt + 1
			key = fmt.Sprintf("%s_%d", key, cnt+1)
		} else {
			usedKeys[key] = 1
		}
		it.Key = key
		cleaned = append(cleaned, it)
	}
	if len(cleaned) == 0 {
		return nil, errors.New("lägg till minst en kontrollpunkt med etikett")
	}
	return cleaned, nil
}

func parseChecklistTemplateForm(values url.Values) (checklistTemplateInput, error) {
	var in checklistTemplateInput
	in.Name = strings.TrimSpace(values.Get("name"))
	if in.Name == "" {
		return in, errors.New("namn på checklistmall saknas")
	}
	in.Code = normalizeChecklistSlug(values.Get("code"))
	if in.Code == "" {
		in.Code = normalizeChecklistSlug(in.Name)
	}
	if in.Code == "" {
		return in, errors.New("giltig mallkod saknas")
	}

	in.Category = normalizeChecklistSlug(values.Get("category"))
	if in.Category == "" {
		in.Category = "adhoc"
	}

	in.TriggerEvent = strings.TrimSpace(values.Get("trigger_event"))
	if !validChecklistTriggers[in.TriggerEvent] {
		return in, fmt.Errorf("ogiltig triggerhändelse %q", in.TriggerEvent)
	}

	// Build structured trigger_filter JSONB matching spawn_checklists_for_event's p_context @> trigger_filter.
	filter := map[string]any{}
	if in.TriggerEvent == "shift_start" {
		if st := strings.ToUpper(strings.TrimSpace(values.Get("filter_shift_type"))); production.IsValidShift(st) {
			filter["shift_type"] = st
		}
	}
	if in.TriggerEvent == "between_batch_phase" {
		if act := strings.TrimSpace(values.Get("filter_activity_code")); act != "" {
			filter["activity_code"] = act
		}
		if ph := strings.TrimSpace(values.Get("filter_phase_code")); ph != "" {
			filter["phase_code"] = ph
		}
	}
	// Customer/article filters (usable on batch_start and future CIP/skölj-matris)
	if in.TriggerEvent != "manual" {
		if brand := strings.TrimSpace(values.Get("filter_brand")); brand != "" {
			filter["brand"] = brand
		}
		if art := strings.TrimSpace(values.Get("filter_banco_art")); art != "" {
			filter["banco_art"] = art
		}
	}
	in.TriggerFilter = filter

	// Applicable lines
	for _, ln := range values["applicable_lines"] {
		ln = strings.ToUpper(strings.TrimSpace(ln))
		if production.IsValidLine(ln) && !views.HasLine(in.ApplicableLines, ln) {
			in.ApplicableLines = append(in.ApplicableLines, ln)
		}
	}
	if len(in.ApplicableLines) == 0 {
		in.ApplicableLines = append([]string(nil), production.ValidLines...)
	}

	in.IsBlocking = values.Get("is_blocking") == "on" || values.Get("is_blocking") == "true"
	in.RequiresSign = values.Get("requires_sign") == "on" || values.Get("requires_sign") == "true"
	in.IsActive = values.Get("is_active") == "on" || values.Get("is_active") == "true"

	items, err := parseChecklistItemsJSON(values.Get("items_json"))
	if err != nil {
		return in, err
	}
	in.Items = items
	return in, nil
}

func createChecklistTemplate(ctx context.Context, pool *pgxpool.Pool, in checklistTemplateInput) (int64, error) {
	filterJSON, err := json.Marshal(in.TriggerFilter)
	if err != nil {
		return 0, err
	}
	itemsJSON, err := json.Marshal(in.Items)
	if err != nil {
		return 0, err
	}

	var id int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO checklist_templates (
			code, name, category, trigger_event, trigger_filter,
			applicable_lines, is_blocking, requires_sign, is_active, items
		) VALUES (
			$1, $2, $3, $4, $5::jsonb,
			$6, $7, $8, $9, $10::jsonb
		) RETURNING id`,
		in.Code, in.Name, in.Category, in.TriggerEvent, string(filterJSON),
		in.ApplicableLines, in.IsBlocking, in.RequiresSign, in.IsActive, string(itemsJSON),
	).Scan(&id)
	return id, err
}

func updateChecklistTemplate(ctx context.Context, pool *pgxpool.Pool, id int64, in checklistTemplateInput) error {
	filterJSON, err := json.Marshal(in.TriggerFilter)
	if err != nil {
		return err
	}
	itemsJSON, err := json.Marshal(in.Items)
	if err != nil {
		return err
	}
	tag, err := pool.Exec(
		ctx,
		`UPDATE checklist_templates
		 SET code = $2,
		     name = $3,
		     category = $4,
		     trigger_event = $5,
		     trigger_filter = $6::jsonb,
		     applicable_lines = $7,
		     is_blocking = $8,
		     requires_sign = $9,
		     is_active = $10,
		     items = $11::jsonb,
		     updated_at = NOW()
		 WHERE id = $1`,
		id, in.Code, in.Name, in.Category, in.TriggerEvent, string(filterJSON),
		in.ApplicableLines, in.IsBlocking, in.RequiresSign, in.IsActive, string(itemsJSON),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func duplicateChecklistTemplate(ctx context.Context, pool *pgxpool.Pool, srcID int64) (int64, string, error) {
	var code, name, category, triggerEvent string
	var filterRaw, itemsRaw []byte
	var lines []string
	var isBlocking, requiresSign bool
	err := pool.QueryRow(
		ctx,
		`SELECT code, name, category, trigger_event, trigger_filter, applicable_lines, is_blocking, requires_sign, items
		 FROM checklist_templates WHERE id = $1`,
		srcID,
	).Scan(&code, &name, &category, &triggerEvent, &filterRaw, &lines, &isBlocking, &requiresSign, &itemsRaw)
	if err != nil {
		return 0, "", err
	}

	newName := name + " (kopia)"
	baseCode := code + "_kopia"
	newCode := baseCode
	for i := 2; i < 100; i++ {
		var exists bool
		_ = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM checklist_templates WHERE code = $1)`, newCode).Scan(&exists)
		if !exists {
			break
		}
		newCode = fmt.Sprintf("%s_%d", baseCode, i)
	}

	var newID int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO checklist_templates (
			code, name, category, trigger_event, trigger_filter,
			applicable_lines, is_blocking, requires_sign, is_active, items
		) VALUES (
			$1, $2, $3, $4, $5::jsonb,
			$6, $7, $8, FALSE, $9::jsonb
		) RETURNING id`,
		newCode, newName, category, triggerEvent, string(filterRaw),
		lines, isBlocking, requiresSign, string(itemsRaw),
	).Scan(&newID)
	return newID, newName, err
}

func dispatchOneOffChecklist(ctx context.Context, pool *pgxpool.Pool, values url.Values) (int64, string, error) {
	mode := strings.TrimSpace(values.Get("mode"))
	line := strings.ToUpper(strings.TrimSpace(values.Get("line")))
	if !production.IsValidLine(line) {
		return 0, "", errors.New("välj en giltig produktionslinje")
	}

	var shiftID, batchID *int64
	if raw := strings.TrimSpace(values.Get("shift_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			shiftID = &id
		}
	}
	if raw := strings.TrimSpace(values.Get("batch_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			batchID = &id
		}
	}
	// If only batch_id was picked, also attach its shift_id if present.
	if batchID != nil && shiftID == nil {
		var sid *int64
		if err := pool.QueryRow(ctx, `SELECT shift_id FROM batches WHERE id = $1`, *batchID).Scan(&sid); err == nil && sid != nil {
			shiftID = sid
		}
	}
	if shiftID == nil && batchID == nil {
		return 0, "", errors.New("välj ett skift eller en batch som engångschecklistan ska kopplas till")
	}

	isBlocking := values.Get("is_blocking") == "on" || values.Get("is_blocking") == "true"
	requiresSign := values.Get("requires_sign") == "on" || values.Get("requires_sign") == "true"

	var templateCode, category, title string
	var items []views.ChecklistItemDef

	if mode == "from_template" {
		tplID, err := strconv.ParseInt(strings.TrimSpace(values.Get("template_id")), 10, 64)
		if err != nil || tplID <= 0 {
			return 0, "", errors.New("välj en checklistmall att utgå från")
		}
		var itemsRaw []byte
		var tplBlocking, tplSign bool
		err = pool.QueryRow(
			ctx,
			`SELECT code, name, category, is_blocking, requires_sign, items
			 FROM checklist_templates WHERE id = $1`,
			tplID,
		).Scan(&templateCode, &title, &category, &tplBlocking, &tplSign, &itemsRaw)
		if err != nil {
			return 0, "", errors.New("vald mall hittades inte")
		}
		if customTitle := strings.TrimSpace(values.Get("title_override")); customTitle != "" {
			title = customTitle
		}
		if err := json.Unmarshal(itemsRaw, &items); err != nil || len(items) == 0 {
			return 0, "", errors.New("vald mall saknar kontrollpunkter")
		}
		if !values.Has("is_blocking_override") {
			isBlocking = tplBlocking
		}
		if !values.Has("requires_sign_override") {
			requiresSign = tplSign
		}
	} else {
		title = strings.TrimSpace(values.Get("title"))
		if title == "" {
			return 0, "", errors.New("ange en rubrik för engångschecklistan")
		}
		category = normalizeChecklistSlug(values.Get("category"))
		if category == "" {
			category = "adhoc"
		}
		templateCode = "adhoc"
		var err error
		items, err = parseChecklistItemsJSON(values.Get("items_json"))
		if err != nil {
			return 0, "", err
		}
	}

	snapshotJSON, err := json.Marshal(map[string]any{
		"name":          title,
		"requires_sign": requiresSign,
		"items":         items,
	})
	if err != nil {
		return 0, "", err
	}

	// template_id is intentionally NULL for one-offs so admins can dispatch multiple
	// ad-hoc checks (e.g. random ATP tests) on the same shift/batch without hitting uq_checklists_event_dedup.
	var newID int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO checklists (
			template_id, template_code, category,
			line, shift_id, batch_id, stop_id,
			status, is_blocking, template_snapshot
		) VALUES (
			NULL, $1, $2,
			$3, $4, $5, NULL,
			'open', $6, $7::jsonb
		) RETURNING id`,
		templateCode, category,
		line, shiftID, batchID,
		isBlocking, string(snapshotJSON),
	).Scan(&newID)
	if err != nil {
		return 0, "", fmt.Errorf("kunde inte skapa engångschecklista: %w", err)
	}
	return newID, title, nil
}

func completeChecklistInstance(ctx context.Context, pool *pgxpool.Pool, instID int64, values url.Values, actor string) (string, error) {
	var clientID *string
	if rawCID := strings.TrimSpace(values.Get("client_id")); rawCID != "" && reUUIDv4.MatchString(rawCID) {
		clientID = &rawCID
		// Idempotent replay check: if this client_id was already persisted, succeed without duplicate error.
		var existingStatus string
		if err := pool.QueryRow(ctx, `SELECT status FROM checklists WHERE client_id = $1::uuid`, rawCID).Scan(&existingStatus); err == nil {
			return existingStatus, nil
		}
	}

	inst, err := queryChecklistInstance(ctx, pool, instID)
	if err != nil {
		return "", errors.New("checklista hittades inte")
	}

	action := strings.TrimSpace(values.Get("action"))
	comment := strings.TrimSpace(values.Get("comment"))
	if action == "skip" {
		if _, err := pool.Exec(
			ctx,
			`UPDATE checklists
			 SET status = 'skipped',
			     completed_by = $2,
			     comment = $3,
			     client_id = COALESCE(client_id, $4::uuid),
			     completed_at = NOW(),
			     updated_at = NOW()
			 WHERE id = $1`,
			instID, actor, comment, clientID,
		); err != nil {
			return "", fmt.Errorf("kunde inte hoppa över checklista: %w", err)
		}
		return "skipped", nil
	}

	responses := map[string]any{}
	hasFailure := false
	for _, it := range inst.Items {
		fieldName := "resp_" + it.Key
		raw := strings.TrimSpace(values.Get(fieldName))
		switch it.Type {
		case "ok_nok":
			val := normalizeOkValue(raw)
			if it.Required && val == "" {
				return "", fmt.Errorf("punkt %q måste besvaras (OK / EJ OK)", it.Label)
			}
			if val != "" {
				responses[it.Key] = val
				if val == "EJ OK" {
					hasFailure = true
				}
			}
		case "number":
			if raw == "" {
				if it.Required {
					return "", fmt.Errorf("mätvärde saknas för %q", it.Label)
				}
				continue
			}
			norm := strings.ReplaceAll(strings.ReplaceAll(raw, " ", ""), ",", ".")
			v, err := strconv.ParseFloat(norm, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return "", fmt.Errorf("ogiltigt mätvärde för %q: %q", it.Label, raw)
			}
			responses[it.Key] = v
			if (it.Min != nil && v < *it.Min) || (it.Max != nil && v > *it.Max) {
				hasFailure = true
			}
		case "boolean", "checkbox":
			checked := raw == "on" || raw == "true" || raw == "1"
			if it.Required && !checked {
				return "", fmt.Errorf("punkt %q måste bockas i", it.Label)
			}
			responses[it.Key] = checked
		default: // text
			if it.Required && raw == "" {
				return "", fmt.Errorf("textfältet %q måste fyllas i", it.Label)
			}
			if raw != "" {
				responses[it.Key] = raw
			}
		}
	}

	sig := strings.TrimSpace(values.Get("signature_svg"))
	if sig != "" && (!strings.HasPrefix(sig, "data:image/svg+xml;") || len(sig) > 256*1024) {
		return "", errors.New("ogiltigt signaturformat")
	}
	if inst.RequiresSign && sig == "" {
		return "", errors.New("signatur krävs för denna checklista")
	}

	status := "completed"
	if hasFailure {
		status = "failed"
	}
	respJSON, err := json.Marshal(responses)
	if err != nil {
		return "", err
	}

	_, err = pool.Exec(
		ctx,
		`UPDATE checklists
		 SET status = $2,
		     responses = $3::jsonb,
		     completed_by = $4,
		     signature_svg = NULLIF($5, ''),
		     comment = $6,
		     client_id = COALESCE(client_id, $7::uuid),
		     completed_at = NOW(),
		     updated_at = NOW()
		 WHERE id = $1`,
		instID, status, string(respJSON), actor, sig, comment, clientID,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && clientID != nil {
			return status, nil
		}
		return "", fmt.Errorf("kunde inte spara checklista: %w", err)
	}
	return status, nil
}

func requireChecklistAccess(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, inst views.ChecklistInstanceView) bool {
	if inst.BatchID != nil && *inst.BatchID > 0 {
		return requireBatchAccess(w, r, pool, *inst.BatchID)
	}
	if inst.ShiftID != nil && *inst.ShiftID > 0 {
		return requireShiftAccess(w, r, pool, *inst.ShiftID)
	}
	_, ok := requireLineScope(w, r, pool, inst.Line)
	return ok
}

func queryOpenChecklistsForLine(ctx context.Context, pool dbQuerier, line string, shiftFilter *int64) ([]views.ChecklistInstanceView, error) {
	query := `
		SELECT
			v.id,
			v.template_code,
			v.category,
			v.line,
			v.shift_id,
			COALESCE(s.shift_ref, ''),
			v.batch_id,
			COALESCE(b.batch_number, ''),
			v.stop_id,
			v.status,
			v.is_blocking,
			COALESCE(v.title, v.template_code),
			v.requires_sign,
			COALESCE(v.items, '[]'::jsonb),
			COALESCE(v.responses, '{}'::jsonb),
			to_char(v.created_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')
		FROM v_open_checklists v
		LEFT JOIN shifts s ON s.id = v.shift_id
		LEFT JOIN batches b ON b.id = v.batch_id
		WHERE v.line = $1
		  AND ($2::bigint IS NULL OR v.shift_id = $2 OR v.shift_id IS NULL)
		ORDER BY v.is_blocking DESC, v.created_at ASC, v.id ASC
	`
	rows, err := pool.Query(ctx, query, strings.TrimSpace(line), shiftFilter)
	if err != nil {
		return nil, fmt.Errorf("query v_open_checklists (%s): %w", line, err)
	}
	defer rows.Close()

	var list []views.ChecklistInstanceView
	for rows.Next() {
		var c views.ChecklistInstanceView
		var itemsRaw, respRaw []byte
		if err := rows.Scan(
			&c.ID, &c.TemplateCode, &c.Category, &c.Line,
			&c.ShiftID, &c.ShiftRef, &c.BatchID, &c.BatchNumber, &c.StopID,
			&c.Status, &c.IsBlocking, &c.Title, &c.RequiresSign,
			&itemsRaw, &respRaw, &c.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan v_open_checklists: %w", err)
		}
		if len(itemsRaw) > 0 {
			_ = json.Unmarshal(itemsRaw, &c.Items)
		}
		c.Responses = map[string]any{}
		if len(respRaw) > 0 {
			_ = json.Unmarshal(respRaw, &c.Responses)
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func listManualChecklistOptions(ctx context.Context, pool dbQuerier, line string) ([]views.ChecklistManualOption, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id, code, name, category, trigger_event
		 FROM checklist_templates
		 WHERE is_active = TRUE
		   AND $1 = ANY(applicable_lines)
		   AND code <> 'shift_start'
		 ORDER BY (trigger_event = 'manual') DESC, (category = 'atp') DESC, name ASC`,
		strings.TrimSpace(line),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.ChecklistManualOption
	for rows.Next() {
		var o views.ChecklistManualOption
		if err := rows.Scan(&o.ID, &o.Code, &o.Name, &o.Category, &o.TriggerEvent); err != nil {
			return nil, err
		}
		list = append(list, o)
	}
	return list, rows.Err()
}

func startManualChecklistForShift(ctx context.Context, pool *pgxpool.Pool, line string, shiftID int64, templateCode string) (int64, error) {
	var code, name, category string
	var isBlocking, requiresSign bool
	var itemsRaw []byte
	err := pool.QueryRow(
		ctx,
		`SELECT code, name, category, is_blocking, requires_sign, items
		 FROM checklist_templates
		 WHERE code = $1 AND is_active = TRUE AND $2 = ANY(applicable_lines)`,
		strings.TrimSpace(templateCode), strings.TrimSpace(line),
	).Scan(&code, &name, &category, &isBlocking, &requiresSign, &itemsRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("vald checklistmall är inte aktiv för denna linje")
	}
	if err != nil {
		return 0, fmt.Errorf("läs checklistmall: %w", err)
	}

	var batchID *int64
	var activeBID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM batches WHERE line = $1 AND status = 'active' LIMIT 1`, line).Scan(&activeBID); err == nil {
		batchID = &activeBID
	}

	snapJSON, err := json.Marshal(map[string]any{
		"name":          name,
		"requires_sign": requiresSign,
		"items":         json.RawMessage(itemsRaw),
	})
	if err != nil {
		return 0, err
	}

	// template_id is NULL for manually triggered instances so repeat checks (e.g. extra ATP) are always allowed.
	var newID int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO checklists (
			template_id, template_code, category,
			line, shift_id, batch_id, stop_id,
			status, is_blocking, template_snapshot
		) VALUES (
			NULL, $1, $2,
			$3, $4, $5, NULL,
			'open', $6, $7::jsonb
		) RETURNING id`,
		code, category, line, shiftID, batchID, isBlocking, string(snapJSON),
	).Scan(&newID)
	if err != nil {
		return 0, fmt.Errorf("kunde inte starta checklista: %w", err)
	}
	return newID, nil
}

func loadChecklistsAdminData(ctx context.Context, pool *pgxpool.Pool, tab string, editID int64, showNew bool, flash, errMsg string) (views.ChecklistsAdminData, error) {
	out := views.ChecklistsAdminData{
		ActiveTab:     tab,
		ShowNewEditor: showNew,
		DefaultLine:   production.DefaultLine,
		Flash:         flash,
		Error:         errMsg,
	}

	templates, err := listChecklistTemplates(ctx, pool)
	if err != nil {
		return out, err
	}
	out.Templates = templates
	if editID > 0 {
		for i := range templates {
			if templates[i].ID == editID {
				cp := templates[i]
				out.EditingTemplate = &cp
				break
			}
		}
	}

	instances, openCount, err := listChecklistInstances(ctx, pool, 60)
	if err != nil {
		return out, err
	}
	out.Instances = instances
	out.OpenCount = openCount

	if acts, err := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchActivity); err == nil {
		out.Activities = acts
	}
	if phases, err := ListLookupOptions(ctx, pool, lookupCategoryBetweenBatchPhase); err == nil {
		out.Phases = phases
	}

	// Distinct brands from articles for the customer/brand trigger filter datalist
	if rows, err := pool.Query(ctx, `SELECT DISTINCT TRIM(brand) FROM articles WHERE active = TRUE AND TRIM(COALESCE(brand, '')) <> '' ORDER BY 1 LIMIT 100`); err == nil {
		for rows.Next() {
			var b string
			if rows.Scan(&b) == nil && b != "" {
				out.Brands = append(out.Brands, b)
			}
		}
		rows.Close()
	}

	// Active & recent shifts for one-off targeting
	if rows, err := pool.Query(ctx, `
		SELECT id,
		       COALESCE(line, ''),
		       COALESCE(NULLIF(shift_ref, ''), to_char(started_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY') || ' ' || COALESCE(line, '') || ' ' || COALESCE(shift_team, '')),
		       (status = 'active')
		FROM shifts
		ORDER BY (status = 'active') DESC, started_at DESC, id DESC
		LIMIT 25
	`); err == nil {
		for rows.Next() {
			var opt views.ChecklistTargetOption
			if rows.Scan(&opt.ID, &opt.Line, &opt.Label, &opt.Active) == nil {
				if opt.Active {
					opt.Label = "[AKTIVT] " + opt.Label
				}
				out.Shifts = append(out.Shifts, opt)
			}
		}
		rows.Close()
	}

	// Active & recent batches for one-off targeting
	if rows, err := pool.Query(ctx, `
		SELECT b.id,
		       COALESCE(b.line, ''),
		       b.batch_number || ' · ' || COALESCE(NULLIF(b.article_snapshot->>'name', ''), a.name, ''),
		       (b.status = 'active')
		FROM batches b
		LEFT JOIN articles a ON a.id = b.article_id
		ORDER BY (b.status = 'active') DESC, b.started_at DESC, b.id DESC
		LIMIT 25
	`); err == nil {
		for rows.Next() {
			var opt views.ChecklistTargetOption
			if rows.Scan(&opt.ID, &opt.Line, &opt.Label, &opt.Active) == nil {
				if opt.Active {
					opt.Label = "[PÅGÅENDE] " + opt.Label
				}
				out.Batches = append(out.Batches, opt)
			}
		}
		rows.Close()
	}

	return out, nil
}

func listChecklistTemplates(ctx context.Context, pool dbQuerier) ([]views.ChecklistTemplateView, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			t.id, t.code, t.name, t.category, t.trigger_event,
			COALESCE(t.trigger_filter, '{}'::jsonb),
			COALESCE(t.applicable_lines, ARRAY[]::text[]),
			t.is_blocking, t.requires_sign, t.is_active,
			COALESCE(t.items, '[]'::jsonb),
			(SELECT COUNT(*) FROM checklists c WHERE c.template_id = t.id)::int,
			to_char(t.updated_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI')
		 FROM checklist_templates t
		 ORDER BY t.is_active DESC, t.trigger_event ASC, t.name ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list checklist_templates: %w", err)
	}
	defer rows.Close()

	var list []views.ChecklistTemplateView
	for rows.Next() {
		var t views.ChecklistTemplateView
		var filterRaw, itemsRaw []byte
		if err := rows.Scan(
			&t.ID, &t.Code, &t.Name, &t.Category, &t.TriggerEvent,
			&filterRaw, &t.ApplicableLines, &t.IsBlocking, &t.RequiresSign,
			&t.IsActive, &itemsRaw, &t.InstanceCount, &t.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan checklist_template: %w", err)
		}
		t.TriggerFilter = map[string]any{}
		if len(filterRaw) > 0 {
			_ = json.Unmarshal(filterRaw, &t.TriggerFilter)
			t.TriggerFilterJSON = string(filterRaw)
		}
		t.FilterShiftType = strField(t.TriggerFilter, "shift_type")
		t.FilterActivityCode = strField(t.TriggerFilter, "activity_code")
		t.FilterPhaseCode = strField(t.TriggerFilter, "phase_code")
		t.FilterBrand = strField(t.TriggerFilter, "brand")
		t.FilterBancoArt = strField(t.TriggerFilter, "banco_art")

		if len(itemsRaw) > 0 {
			_ = json.Unmarshal(itemsRaw, &t.Items)
			t.ItemsJSON = string(itemsRaw)
		} else {
			t.ItemsJSON = "[]"
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func scanChecklistInstance(row pgx.Row) (views.ChecklistInstanceView, error) {
	var c views.ChecklistInstanceView
	var snapRaw, respRaw []byte
	err := row.Scan(
		&c.ID, &c.TemplateID, &c.TemplateCode, &c.Category, &c.Line,
		&c.ShiftID, &c.ShiftRef, &c.BatchID, &c.BatchNumber, &c.StopID,
		&c.Status, &c.IsBlocking, &snapRaw, &respRaw,
		&c.CompletedBy, &c.SignatureSVG, &c.Comment, &c.CreatedAt, &c.CompletedAt,
	)
	if err != nil {
		return c, err
	}
	var snap struct {
		Name         string                   `json:"name"`
		RequiresSign *bool                    `json:"requires_sign"`
		Items        []views.ChecklistItemDef `json:"items"`
	}
	if len(snapRaw) > 0 {
		_ = json.Unmarshal(snapRaw, &snap)
	}
	c.Title = firstNonEmpty(snap.Name, c.TemplateCode)
	c.RequiresSign = snap.RequiresSign == nil || *snap.RequiresSign
	c.Items = snap.Items

	c.Responses = map[string]any{}
	if len(respRaw) > 0 {
		_ = json.Unmarshal(respRaw, &c.Responses)
	}
	return c, nil
}

const checklistInstanceSelectSQL = `
	SELECT
		c.id,
		c.template_id,
		c.template_code,
		c.category,
		c.line,
		c.shift_id,
		COALESCE(s.shift_ref, ''),
		c.batch_id,
		COALESCE(b.batch_number, ''),
		c.stop_id,
		c.status,
		c.is_blocking,
		c.template_snapshot,
		COALESCE(c.responses, '{}'::jsonb),
		COALESCE(c.completed_by, ''),
		COALESCE(c.signature_svg, ''),
		COALESCE(c.comment, ''),
		to_char(c.created_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI'),
		COALESCE(to_char(c.completed_at AT TIME ZONE 'Europe/Stockholm', 'DD-MM-YYYY HH24:MI'), '')
	FROM checklists c
	LEFT JOIN shifts s ON s.id = c.shift_id
	LEFT JOIN batches b ON b.id = c.batch_id
`

func listChecklistInstances(ctx context.Context, pool dbQuerier, limit int) ([]views.ChecklistInstanceView, int, error) {
	rows, err := pool.Query(
		ctx,
		checklistInstanceSelectSQL+`
		ORDER BY (c.status = 'open') DESC, c.is_blocking DESC, c.created_at DESC, c.id DESC
		LIMIT $1`,
		limit,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list checklists: %w", err)
	}
	defer rows.Close()

	var list []views.ChecklistInstanceView
	openCount := 0
	for rows.Next() {
		c, err := scanChecklistInstance(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan checklist instance: %w", err)
		}
		if c.Status == "open" {
			openCount++
		}
		list = append(list, c)
	}
	return list, openCount, rows.Err()
}

func queryChecklistInstance(ctx context.Context, pool dbQuerier, id int64) (views.ChecklistInstanceView, error) {
	return scanChecklistInstance(pool.QueryRow(ctx, checklistInstanceSelectSQL+` WHERE c.id = $1`, id))
}
