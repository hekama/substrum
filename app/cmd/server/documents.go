package main

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/production"
	"substrum/views"
)

type documentRenderer struct {
	dir string
}

type kvaDocumentData struct {
	Batch      views.BatchDetail
	Controls   []views.ControlRow
	StaffNames []string
}

type canDiscrepancyView struct {
	EmptiesToDate string
	DateToPallet  string
}

func newDocumentRenderer(dir string) *documentRenderer {
	if strings.TrimSpace(dir) == "" {
		dir = resolveDocTemplatesDir()
	}
	return &documentRenderer{dir: dir}
}

func resolveDocTemplatesDir() string {
	if envDir := strings.TrimSpace(os.Getenv("DOC_TEMPLATES_DIR")); envDir != "" {
		return envDir
	}
	candidates := []string{
		filepath.Join("templates", "documents"),
		filepath.Join("..", "..", "templates", "documents"),
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c
		}
	}
	return candidates[0]
}

func docTemplateFuncs() template.FuncMap {
	return template.FuncMap{
		"valOrDash": func(v string) string {
			if strings.TrimSpace(v) == "" {
				return "–"
			}
			return v
		},
		"batchStatusLabel": func(status string) string {
			switch status {
			case "active":
				return "Pågående"
			case "completed":
				return "Slutförd"
			case "archived":
				return "Arkiverad"
			default:
				return status
			}
		},
		"isEjOk": func(v string) bool {
			return v == "EJ OK" || v == "Ej OK"
		},
		"okSelectClass": func(v string) string {
			if v == "EJ OK" || v == "Ej OK" {
				return "cell-control--fail"
			}
			if v == "OK" {
				return "cell-control--ok"
			}
			return ""
		},
		"lineHeading": func(line string) string {
			if line == "P01" {
				return "Tappningsrapport P01 PET-linjen"
			}
			return fmt.Sprintf("Tappningsrapport %s Burklinjen", line)
		},
		"formatSlashDate": func(iso string) string {
			s := strings.TrimSpace(iso)
			if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
				return fmt.Sprintf("%s / %s / %s", s[8:10], s[5:7], s[0:4])
			}
			if s == "" {
				return "–"
			}
			return s
		},
		"formatIntSV": func(n int) string {
			s := strconv.Itoa(n)
			if len(s) <= 3 {
				return s
			}
			var out []byte
			neg := false
			if s[0] == '-' {
				neg = true
				s = s[1:]
			}
			rem := len(s) % 3
			if rem > 0 {
				out = append(out, s[:rem]...)
			}
			for i := rem; i < len(s); i += 3 {
				if len(out) > 0 {
					out = append(out, ' ')
				}
				out = append(out, s[i:i+3]...)
			}
			if neg {
				return "-" + string(out)
			}
			return string(out)
		},
		"canDiscrepancies": func(b views.BatchDetail) canDiscrepancyView {
			stopCount, _ := strconv.Atoi(strings.TrimSpace(b.StopCount))
			if stopCount == 0 {
				stopCount, _ = strconv.Atoi(strings.TrimSpace(b.ProducedUnits))
			}
			empPal, _ := strconv.Atoi(strings.TrimSpace(b.EmptiesPallets))
			empLay, _ := strconv.Atoi(strings.TrimSpace(b.EmptiesLayers))
			prodPal, _ := strconv.Atoi(strings.TrimSpace(b.ProductPallets))
			prodDfps, _ := strconv.Atoi(strings.TrimSpace(b.ProductDfps))
			dfpSize := b.BomSnapshot.DFPSize
			dfpsPerPal := b.BomSnapshot.DFPsPerPallet
			if dfpSize == 0 {
				dfpSize = 24
			}
			empDiff, prodDiff := production.CalcCanDiscrepancies(
				stopCount,
				empPal,
				empLay,
				b.EmptiesCansPerLayer,
				b.EmptiesLayersPerPal,
				prodPal,
				prodDfps,
				dfpSize,
				dfpsPerPal,
			)
			return canDiscrepancyView{
				EmptiesToDate: empDiff,
				DateToPallet:  prodDiff,
			}
		},
		"safeDataSVGAttr": func(raw string) template.HTMLAttr {
			s := strings.TrimSpace(raw)
			if !strings.HasPrefix(s, "data:image/svg+xml;") {
				return ""
			}
			return template.HTMLAttr(`src="` + html.EscapeString(s) + `"`)
		},
	}
}

func (d *documentRenderer) parseTemplate(filename string) (*template.Template, error) {
	fullPath := filepath.Join(d.dir, filename)
	tmpl, err := template.New(filename).Funcs(docTemplateFuncs()).ParseFiles(fullPath)
	if err != nil {
		return nil, fmt.Errorf("parse document template %s: %w", fullPath, err)
	}
	return tmpl, nil
}

func (d *documentRenderer) render(w http.ResponseWriter, filename, blockName string, data any) error {
	tmpl, err := d.parseTemplate(filename)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if blockName == "" {
		err = tmpl.Execute(&buf, data)
	} else {
		err = tmpl.ExecuteTemplate(&buf, blockName, data)
	}
	if err != nil {
		return fmt.Errorf("execute document template %s (%s): %w", filename, blockName, err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, err = buf.WriteTo(w)
	return err
}

func (d *documentRenderer) renderKvaFull(w http.ResponseWriter, data kvaDocumentData) error {
	return d.render(w, "kvalitetskontroll.html", "", data)
}

func (d *documentRenderer) renderKvaHeader(w http.ResponseWriter, data kvaDocumentData) error {
	return d.render(w, "kvalitetskontroll.html", "kva-header", data)
}

func (d *documentRenderer) renderKvaControls(w http.ResponseWriter, data kvaDocumentData) error {
	return d.render(w, "kvalitetskontroll.html", "kva-controls-rows", data)
}

func (d *documentRenderer) renderTapprapportFull(w http.ResponseWriter, data views.TappningsRapportData) error {
	return d.render(w, "tapprapport.html", "", data)
}

func (d *documentRenderer) renderTapprapportBody(w http.ResponseWriter, data views.TappningsRapportData) error {
	return d.render(w, "tapprapport.html", "tapprapport-body", data)
}

func registerDocumentRoutes(mux *http.ServeMux, pool *pgxpool.Pool, docs *documentRenderer) {
	// Serve vanilla A4 stylesheet directly from templates/documents/ so layout edits apply immediately without rebuild.
	mux.HandleFunc("GET /documents/a4-base.css", func(w http.ResponseWriter, r *http.Request) {
		cssPath := filepath.Join(docs.dir, "a4-base.css")
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, cssPath)
	})

	// Standalone KVA-03-01 (Kvalitetskontroll) A4 HTML document
	mux.HandleFunc("GET /documents/kvalitetskontroll/{id}", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load kvalitetskontroll batch %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av batch", http.StatusInternalServerError)
			return
		}
		controls, err := queryBatchControls(r.Context(), pool, batch, false)
		if err != nil {
			log.Printf("load kvalitetskontroll controls %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av kontroller", http.StatusInternalServerError)
			return
		}
		staffNames, err := queryActiveStaffNames(r.Context(), pool)
		if err != nil {
			log.Printf("load staff names for kvalitetskontroll %d: %v", batchID, err)
			staffNames = nil
		}
		if err := docs.renderKvaFull(w, kvaDocumentData{
			Batch:      batch,
			Controls:   controls,
			StaffNames: staffNames,
		}); err != nil {
			log.Printf("render kvalitetskontroll %d: %v", batchID, err)
			http.Error(w, "Kunde inte rendera dokumentet", http.StatusInternalServerError)
		}
	})

	// Live-mirrored KVA-03-01 header fragment (SSE target inside iframe)
	mux.HandleFunc("GET /documents/kvalitetskontroll/{id}/header", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load kvalitetskontroll header %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if err := docs.renderKvaHeader(w, kvaDocumentData{Batch: batch}); err != nil {
			log.Printf("render kvalitetskontroll header %d: %v", batchID, err)
			http.Error(w, "Kunde inte rendera dokumenthuvud", http.StatusInternalServerError)
		}
	})

	// Live-mirrored KVA-03-01 control rows fragment (SSE target inside iframe)
	mux.HandleFunc("GET /documents/kvalitetskontroll/{id}/controls", func(w http.ResponseWriter, r *http.Request) {
		batchID, err := parseBatchIDPath(r)
		if err != nil {
			http.Error(w, "Ogiltigt batch-ID", http.StatusBadRequest)
			return
		}
		batch, err := queryBatchDetail(r.Context(), pool, batchID)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Batch hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("load kvalitetskontroll controls batch %d: %v", batchID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		controls, err := queryBatchControls(r.Context(), pool, batch, false)
		if err != nil {
			log.Printf("load kvalitetskontroll controls %d: %v", batchID, err)
			http.Error(w, "Databasfel vid hämtning av kontroller", http.StatusInternalServerError)
			return
		}
		if err := docs.renderKvaControls(w, kvaDocumentData{
			Batch:    batch,
			Controls: controls,
		}); err != nil {
			log.Printf("render kvalitetskontroll controls %d: %v", batchID, err)
			http.Error(w, "Kunde inte rendera kontrollrader", http.StatusInternalServerError)
		}
	})

	// Standalone Tappningsrapport A4 HTML document
	mux.HandleFunc("GET /documents/tapprapport/{id}", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "id")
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
			log.Printf("load tapprapport %d: %v", shiftID, err)
			http.Error(w, "Databasfel vid laddning av Tappningsrapport", http.StatusInternalServerError)
			return
		}
		if err := docs.renderTapprapportFull(w, data); err != nil {
			log.Printf("render tapprapport %d: %v", shiftID, err)
			http.Error(w, "Kunde inte rendera dokumentet", http.StatusInternalServerError)
		}
	})

	// Live-mirrored Tappningsrapport body fragment (SSE target inside iframe)
	mux.HandleFunc("GET /documents/tapprapport/{id}/body", func(w http.ResponseWriter, r *http.Request) {
		shiftID, err := parsePathInt64(r, "id")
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
			log.Printf("load tapprapport body %d: %v", shiftID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}
		if err := docs.renderTapprapportBody(w, data); err != nil {
			log.Printf("render tapprapport body %d: %v", shiftID, err)
			http.Error(w, "Kunde inte rendera dokumentinnehåll", http.StatusInternalServerError)
		}
	})
}
