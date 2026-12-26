package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"substrum/internal/auth"
	"substrum/internal/production"
	"substrum/views"
)

func TestStandaloneDocumentTemplatesRender(t *testing.T) {
	docs := newDocumentRenderer("")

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
		BestBefore:    "2028-06-22",
		ProducedUnits: "23000",
		BomSnapshot: production.BomSnapshot{
			BancoArt:      "14514",
			Name:          "RTD 330ml GAAM Energy Julmust",
			DFPSize:       24,
			DFPsPerPallet: 90,
		},
		BrixSpec:      production.ParseNumericTarget("1.00", 0.4, 0.4, ""),
		CO2Spec:       production.ParseNumericTarget("5.50", 0.3, 0.3, ""),
		PasteurSpec:   production.ParseNumericTarget("72-74", 1.0, 2.0, "°C"),
		StartupChecks: production.StartupChecks{CIPControl: "OK", ProductSheet: "OK", OperatorSign: "AH"},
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
			Signature:    "data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E",
		},
		{
			ID:        3,
			TimeLabel: "09:30",
			Signature: "javascript:alert(1)",
		},
	}

	t.Run("source template files carry locked-layout header comments", func(t *testing.T) {
		for _, name := range []string{"kvalitetskontroll.html", "tapprapport.html"} {
			raw, err := os.ReadFile(filepath.Join(docs.dir, name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if !strings.Contains(string(raw), `<!-- LOCKED LAYOUT: Do not refactor, restyle, or convert to Tailwind -->`) {
				t.Errorf("%s missing LOCKED LAYOUT header comment", name)
			}
		}
	})

	t.Run("kvalitetskontroll standalone HTML has A4 CSS, SSE mirroring, and no Tailwind", func(t *testing.T) {
		rec := httptest.NewRecorder()
		err := docs.renderKvaFull(rec, kvaDocumentData{
			Batch:      batch,
			Controls:   controls,
			StaffNames: []string{"Arne Hamberg"},
		})
		if err != nil {
			t.Fatalf("renderKvaFull: %v", err)
		}
		html := rec.Body.String()

		for _, want := range []string{
			`href="/documents/a4-base.css"`,
			`margin: 22mm 12mm 10mm 12mm`,
			`class="a4-sheet a4-sheet--kva"`,
			`sse-connect="/batches/30/events"`,
			`hx-get="/documents/kvalitetskontroll/30/header"`,
			`hx-get="/documents/kvalitetskontroll/30/controls"`,
			`hx-trigger="sse:batch-updated"`,
			`Dokument: KVA-03-01`,
			`Version 2, Gäller från 2025-09-17`,
			`Kontroll Tappning`,
			`hx-post="/batches/30/update"`,
			`hx-post="/batches/30/controls/2"`,
			`hx-post="/batches/30/controls/quick-add"`,
			`cell-alert`,
			`data:image/svg+xml;utf8,%3Csvg%3E%3C/svg%3E`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("kvalitetskontroll HTML missing %q", want)
			}
		}

		for _, forbid := range []string{
			`tailwindcss`,
			`dark:`,
			`javascript:alert(1)`,
		} {
			if strings.Contains(html, forbid) {
				t.Errorf("kvalitetskontroll HTML must not contain %q", forbid)
			}
		}
	})

	t.Run("kvalitetskontroll header and controls partials render without full HTML shell", func(t *testing.T) {
		hdrRec := httptest.NewRecorder()
		if err := docs.renderKvaHeader(hdrRec, kvaDocumentData{Batch: batch}); err != nil {
			t.Fatalf("renderKvaHeader: %v", err)
		}
		hdrHTML := hdrRec.Body.String()
		if strings.Contains(hdrHTML, "<!DOCTYPE") {
			t.Errorf("kva-header partial should not contain DOCTYPE")
		}
		if !strings.Contains(hdrHTML, `name="sc_cip_control"`) || !strings.Contains(hdrHTML, `Riktvärden (Fryst recept)`) {
			t.Errorf("kva-header partial missing expected form fields")
		}

		rowsRec := httptest.NewRecorder()
		if err := docs.renderKvaControls(rowsRec, kvaDocumentData{Batch: batch, Controls: controls}); err != nil {
			t.Fatalf("renderKvaControls: %v", err)
		}
		rowsHTML := rowsRec.Body.String()
		if strings.Contains(rowsHTML, "<!DOCTYPE") {
			t.Errorf("kva-controls-rows partial should not contain DOCTYPE")
		}
		if !strings.Contains(rowsHTML, `hx-post="/batches/30/controls/2"`) {
			t.Errorf("kva-controls-rows partial missing control row update endpoint")
		}
	})

	t.Run("tapprapport standalone HTML and body partial render cleanly without Tailwind", func(t *testing.T) {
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
			Stops:         []views.StopRow{{BancoArt: "14514", MachineName: "Tapp", Reason: "Test", StartTime: "09:00", DurationMin: "10", StopType: "Tekniskt"}},
			Deviations:    []views.DeviationRow{{ID: 7, BancoArt: "14514", Description: "Skadade burkar", Amount: "12", SignedBy: "AH"}},
			StaffNames:    []string{"Arne Hamberg"},
			TotalProduced: 23000,
		}

		rec := httptest.NewRecorder()
		if err := docs.renderTapprapportFull(rec, tappData); err != nil {
			t.Fatalf("renderTapprapportFull: %v", err)
		}
		html := rec.Body.String()

		for _, want := range []string{
			`href="/documents/a4-base.css"`,
			`class="a4-sheet a4-sheet--landscape"`,
			`sse-connect="/shifts/10/events"`,
			`hx-get="/documents/tapprapport/10/body"`,
			`hx-trigger="sse:shift-updated"`,
			`Tappningsrapport B01 Burklinjen`,
			`target="_top"`,
			`Kalibrering Brixmätare`,
			`Stopporsaker`,
			`Avvikelser Burkkörning`,
			`23 000`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("tapprapport HTML missing %q", want)
			}
		}

		for _, forbid := range []string{
			`tailwindcss`,
			`dark:`,
		} {
			if strings.Contains(html, forbid) {
				t.Errorf("tapprapport HTML must not contain %q", forbid)
			}
		}

		bodyRec := httptest.NewRecorder()
		if err := docs.renderTapprapportBody(bodyRec, tappData); err != nil {
			t.Fatalf("renderTapprapportBody: %v", err)
		}
		if strings.Contains(bodyRec.Body.String(), "<!DOCTYPE") {
			t.Errorf("tapprapport-body partial should not contain DOCTYPE")
		}
	})
}

func TestDocumentCSSAndAuthProtection(t *testing.T) {
	docs := newDocumentRenderer("")
	mux := http.NewServeMux()
	registerDocumentRoutes(mux, nil, docs)

	t.Run("serves vanilla a4-base.css with A4 print geometry", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/documents/a4-base.css", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /documents/a4-base.css status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/css") {
			t.Errorf("Content-Type = %q, want text/css", ct)
		}
		css := rec.Body.String()
		for _, want := range []string{
			`size: A4 portrait`,
			`margin: 10mm`,
			`width: 210mm`,
			`min-height: 297mm`,
			`@media print`,
			`.no-print`,
		} {
			if !strings.Contains(css, want) {
				t.Errorf("a4-base.css missing %q", want)
			}
		}
	})

	t.Run("document routes require normal session auth", func(t *testing.T) {
		svc := auth.NewService(auth.Config{DevAuthBypass: false}, nil, nil)
		protected := svc.RequireAuth(mux)

		for _, path := range []string{
			"/documents/a4-base.css",
			"/documents/kvalitetskontroll/30",
			"/documents/tapprapport/10",
		} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)

			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
				t.Errorf("GET %s without session: status=%d location=%q, want 303 /login", path, rec.Code, rec.Header().Get("Location"))
			}
		}
	})
}
