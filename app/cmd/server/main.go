package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/auth"
	"substrum/internal/events"
	"substrum/views"
)

func main() {
	storageDir := envOrDefault("STORAGE_DIR", "/data/storage")
	for _, sub := range []string{"documents", "ai-inbox"} {
		dir := filepath.Join(storageDir, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatalf("create storage dir %s: %v", dir, err)
		}
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	appCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	connectCtx, cancel := context.WithTimeout(appCtx, 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(connectCtx, databaseURL)
	if err != nil {
		log.Fatalf("connect to PostgreSQL: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(connectCtx); err != nil {
		log.Fatalf("ping PostgreSQL: %v", err)
	}
	log.Println("Connected to PostgreSQL")

	hub := events.NewHub()
	broker := events.NewBroker()
	if err := events.StartUnifiedListener(appCtx, databaseURL, hub, broker); err != nil {
		log.Fatalf("start PostgreSQL listener: %v", err)
	}

	port := envOrDefault("PORT", "8080")
	authCfg := auth.ConfigFromEnv(port)
	authStore := auth.NewPostgresStore(pool)
	authSvc := auth.NewService(authCfg, authStore, func(w http.ResponseWriter, r *http.Request, errMsg string, googleConfigured bool) {
		if err := views.LoginPage(errMsg, googleConfigured).Render(r.Context(), w); err != nil {
			log.Printf("render login page: %v", err)
		}
	})
	if authCfg.DevAuthBypass {
		log.Println("WARNING: DEV_AUTH_BYPASS=true — authentication bypassed for local development")
	} else {
		log.Printf("Google OAuth enabled (callback: %s, configured: %t)", authCfg.RedirectURL(), authCfg.IsGoogleConfigured())
	}

	mux := http.NewServeMux()

	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static"))))
	registerPWARoutes(mux, "static")
	authSvc.RegisterRoutes(mux)

	docs := newDocumentRenderer("")

	registerIngestRoutes(mux, pool, broker, os.Getenv("INGEST_API_KEY"))
	registerExtractRoutes(mux, pool, extractConfigFromEnv())
	registerLagerRoutes(mux, pool, lagerConfigFromEnv())
	registerDocumentRoutes(mux, pool, docs)
	registerArticleRoutes(mux, pool, hub)
	registerPlanningRoutes(mux, pool, hub)
	registerVeckoprogramRoutes(mux, pool)
	registerBatchRoutes(mux, pool, hub, docs)
	registerStaffRoutes(mux, pool, hub)
	registerChecklistRoutes(mux, pool)

	addr := ":" + port
	server := &http.Server{
		Addr:              addr,
		Handler:           authSvc.RequireAuth(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		<-appCtx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("server shutdown: %v", err)
		}
	}()

	log.Printf("Listening on %s", addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server failed: %v", err)
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
