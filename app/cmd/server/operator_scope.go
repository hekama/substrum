package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"substrum/internal/auth"
	"substrum/internal/production"
	"substrum/views"
)

// operatorScope describes the line and shift binding for a shift operator (op1 / op2)
// derived from Schema (staff_roster where status = 'scheduled') for the current Swedish date.
// Admin and cross-line roles have Restricted == false.
type operatorScope struct {
	Restricted    bool
	HasAssignment bool
	StaffID       int64
	WorkDate      string
	Line          string
	ShiftType     string
	StationRole   string
}

// resolveOperatorScope resolves the current Schema assignment for the authenticated user.
// Non-operator users (admin, qa, planner, viewer) and requests without a user in context
// return Restricted: false.
func resolveOperatorScope(ctx context.Context, q dbQuerier, now time.Time) (operatorScope, error) {
	u, ok := auth.UserFromContext(ctx)
	if !ok || !u.IsShiftOperator() {
		return operatorScope{Restricted: false}, nil
	}

	today := now.Format("2006-01-02")
	scope := operatorScope{
		Restricted: true,
		StaffID:    u.ID,
		WorkDate:   today,
	}
	if q == nil {
		return scope, nil
	}

	curShift := production.DefaultShiftType(now)
	var line, shiftType, stationRole string
	err := q.QueryRow(
		ctx,
		`SELECT
			sr.line,
			sr.shift_type,
			COALESCE(sr.station_role, '')
		 FROM staff_roster sr
		 LEFT JOIN shifts s
		   ON s.line = sr.line
		  AND s.status = 'active'
		  AND UPPER(COALESCE(NULLIF(s.shift_team, ''), s.data->>'shift_type', s.data->>'Shift_Type', '')) = UPPER(sr.shift_type)
		  AND COALESCE(NULLIF(s.data->>'date', ''), NULLIF(s.data->>'Date', ''), to_char(s.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD')) = to_char(sr.work_date, 'YYYY-MM-DD')
		 WHERE sr.staff_id = $1
		   AND sr.work_date = $2::date
		   AND sr.status = 'scheduled'
		 ORDER BY
		   (s.id IS NOT NULL) DESC,
		   (UPPER(sr.shift_type) = UPPER($3)) DESC,
		   sr.id ASC
		 LIMIT 1`,
		u.ID,
		today,
		curShift,
	).Scan(&line, &shiftType, &stationRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return scope, nil
	}
	if err != nil {
		return scope, err
	}

	scope.HasAssignment = true
	scope.Line = strings.TrimSpace(line)
	scope.ShiftType = strings.TrimSpace(shiftType)
	scope.StationRole = strings.TrimSpace(stationRole)
	return scope, nil
}

func (s operatorScope) AllowsLine(line string) bool {
	if !s.Restricted {
		return true
	}
	return s.HasAssignment && strings.EqualFold(strings.TrimSpace(line), s.Line)
}

func (s operatorScope) AllowsLineAndShift(line, shiftType, dateStr string) bool {
	if !s.Restricted {
		return true
	}
	if !s.HasAssignment {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(line), s.Line) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(shiftType), s.ShiftType) {
		return false
	}
	return strings.TrimSpace(dateStr) == s.WorkDate
}

func (s operatorScope) AllowsShiftSummary(sh *views.ShiftSummary) bool {
	if !s.Restricted {
		return true
	}
	if sh == nil {
		return false
	}
	return s.AllowsLineAndShift(sh.Line, sh.ShiftType, sh.Date)
}

func (s operatorScope) CanAccessShift(ctx context.Context, q dbQuerier, shiftID int64) (bool, error) {
	if !s.Restricted {
		return true, nil
	}
	if !s.HasAssignment || q == nil {
		return false, nil
	}
	var line, shiftType, dateStr string
	err := q.QueryRow(
		ctx,
		`SELECT
			COALESCE(NULLIF(line, ''), data->>'Line', ''),
			COALESCE(NULLIF(shift_team, ''), data->>'shift_type', data->>'Shift_Type', ''),
			COALESCE(NULLIF(data->>'date', ''), NULLIF(data->>'Date', ''), to_char(started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'))
		 FROM shifts
		 WHERE id = $1`,
		shiftID,
	).Scan(&line, &shiftType, &dateStr)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.AllowsLineAndShift(line, shiftType, dateStr), nil
}

func (s operatorScope) CanAccessBatch(ctx context.Context, q dbQuerier, batchID int64) (bool, error) {
	if !s.Restricted {
		return true, nil
	}
	if !s.HasAssignment || q == nil {
		return false, nil
	}
	var hasShift bool
	var batchLine, shiftLine, shiftType, shiftDate string
	err := q.QueryRow(
		ctx,
		`SELECT
			(sh.id IS NOT NULL),
			COALESCE(NULLIF(b.line, ''), b.extra->>'Line', ''),
			COALESCE(NULLIF(sh.line, ''), sh.data->>'Line', ''),
			COALESCE(NULLIF(sh.shift_team, ''), sh.data->>'shift_type', sh.data->>'Shift_Type', ''),
			COALESCE(NULLIF(sh.data->>'date', ''), NULLIF(sh.data->>'Date', ''), to_char(sh.started_at AT TIME ZONE 'Europe/Stockholm', 'YYYY-MM-DD'))
		 FROM batches b
		 LEFT JOIN shifts sh ON sh.id = b.shift_id
		 WHERE b.id = $1`,
		batchID,
	).Scan(&hasShift, &batchLine, &shiftLine, &shiftType, &shiftDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !hasShift {
		return false, nil
	}
	if batchLine != "" && !strings.EqualFold(batchLine, s.Line) {
		return false, nil
	}
	return s.AllowsLineAndShift(shiftLine, shiftType, shiftDate), nil
}

func (s operatorScope) CanAccessOrder(ctx context.Context, q dbQuerier, orderID int64) (bool, error) {
	if !s.Restricted {
		return true, nil
	}
	if !s.HasAssignment || q == nil {
		return false, nil
	}
	var line string
	err := q.QueryRow(ctx, `SELECT COALESCE(line, '') FROM production_orders WHERE id = $1`, orderID).Scan(&line)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.AllowsLine(line), nil
}

const forbiddenScopeMsg = "Åtkomst nekad — du är endast behörig till din schemalagda linje och skift."

func requireLineScope(w http.ResponseWriter, r *http.Request, q dbQuerier, line string) (operatorScope, bool) {
	scope, err := resolveOperatorScope(r.Context(), q, swedishNow())
	if err != nil {
		log.Printf("resolve operator scope: %v", err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return scope, false
	}
	if !scope.AllowsLine(line) {
		http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
		return scope, false
	}
	return scope, true
}

func requireShiftAccess(w http.ResponseWriter, r *http.Request, q dbQuerier, shiftID int64) bool {
	scope, err := resolveOperatorScope(r.Context(), q, swedishNow())
	if err != nil {
		log.Printf("resolve operator scope (shift %d): %v", shiftID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	allowed, err := scope.CanAccessShift(r.Context(), q, shiftID)
	if err != nil {
		log.Printf("check shift access (%d): %v", shiftID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
		return false
	}
	return true
}

func requireBatchAccess(w http.ResponseWriter, r *http.Request, q dbQuerier, batchID int64) bool {
	scope, err := resolveOperatorScope(r.Context(), q, swedishNow())
	if err != nil {
		log.Printf("resolve operator scope (batch %d): %v", batchID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	allowed, err := scope.CanAccessBatch(r.Context(), q, batchID)
	if err != nil {
		log.Printf("check batch access (%d): %v", batchID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
		return false
	}
	return true
}

func requireOrderAccess(w http.ResponseWriter, r *http.Request, q dbQuerier, orderID int64) bool {
	scope, err := resolveOperatorScope(r.Context(), q, swedishNow())
	if err != nil {
		log.Printf("resolve operator scope (order %d): %v", orderID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	allowed, err := scope.CanAccessOrder(r.Context(), q, orderID)
	if err != nil {
		log.Printf("check order access (%d): %v", orderID, err)
		http.Error(w, "Databasfel vid behörighetskontroll", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, forbiddenScopeMsg, http.StatusForbidden)
		return false
	}
	return true
}

func guardBatchAccess(q dbQuerier, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		if !requireBatchAccess(w, r, q, batchID) {
			return
		}
		next(w, r)
	}
}

func guardShiftAccess(q dbQuerier, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "shiftId")
		if err != nil {
			http.Error(w, "Ogiltigt skift-ID", http.StatusBadRequest)
			return
		}
		if !requireShiftAccess(w, r, q, shiftID) {
			return
		}
		next(w, r)
	}
}
