package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// Paging bounds for the run list. defaultRunLimit is what the UI gets without
// asking; maxRunLimit caps what it may ask for, so one request can't drag the
// whole history across the wire.
const (
	defaultRunLimit = 50
	maxRunLimit     = 200
)

// runReader is the slice of the store the API needs — read-only. The narrow
// interface (rather than *store.Store) keeps the handlers testable with a fake,
// mirroring the webhook's Enqueuer and the worker's runStore.
type runReader interface {
	ListRuns(ctx context.Context, limit int) ([]store.RunSummary, error)
	GetRun(ctx context.Context, id int64) (*store.RunDetail, error)
	ListSteps(ctx context.Context, runID int64) ([]store.StepRecord, error)
}

type server struct {
	reader runReader
}

// routes wires the (read-only) API surface:
//
//	GET /api/runs           the most recent runs, newest first (?limit=N)
//	GET /api/runs/{id}      one run: its record, spec, and steps with logs
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/runs", s.handleListRuns)
	mux.HandleFunc("GET /api/runs/{id}", s.handleGetRun)
	return withCORS(mux)
}

// withCORS lets a browser frontend served from a different origin (the Vite dev
// server, most importantly) call this API. Wide open ("*") is fine here because
// the API is read-only and unauthenticated; the moment either stops being true,
// this must become an allowlist.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

func (s *server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit := defaultRunLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = min(n, maxRunLimit)
	}

	runs, err := s.reader.ListRuns(r.Context(), limit)
	if err != nil {
		internalError(w, "listing runs", err)
		return
	}
	writeJSON(w, map[string]any{"runs": runs})
}

func (s *server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "run id must be an integer", http.StatusBadRequest)
		return
	}

	run, err := s.reader.GetRun(r.Context(), id)
	if errors.Is(err, store.ErrRunNotFound) {
		http.Error(w, "run not found", http.StatusNotFound)
		return
	}
	if err != nil {
		internalError(w, "getting run", err)
		return
	}

	steps, err := s.reader.ListSteps(r.Context(), id)
	if err != nil {
		internalError(w, "listing steps", err)
		return
	}
	writeJSON(w, map[string]any{"run": run, "steps": steps})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// Headers are already gone; all we can do is log.
		log.Printf("apiserver: encoding response: %v", err)
	}
}

// internalError answers 500 with a generic body and logs the real cause —
// database errors are for the operator's logs, not the browser.
func internalError(w http.ResponseWriter, doing string, err error) {
	log.Printf("apiserver: %s: %v", doing, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
