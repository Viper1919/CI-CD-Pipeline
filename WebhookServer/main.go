// Command whserver is the pipeline's webhook receiver. It accepts GitHub push
// events, verifies their HMAC signature, and enqueues a "queued" run in Postgres
// for a worker to pick up later. It is the *consumer* side of this project's
// schema story: the payload shape is GitHub's, and we translate the slice we
// care about into our own run record.
//
// Configuration is via environment:
//
//	DATABASE_URL    Postgres connection string (required — runs are enqueued here)
//	WEBHOOK_SECRET  shared secret GitHub signs deliveries with (required)
//	LISTEN_ADDR     address to listen on (default ":8080")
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
	// Both are required and fail-closed: without a database there is nowhere to
	// enqueue, and without a secret we cannot authenticate deliveries — serving
	// unauthenticated webhooks would let anyone trigger runs.
	dbURL := mustEnv("DATABASE_URL")
	secret := mustEnv("WEBHOOK_SECRET")

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	// Signals become context cancellation so an in-flight request can drain
	// before the process exits (graceful shutdown below).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		log.Fatalf("whserver: %v", err)
	}
	defer st.Close()

	srv := &server{secret: secret, enqueuer: st}

	mux := http.NewServeMux()
	mux.HandleFunc("/webhook", srv.handleWebhook)

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second, // basic slow-loris protection
	}

	// Run the server in the background so main can wait on the signal context.
	go func() {
		log.Printf("whserver: listening on %s", addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("whserver: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("whserver: shutting down")

	// Give in-flight requests a bounded window to finish before forcing exit.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("whserver: graceful shutdown failed: %v", err)
	}
}

// mustEnv reads a required environment variable or exits with a clear message,
// so misconfiguration fails immediately at startup rather than at first request.
func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("whserver: %s is required", key)
	}
	return v
}
