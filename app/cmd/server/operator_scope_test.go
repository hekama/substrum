package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/views"
)

func TestOperatorScopeRules(t *testing.T) {
	t.Run("IsShiftOperator identifies only non-admin op1 and op2", func(t *testing.T) {
		cases := []struct {
			u    *auth.User
			want bool
		}{
			{nil, false},
			{&auth.User{Role: "admin", IsAdmin: true}, false},
			{&auth.User{Role: "op1", IsAdmin: true}, false},
			{&auth.User{Role: "qa"}, false},
			{&auth.User{Role: "planner"}, false},
			{&auth.User{Role: "viewer"}, false},
			{&auth.User{Role: "warehouse"}, false},
			{&auth.User{Role: "op1"}, true},
			{&auth.User{Role: "op2"}, true},
		}
		for _, tc := range cases {
			if got := tc.u.IsShiftOperator(); got != tc.want {
				t.Errorf("IsShiftOperator(%+v) = %v, want %v", tc.u, got, tc.want)
			}
		}
	})

	t.Run("bound scope only matches exact date, line, and shift_type", func(t *testing.T) {
		s := operatorScope{
			Restricted:    true,
			HasAssignment: true,
			StaffID:       10,
			WorkDate:      "2026-12-28",
			Line:          "B02",
			ShiftType:     "FM",
			StationRole:   "P01",
		}
		if !s.AllowsLine("B02") || s.AllowsLine("B01") || s.AllowsLine("P01") {
			t.Fatalf("unexpected AllowsLine behavior: B02=%v B01=%v P01=%v", s.AllowsLine("B02"), s.AllowsLine("B01"), s.AllowsLine("P01"))
		}
		if !s.AllowsShiftSummary(&views.ShiftSummary{Line: "B02", ShiftType: "FM", Date: "2026-12-28"}) {
			t.Fatal("expected exact shift match to be allowed")
		}
		if s.AllowsShiftSummary(&views.ShiftSummary{Line: "B02", ShiftType: "EM", Date: "2026-12-28"}) {
			t.Fatal("different shift_type on same line must be denied")
		}
		if s.AllowsShiftSummary(&views.ShiftSummary{Line: "B01", ShiftType: "FM", Date: "2026-12-28"}) {
			t.Fatal("different line must be denied")
		}
		if s.AllowsShiftSummary(&views.ShiftSummary{Line: "B02", ShiftType: "FM", Date: "2026-12-27"}) {
			t.Fatal("different date must be denied")
		}
	})

	t.Run("unassigned restricted scope denies everything", func(t *testing.T) {
		s := operatorScope{Restricted: true, HasAssignment: false, WorkDate: "2026-12-28"}
		if s.AllowsLine("B02") || s.AllowsLineAndShift("B02", "FM", "2026-12-28") {
			t.Fatal("unassigned operator scope must deny all lines and shifts")
		}
	})
}

func TestOperatorLineAndShiftBindingDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	now := swedishNow()
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	suffix := fmt.Sprintf("SCP%d", time.Now().UnixNano()%10000000)

	var staffIDs, shiftIDs, batchIDs []int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		for _, id := range batchIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, id)
		}
		for _, id := range shiftIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM shifts WHERE id = $1`, id)
		}
		for _, sid := range staffIDs {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM staff_roster WHERE staff_id = $1`, sid)
			_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id = $1`, sid)
		}
	}()

	insertStaff := func(pid, name, role string, isAdmin bool) int64 {
		var id int64
		if err := pool.QueryRow(
			ctx,
			`INSERT INTO staff (personal_id, name, app_role, is_admin, active)
			 VALUES ($1, $2, $3, $4, TRUE) RETURNING id`,
			pid, name, role, isAdmin,
		).Scan(&id); err != nil {
			t.Fatalf("insert test staff %s: %v", pid, err)
		}
		staffIDs = append(staffIDs, id)
		return id
	}

	p01ID := insertStaff("P01-"+suffix, "Test P01 "+suffix, "op1", false)
	teamID := insertStaff("OP2-"+suffix, "Test Team "+suffix, "op2", false)
	unschedID := insertStaff("UNS-"+suffix, "Test Unsched "+suffix, "op1", false)
	adminID := insertStaff("ADM-"+suffix, "Test Admin "+suffix, "admin", true)

	// Pick an unoccupied shift on B02 today (prefer DAG so it never collides with live FM/EM schedules)
	ownShiftType := "DAG"
	otherShiftType := "EM"
	for _, cand := range []string{"DAG", "FM", "EM"} {
		var occ int
		_ = pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM staff_roster WHERE work_date = $1::date AND line = 'B02' AND shift_type = $2 AND status = 'scheduled' AND station_role IN ('p01','p02')`,
			today, cand,
		).Scan(&occ)
		if occ == 0 {
			ownShiftType = cand
			if cand == "EM" {
				otherShiftType = "FM"
			}
			break
		}
	}

	// Schedule BOTH P01 and team member (Op2) on B02 <ownShiftType> today in Schema (staff_roster)
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO staff_roster (work_date, staff_id, status, line, shift_type, station_role)
		 VALUES ($1::date, $2, 'scheduled', 'B02', $4, 'p01'),
		        ($1::date, $3, 'scheduled', 'B02', $4, 'p02')`,
		today, p01ID, teamID, ownShiftType,
	); err != nil {
		t.Fatalf("insert test staff_roster: %v", err)
	}

	insertShift := func(line, shiftType, dateStr string) int64 {
		var id int64
		dataJSON := fmt.Sprintf(`{"date":%q,"shift_type":%q,"crew":{"p01":"Test P01"}}`, dateStr, shiftType)
		if err := pool.QueryRow(
			ctx,
			`INSERT INTO shifts (line, shift_team, status, shift_ref, data)
			 VALUES ($1, $2, 'closed', $3, $4::jsonb) RETURNING id`,
			line, shiftType, dateStr+"-"+line+"-"+shiftType+"-"+suffix, dataJSON,
		).Scan(&id); err != nil {
			t.Fatalf("insert test shift %s %s %s: %v", line, shiftType, dateStr, err)
		}
		shiftIDs = append(shiftIDs, id)
		return id
	}

	insertBatch := func(shiftID int64, line, batchNo string) int64 {
		var id int64
		extraJSON := fmt.Sprintf(`{"Line":%q,"Banco_Art":"99999","Name":"Scope Test"}`, line)
		if err := pool.QueryRow(
			ctx,
			`INSERT INTO batches (batch_number, shift_id, line, status, extra)
			 VALUES ($1, $2, $3, 'completed', $4::jsonb) RETURNING id`,
			batchNo, shiftID, line, extraJSON,
		).Scan(&id); err != nil {
			t.Fatalf("insert test batch %s: %v", batchNo, err)
		}
		batchIDs = append(batchIDs, id)
		return id
	}

	ownShift := insertShift("B02", ownShiftType, today)
	otherLineShift := insertShift("B01", ownShiftType, today)
	otherShiftSameLine := insertShift("B02", otherShiftType, today)
	yesterdayShift := insertShift("B02", ownShiftType, yesterday)

	ownBatch := insertBatch(ownShift, "B02", "OWN-"+suffix)
	otherLineBatch := insertBatch(otherLineShift, "B01", "OTL-"+suffix)
	otherShiftBatch := insertBatch(otherShiftSameLine, "B02", "OTS-"+suffix)
	yesterdayBatch := insertBatch(yesterdayShift, "B02", "YST-"+suffix)

	mux := http.NewServeMux()
	docs := newDocumentRenderer("")
	hub := events.NewHub()
	registerDocumentRoutes(mux, pool, docs)
	registerBatchRoutes(mux, pool, hub, docs)
	registerStaffRoutes(mux, pool, hub)

	doReq := func(u *auth.User, method, target string, form url.Values) *httptest.ResponseRecorder {
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, target, body).WithContext(auth.WithUser(ctx, u))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	p01User := &auth.User{ID: p01ID, Name: "Test P01", Role: "op1", IsAdmin: false}
	teamUser := &auth.User{ID: teamID, Name: "Test Team", Role: "op2", IsAdmin: false}
	unschedUser := &auth.User{ID: unschedID, Name: "Test Unsched", Role: "op1", IsAdmin: false}
	adminUser := &auth.User{ID: adminID, Name: "Test Admin", Role: "admin", IsAdmin: true}

	// 1. Both P01 (op1) and team member (op2) are bound strictly to B02 FM today
	for _, op := range []*auth.User{p01User, teamUser} {
		// Allowed: own shift & batch
		for _, path := range []string{
			fmt.Sprintf("/batches/%d", ownBatch),
			fmt.Sprintf("/documents/kvalitetskontroll/%d", ownBatch),
			fmt.Sprintf("/shifts/%d", ownShift),
			fmt.Sprintf("/documents/tapprapport/%d", ownShift),
			"/batches/queue?line=B02",
			"/batches/alerts?line=B02",
		} {
			rec := doReq(op, http.MethodGet, path, nil)
			if rec.Code != http.StatusOK {
				t.Errorf("%s GET %s = %d, want 200 (body=%q)", op.Role, path, rec.Code, rec.Body.String())
			}
		}

		// Denied: other line, other shift on same line, yesterday's shift
		for _, path := range []string{
			fmt.Sprintf("/batches/%d", otherLineBatch),
			fmt.Sprintf("/documents/kvalitetskontroll/%d", otherLineBatch),
			fmt.Sprintf("/batches/%d", otherShiftBatch),
			fmt.Sprintf("/documents/kvalitetskontroll/%d", otherShiftBatch),
			fmt.Sprintf("/batches/%d", yesterdayBatch),
			fmt.Sprintf("/shifts/%d", otherLineShift),
			fmt.Sprintf("/shifts/%d", otherShiftSameLine),
			fmt.Sprintf("/documents/tapprapport/%d", otherShiftSameLine),
			fmt.Sprintf("/shifts/%d", yesterdayShift),
			"/batches/queue?line=B01",
			"/batches/alerts?line=P01",
		} {
			rec := doReq(op, http.MethodGet, path, nil)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s GET %s = %d, want 403", op.Role, path, rec.Code)
			}
		}

		// Denied mutations on other line / other shift
		if rec := doReq(op, http.MethodPost, fmt.Sprintf("/batches/%d/update", otherLineBatch), url.Values{"comment": {"hack"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s POST update otherLineBatch = %d, want 403", op.Role, rec.Code)
		}
		if rec := doReq(op, http.MethodPost, fmt.Sprintf("/batches/%d/controls", otherShiftBatch), url.Values{"brix": {"10.5"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s POST controls otherShiftBatch = %d, want 403", op.Role, rec.Code)
		}
		if rec := doReq(op, http.MethodPost, "/shifts/start", url.Values{"line": {"B01"}, "shift_type": {ownShiftType}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s POST /shifts/start other line = %d, want 403", op.Role, rec.Code)
		}
		if rec := doReq(op, http.MethodPost, "/shifts/start", url.Values{"line": {"B02"}, "shift_type": {otherShiftType}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s POST /shifts/start other shift = %d, want 403", op.Role, rec.Code)
		}
		if rec := doReq(op, http.MethodPatch, "/machines/B01/between-batch-stop", url.Values{"phase": {"changeover"}, "activity": {"rinse"}}); rec.Code != http.StatusForbidden {
			t.Errorf("%s PATCH between-batch-stop other line = %d, want 403", op.Role, rec.Code)
		}

		// /batches?line=B01&tab=history locks operator to B02 and hides History tab and other lines
		wsRec := doReq(op, http.MethodGet, "/batches?line=B01&tab=history", nil)
		if wsRec.Code != http.StatusOK {
			t.Fatalf("%s GET /batches = %d, want 200", op.Role, wsRec.Code)
		}
		html := wsRec.Body.String()
		if strings.Contains(html, "Historik &amp; Rapporter") {
			t.Errorf("%s /batches should hide Historik & Rapporter tab", op.Role)
		}
		if strings.Contains(html, "OTL-"+suffix) || strings.Contains(html, "OTS-"+suffix) || strings.Contains(html, "YST-"+suffix) {
			t.Errorf("%s /batches leaked foreign batch data", op.Role)
		}
		if !strings.Contains(html, "Låst till Schema: B02 · "+ownShiftType) {
			t.Errorf("%s /batches missing Schema lock badge for B02 · %s", op.Role, ownShiftType)
		}
	}

	// 2. Unscheduled operator sees clean unassigned message and gets 403 on all batch/shift endpoints
	unsWS := doReq(unschedUser, http.MethodGet, "/batches?line=B02", nil)
	if unsWS.Code != http.StatusOK || !strings.Contains(unsWS.Body.String(), "Inget tilldelat skift idag") {
		t.Errorf("unscheduled op /batches = %d, expected unassigned notice", unsWS.Code)
	}
	if strings.Contains(unsWS.Body.String(), "OWN-"+suffix) {
		t.Errorf("unscheduled op /batches leaked batch data")
	}
	for _, path := range []string{
		fmt.Sprintf("/batches/%d", ownBatch),
		fmt.Sprintf("/shifts/%d", ownShift),
		"/batches/queue?line=B02",
	} {
		if rec := doReq(unschedUser, http.MethodGet, path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("unscheduled op GET %s = %d, want 403", path, rec.Code)
		}
	}

	// 3. Admin can view ALL lines, shifts, batches, and history unrestricted
	for _, path := range []string{
		fmt.Sprintf("/batches/%d", ownBatch),
		fmt.Sprintf("/batches/%d", otherLineBatch),
		fmt.Sprintf("/batches/%d", otherShiftBatch),
		fmt.Sprintf("/batches/%d", yesterdayBatch),
		fmt.Sprintf("/shifts/%d", otherLineShift),
		fmt.Sprintf("/shifts/%d", otherShiftSameLine),
		"/batches?line=B01&tab=history",
	} {
		if rec := doReq(adminUser, http.MethodGet, path, nil); rec.Code != http.StatusOK {
			t.Errorf("admin GET %s = %d, want 200", path, rec.Code)
		}
	}
}
