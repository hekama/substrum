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

func swedishLocation() *time.Location {
	loc, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		return time.FixedZone("CET", 3600)
	}
	return loc
}

func swedishNow() time.Time {
	return time.Now().In(swedishLocation())
}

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

		crew := production.ShiftCrew{
			P01:       strings.TrimSpace(r.PostForm.Get("crew_p01")),
			P02:       strings.TrimSpace(r.PostForm.Get("crew_p02")),
			P03:       strings.TrimSpace(r.PostForm.Get("crew_p03")),
			P04:       strings.TrimSpace(r.PostForm.Get("crew_p04")),
			Mixer:     strings.TrimSpace(r.PostForm.Get("crew_mixer")),
			Warehouse: strings.TrimSpace(r.PostForm.Get("crew_warehouse")),
			Absent:    strings.TrimSpace(r.PostForm.Get("crew_absent")),
		}
		checklist := production.ShiftChecklist{
			CIPCheck:      normalizeOkValue(r.PostForm.Get("chk_cip")),
			DesFiller:     normalizeOkValue(r.PostForm.Get("chk_des_filler")),
			FillLevel:     normalizeOkValue(r.PostForm.Get("chk_fill_level")),
			DateMarker:    normalizeOkValue(r.PostForm.Get("chk_date_marker")),
			RinserType:    normalizeOkValue(r.PostForm.Get("chk_rinser_type")),
			Refractometer: normalizeOkValue(r.PostForm.Get("chk_refractometer")),
		}

		if _, err := createActiveShift(r.Context(), pool, line, shiftType, crew, checklist); err != nil {
			log.Printf("start shift on %s: %v", line, err)
			http.Error(w, "Kunde inte starta skiftet: "+err.Error(), http.StatusConflict)
			return
		}

		http.Redirect(w, r, fmt.Sprintf("/batches?line=%s&msg=%s", url.QueryEscape(line), url.QueryEscape("Skift startat")), http.StatusSeeOther)
	})

	mux.HandleFunc("GET /shifts/{shiftId}", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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

	mux.HandleFunc("GET /shifts/{shiftId}/partial", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		data, err := loadTappningsRapportData(r.Context(), pool, shiftID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Skift hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load tappningsrapport partial %d: %v", shiftID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if err := docs.renderTapprapportBody(w, data); err != nil {
			log.Printf("render tappningsrapport partial %d: %v", shiftID, err)
			http.Error(w, "Kunde inte rendera dokumentinnehåll", http.StatusInternalServerError)
		}
	})

	mux.HandleFunc("POST /shifts/{shiftId}/update", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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

		if redir := r.PostForm.Get("redirect"); redir != "" && strings.HasPrefix(redir, "/batches") {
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
		if !production.IsValidLine(line) {
			line = "B01"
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
	})

	mux.HandleFunc("POST /shifts/{shiftId}/stops/{stopId}/end", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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
		if !production.IsValidLine(line) {
			line = "B01"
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
	})

	mux.HandleFunc("POST /shifts/{shiftId}/stops/{stopId}/delete", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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
		if !production.IsValidLine(line) {
			line = "B01"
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
	})

	mux.HandleFunc("POST /shifts/{shiftId}/deviations", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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

		if redir := r.PostForm.Get("redirect"); redir != "" && strings.HasPrefix(redir, "/batches") {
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
		if redir := r.PostForm.Get("redirect"); redir != "" && strings.HasPrefix(redir, "/batches") {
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

	mux.HandleFunc("GET /shifts/{shiftId}/events", makeShiftEventsHandler(hub, 25*time.Second))
}

func makeShiftEventsHandler(hub *events.Hub, heartbeat time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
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

		ch, unsubscribe := hub.SubscribeShift(shiftID)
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
				if _, err := fmt.Fprint(w, "event: shift-updated\ndata: refresh\n\n"); err != nil {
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

func createActiveShift(ctx context.Context, pool *pgxpool.Pool, line, shiftType string, crew production.ShiftCrew, checklist production.ShiftChecklist) (int64, error) {
	now := swedishNow()
	dateStr := now.Format("2006-01-02")
	shiftRef := production.BuildShiftRef(line, shiftType, now)

	brixStatus := "OK"
	if checklist.Refractometer == "EJ OK" {
		brixStatus = "EJ OK"
	}

	payload := map[string]any{
		"date":       dateStr,
		"shift_type": shiftType,
		"crew":       crew,
		"checklist":  checklist,
		"brixCalibration": map[string]string{
			"status":    brixStatus,
			"signature": crew.P01,
		},
		"comment": "",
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

	chk := extractShiftChecklist(data)
	if values.Has("chk_cip") {
		chk.CIPCheck = normalizeOkValue(values.Get("chk_cip"))
	}
	if values.Has("chk_des_filler") {
		chk.DesFiller = normalizeOkValue(values.Get("chk_des_filler"))
	}
	if values.Has("chk_fill_level") {
		chk.FillLevel = normalizeOkValue(values.Get("chk_fill_level"))
	}
	if values.Has("chk_date_marker") {
		chk.DateMarker = normalizeOkValue(values.Get("chk_date_marker"))
	}
	if values.Has("chk_rinser_type") {
		chk.RinserType = normalizeOkValue(values.Get("chk_rinser_type"))
	}
	if values.Has("chk_refractometer") {
		chk.Refractometer = normalizeOkValue(values.Get("chk_refractometer"))
	}
	data["checklist"] = chk

	brixCal := extractBrixCal(data, crew.P01)
	if values.Has("brix_cal_status") {
		brixCal.Status = normalizeOkValue(values.Get("brix_cal_status"))
	}
	if values.Has("brix_cal_sign") {
		brixCal.Signature = strings.TrimSpace(values.Get("brix_cal_sign"))
	}
	data["brixCalibration"] = brixCal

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

func queryActiveShiftForLine(ctx context.Context, pool *pgxpool.Pool, line string, staffMap map[string]string) (*views.ShiftSummary, error) {
	var id int64
	err := pool.QueryRow(ctx, `SELECT id FROM shifts WHERE line = $1 AND status = 'active' LIMIT 1`, line).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := queryShiftByID(ctx, pool, id, staffMap)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func queryShiftByID(ctx context.Context, pool *pgxpool.Pool, shiftID int64, staffMap map[string]string) (views.ShiftSummary, error) {
	var s views.ShiftSummary
	var rawData []byte
	var startedDate string
	err := pool.QueryRow(
		ctx,
		`SELECT
			id,
			COALESCE(NULLIF(shift_ref, ''), COALESCE(legacy_id, id::text)),
			COALESCE(line, ''),
			COALESCE(shift_team, ''),
			status,
			to_char(started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'),
			data
		 FROM shifts
		 WHERE id = $1`,
		shiftID,
	).Scan(&s.ID, &s.ShiftRef, &s.Line, &s.ShiftType, &s.Status, &startedDate, &rawData)
	if err != nil {
		return s, err
	}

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
	s.Checklist = extractShiftChecklist(data)
	s.BrixCal = extractBrixCal(data, s.Crew.P01)
	s.Comment = strField(data, "comment")
	return s, nil
}

func queryRecentShifts(ctx context.Context, pool *pgxpool.Pool, staffMap map[string]string) ([]views.ShiftSummary, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT
			id,
			COALESCE(NULLIF(shift_ref, ''), COALESCE(legacy_id, id::text)),
			COALESCE(line, ''),
			COALESCE(shift_team, ''),
			status,
			to_char(started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'),
			data
		 FROM shifts
		 ORDER BY (status = 'active') DESC, started_at DESC, COALESCE(data->>'Date', '') DESC, id DESC
		 LIMIT 20`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []views.ShiftSummary
	for rows.Next() {
		var s views.ShiftSummary
		var rawData []byte
		var startedDate string
		if err := rows.Scan(&s.ID, &s.ShiftRef, &s.Line, &s.ShiftType, &s.Status, &startedDate, &rawData); err != nil {
			return nil, err
		}
		data := map[string]any{}
		if len(rawData) > 0 {
			_ = json.Unmarshal(rawData, &data)
		}
		s.Date = firstNonEmpty(strField(data, "date"), strField(data, "Date"), startedDate)
		if s.ShiftType == "" {
			s.ShiftType = firstNonEmpty(strField(data, "shift_type"), strField(data, "Shift_Type"))
		}
		s.Crew = extractShiftCrew(data, staffMap)
		s.Checklist = extractShiftChecklist(data)
		s.BrixCal = extractBrixCal(data, s.Crew.P01)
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

func normalizeOkValue(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "ok", "true", "ja":
		return "OK"
	case "0", "ej ok", "ej_ok", "false", "nej":
		return "EJ OK"
	default:
		return ""
	}
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nullableStr(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

func parsePathInt64(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s: %q", name, raw)
	}
	return id, nil
}
