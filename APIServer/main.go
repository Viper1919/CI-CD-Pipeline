// Command apiserver is the pipeline's read API: it serves recorded runs, their
// steps, and captured logs out of Postgres as JSON, for the frontend to render.
// It is strictly read-only — runs are created by the webhook server or the CLI,
// and mutated by the worker/engine; this server only reports.
//
// Configuration is via environment:
//
//	DATABASE_URL    Postgres connection string (required — runs are read from here)
//	LISTEN_ADDR     address to listen on (default ":8081")
//	STATIC_DIR      directory of built frontend files to serve at / (optional;
//	                unset ⇒ API only, e.g. behind the Vite dev server's proxy)
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

func main() {
	dbURL := mustEnv("DATABASE_URL")

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8081"
	}

	// Signals become context cancellation so in-flight requests can drain
	// before the process exits (graceful shutdown below).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		log.Fatalf("apiserver: %v", err)
	}
	defer st.Close()

	srv := &server{reader: st}

	mux := http.NewServeMux()
	mux.Handle("/api/", srv.routes())
	// In production the built frontend is served from the same origin as the
	// API, so the browser needs no CORS and no second server. In development
	// this stays unset and the Vite dev server proxies /api here instead.
	if dir := os.Getenv("STATIC_DIR"); dir != "" {
		mux.Handle("/", http.FileServer(http.Dir(dir)))
		log.Printf("apiserver: serving frontend from %s", dir)
	}

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second, // basic slow-loris protection
	}

	go func() {
		log.Printf("apiserver: listening on %s", addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("apiserver: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("apiserver: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("apiserver: graceful shutdown failed: %v", err)
	}
}

// mustEnv reads a required environment variable or exits with a clear message,
// so misconfiguration fails immediately at startup rather than at first request.
func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("apiserver: %s is required", key)
	}
	return v
}
