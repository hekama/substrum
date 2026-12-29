package main

import (
	"bytes"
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
	"substrum/views"
)

func TestBuildVeckoprogramDays(t *testing.T) {
	days, span, monISO, friISO := buildVeckoprogramDays(2026, 53, "2026-12-28")
	if len(days) != 5 {
		t.Fatalf("len(days) = %d, want 5", len(days))
	}
	if monISO != "2026-12-28" || friISO != "2027-01-01" {
		t.Fatalf("monISO=%q friISO=%q, want 2026-12-28 .. 2027-01-01", monISO, friISO)
	}
	if span != "28-12-2026 – 01-01-2027" {
		t.Fatalf("span = %q, want %q", span, "28-12-2026 – 01-01-2027")
	}

	wantWeekdays := []string{"Måndag", "Tisdag", "Onsdag", "Torsdag", "Fredag"}
	wantDates := []string{"28-12-2026", "29-12-2026", "30-12-2026", "31-12-2026", "01-01-2027"}
	for i, d := range days {
		if d.WeekdayName != wantWeekdays[i] {
			t.Errorf("day[%d].WeekdayName = %q, want %q", i, d.WeekdayName, wantWeekdays[i])
		}
		if d.DateFormatted != wantDates[i] {
			t.Errorf("day[%d].DateFormatted = %q, want %q", i, d.DateFormatted, wantDates[i])
		}
		if i < 4 {
			if d.IsFriday || d.FMCapacityMinutes != 510 || d.EMCapacityMinutes != 510 {
				t.Errorf("day[%d] unexpected Mon-Thu cap/friday: fri=%v fm=%d em=%d", i, d.IsFriday, d.FMCapacityMinutes, d.EMCapacityMinutes)
			}
			if d.FMTimeRange != "06:00 - 14:30" || d.EMTimeRange != "14:30 - 23:00" {
				t.Errorf("day[%d] hours = (%q, %q), want Mon-Thu hours", i, d.FMTimeRange, d.EMTimeRange)
			}
		} else {
			if !d.IsFriday || d.FMCapacityMinutes != 360 || d.EMCapacityMinutes != 360 {
				t.Errorf("Friday unexpected cap/friday: fri=%v fm=%d em=%d", d.IsFriday, d.FMCapacityMinutes, d.EMCapacityMinutes)
			}
			if d.FMTimeRange != "06:00 - 12:00" || d.EMTimeRange != "12:00 - 18:00" {
				t.Errorf("Friday hours = (%q, %q), want (06:00 - 12:00, 12:00 - 18:00)", d.FMTimeRange, d.EMTimeRange)
			}
		}
	}
	if !days[0].IsToday || days[1].IsToday {
		t.Errorf("IsToday flags unexpected: mon=%v tue=%v", days[0].IsToday, days[1].IsToday)
	}
}

func TestFormatScheduleAmountK(t *testing.T) {
	cases := []struct {
		amount int
		want   string
	}{
		{80000, "80´"},
		{120000, "120´"},
		{8600, "8,6´"},
		{12500, "12,5´"},
		{500, "0,5´"},
		{0, ""},
		{-100, ""},
	}
	for _, tc := range cases {
		if got := formatScheduleAmountK(tc.amount); got != tc.want {
			t.Errorf("formatScheduleAmountK(%d) = %q, want %q", tc.amount, got, tc.want)
		}
	}
}

func TestComputeScheduleEntryStatus(t *testing.T) {
	t.Run("active batch overrides planned order status", func(t *testing.T) {
		status, produced, pct := computeScheduleEntryStatus("Planerad", true, false, 80000, 0, 40000)
		if status != "active" || produced != 40000 || pct != 50 {
			t.Fatalf("got (%q, %d, %d), want (active, 40000, 50)", status, produced, pct)
		}
	})
	t.Run("completed order status renders completed", func(t *testing.T) {
		for _, raw := range []string{"Klar", "Utförd", "Utford"} {
			status, _, _ := computeScheduleEntryStatus(raw, false, true, 50000, 50100, 0)
			if status != "completed" {
				t.Errorf("order status %q -> %q, want completed", raw, status)
			}
		}
	})
	t.Run("planned order without batches is planned", func(t *testing.T) {
		status, _, pct := computeScheduleEntryStatus("Planerad", false, false, 80000, 0, 0)
		if status != "planned" || pct != 0 {
			t.Fatalf("got (%q, %d), want (planned, 0)", status, pct)
		}
	})
}

func TestProjectOrdersToVeckoprogram(t *testing.T) {
	// At 420 units/min, one Mon-Thu shift (510 min) holds exactly 214,200 units.
	t.Run("projects orders across FM into EM with automatic Forts. continuation at 420 upm", func(t *testing.T) {
		days, _, _, _ := buildVeckoprogramDays(2026, 52, "")
		orders := []veckoprogramOrder{
			{OrderID: 1, BancoArt: "20696", ArticleName: "Order A", Amount: 168000, OrderStatus: "Klar"},    // 400 min -> fits in Mon FM (110 min left)
			{OrderID: 2, BancoArt: "20859", ArticleName: "Order B", Amount: 84000, OrderStatus: "Pågående"}, // 200 min -> 110 min in Mon FM + 90 min Forts. in Mon EM
			{OrderID: 3, BancoArt: "21357", ArticleName: "Order C", Amount: 42000, OrderStatus: "Planerad"}, // 100 min -> fits in Mon EM (total 190 min in Mon EM)
		}
		gotDays, overflow, totalMin := projectOrdersToVeckoprogram(days, "B02", orders, 420)
		if len(overflow) != 0 {
			t.Fatalf("unexpected overflow: %+v", overflow)
		}
		if int(totalMin+0.5) != 700 {
			t.Fatalf("totalMin = %.2f, want 700", totalMin)
		}
		// Monday FM should have Order A (168´) and Order B (84´), full 510 min
		if len(gotDays[0].FMEntries) != 2 {
			t.Fatalf("Mon FM entries = %d, want 2", len(gotDays[0].FMEntries))
		}
		if gotDays[0].FMEntries[0].AmountKLabel != "168´" || gotDays[0].FMEntries[0].Status != "completed" {
			t.Errorf("Mon FM[0] = %+v", gotDays[0].FMEntries[0])
		}
		if gotDays[0].FMEntries[1].IsContinuation || gotDays[0].FMEntries[1].AmountKLabel != "84´" {
			t.Errorf("Mon FM[1] should be initial start of Order B (84´), got %+v", gotDays[0].FMEntries[1])
		}
		if gotDays[0].FMUsedMinutes != 510 {
			t.Errorf("Mon FMUsedMinutes = %d, want 510", gotDays[0].FMUsedMinutes)
		}

		// Monday EM should start with Order B as Forts. (90 min) followed by Order C (100 min) = 190 min
		if len(gotDays[0].EMEntries) != 2 {
			t.Fatalf("Mon EM entries = %d, want 2", len(gotDays[0].EMEntries))
		}
		if !gotDays[0].EMEntries[0].IsContinuation || gotDays[0].EMEntries[0].BancoArt != "20859" || gotDays[0].EMEntries[0].AmountKLabel != "" {
			t.Errorf("Mon EM[0] should be Forts. of Order B, got %+v", gotDays[0].EMEntries[0])
		}
		if gotDays[0].EMEntries[1].IsContinuation || gotDays[0].EMEntries[1].AmountKLabel != "42´" {
			t.Errorf("Mon EM[1] should be Order C (42´), got %+v", gotDays[0].EMEntries[1])
		}
		if gotDays[0].EMUsedMinutes != 190 {
			t.Errorf("Mon EMUsedMinutes = %d, want 190", gotDays[0].EMUsedMinutes)
		}
	})

	t.Run("halving line speed recalculates and pushes orders into later days", func(t *testing.T) {
		days, _, _, _ := buildVeckoprogramDays(2026, 52, "")
		orders := []veckoprogramOrder{
			{OrderID: 1, BancoArt: "20696", ArticleName: "Order A", Amount: 214200, OrderStatus: "Planerad"}, // 510 min @ 420 upm, 1020 min @ 210 upm (2 full shifts!)
			{OrderID: 2, BancoArt: "20859", ArticleName: "Order B", Amount: 42000, OrderStatus: "Planerad"},  // lands on Tuesday FM @ 210 upm
		}
		gotDays, overflow, _ := projectOrdersToVeckoprogram(days, "B02", orders, 210)
		if len(overflow) != 0 {
			t.Fatalf("unexpected overflow: %+v", overflow)
		}
		if len(gotDays[0].FMEntries) != 1 || gotDays[0].FMEntries[0].IsContinuation {
			t.Fatalf("expected Order A start in Mon FM, got %+v", gotDays[0].FMEntries)
		}
		if len(gotDays[0].EMEntries) != 1 || !gotDays[0].EMEntries[0].IsContinuation {
			t.Fatalf("expected Order A Forts. in Mon EM, got %+v", gotDays[0].EMEntries)
		}
		if len(gotDays[1].FMEntries) != 1 || gotDays[1].FMEntries[0].BancoArt != "20859" || gotDays[1].FMEntries[0].IsContinuation {
			t.Fatalf("expected Order B to start cleanly on Tuesday FM, got %+v", gotDays[1].FMEntries)
		}
	})

	t.Run("weekly capacity overflow past Friday 18:00 is captured", func(t *testing.T) {
		// Total weekly capacity = 8*510 + 2*360 = 4800 min. At 420 upm = 2,016,000 units.
		days, _, _, _ := buildVeckoprogramDays(2026, 52, "")
		orders := []veckoprogramOrder{
			{OrderID: 1, BancoArt: "20696", ArticleName: "Huge Order", Amount: 2016000, OrderStatus: "Planerad"}, // fills all 10 shifts exactly
			{OrderID: 2, BancoArt: "20859", ArticleName: "Overflow Order", Amount: 50000, OrderStatus: "Planerad"},
		}
		gotDays, overflow, _ := projectOrdersToVeckoprogram(days, "B02", orders, 420)
		if gotDays[4].EMUsedMinutes != 360 {
			t.Fatalf("Fri EMUsedMinutes = %d, want 360", gotDays[4].EMUsedMinutes)
		}
		if len(overflow) != 1 || overflow[0].BancoArt != "20859" || overflow[0].IsContinuation {
			t.Fatalf("overflow = %+v, want single non-continuation order 20859", overflow)
		}
	})
}

func TestVeckoprogramViewsRender(t *testing.T) {
	days, span, _, _ := buildVeckoprogramDays(2026, 53, "2026-12-28")
	orders := []veckoprogramOrder{
		{OrderID: 100, BancoArt: "20696", ArticleName: `Latitude 65 "Dimma" Blåbär`, Amount: 252000, OrderStatus: "Klar"}, // 600 min @ 420 -> Mon FM + Forts. Mon EM
		{OrderID: 101, BancoArt: "20859", ArticleName: "Clean Lemon Lime", Amount: 80000, Result: 36000, OrderStatus: "Pågående", HasActiveBatch: true},
	}
	days, overflow, totalMin := projectOrdersToVeckoprogram(days, "B02", orders, 420)

	base := views.VeckoprogramPageData{
		SelectedLine:    "B02",
		Lines:           []string{"B01", "B02", "P01"},
		Year:            2026,
		Week:            53,
		WeekKey:         "2026-W53",
		PrevWeekKey:     "2026-W52",
		CurrentWeekKey:  "2026-W53",
		NextWeekKey:     "2027-W01",
		DateSpan:        span,
		DocURL:          "/documents/veckoprogram?week=2026-W53&line=B02&speed=420",
		LineSpeedUPM:    420,
		LineSpeedLabel:  "420",
		TotalOrders:     len(orders),
		TotalUnits:      332000,
		TotalHoursLabel: formatHoursLabel(totalMin),
		Days:            days,
		OverflowEntries: overflow,
	}

	t.Run("read-only non-admin page embeds A4 portrait iframe without settings form", func(t *testing.T) {
		data := base
		data.IsAdmin = false
		var buf bytes.Buffer
		if err := views.VeckoprogramPage(data).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render non-admin page: %v", err)
		}
		html := buf.String()
		for _, want := range []string{
			"Preliminärt Veckoprogram vecka: 53",
			"28-12-2026 – 01-01-2027",
			"420 enh/min",
			`id="doc-preview"`,
			`/documents/veckoprogram?week=2026-W53&amp;line=B02&amp;speed=420`,
			"Öppna flik",
			"Skriv ut / PDF",
		} {
			if !strings.Contains(html, want) {
				t.Errorf("non-admin HTML missing %q", want)
			}
		}
		if strings.Contains(html, `hx-post="/veckoprogram/settings"`) {
			t.Errorf("non-admin HTML must not contain line speed edit form")
		}
	})

	t.Run("standalone A4 portrait document template renders paper-mirror grid", func(t *testing.T) {
		docs := newDocumentRenderer("")
		rec := httptest.NewRecorder()
		if err := docs.renderVeckoprogram(rec, buildVeckoprogramDocumentData(base)); err != nil {
			t.Fatalf("render veckoprogram.html: %v", err)
		}
		html := rec.Body.String()
		for _, want := range []string{
			"size: A4 portrait;",
			"a4-sheet--veckoprogram",
			"Preliminärt Veckoprogram vecka: 53",
			"28-12-2026 – 01-01-2027",
			"06:00 - 14:30",
			"14:30 - 23:00",
			"Burk",
			"BL 2",
			"06:00 - 12:00",
			"12:00 - 18:00",
			"20696",
			"252´",
			"Forts.",
			"80´",
			`aria-label="Klar"`,
			"Pågår 45%",
		} {
			if !strings.Contains(html, want) {
				t.Errorf("veckoprogram.html missing %q", want)
			}
		}
	})

	t.Run("admin view includes line speed settings form", func(t *testing.T) {
		data := base
		data.IsAdmin = true
		var buf bytes.Buffer
		if err := views.VeckoprogramPage(data).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render admin page: %v", err)
		}
		html := buf.String()
		for _, want := range []string{
			`hx-post="/veckoprogram/settings"`,
			`name="line_speed_upm"`,
			`value="420"`,
			`Planering →`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("admin HTML missing %q", want)
			}
		}
	})
}

func TestVeckoprogramSettingsAndRecalculationDBIntegration(t *testing.T) {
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
	t.Cleanup(pool.Close)

	// Capture current B02 speed from settings table (preserving user's configured value on cleanup)
	origB02Speed, err := getLineSpeedUPM(ctx, pool, "B02")
	if err != nil {
		t.Fatalf("getLineSpeedUPM(B02): %v", err)
	}
	if origB02Speed <= 0 {
		t.Fatalf("line_speed_B02 = %v, want > 0", origB02Speed)
	}
	if err := updateLineSpeedUPM(ctx, pool, "B02", 420, "test-setup"); err != nil {
		t.Fatalf("set test B02 speed 420: %v", err)
	}

	// Seed isolated staff users + sessions for admin, op1, and warehouse
	ts := time.Now().UnixNano()
	var adminStaffID, opStaffID, whStaffID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO staff (personal_id, name, email, app_role, is_admin, active) VALUES ($1, $2, $3, 'admin', TRUE, TRUE) RETURNING id`,
		fmt.Sprintf("VP-ADM-%d", ts), "VP Test Admin", fmt.Sprintf("vp-admin-%d@test.local", ts),
	).Scan(&adminStaffID); err != nil {
		t.Fatalf("insert admin staff: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO staff (personal_id, name, email, app_role, is_admin, active) VALUES ($1, $2, $3, 'op1', FALSE, TRUE) RETURNING id`,
		fmt.Sprintf("VP-OP1-%d", ts), "VP Test Op1", fmt.Sprintf("vp-op1-%d@test.local", ts),
	).Scan(&opStaffID); err != nil {
		t.Fatalf("insert op1 staff: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO staff (personal_id, name, email, app_role, is_admin, active) VALUES ($1, $2, $3, 'warehouse', FALSE, TRUE) RETURNING id`,
		fmt.Sprintf("VP-WH-%d", ts), "VP Test Lager", fmt.Sprintf("vp-wh-%d@test.local", ts),
	).Scan(&whStaffID); err != nil {
		t.Fatalf("insert warehouse staff: %v", err)
	}

	// Seed 2 isolated planning orders in ISO week 2099-W01 on B02:
	// Order 1: 168,000 cans (Klar) = 400 min @ 420 upm
	// Order 2: 80,000 cans (Planerad) = 190.5 min @ 420 upm -> starts Mon FM, continues as Forts. in Mon EM
	var order1ID, order2ID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO production_orders (banco_art, name, amount, result, line, status, week, year, sort_order)
		 VALUES ('20696', 'Latitude 65 "Dimma" Blåbär', 168000, 168000, 'B02', 'Klar', 1, 2099, 1) RETURNING id`,
	).Scan(&order1ID); err != nil {
		t.Fatalf("insert order1: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO production_orders (banco_art, name, amount, result, line, status, week, year, sort_order)
		 VALUES ('20859', 'ALL STARS Orange Test', 80000, 0, 'B02', 'Planerad', 1, 2099, 2) RETURNING id`,
	).Scan(&order2ID); err != nil {
		t.Fatalf("insert order2: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = updateLineSpeedUPM(cleanCtx, pool, "B02", origB02Speed, "test-cleanup")
		_, _ = pool.Exec(cleanCtx, `DELETE FROM production_orders WHERE id IN ($1, $2)`, order1ID, order2ID)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id IN ($1, $2, $3)`, adminStaffID, opStaffID, whStaffID)
	})

	store := auth.NewPostgresStore(pool)
	adminToken, _, err := store.CreateSession(ctx, adminStaffID, time.Hour)
	if err != nil {
		t.Fatalf("create admin session: %v", err)
	}
	opToken, _, err := store.CreateSession(ctx, opStaffID, time.Hour)
	if err != nil {
		t.Fatalf("create op1 session: %v", err)
	}
	whToken, _, err := store.CreateSession(ctx, whStaffID, time.Hour)
	if err != nil {
		t.Fatalf("create wh session: %v", err)
	}

	authSvc := auth.NewService(auth.Config{
		AppBaseURL:    "http://localhost:8080",
		DevAuthBypass: false,
	}, store, nil)

	mux := http.NewServeMux()
	docs := newDocumentRenderer("")
	registerDocumentRoutes(mux, pool, docs)
	registerVeckoprogramRoutes(mux, pool)
	handler := authSvc.RequireAuth(mux)

	// 1. GET /veckoprogram and GET /documents/veckoprogram are readable by everyone at 420 upm
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"unauthenticated", ""},
		{"op1", opToken},
		{"warehouse", whToken},
	} {
		req := httptest.NewRequest(http.MethodGet, "/veckoprogram?week=2099-W01&line=B02", nil)
		if tc.token != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tc.token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s GET /veckoprogram = %d, want 200", tc.name, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{"420 enh/min", `id="doc-preview"`, `/documents/veckoprogram?week=2099-W01&amp;line=B02`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s GET /veckoprogram missing %q", tc.name, want)
			}
		}
		if strings.Contains(body, `hx-post="/veckoprogram/settings"`) {
			t.Errorf("%s GET /veckoprogram must not render admin speed editor", tc.name)
		}

		docReq := httptest.NewRequest(http.MethodGet, "/documents/veckoprogram?week=2099-W01&line=B02", nil)
		if tc.token != "" {
			docReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tc.token})
		}
		docRec := httptest.NewRecorder()
		handler.ServeHTTP(docRec, docReq)
		if docRec.Code != http.StatusOK {
			t.Errorf("%s GET /documents/veckoprogram = %d, want 200", tc.name, docRec.Code)
		}
		docBody := docRec.Body.String()
		for _, want := range []string{"420 enh/min", "168´", "80´", "Forts.", `aria-label="Klar"`, "BL 2", "Burk"} {
			if !strings.Contains(docBody, want) {
				t.Errorf("%s GET /documents/veckoprogram missing %q", tc.name, want)
			}
		}
	}

	// 2. Non-admin POST /veckoprogram/settings is rejected (401 unauth HTMX, 403 op1/warehouse)
	speedForm := url.Values{"line": {"B02"}, "week": {"2099-W01"}, "line_speed_upm": {"600"}}
	unauthReq := httptest.NewRequest(http.MethodPost, "/veckoprogram/settings", strings.NewReader(speedForm.Encode()))
	unauthReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	unauthReq.Header.Set("HX-Request", "true")
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated HTMX POST /veckoprogram/settings = %d, want 401", unauthRec.Code)
	}

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"op1", opToken},
		{"warehouse", whToken},
	} {
		req := httptest.NewRequest(http.MethodPost, "/veckoprogram/settings", strings.NewReader(speedForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tc.token})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s POST /veckoprogram/settings = %d, want 403", tc.name, rec.Code)
		}
	}

	// 3. Admin raises B02 speed to 600 upm (510*600 = 306,000 > 248,000 total -> both orders now fit in Mon FM, no Forts.!)
	adminReq := httptest.NewRequest(http.MethodPost, "/veckoprogram/settings", strings.NewReader(speedForm.Encode()))
	adminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	adminReq.Header.Set("HX-Request", "true")
	adminReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminToken})
	adminRec := httptest.NewRecorder()
	handler.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin POST /veckoprogram/settings = %d body=%s", adminRec.Code, adminRec.Body.String())
	}
	adminBody := adminRec.Body.String()
	if !strings.Contains(adminBody, "600 enh/min") || !strings.Contains(adminBody, "speed=600") {
		t.Fatalf("expected updated 600 enh/min and refreshed iframe URL in recalculated grid")
	}

	docAfterReq := httptest.NewRequest(http.MethodGet, "/documents/veckoprogram?week=2099-W01&line=B02", nil)
	docAfterRec := httptest.NewRecorder()
	handler.ServeHTTP(docAfterRec, docAfterReq)
	if docAfterRec.Code != http.StatusOK {
		t.Fatalf("GET /documents/veckoprogram after speed update = %d", docAfterRec.Code)
	}
	if !strings.Contains(docAfterRec.Body.String(), "600 enh/min") || strings.Contains(docAfterRec.Body.String(), "Forts.") {
		t.Fatalf("expected Forts. to disappear in A4 document at 600 enh/min")
	}
}
