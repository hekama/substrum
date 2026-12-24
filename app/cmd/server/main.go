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

	"substrum/internal/events"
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
	if err := hub.StartPostgresListener(appCtx, databaseURL); err != nil {
		log.Fatalf("start PostgreSQL listener: %v", err)
	}

	mux := http.NewServeMux()

	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static"))))
	registerPWARoutes(mux, "static")

	registerArticleRoutes(mux, pool, hub)
	registerPlanningRoutes(mux, pool, hub)
	registerBatchRoutes(mux, pool, hub)
	registerStaffRoutes(mux, pool, hub)

	port := envOrDefault("PORT", "8080")
	addr := ":" + port
	server := &http.Server{
		Addr:    addr,
		Handler: mux,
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
