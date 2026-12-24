package main

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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

	// 2. KVA-03-01 (A4) View
	var kvaBuf bytes.Buffer
	if err := views.BatchPage(batch, controls, []string{"Arne Hamberg"}, "a4").Render(context.Background(), &kvaBuf); err != nil {
		t.Fatalf("render KVA view: %v", err)
	}
	kvaHTML := kvaBuf.String()
	for _, want := range []string{
		`Dokument: KVA-03-01`,
		`Version 2, Gäller från 2025-09-17`,
		`Kontroll Tappning`,
		`margin: 22mm 12mm 10mm 12mm`,
		`hx-post="/batches/30/controls/quick-add"`,
		`hx-post="/batches/30/update"`,
		`hx-post="/batches/30/controls/2"`,
		`window.print()`,
		`data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E`,
		`kva-page w-[297mm] min-h-[210mm] mx-auto bg-white text-black`,
		`-webkit-calendar-picker-indicator`,
		`appearance: none !important`,
	} {
		if !strings.Contains(kvaHTML, want) {
			t.Errorf("KVA HTML missing %q", want)
		}
	}
	if sheetIdx := strings.Index(kvaHTML, `class="kva-page `); sheetIdx >= 0 {
		sheetHTML := kvaHTML[sheetIdx:]
		if endIdx := strings.Index(sheetHTML, `</main>`); endIdx > 0 {
			sheetHTML = sheetHTML[:endIdx]
		}
		if strings.Contains(sheetHTML, "dark:") {
			t.Errorf("KVA-03-01 A4 sheet must remain locked to white paper/black text without dark: classes")
		}
	}

	// 3. Tappningsrapport (Shift A4 View)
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
		`Tappningsrapport B01 Burklinjen`,
		`sse-connect="/shifts/10/events"`,
		`hx-trigger="sse:shift-updated"`,
		`Kalibrering Brixmätare`,
		`Stopporsaker`,
		`Avvikelser Burkkörning`,
	} {
		if !strings.Contains(tappHTML, want) {
			t.Errorf("Tappningsrapport HTML missing %q", want)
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
