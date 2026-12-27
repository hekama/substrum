package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/gemini"
)

// GenericFieldExtractor extracts a single field from an uploaded image for the given extractType.
type GenericFieldExtractor func(ctx context.Context, extractType, mimeType string, imageBytes []byte) (gemini.ExtractFieldResult, error)

type extractConfig struct {
	UploadDir string
	Extractor GenericFieldExtractor
	Now       func() time.Time
}

func extractConfigFromEnv() extractConfig {
	client := gemini.NewClientFromEnv()
	uploadDir := strings.TrimSpace(os.Getenv("UPLOAD_DIR"))
	if uploadDir == "" {
		uploadDir = "./data/uploads"
	}
	return extractConfig{
		UploadDir: uploadDir,
		Extractor: client.ExtractField,
		Now:       swedishNow,
	}
}

type extractAPIResponse struct {
	Value      *string `json:"value"`
	Confidence string  `json:"confidence"`
	Notes      string  `json:"notes"`
	ImageID    *int64  `json:"image_id,omitempty"`
}

func registerExtractRoutes(mux *http.ServeMux, pool *pgxpool.Pool, cfg extractConfig) {
	if strings.TrimSpace(cfg.UploadDir) == "" {
		cfg.UploadDir = "./data/uploads"
	}
	if cfg.Extractor == nil {
		cfg.Extractor = gemini.NewClientFromEnv().ExtractField
	}
	if cfg.Now == nil {
		cfg.Now = swedishNow
	}

	// Authenticated generic Gemini Vision extraction endpoint with optional traceability archiving
	mux.HandleFunc("POST /api/extract", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, gemini.MaxImageBytes+128*1024)
		if err := r.ParseMultipartForm(gemini.MaxImageBytes); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Kunde inte läsa uppladdningen (max 10 MB).")
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}

		extractType := strings.ToLower(strings.TrimSpace(r.FormValue("extract_type")))
		if extractType == "" {
			writeJSONError(w, http.StatusBadRequest, "extract_type krävs.")
			return
		}
		if _, ok := gemini.LookupExtractPrompt(extractType); !ok {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Okänd extract_type: %q", extractType))
			return
		}

		file, header, err := r.FormFile("photo")
		if err != nil {
			file, header, err = r.FormFile("image")
		}
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Ingen bild bifogades (fältet photo krävs).")
			return
		}
		defer file.Close()

		imgBytes, err := io.ReadAll(io.LimitReader(file, gemini.MaxImageBytes+1))
		if err != nil || len(imgBytes) == 0 {
			writeJSONError(w, http.StatusBadRequest, "Bilden var tom eller kunde inte läsas.")
			return
		}
		if len(imgBytes) > gemini.MaxImageBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Bilden är för stor (max 10 MB).")
			return
		}

		mimeType, err := gemini.ValidateImageMIME(imgBytes, header.Header.Get("Content-Type"))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "Endast JPEG, PNG eller WebP-bilder stöds.")
			return
		}

		saveImage := parseBoolFlag(r.FormValue("save_image"))
		var batchID *int64
		if rawBID := strings.TrimSpace(r.FormValue("batch_id")); rawBID != "" {
			bid, parseErr := strconv.ParseInt(rawBID, 10, 64)
			if parseErr != nil || bid <= 0 {
				writeJSONError(w, http.StatusBadRequest, "Ogiltigt batch_id.")
				return
			}
			batchID = &bid
		}

		extracted, err := cfg.Extractor(r.Context(), extractType, mimeType, imgBytes)
		if errors.Is(err, gemini.ErrNotConfigured) {
			writeJSONError(w, http.StatusServiceUnavailable, "Gemini API är inte konfigurerad (GEMINI_API_KEY saknas).")
			return
		}
		if errors.Is(err, gemini.ErrUnknownExtractType) {
			writeJSONError(w, http.StatusBadRequest, "Okänd extract_type.")
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeJSONError(w, http.StatusGatewayTimeout, "Bildläsningen tog för lång tid. Försök igen.")
			return
		}
		if err != nil {
			log.Printf("api extract (%s) gemini error: %v", extractType, err)
			writeJSONError(w, http.StatusBadGateway, "Kunde inte tolka bilden via Gemini API. Försök igen eller skriv manuellt.")
			return
		}

		var imageID *int64
		if saveImage {
			createdBy := ""
			if u, ok := auth.UserFromContext(r.Context()); ok {
				createdBy = strings.TrimSpace(u.Name)
			}
			id, archErr := archiveTraceabilityImage(r.Context(), pool, cfg.UploadDir, cfg.Now(), batchID, extractType, extracted.Value, mimeType, imgBytes, createdBy)
			if archErr != nil {
				log.Printf("archive traceability image (%s): %v", extractType, archErr)
				writeJSONError(w, http.StatusInternalServerError, "Koden lästes av men bilden kunde inte arkiveras.")
				return
			}
			imageID = &id
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(extractAPIResponse{
			Value:      extracted.Value,
			Confidence: extracted.Confidence,
			Notes:      extracted.Notes,
			ImageID:    imageID,
		})
	})

	// Authenticated read endpoint for archived traceability images (path-traversal safe)
	mux.HandleFunc("GET /api/traceability-images/{id}", func(w http.ResponseWriter, r *http.Request) {
		imageID, err := parsePathInt64(r, "id")
		if err != nil {
			http.Error(w, "Ogiltigt bild-ID", http.StatusBadRequest)
			return
		}

		var relPath, mimeType string
		err = pool.QueryRow(
			r.Context(),
			`SELECT file_path, mime_type FROM traceability_images WHERE id = $1`,
			imageID,
		).Scan(&relPath, &mimeType)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "Bilden hittades inte", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("query traceability image %d: %v", imageID, err)
			http.Error(w, "Databasfel", http.StatusInternalServerError)
			return
		}

		absPath, err := safeJoinUploadPath(cfg.UploadDir, relPath)
		if err != nil {
			log.Printf("unsafe traceability image path %d (%q): %v", imageID, relPath, err)
			http.Error(w, "Ogiltig filsökväg", http.StatusForbidden)
			return
		}

		f, err := os.Open(absPath)
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "Bildfilen saknas på disk", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("open traceability image %d: %v", imageID, err)
			http.Error(w, "Kunde inte läsa bildfilen", http.StatusInternalServerError)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.Error(w, "Ogiltig bildfil", http.StatusNotFound)
			return
		}

		if strings.TrimSpace(mimeType) == "" {
			mimeType = "image/jpeg"
		}
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeContent(w, r, filepath.Base(absPath), info.ModTime(), f)
	})
}

func archiveTraceabilityImage(
	ctx context.Context,
	pool *pgxpool.Pool,
	uploadDir string,
	now time.Time,
	batchID *int64,
	extractType string,
	extractedValue *string,
	mimeType string,
	imgBytes []byte,
	createdBy string,
) (int64, error) {
	uuid, err := generateUUIDv4()
	if err != nil {
		return 0, fmt.Errorf("generate uuid: %w", err)
	}
	ext := mimeToFileExt(mimeType)
	relPath := fmt.Sprintf("traceability/%04d/%02d/%s%s", now.Year(), int(now.Month()), uuid, ext)

	absPath, err := safeJoinUploadPath(uploadDir, relPath)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return 0, fmt.Errorf("mkdir traceability dir: %w", err)
	}
	if err := os.WriteFile(absPath, imgBytes, 0o640); err != nil {
		return 0, fmt.Errorf("write traceability file: %w", err)
	}

	var id int64
	err = pool.QueryRow(
		ctx,
		`INSERT INTO traceability_images (
			batch_id, extract_type, extracted_value, file_path, mime_type, file_size_bytes, created_by
		) VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id`,
		batchID,
		extractType,
		extractedValue,
		relPath,
		mimeType,
		len(imgBytes),
		nullableStr(createdBy),
	).Scan(&id)
	if err != nil {
		_ = os.Remove(absPath)
		return 0, fmt.Errorf("insert traceability_images: %w", err)
	}
	return id, nil
}

// safeJoinUploadPath joins baseDir and relPath and verifies the result cannot escape baseDir.
func safeJoinUploadPath(baseDir, relPath string) (string, error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return "", errors.New("empty or invalid path")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", errors.New("absolute paths are not allowed")
	}

	// Normalize forward/backslashes before checking segments
	normalized := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(trimmed, `\`, "/")))
	if normalized == "." || normalized == ".." || strings.HasPrefix(normalized, ".."+string(filepath.Separator)) {
		return "", errors.New("path traversal detected")
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("resolve upload base dir: %w", err)
	}
	absTarget, err := filepath.Abs(filepath.Join(absBase, normalized))
	if err != nil {
		return "", fmt.Errorf("resolve target path: %w", err)
	}

	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", errors.New("resolved path escapes upload directory")
	}
	return absTarget, nil
}

func mimeToFileExt(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	default:
		return ".jpg"
	}
}

func parseBoolFlag(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return s == "true" || s == "1" || s == "yes"
}

func generateUUIDv4() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
