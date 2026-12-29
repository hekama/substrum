package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/jackc/pgx/v5"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/internal/format"
	"substrum/internal/gemini"
	"substrum/internal/production"
	"substrum/views"
)

type dbQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func swedishLocation() *time.Location {
	return format.StockholmLocation()
}

func swedishNow() time.Time {
	return format.StockholmNow()
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func renderComponent(w http.ResponseWriter, r *http.Request, label string, c templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := c.Render(r.Context(), w); err != nil {
		log.Printf("render %s: %v", label, err)
	}
}

// safeRedirectPath returns raw if it is a safe relative path (starts with "/" and not "//"),
// otherwise returns fallback.
func safeRedirectPath(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return s
	}
	return fallback
}

// actorName returns the authenticated user's name from context, or fallback if unavailable.
func actorName(r *http.Request, fallback string) string {
	if u, ok := auth.UserFromContext(r.Context()); ok && strings.TrimSpace(u.Name) != "" {
		return strings.TrimSpace(u.Name)
	}
	return fallback
}

func parsePathInt64(r *http.Request, name string) (int64, error) {
	raw := r.PathValue(name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s: %q", name, raw)
	}
	return id, nil
}

func nullableStr(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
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

func parseBoolFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", "ja":
		return true
	default:
		return false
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

func resolveISOWeek(weekKey string) (int, int) {
	if y, w, ok := production.ParseISOWeekKey(weekKey); ok {
		return y, w
	}
	return swedishNow().ISOWeek()
}

func buildWeekOptions(now time.Time, year, week, startOffset, endOffset int) []views.WeekOption {
	curKey := production.FormatISOWeekKey(year, week)
	nowY, nowW := now.ISOWeek()
	opts := make([]views.WeekOption, 0, endOffset-startOffset+2)
	seenCur := false
	for i := startOffset; i <= endOffset; i++ {
		oy, ow := production.ShiftWeek(nowY, nowW, i)
		k := production.FormatISOWeekKey(oy, ow)
		if k == curKey {
			seenCur = true
		}
		opts = append(opts, views.WeekOption{Key: k, Label: fmt.Sprintf("%d – Vecka %d", oy, ow)})
	}
	if !seenCur {
		opts = append(opts, views.WeekOption{Key: curKey, Label: fmt.Sprintf("%d – Vecka %d", year, week)})
		sort.Slice(opts, func(i, j int) bool { return opts[i].Key < opts[j].Key })
	}
	return opts
}

// serveSSETopic streams simple refresh SSE events from a signal channel with heartbeat pings.
func serveSSETopic(w http.ResponseWriter, r *http.Request, eventName string, heartbeat time.Duration, subscribe func() (<-chan struct{}, func())) {
	if heartbeat <= 0 {
		heartbeat = 25 * time.Second
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE stöds inte av servern", http.StatusInternalServerError)
		return
	}

	writeSSEHeaders(w)
	ch, unsubscribe := subscribe()
	defer unsubscribe()

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()

	frame := fmt.Sprintf("event: %s\ndata: refresh\n\n", eventName)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if _, err := fmt.Fprint(w, frame); err != nil {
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

// serveSSEMessages streams typed SSEMessage payloads (e.g. machine_event JSON) with keepalive pings.
func serveSSEMessages(w http.ResponseWriter, r *http.Request, defaultEvent string, keepalive time.Duration, subscribe func() (<-chan events.SSEMessage, func())) {
	if keepalive <= 0 {
		keepalive = 25 * time.Second
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE stöds inte av servern", http.StatusInternalServerError)
		return
	}

	writeSSEHeaders(w)
	ch, unsubscribe := subscribe()
	defer unsubscribe()

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ticker := time.NewTicker(keepalive)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			evName := strings.TrimSpace(msg.Event)
			if evName == "" {
				evName = defaultEvent
			}
			clean := strings.ReplaceAll(strings.ReplaceAll(msg.Data, "\r", ""), "\n", " ")
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, clean); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

type uploadError struct {
	Status  int
	Message string
}

func (e *uploadError) Error() string { return e.Message }

// readUploadedImage parses a multipart image upload ("photo" or legacy "image"),
// validates size <= gemini.MaxImageBytes and MIME type (JPEG/PNG/WebP).
// Caller is responsible for deferring r.MultipartForm.RemoveAll() if needed, or letting GC clean up;
// this helper parses the multipart form and cleans up temp files before returning.
func readUploadedImage(w http.ResponseWriter, r *http.Request) ([]byte, string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, gemini.MaxImageBytes+128*1024)
	if err := r.ParseMultipartForm(gemini.MaxImageBytes); err != nil {
		return nil, "", &uploadError{Status: http.StatusBadRequest, Message: "Kunde inte läsa uppladdningen (max 10 MB)."}
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}

	file, header, err := r.FormFile("photo")
	if err != nil {
		file, header, err = r.FormFile("image")
	}
	if err != nil {
		return nil, "", &uploadError{Status: http.StatusBadRequest, Message: "Ingen bild bifogades (fältet photo krävs)."}
	}
	defer file.Close()

	imgBytes, err := io.ReadAll(io.LimitReader(file, gemini.MaxImageBytes+1))
	if err != nil || len(imgBytes) == 0 {
		return nil, "", &uploadError{Status: http.StatusBadRequest, Message: "Bilden var tom eller kunde inte läsas."}
	}
	if len(imgBytes) > gemini.MaxImageBytes {
		return nil, "", &uploadError{Status: http.StatusRequestEntityTooLarge, Message: "Bilden är för stor (max 10 MB)."}
	}

	mimeType, err := gemini.ValidateImageMIME(imgBytes, header.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", &uploadError{Status: http.StatusBadRequest, Message: "Endast JPEG, PNG eller WebP-bilder stöds."}
	}
	return imgBytes, mimeType, nil
}

func uploadErrorStatusAndMsg(err error) (int, string) {
	var ue *uploadError
	if errors.As(err, &ue) {
		return ue.Status, ue.Message
	}
	return http.StatusBadRequest, err.Error()
}
