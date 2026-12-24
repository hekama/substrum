package main

import (
	"net/http"
	"path/filepath"
)

func registerPWARoutes(mux *http.ServeMux, staticDir string) {
	manifestPath := filepath.Join(staticDir, "manifest.json")
	swPath := filepath.Join(staticDir, "sw.js")

	mux.HandleFunc("GET /manifest.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, manifestPath)
	})

	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		http.ServeFile(w, r, swPath)
	})
}
