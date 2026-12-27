package main

import (
	"bufio"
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

	"substrum/internal/events"
	"substrum/internal/production"
	"substrum/views"
)

func TestParseControlForm(t *testing.T) {
	t.Run("valid Swedish decimals, sensory and fields", func(t *testing.T) {
		form := url.Values{
			"time":          {"10:15"},
			"cur_amount":    {"12500"},
			"taste":         {"OK"},
			"aroma":         {"OK"},
			"appearance":    {"OK"},
			"fill_level":    {"EJ OK"},
			"brix":          {"1,65"},
			"co2":           {"5.40"},
			"temperature":   {"73,2"},
			"ph":            {"3,31"},
			"seam_ok":       {"true"},
			"operator_name": {"  Arne Hamberg  "},
			"comment":       {"  Ser bra ut  "},
		}

		in, err := parseControlForm(form)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.Brix == nil || *in.Brix != 1.65 {
			t.Fatalf("brix = %v, want 1.65", in.Brix)
		}
		if in.CO2 == nil || *in.CO2 != 5.40 {
			t.Fatalf("co2 = %v, want 5.40", in.CO2)
		}
		if in.Temperature == nil || *in.Temperature != 73.2 {
			t.Fatalf("temperature = %v, want 73.2", in.Temperature)
		}
		if in.PH == nil || *in.PH != 3.31 {
			t.Fatalf("ph = %v, want 3.31", in.PH)
		}
		if in.CurAmount == nil || *in.CurAmount != 12500 {
			t.Fatalf("cur_amount = %v, want 12500", in.CurAmount)
		}
		if in.Taste != "OK" || in.FillLevel != "EJ OK" {
			t.Fatalf("sensory = taste:%q fill:%q", in.Taste, in.FillLevel)
		}
		if in.SeamOK == nil || !*in.SeamOK {
			t.Fatalf("seam_ok = %v, want true", in.SeamOK)
		}
		if in.OperatorName == nil || *in.OperatorName != "Arne Hamberg" {
			t.Fatalf("operator_name = %v, want Arne Hamberg", in.OperatorName)
		}
		if !strings.Contains(string(in.ExtraJSON), `"pH":3.31`) {
			t.Fatalf("extra json missing pH: %s", string(in.ExtraJSON))
		}
	})

	t.Run("pH out of 0-13 bounds rejected", func(t *testing.T) {
		form := url.Values{"ph": {"14.5"}}
		if _, err := parseControlForm(form); err == nil {
			t.Fatal("expected error for pH > 13, got nil")
		}
	})

	t.Run("valid signature stored in extra JSON", func(t *testing.T) {
		sig := "data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"
		form := url.Values{"brix": {"1.5"}, "signature": {sig}}
		in, err := parseControlForm(form)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.Signature == nil || *in.Signature != sig {
			t.Fatalf("signature = %v, want %q", in.Signature, sig)
		}
		if !strings.Contains(string(in.ExtraJSON), `"signature":"data:image/svg+xml;utf8,`) {
			t.Fatalf("extra json missing signature: %s", string(in.ExtraJSON))
		}
	})

	t.Run("invalid signature rejected", func(t *testing.T) {
		form := url.Values{"brix": {"1.5"}, "signature": {"javascript:alert(1)"}}
		if _, err := parseControlForm(form); err == nil {
			t.Fatal("expected error for non-SVG signature, got nil")
		}
	})

	t.Run("empty submission rejected", func(t *testing.T) {
		if _, err := parseControlForm(url.Values{}); err == nil {
			t.Fatal("expected error for empty submission, got nil")
		}
	})

	t.Run("invalid number rejected", func(t *testing.T) {
		form := url.Values{"brix": {"abc"}}
		if _, err := parseControlForm(form); err == nil {
			t.Fatal("expected error for invalid brix, got nil")
		}
	})

	t.Run("empty time defaults to current HH:MM", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 24, 14, 7, 0, 0, time.UTC)
		form := url.Values{"brix": {"1.50"}}
		in, err := parseControlFormAt(form, fixedNow)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.Time != "14:07" {
			t.Fatalf("time = %q, want 14:07", in.Time)
		}
		if !strings.Contains(string(in.ExtraJSON), `"Time":"14:07"`) {
			t.Fatalf("extra json missing default Time: %s", string(in.ExtraJSON))
		}
	})
}

func TestBuildStopInputDefaultTime(t *testing.T) {
	fixedNow := time.Date(2026, 12, 24, 9, 42, 0, 0, time.UTC)

	t.Run("empty start_time defaults to current HH:MM", func(t *testing.T) {
		in, err := buildStopInput(url.Values{
			"stop_type": {"Tekniskt"},
			"reason":    {"Transportband fastnade"},
		}, fixedNow)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.StartTime != "09:42" {
			t.Fatalf("start_time = %q, want 09:42", in.StartTime)
		}
		if !strings.Contains(string(in.ExtraJSON), `"Start":"09:42"`) {
			t.Fatalf("extra json missing default Start: %s", string(in.ExtraJSON))
		}
		if in.EndedAt != nil {
			t.Fatalf("expected active stop (nil EndedAt), got %v", in.EndedAt)
		}
	})

	t.Run("explicit start_time and stop_time preserved with duration", func(t *testing.T) {
		in, err := buildStopInput(url.Values{
			"stop_type":  {"Formatbyte"},
			"start_time": {"09:10"},
			"stop_time":  {"09:35"},
		}, fixedNow)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if in.StartTime != "09:10" {
			t.Fatalf("start_time = %q, want 09:10", in.StartTime)
		}
		if in.DurationMin == nil || *in.DurationMin != 25 {
			t.Fatalf("duration_min = %v, want 25", in.DurationMin)
		}
		if !strings.Contains(string(in.ExtraJSON), `"Start":"09:10"`) {
			t.Fatalf("extra json missing explicit Start: %s", string(in.ExtraJSON))
		}
	})
}

func TestNormalizeViewMode(t *testing.T) {
	if got := normalizeViewMode("a4"); got != "a4" {
		t.Fatalf("got %q, want a4", got)
	}
	if got := normalizeViewMode("kva"); got != "a4" {
		t.Fatalf("got %q, want a4", got)
	}
	if got := normalizeViewMode("mobile"); got != "mobile" {
		t.Fatalf("got %q, want mobile", got)
	}
	if got := normalizeViewMode(""); got != "mobile" {
		t.Fatalf("got %q, want mobile", got)
	}
}

func TestBatchAndShiftEventsSSEHandlers(t *testing.T) {
	hub := events.NewHub()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /batches/{id}/events", makeBatchEventsHandler(hub, time.Hour))
	mux.HandleFunc("GET /shifts/{shiftId}/events", makeShiftEventsHandler(hub, time.Hour))

	srv := httptest.NewServer(mux)
	defer srv.Close()

	t.Run("batch SSE stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/batches/30/events", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		defer resp.Body.Close()

		reader := bufio.NewReader(resp.Body)
		line, _ := reader.ReadString('\n')
		if !strings.HasPrefix(line, ": connected") {
			t.Fatalf("initial SSE line = %q", line)
		}
		_, _ = reader.ReadString('\n')

		hub.Publish(30)
		evLine, _ := reader.ReadString('\n')
		dataLine, _ := reader.ReadString('\n')
		if strings.TrimSpace(evLine) != "event: batch-updated" || strings.TrimSpace(dataLine) != "data: refresh" {
			t.Fatalf("unexpected SSE lines: %q / %q", evLine, dataLine)
		}
	})

	t.Run("shift SSE stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/shifts/55/events", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		defer resp.Body.Close()

		reader := bufio.NewReader(resp.Body)
		line, _ := reader.ReadString('\n')
		if !strings.HasPrefix(line, ": connected") {
			t.Fatalf("initial SSE line = %q", line)
		}
		_, _ = reader.ReadString('\n')

		hub.PublishShift(55)
		evLine, _ := reader.ReadString('\n')
		dataLine, _ := reader.ReadString('\n')
		if strings.TrimSpace(evLine) != "event: shift-updated" || strings.TrimSpace(dataLine) != "data: refresh" {
			t.Fatalf("unexpected shift SSE lines: %q / %q", evLine, dataLine)
		}
	})
}

func TestPhase1ViewsRender(t *testing.T) {
	snap := production.BomSnapshot{
		BancoArt:    "14514",
		Name:        "RTD 330ml GAAM Energy Julmust",
		CanType:     "Sleek 330ml",
		LidType:     "Silver",
		BrixNominal: "1.00",
		CO2Nominal:  "5.50",
		PasteurTemp: "72-74",
	}
	batch := views.BatchDetail{
		ID:            30,
		ShiftID:       10,
		ShiftRef:      "261224-B01-FM",
		BatchNumber:   "1451412112026",
		BancoArt:      "14514",
		ArticleName:   "RTD 330ml GAAM Energy Julmust",
		Line:          "B01",
		Status:        "active",
		BatchDate:     "2026-12-24",
		Shift:         "FM",
		StartTime:     "08:00",
		StartedAtMs:   time.Now().Add(-30 * time.Minute).UnixMilli(),
		BestBefore:    "2028-06-22",
		OrderAmount:   30000,
		ProducedUnits: "23000",
		BrixNominal:   "1.00",
		CO2Nominal:    "5.50",
		PasteurTemp:   "72-74",
		BomSnapshot:   snap,
		BrixSpec:      production.ParseNumericTarget("1.00", 0.4, 0.4, ""),
		CO2Spec:       production.ParseNumericTarget("5.50", 0.3, 0.3, ""),
		PasteurSpec:   production.ParseNumericTarget("72-74", 1.0, 2.0, "°C"),
		StartupChecks: production.StartupChecks{CIPControl: "OK", ProductSheet: "OK"},
	}
	controls := []views.ControlRow{
		{
			ID:           2,
			TimeLabel:    "08:30",
			CurAmount:    "12000",
			Taste:        "OK",
			Aroma:        "OK",
			Appearance:   "OK",
			FillLevel:    "OK",
			OperatorName: "Arne Hamberg",
			Brix:         "1.80",
			BrixOut:      true,
			CO2:          "5.56",
			Temperature:  "73.4",
			PH:           "3.32",
			SeamOK:       "OK",
			Comment:      "Godkänd uppstart",
			Signature:    "data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E",
		},
	}

	// 1. Mobile Batch View
	var mobileBuf bytes.Buffer
	if err := views.BatchPage(batch, controls, []string{"Arne Hamberg"}, "mobile").Render(context.Background(), &mobileBuf); err != nil {
		t.Fatalf("render mobile view: %v", err)
	}
	mobileHTML := mobileBuf.String()
	for _, want := range []string{
		`/static/js/components.js`,
		`<sub-signature-pad`,
		`hx-post="/batches/30/controls?view=mobile"`,
		`sse-connect="/batches/30/events"`,
		`hx-get="/batches/30/controls?view=mobile"`,
		`hx-trigger="sse:batch-updated"`,
		`Utanför tolerans`,
		`Timkontroll`,
	} {
		if !strings.Contains(mobileHTML, want) {
			t.Errorf("mobile HTML missing %q", want)
		}
	}

	// 2. KVA-03-01 (A4) Iframe Host View
	var kvaBuf bytes.Buffer
	if err := views.BatchPage(batch, controls, []string{"Arne Hamberg"}, "a4").Render(context.Background(), &kvaBuf); err != nil {
		t.Fatalf("render KVA view: %v", err)
	}
	kvaHTML := kvaBuf.String()
	for _, want := range []string{
		`id="doc-preview"`,
		`src="/documents/kvalitetskontroll/30"`,
		`href="/documents/kvalitetskontroll/30"`,
		`contentWindow.print()`,
		`Skriv ut / PDF`,
		`Fryst recept &amp; inställningar`,
	} {
		if !strings.Contains(kvaHTML, want) {
			t.Errorf("KVA host HTML missing %q", want)
		}
	}

	// 3. Tappningsrapport (Shift A4 Iframe Host View)
	var tappBuf bytes.Buffer
	tappData := views.TappningsRapportData{
		Shift: views.ShiftSummary{
			ID:        10,
			ShiftRef:  "261224-B01-FM",
			Line:      "B01",
			ShiftType: "FM",
			Date:      "2026-12-24",
			Status:    "active",
			Crew:      production.ShiftCrew{P01: "Arne Hamberg"},
			Checklist: production.ShiftChecklist{CIPCheck: "OK"},
			BrixCal:   views.BrixCalibration{Status: "OK", Signature: "AH"},
		},
		Batches:       []views.BatchDetail{batch},
		TotalProduced: 23000,
	}
	if err := views.TappningsRapportPage(tappData).Render(context.Background(), &tappBuf); err != nil {
		t.Fatalf("render Tappningsrapport: %v", err)
	}
	tappHTML := tappBuf.String()
	for _, want := range []string{
		`id="doc-preview"`,
		`src="/documents/tapprapport/10"`,
		`href="/documents/tapprapport/10"`,
		`contentWindow.print()`,
		`Skriv ut / PDF`,
		`Skiftref: 261224-B01-FM`,
	} {
		if !strings.Contains(tappHTML, want) {
			t.Errorf("Tappningsrapport host HTML missing %q", want)
		}
	}

	// 4. Unified P01 Workspace (Active Shift + Lid-Change Warning + Wizard)
	var wsBuf bytes.Buffer
	wsData := views.WorkspaceData{
		SelectedLine: "B01",
		ActiveTab:    "operator",
		Lines:        []views.LineBadge{{Line: "B01", Label: "Aluburk 1", HasActiveShift: true, HasActiveBatch: true}},
		ActiveShift:  &tappData.Shift,
		ActiveBatch:  &batch,
		LidReminder:  production.EvaluateLidChange("Silver", "Svart", "19652", "Sour Cola", 30000, 23000, false),
		QueuedOrders: []views.OrderRow{{ID: 1, BancoArt: "19652", Name: "Sour Cola", Amount: 30000}},
	}
	if err := views.BatchesWorkspace(wsData).Render(context.Background(), &wsBuf); err != nil {
		t.Fatalf("render BatchesWorkspace: %v", err)
	}
	wsHTML := wsBuf.String()
	for _, want := range []string{
		`Lockbyte krävs snart`,
		`Bekräfta lockbyte`,
		`Överlämna till nästa skift`,
		`Slutför batch`,
		`Stopp &amp; Sortbyte`,
		`+ Logga stopp`,
		`+ Logga kontroll`,
		`toggleStopForm()`,
		`toggleControlForm()`,
		`nowHHMM()`,
	} {
		if !strings.Contains(wsHTML, want) {
			t.Errorf("workspace HTML missing %q", want)
		}
	}

	// 5. Articles overview still renders barcode scanner
	var indexBuf bytes.Buffer
	if err := views.ArticlesPage(views.ArticleListData{
		Filter:   views.ArticleFilter{Tab: "all", ViewMode: "cards"},
		Articles: []views.ArticleDetail{{BancoArt: "13899", Name: "Cola", Active: true, Status: "Godkänd"}},
	}).Render(context.Background(), &indexBuf); err != nil {
		t.Fatalf("render articles view: %v", err)
	}
	if !strings.Contains(indexBuf.String(), `<sub-barcode-scanner`) {
		t.Errorf("articles HTML missing <sub-barcode-scanner")
	}
}

func TestBatchSequenceDownwardOrderingAndLocking(t *testing.T) {
	finished := []views.FinishedBatchItem{
		{ID: 1, BatchNumber: "OLD-01", BancoArt: "10001", ArticleName: "Äldsta", StartTime: "06:00", StopTime: "07:00"},
		{ID: 2, BatchNumber: "FIN-02", BancoArt: "10002", ArticleName: "Klar Två", StartTime: "07:10", StopTime: "08:00"},
		{ID: 3, BatchNumber: "FIN-03", BancoArt: "10003", ArticleName: "Klar Tre", StartTime: "08:10", StopTime: "09:00"},
		{ID: 4, BatchNumber: "FIN-04", BancoArt: "10004", ArticleName: "Klar Fyra", StartTime: "09:10", StopTime: "10:00"},
	}
	active := &views.BatchDetail{
		ID:          50,
		OrderID:     100,
		BatchNumber: "ACT-50",
		BancoArt:    "99999",
		ArticleName: "Kolsyrat vatten",
		StartTime:   "10:15",
		BestBefore:  "2028-06-22",
		OrderAmount: 8600,
		BomSnapshot: production.BomSnapshot{LidType: "CDL 202 Black"},
	}
	queued := []views.OrderRow{
		// Same order as active batch -> must NOT be duplicated below
		{ID: 100, BancoArt: "99999", Name: "Kolsyrat vatten", Amount: 8600, Status: "Pågående"},
		// Next planned order -> must appear below active batch with disabled start button
		{ID: 101, BancoArt: "27888", Name: "Abnormal RTD 330ml", Amount: 50000, Status: "Planerad", LidType: "CDL 202 Black", Week: 52},
	}

	t.Run("active batch sits between finished above and locked next order below", func(t *testing.T) {
		var buf bytes.Buffer
		err := views.BatchSequencePanel(views.WorkspaceData{
			SelectedLine:         "B02",
			CurrentWeek:          52,
			Lines:                []views.LineBadge{{Line: "B02", Label: "Aluburk 2"}},
			FinishedBatches:      finished,
			TotalFinishedBatches: 4,
			ActiveBatch:          active,
			QueuedOrders:         queued,
		}).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render BatchSequencePanel: %v", err)
		}
		html := buf.String()

		idxMore := strings.Index(html, "Se mer historik... (1 äldre)")
		idxFin := strings.Index(html, "FIN-04")
		idxAct := strings.Index(html, "ACT-50")
		idxNext := strings.Index(html, "27888")
		if idxMore < 0 || idxFin < 0 || idxAct < 0 || idxNext < 0 {
			t.Fatalf("missing expected sequence items: more=%d fin=%d act=%d next=%d", idxMore, idxFin, idxAct, idxNext)
		}
		if !(idxMore < idxFin && idxFin < idxAct && idxAct < idxNext) {
			t.Fatalf("expected downward order more < fin < act < next, got %d < %d < %d < %d", idxMore, idxFin, idxAct, idxNext)
		}
		if !strings.Contains(html, "Planerad (Nästa)") {
			t.Errorf("missing Planerad (Nästa) badge")
		}
		if !strings.Contains(html, `disabled title="Slutför eller överlämna pågående batch`) {
			t.Errorf("expected disabled play button on next planned order while active batch is running")
		}
		if strings.Contains(html, "startModalOrder =") {
			t.Errorf("next order must NOT expose clickable startModalOrder while active batch is running")
		}
		// Active batch's order (ID 100) must not be duplicated in upcoming queue
		if strings.Count(html, "Kolsyrat vatten") != 1 {
			t.Errorf("active batch article rendered %d times, want 1", strings.Count(html, "Kolsyrat vatten"))
		}
	})

	t.Run("no active batch enables starting next planned order", func(t *testing.T) {
		var buf bytes.Buffer
		err := views.BatchSequencePanel(views.WorkspaceData{
			SelectedLine:         "B02",
			CurrentWeek:          52,
			FinishedBatches:      finished[1:],
			TotalFinishedBatches: 3,
			ActiveBatch:          nil,
			QueuedOrders:         queued[1:],
		}).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render BatchSequencePanel without active batch: %v", err)
		}
		html := buf.String()
		if strings.Contains(html, "Se mer historik...") {
			t.Errorf("unexpected Se mer historik... when only 3 finished batches exist")
		}
		if !strings.Contains(html, "startModalOrder =") {
			t.Errorf("expected enabled start button when no active batch is running")
		}
	})
}

func TestBatchloggLineAndShiftMovedToHeaderMenu(t *testing.T) {
	wsData := views.WorkspaceData{
		SelectedLine: "B02",
		ActiveTab:    "operator",
		Lines: []views.LineBadge{
			{Line: "B01", Label: "Aluburk 1"},
			{Line: "B02", Label: "Aluburk 2", HasActiveShift: true, HasActiveBatch: true},
			{Line: "P01", Label: "PET 1"},
		},
		ActiveShift: &views.ShiftSummary{
			ID:        895,
			ShiftRef:  "261224-B02-EM",
			Line:      "B02",
			ShiftType: "EM",
			Date:      "2026-12-24",
			Status:    "active",
			Crew:      production.ShiftCrew{P01: "Henrik Ingo"},
		},
	}
	var buf bytes.Buffer
	if err := views.BatchesWorkspace(wsData).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render BatchesWorkspace: %v", err)
	}
	html := buf.String()
	mainIdx := strings.Index(html, "<main")
	if mainIdx < 0 {
		t.Fatal("rendered HTML missing <main>")
	}
	headerPart := html[:mainIdx]
	mainPart := html[mainIdx:]

	for _, wantInHeader := range []string{
		`B02 · EM`,
		`Skift &amp; Linje`,
		`Operatör (P01)`,
		`Historik &amp; Rapporter`,
		`Aktivt skift`,
		`Op1 (Skiftledare): Henrik Ingo`,
		`Tappningsrapport (A4)`,
		`open-shift-crew`,
		`open-end-shift`,
	} {
		if !strings.Contains(headerPart, wantInHeader) {
			t.Errorf("header/hamburger menu missing %q", wantInHeader)
		}
	}

	if strings.Contains(mainPart, `Operatör (P01)`) || strings.Contains(mainPart, `Aktivt skift`) {
		t.Errorf("line/shift strip should be in header/hamburger menu, not duplicated inside <main>")
	}
}

func TestMobileControlCardsRenderEditAndDelete(t *testing.T) {
	batch := views.BatchDetail{
		ID:          42,
		BrixNominal: "10.50",
		CO2Nominal:  "5.20",
		PasteurTemp: "72",
	}
	controls := []views.ControlRow{
		{
			ID:           99,
			TimeLabel:    "13:45",
			CurAmount:    "4200",
			Taste:        "OK",
			Aroma:        "OK",
			Appearance:   "OK",
			FillLevel:    "OK",
			Brix:         "10.52",
			CO2:          "5.18",
			Temperature:  "72.4",
			PH:           "3.25",
			SeamOK:       "OK",
			OperatorName: "Henrik",
			Comment:      "Ser fint ut",
		},
	}

	var buf bytes.Buffer
	if err := views.MobileControlCards(batch, controls).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render MobileControlCards: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`title="Redigera kontroll"`,
		`title="Ta bort kontroll"`,
		`hx-post="/batches/42/controls/99?view=mobile"`,
		`hx-post="/batches/42/controls/99/delete?view=mobile"`,
		`hx-target="closest [data-controls-list]"`,
		`Spara ändringar`,
		`Ta bort kontroll kl 13:45?`,
		`Ser fint ut`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("MobileControlCards missing %q", want)
		}
	}
}

func TestBatchControlEditAndDeleteDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%10000000)
	artNo := "CTRL-" + suffix
	var articleID, batchID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if batchID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM batches WHERE id = $1`, batchID)
		}
		if articleID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM articles WHERE id = $1`, articleID)
		}
	}()

	if err := pool.QueryRow(
		ctx,
		`INSERT INTO articles (banco_art, name, status, active, brix_nominal, co2_nominal)
		 VALUES ($1, 'Control Edit Test', 'Godkänd', TRUE, 10.0, 5.0) RETURNING id`,
		artNo,
	).Scan(&articleID); err != nil {
		t.Fatalf("insert test article: %v", err)
	}

	testLine := "TC" + suffix[:4]
	if err := pool.QueryRow(
		ctx,
		`INSERT INTO batches (batch_number, article_id, line, status, extra)
		 VALUES ($1, $2, $3, 'active', jsonb_build_object('Line', $3::text)) RETURNING id`,
		"CTRL-B-"+suffix, articleID, testLine,
	).Scan(&batchID); err != nil {
		t.Fatalf("insert test batch: %v", err)
	}

	mux := http.NewServeMux()
	hub := events.NewHub()
	docs := newDocumentRenderer("../../templates/documents")
	registerBatchRoutes(mux, pool, hub, docs)

	// 1. Create a control with signature
	sig := "data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E"
	createForm := url.Values{
		"time":          {"10:00"},
		"cur_amount":    {"1000"},
		"brix":          {"10.10"},
		"co2":           {"5.05"},
		"temperature":   {"72.0"},
		"ph":            {"3.20"},
		"seam_ok":       {"true"},
		"operator_name": {"Alice"},
		"comment":       {"Initial"},
		"signature":     {sig},
	}
	createReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls?view=mobile", batchID), strings.NewReader(createForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create control status=%d body=%s", createRec.Code, createRec.Body.String())
	}

	var controlID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM batch_controls WHERE batch_id = $1 ORDER BY id DESC LIMIT 1`, batchID).Scan(&controlID); err != nil {
		t.Fatalf("lookup control id: %v", err)
	}

	// 2. Edit control from mobile view (updates fields, preserves signature when omitted)
	editForm := url.Values{
		"time":          {"10:15"},
		"cur_amount":    {"1250"},
		"brix":          {"10,25"},
		"co2":           {"5.15"},
		"temperature":   {"73.0"},
		"ph":            {"3.35"},
		"seam_ok":       {"false"},
		"taste":         {"EJ OK"},
		"operator_name": {"Bob"},
		"comment":       {"Uppdaterad kommentar"},
	}
	editReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls/%d?view=mobile", batchID, controlID), strings.NewReader(editForm.Encode()))
	editReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	editRec := httptest.NewRecorder()
	mux.ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK {
		t.Fatalf("edit control (mobile) status=%d body=%s", editRec.Code, editRec.Body.String())
	}
	editHTML := editRec.Body.String()
	for _, want := range []string{"10:15", "1250 st", "10.25", "5.15", "73.00", "3.35", "Fals: Ej OK", "Smak: EJ OK", "Bob", "Uppdaterad kommentar", sig} {
		if !strings.Contains(editHTML, want) {
			t.Errorf("edited mobile card missing %q", want)
		}
	}

	// 3. Invalid pH rejected with 400
	badReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls/%d?view=mobile", batchID, controlID), strings.NewReader(url.Values{"ph": {"15"}}.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid pH status = %d, want 400", badRec.Code)
	}

	// 4. KVA-03-01 on-blur edit (without ?view=mobile) still returns 204 No Content
	kvaReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls/%d", batchID, controlID), strings.NewReader(url.Values{"clear_signature": {"1"}}.Encode()))
	kvaReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	kvaRec := httptest.NewRecorder()
	mux.ServeHTTP(kvaRec, kvaReq)
	if kvaRec.Code != http.StatusNoContent {
		t.Fatalf("kva edit status = %d, want 204", kvaRec.Code)
	}

	// 5. Delete control from mobile view returns 200 with empty state
	delReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/batches/%d/controls/%d/delete?view=mobile", batchID, controlID), nil)
	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete control status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if !strings.Contains(delRec.Body.String(), "Inga kontroller registrerade ännu.") {
		t.Errorf("expected empty state after delete, got: %s", delRec.Body.String())
	}

	var remaining int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM batch_controls WHERE id = $1`, controlID).Scan(&remaining); err != nil {
		t.Fatalf("verify delete in db: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected 0 rows after delete, got %d", remaining)
	}
}

func TestControlTimerBannerRemovedWhenBatchStopped(t *testing.T) {
	nowMs := time.Now().UnixMilli()

	t.Run("active running batch renders timer with interval cleanup", func(t *testing.T) {
		var buf bytes.Buffer
		err := views.ActiveBatchAlerts(views.WorkspaceData{
			SelectedLine: "B02",
			ActiveBatch: &views.BatchDetail{
				ID:          1133,
				Status:      "active",
				StartedAtMs: nowMs,
			},
		}, false).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render active alerts: %v", err)
		}
		html := buf.String()
		for _, want := range []string{`id="active-batch-alerts"`, `data-control-timer`, `clearInterval(this._iv)`} {
			if !strings.Contains(html, want) {
				t.Errorf("active alerts missing %q", want)
			}
		}
	})

	t.Run("completed or stopped batch renders empty timer and OOB clears alert container", func(t *testing.T) {
		var stoppedBuf bytes.Buffer
		err := views.ControlTimerBanner(views.BatchDetail{
			ID:          1133,
			Status:      "completed",
			StopTime:    "22:00",
			StartedAtMs: nowMs,
		}).Render(context.Background(), &stoppedBuf)
		if err != nil {
			t.Fatalf("render completed timer: %v", err)
		}
		if strings.TrimSpace(stoppedBuf.String()) != "" {
			t.Fatalf("completed batch must not render timer, got: %s", stoppedBuf.String())
		}

		var oobBuf bytes.Buffer
		err = views.ActiveBatchAlerts(views.WorkspaceData{
			SelectedLine: "B02",
			ActiveBatch:  nil,
		}, true).Render(context.Background(), &oobBuf)
		if err != nil {
			t.Fatalf("render empty OOB alerts: %v", err)
		}
		oobHTML := oobBuf.String()
		if !strings.Contains(oobHTML, `id="active-batch-alerts"`) || !strings.Contains(oobHTML, `hx-swap-oob="outerHTML"`) {
			t.Fatalf("expected OOB alert clear wrapper, got: %s", oobHTML)
		}
		if strings.Contains(oobHTML, `data-control-timer`) {
			t.Fatalf("empty OOB alerts must not contain timer: %s", oobHTML)
		}
	})
}
