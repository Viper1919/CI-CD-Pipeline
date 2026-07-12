package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// This file is the store's read side — the queries behind the API server (and
// so, ultimately, the UI). The write side (recording, claiming) lives in
// store.go. Same discipline as there: primitives only, no engine types.
//
// The JSON tags define the read API's wire shape directly. Serving the store's
// row types rather than mirroring them in the API layer is a deliberate
// shortcut: one set of types, and the API server stays a thin HTTP skin. If the
// wire shape ever needs to diverge from the rows, that's the moment to
// introduce API-owned response types.

// RunSummary is one row of the run list: everything the UI's run index shows,
// without the spec or logs (fetch RunDetail / steps for those).
type RunSummary struct {
	ID         int64      `json:"id"`
	JobName    string     `json:"job_name"`
	Status     string     `json:"status"`
	ExitCode   *int       `json:"exit_code"`         // nil until finished, and for cancelled/errored
	Source     string     `json:"source"`            // "" for CLI runs, "github" for webhook runs
	Repo       string     `json:"repo"`
	Ref        string     `json:"ref"`
	CommitSHA  string     `json:"commit_sha"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`  // nil while queued
	FinishedAt *time.Time `json:"finished_at"` // nil until terminal
}

// RunDetail is a single run plus its stored job spec (verbatim JSON; nil when a
// webhook-enqueued run has not been resolved by a worker yet).
type RunDetail struct {
	RunSummary
	Spec json.RawMessage `json:"spec"`
}

// StepRecord is one recorded step of a run, logs included. Logs are returned
// inline because they are already stored inline (see schema.sql) — revisit both
// together if output ever outgrows the row.
type StepRecord struct {
	ID         int64      `json:"id"`
	Idx        int        `json:"idx"`
	Name       string     `json:"name"`
	Image      string     `json:"image"`
	Status     string     `json:"status"`
	ExitCode   *int       `json:"exit_code"`
	Logs       string     `json:"logs"`
	StartedAt  *time.Time `json:"started_at"`  // nil for skipped steps
	FinishedAt *time.Time `json:"finished_at"`
}

// ErrRunNotFound is returned by GetRun for an id with no run — a sentinel so
// the API layer can answer 404 instead of 500.
var ErrRunNotFound = errors.New("run not found")

const runColumns = `id, job_name, status, exit_code, source, repo, ref,
	commit_sha, created_at, started_at, finished_at`

func scanRun(row pgx.Row, r *RunSummary) error {
	return row.Scan(&r.ID, &r.JobName, &r.Status, &r.ExitCode, &r.Source,
		&r.Repo, &r.Ref, &r.CommitSHA, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
}

// ListRuns returns the most recent runs, newest first. limit bounds the page —
// there is no cursor yet; "the last N runs" is all the UI needs for now.
func (s *Store) ListRuns(ctx context.Context, limit int) ([]RunSummary, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+runColumns+` FROM runs ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing runs: %w", err)
	}
	defer rows.Close()

	// Non-nil even when empty, so the API serialises an empty list as [] rather
	// than null.
	runs := []RunSummary{}
	for rows.Next() {
		var r RunSummary
		if err := scanRun(rows, &r); err != nil {
			return nil, fmt.Errorf("scanning run: %w", err)
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing runs: %w", err)
	}
	return runs, nil
}

// GetRun returns one run with its stored spec, or ErrRunNotFound.
func (s *Store) GetRun(ctx context.Context, id int64) (*RunDetail, error) {
	var d RunDetail
	row := s.pool.QueryRow(ctx,
		`SELECT `+runColumns+`, spec FROM runs WHERE id = $1`, id)
	err := row.Scan(&d.ID, &d.JobName, &d.Status, &d.ExitCode, &d.Source,
		&d.Repo, &d.Ref, &d.CommitSHA, &d.CreatedAt, &d.StartedAt, &d.FinishedAt,
		&d.Spec)
	switch {
	case err == nil:
		return &d, nil
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrRunNotFound
	default:
		return nil, fmt.Errorf("getting run %d: %w", id, err)
	}
}

// ListSteps returns a run's steps in job order (idx), logs included. An unknown
// run id yields an empty list, not an error — GetRun is the existence check.
func (s *Store) ListSteps(ctx context.Context, runID int64) ([]StepRecord, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, idx, name, image, status, exit_code, logs, started_at, finished_at
		   FROM steps WHERE run_id = $1 ORDER BY idx`, runID)
	if err != nil {
		return nil, fmt.Errorf("listing steps for run %d: %w", runID, err)
	}
	defer rows.Close()

	steps := []StepRecord{}
	for rows.Next() {
		var st StepRecord
		if err := rows.Scan(&st.ID, &st.Idx, &st.Name, &st.Image, &st.Status,
			&st.ExitCode, &st.Logs, &st.StartedAt, &st.FinishedAt); err != nil {
			return nil, fmt.Errorf("scanning step: %w", err)
		}
		steps = append(steps, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing steps for run %d: %w", runID, err)
	}
	return steps, nil
}
