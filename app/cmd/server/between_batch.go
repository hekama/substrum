package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/production"
	"substrum/views"
)

const (
	lookupCategoryBetweenBatchPhase    = "between_batch_phase"
	lookupCategoryBetweenBatchActivity = "between_batch_activity"

	defaultBetweenBatchPhaseCode     = "changeover"
	defaultBetweenBatchPhaseLabel    = "Sortbyte"
	defaultBetweenBatchActivityCode  = "rinse"
	defaultBetweenBatchActivityLabel = "Sköljning"
)

// ListLookupOptions returns active lookup options for category ordered by sort_order, label.
func ListLookupOptions(ctx context.Context, q dbQuerier, category string) ([]views.LookupOption, error) {
	rows, err := q.Query(
		ctx,
		`SELECT code, label, sort_order
		 FROM lookup_options
		 WHERE category = $1 AND is_active = TRUE
		 ORDER BY sort_order ASC, label ASC`,
		strings.TrimSpace(category),
	)
	if err != nil {
		return nil, fmt.Errorf("list lookup options (%s): %w", category, err)
	}
	defer rows.Close()

	var list []views.LookupOption
	for rows.Next() {
		var opt views.LookupOption
		if err := rows.Scan(&opt.Code, &opt.Label, &opt.SortOrder); err != nil {
			return nil, fmt.Errorf("scan lookup option (%s): %w", category, err)
		}
		list = append(list, opt)
	}
	return list, rows.Err()
}

func defaultBetweenBatchOptions(ctx context.Context, q dbQuerier) (phase views.LookupOption, activity views.LookupOption) {
	phase = views.LookupOption{Code: defaultBetweenBatchPhaseCode, Label: defaultBetweenBatchPhaseLabel}
	activity = views.LookupOption{Code: defaultBetweenBatchActivityCode, Label: defaultBetweenBatchActivityLabel}

	if phases, err := ListLookupOptions(ctx, q, lookupCategoryBetweenBatchPhase); err == nil && len(phases) > 0 {
		phase = phases[0]
	}
	if activities, err := ListLookupOptions(ctx, q, lookupCategoryBetweenBatchActivity); err == nil && len(activities) > 0 {
		activity = activities[0]
	}
	return phase, activity
}

func formatBetweenBatchReason(phaseLabel, activityLabel string) string {
	return fmt.Sprintf("%s - %s", strings.TrimSpace(phaseLabel), strings.TrimSpace(activityLabel))
}

func lookupOptionLabel(ctx context.Context, q dbQuerier, category, code string) (string, error) {
	var label string
	err := q.QueryRow(
		ctx,
		`SELECT label
		 FROM lookup_options
		 WHERE category = $1 AND code = $2 AND is_active = TRUE`,
		strings.TrimSpace(category),
		strings.TrimSpace(code),
	).Scan(&label)
	return label, err
}

func queryActiveBetweenBatchStop(ctx context.Context, q dbQuerier, line string) (*views.BetweenBatchStopView, error) {
	var st views.BetweenBatchStopView
	err := q.QueryRow(
		ctx,
		`SELECT
			s.id,
			COALESCE(s.line, ''),
			COALESCE(NULLIF(s.phase_code, ''), 'changeover'),
			COALESCE(lp.label, s.stop_type, s.phase_code, 'Sortbyte'),
			COALESCE(NULLIF(s.activity_code, ''), 'rinse'),
			COALESCE(la.label, s.reason, s.activity_code, 'Sköljning'),
			COALESCE(
				NULLIF(LEFT(s.extra->>'Start', 5), ''),
				to_char(s.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI')
			)
		 FROM stops s
		 LEFT JOIN lookup_options lp
		   ON lp.category = 'between_batch_phase' AND lp.code = COALESCE(NULLIF(s.phase_code, ''), 'changeover')
		 LEFT JOIN lookup_options la
		   ON la.category = 'between_batch_activity' AND la.code = COALESCE(NULLIF(s.activity_code, ''), 'rinse')
		 WHERE s.line = $1
		   AND s.batch_id IS NULL
		   AND s.ended_at IS NULL
		   AND s.phase_code IS NOT NULL
		 ORDER BY s.started_at DESC, s.id DESC
		 LIMIT 1`,
		strings.TrimSpace(line),
	).Scan(
		&st.ID,
		&st.Line,
		&st.PhaseCode,
		&st.PhaseLabel,
		&st.ActivityCode,
		&st.ActivityLabel,
		&st.StartTime,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query active between-batch stop (%s): %w", line, err)
	}
	return &st, nil
}

// createAutoBetweenBatchStopTx opens an automatic between-batch stop on line using the
// first active options (sort_order ASC) from lookup_options (default: "Sortbyte - Sköljning").
func createAutoBetweenBatchStopTx(
	ctx context.Context,
	tx pgx.Tx,
	line string,
	shiftID *int64,
	startHm string,
	todayDate string,
) (int64, error) {
	line = strings.TrimSpace(line)
	phase, activity := defaultBetweenBatchOptions(ctx, tx)
	reason := formatBetweenBatchReason(phase.Label, activity.Label)

	// Close any stray open between-batch stop on this line so only one open row exists
	if _, err := tx.Exec(
		ctx,
		`UPDATE stops
		 SET ended_at = NOW(),
		     duration_min = GREATEST(0, ROUND(EXTRACT(EPOCH FROM (NOW() - started_at)) / 60.0))::int,
		     extra = COALESCE(extra, '{}'::jsonb) || jsonb_build_object('Stop', $2::text)
		 WHERE line = $1
		   AND batch_id IS NULL
		   AND ended_at IS NULL
		   AND phase_code IS NOT NULL`,
		line,
		startHm,
	); err != nil {
		return 0, fmt.Errorf("close stale between-batch stop (%s): %w", line, err)
	}

	if shiftID == nil {
		var sid int64
		if err := tx.QueryRow(ctx, `SELECT id FROM shifts WHERE line = $1 AND status = 'active' LIMIT 1`, line).Scan(&sid); err == nil {
			shiftID = &sid
		}
	}

	extraJSON, err := json.Marshal(map[string]any{
		"Type":          phase.Label,
		"Start":         startHm,
		"Date":          todayDate,
		"Line":          line,
		"phase_code":    phase.Code,
		"activity_code": activity.Code,
		"between_batch": true,
		"auto_logged":   true,
	})
	if err != nil {
		return 0, err
	}

	var stopID int64
	err = tx.QueryRow(
		ctx,
		`INSERT INTO stops (
			batch_id, shift_id, line, started_at, ended_at,
			stop_type, reason, phase_code, activity_code, extra
		) VALUES (
			NULL, $1, $2, NOW(), NULL,
			$3, $4, $5, $6, $7::jsonb
		) RETURNING id`,
		shiftID,
		line,
		phase.Label,
		reason,
		phase.Code,
		activity.Code,
		string(extraJSON),
	).Scan(&stopID)
	if err != nil {
		return 0, fmt.Errorf("insert auto between-batch stop (%s): %w", line, err)
	}

	// Trigger event-driven checklists matching this between-batch phase/activity (e.g. rinse_check)
	if _, err := tx.Exec(
		ctx,
		`SELECT spawn_checklists_for_event('between_batch_phase', $1, $2, NULL, $3, jsonb_build_object('phase_code', $4::text, 'activity_code', $5::text))`,
		line, shiftID, stopID, phase.Code, activity.Code,
	); err != nil {
		return 0, fmt.Errorf("spawn checklists for auto between-batch stop (%s): %w", line, err)
	}
	return stopID, nil
}

var (
	errNoOpenBetweenBatchStop    = errors.New("no open between-batch stop for line")
	errInvalidBetweenBatchOption = errors.New("invalid between-batch lookup option")
)

func updateBetweenBatchStop(ctx context.Context, pool *pgxpool.Pool, line, phaseCode, activityCode string) (*views.BetweenBatchStopView, error) {
	line = strings.TrimSpace(line)
	phaseCode = strings.TrimSpace(phaseCode)
	activityCode = strings.TrimSpace(activityCode)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update between-batch stop tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	phaseLabel, err := lookupOptionLabel(ctx, tx, lookupCategoryBetweenBatchPhase, phaseCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: ogiltig fas %q", errInvalidBetweenBatchOption, phaseCode)
	}
	if err != nil {
		return nil, fmt.Errorf("validate phase %q: %w", phaseCode, err)
	}

	activityLabel, err := lookupOptionLabel(ctx, tx, lookupCategoryBetweenBatchActivity, activityCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: ogiltig aktivitet %q", errInvalidBetweenBatchOption, activityCode)
	}
	if err != nil {
		return nil, fmt.Errorf("validate activity %q: %w", activityCode, err)
	}

	reason := formatBetweenBatchReason(phaseLabel, activityLabel)

	var stopID int64
	var stopShiftID *int64
	var startTime string
	err = tx.QueryRow(
		ctx,
		`WITH target AS (
			SELECT id
			FROM stops
			WHERE line = $1
			  AND batch_id IS NULL
			  AND ended_at IS NULL
			  AND phase_code IS NOT NULL
			ORDER BY started_at DESC, id DESC
			LIMIT 1
		)
		UPDATE stops s
		SET stop_type = $2,
		    reason = $3,
		    phase_code = $4,
		    activity_code = $5,
		    extra = COALESCE(s.extra, '{}'::jsonb)
		            || jsonb_build_object('Type', $2::text, 'phase_code', $4::text, 'activity_code', $5::text)
		FROM target
		WHERE s.id = target.id
		RETURNING s.id,
		          s.shift_id,
		          COALESCE(NULLIF(LEFT(s.extra->>'Start', 5), ''), to_char(s.started_at AT TIME ZONE 'Europe/Stockholm', 'HH24:MI'))`,
		line,
		phaseLabel,
		reason,
		phaseCode,
		activityCode,
	).Scan(&stopID, &stopShiftID, &startTime)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoOpenBetweenBatchStop
	}
	if err != nil {
		return nil, fmt.Errorf("update open between-batch stop (%s): %w", line, err)
	}

	// Clean up untouched open checklists on this stop that no longer match the newly selected phase/activity,
	// then spawn matching checklists via PostgreSQL's spawn_checklists_for_event().
	if _, err := tx.Exec(
		ctx,
		`DELETE FROM checklists c
		 USING checklist_templates t
		 WHERE c.stop_id = $1
		   AND c.template_id = t.id
		   AND c.status = 'open'
		   AND c.responses = '{}'::jsonb
		   AND t.trigger_event = 'between_batch_phase'
		   AND NOT (jsonb_build_object('phase_code', $2::text, 'activity_code', $3::text) @> t.trigger_filter)`,
		stopID, phaseCode, activityCode,
	); err != nil {
		return nil, fmt.Errorf("prune stale between-batch checklists (%s): %w", line, err)
	}

	if _, err := tx.Exec(
		ctx,
		`SELECT spawn_checklists_for_event('between_batch_phase', $1, $2, NULL, $3, jsonb_build_object('phase_code', $4::text, 'activity_code', $5::text))`,
		line, stopShiftID, stopID, phaseCode, activityCode,
	); err != nil {
		return nil, fmt.Errorf("spawn checklists for between-batch stop (%s): %w", line, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update between-batch stop: %w", err)
	}

	return &views.BetweenBatchStopView{
		ID:            stopID,
		Line:          line,
		PhaseCode:     phaseCode,
		PhaseLabel:    phaseLabel,
		ActivityCode:  activityCode,
		ActivityLabel: activityLabel,
		StartTime:     startTime,
	}, nil
}

func registerBetweenBatchRoutes(mux *http.ServeMux, pool *pgxpool.Pool) {
	mux.HandleFunc("PATCH /machines/{machine_id}/between-batch-stop", func(w http.ResponseWriter, r *http.Request) {
		machineID := strings.TrimSpace(r.PathValue("machine_id"))
		if !production.IsValidLine(machineID) {
			http.Error(w, "Ogiltig linje", http.StatusBadRequest)
			return
		}
		if _, ok := requireLineScope(w, r, pool, machineID); !ok {
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Kunde inte läsa formulärdata", http.StatusBadRequest)
			return
		}
		phase := strings.TrimSpace(r.Form.Get("phase"))
		activity := strings.TrimSpace(r.Form.Get("activity"))

		updated, err := updateBetweenBatchStop(r.Context(), pool, machineID, phase, activity)
		if errors.Is(err, errNoOpenBetweenBatchStop) {
			http.Error(w, "Inget pågående stopp mellan batcher på denna linje", http.StatusNotFound)
			return
		}
		if errors.Is(err, errInvalidBetweenBatchOption) {
			http.Error(w, "Ogiltig fas eller aktivitet", http.StatusBadRequest)
			return
		}
		if err != nil {
			log.Printf("patch between-batch stop (%s): %v", machineID, err)
			http.Error(w, "Kunde inte uppdatera stopp mellan batcher", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("HX-Trigger", "checklists-updated")
		if err := views.BetweenBatchSavedBadge(updated.PhaseLabel, updated.ActivityLabel).Render(r.Context(), w); err != nil {
			log.Printf("render between-batch saved badge (%s): %v", machineID, err)
		}
	})
}
