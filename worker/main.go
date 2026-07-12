// Command worker executes queued runs. It is the other half of the webhook
// server: the webhook enqueues a run (repo + commit, no spec); the worker claims
// it, resolves the pipeline spec from the repo at that commit, runs it via the
// engine, and records the outcome. Several workers can run at once against one
// database — ClaimRun's SELECT ... FOR UPDATE SKIP LOCKED hands each a distinct
// run, so scaling out is just running more copies.
//
// Configuration is via environment:
//
//	DATABASE_URL    Postgres connection string (required — the run queue lives here)
//	GITHUB_TOKEN    token for fetching specs from private repos (optional)
//	POLL_INTERVAL   how long to wait after finding an empty queue (default "2s")
//
// Before a run's own steps execute, the worker prepends an implicit "checkout"
// step (see checkout.go) that populates the shared /workspace with the
// repository tree at the pushed commit — so steps operate on real source, not
// an empty volume.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

const defaultPollInterval = 2 * time.Second

func main() {
	dbURL := mustEnv("DATABASE_URL")
	pollInterval := durationEnv("POLL_INTERVAL", defaultPollInterval)

	// Signals become context cancellation so a run in flight tears down cleanly
	// (the engine's own deferred cleanup) instead of being orphaned.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		log.Fatalf("worker: %v", err)
	}
	defer st.Close()

	// The engine records step/run progress through the store; run creation is not
	// its job (the webhook already created the run), so it only needs the recorder.
	runner, err := engine.NewRunner(st)
	if err != nil {
		log.Fatalf("worker: %v", err)
	}
	defer runner.Close()

	// One token serves both GitHub touchpoints: the resolver's spec fetch (API)
	// and the checkout step's git fetch (HTTPS).
	githubToken := os.Getenv("GITHUB_TOKEN")

	w := &worker{
		store:       st,
		runner:      runner,
		resolver:    newGitHubResolver(githubToken),
		githubToken: githubToken,
	}

	log.Printf("worker: polling for queued runs (interval %s)", pollInterval)
	run(ctx, w, pollInterval)
	log.Print("worker: shut down")
}

// run is the claim loop: drain the queue as fast as runs appear, and sleep only
// when it is empty. Kept separate from main so the loop's control flow is testable
// without a real store or Docker.
func run(ctx context.Context, w *worker, pollInterval time.Duration) {
	for {
		if ctx.Err() != nil {
			return
		}

		claimed, err := w.processOne(ctx)
		switch {
		case err != nil:
			// A claim-level failure (DB unreachable): back off and retry rather
			// than spin. Transient outages should not kill the worker.
			log.Printf("worker: claim failed: %v", err)
			if !sleep(ctx, pollInterval) {
				return
			}
		case !claimed:
			// Queue empty: wait before polling again.
			if !sleep(ctx, pollInterval) {
				return
			}
			// case claimed: loop immediately to pick up the next run.
		}
	}
}

// sleep waits for d or until ctx is cancelled. It reports false if cancelled, so
// the caller can stop promptly on shutdown instead of finishing the wait.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// mustEnv reads a required environment variable or exits with a clear message,
// so misconfiguration fails at startup rather than mid-run.
func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("worker: %s is required", key)
	}
	return v
}

// durationEnv reads a Go duration (e.g. "2s", "500ms") from the environment,
// falling back to def when unset and exiting on a malformed value.
func durationEnv(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Fatalf("worker: %s: invalid duration %q: %v", key, v, err)
	}
	return d
}
