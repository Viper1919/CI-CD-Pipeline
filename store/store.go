// Package store is the persistence layer for the pipeline: it records runs,
// their steps, and captured logs in Postgres.
//
// It is deliberately decoupled from the runner. The store speaks in primitives
// (ids, names, images, status strings, log text) rather than the runner's job
// spec types, so it never imports the runner and the runner never imports a
// database driver — the runner just needs a value whose methods match its own
// Recorder interface, which *Store satisfies structurally. That boundary is the
// same discipline that keeps the spec decoupled from Docker: storage stays
// swappable, and the domain types stay in one place.
package store

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run and step status values. These are the authoritative source for the status
// strings written to the database; the SQL schema only documents them. Callers
// (the runner) map their outcome onto these constants.
const (
	// StatusQueued is a run accepted but not yet started. Unused by the CLI
	// runner (which starts immediately) — reserved for the webhook server, which
	// will enqueue runs to be picked up later.
	StatusQueued = "queued"

	// StatusRunning marks a run or step that is currently executing.
	StatusRunning = "running"

	// StatusPassed / StatusFailed are terminal states carrying an exit code:
	// passed == exit 0, failed == the non-zero exit code of the failing step.
	StatusPassed = "passed"
	StatusFailed = "failed"

	// StatusSkipped marks a step that never ran because an earlier step failed.
	StatusSkipped = "skipped"

	// StatusCancelled marks a run/step stopped by the operator (Ctrl-C). No exit
	// code is meaningful, so exit_code is stored NULL.
	StatusCancelled = "cancelled"

	// StatusErrored marks a run/step that failed for an infrastructure reason
	// (could not talk to Docker, etc.) rather than the job's own commands. Also
	// stored with a NULL exit code.
	StatusErrored = "errored"
)

//go:embed schema.sql
var schema string

// Store owns a connection pool to Postgres and applies the schema on Open.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to Postgres using a libpq-style connection string (e.g.
// "postgres://user:pass@host:5432/dbname?sslmode=disable"), verifies the
// connection, and applies the schema. The caller must Close the returned Store.
func Open(ctx context.Context, connString string) (*Store, error) {
	pool, err := pgxpool.New(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("connecting to Postgres: %w", err)
	}

	// New() is lazy — it does not actually dial until first use. Ping now so a
	// bad connection string / unreachable database fails at startup with a clear
	// error, not midway through a run.
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging Postgres: %w", err)
	}

	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("applying schema: %w", err)
	}

	return &Store{pool: pool}, nil
}

// Close releases the connection pool.
func (s *Store) Close() {
	s.pool.Close()
}

// EnqueueRun records a run requested by a webhook, in the "queued" state, and
// returns its id. The spec is left NULL — a worker resolves it from the repo at
// the given commit when it later picks the run up.
//
// deliveryID is the provider's unique id for this delivery; it makes the enqueue
// idempotent. Because webhook delivery is at-least-once, the same push can
// arrive twice — the second insert hits the unique delivery_id index and is
// dropped, so created is false and the existing run's id is returned unchanged.
func (s *Store) EnqueueRun(ctx context.Context, source, repo, ref, commitSHA, deliveryID string) (runID int64, created bool, err error) {
	// INSERT ... ON CONFLICT DO NOTHING returns no row on a duplicate delivery.
	// The WHERE mirrors the partial unique index so Postgres can infer it.
	err = s.pool.QueryRow(ctx,
		`INSERT INTO runs (status, source, repo, ref, commit_sha, delivery_id)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (delivery_id) WHERE delivery_id IS NOT NULL DO NOTHING
		 RETURNING id`,
		StatusQueued, source, repo, ref, commitSHA, deliveryID,
	).Scan(&runID)

	switch {
	case err == nil:
		return runID, true, nil
	case errors.Is(err, pgx.ErrNoRows):
		// Duplicate delivery: fetch the id of the run we enqueued the first time.
		if qerr := s.pool.QueryRow(ctx,
			`SELECT id FROM runs WHERE delivery_id = $1`, deliveryID,
		).Scan(&runID); qerr != nil {
			return 0, false, fmt.Errorf("looking up duplicate delivery %q: %w", deliveryID, qerr)
		}
		return runID, false, nil
	default:
		return 0, false, fmt.Errorf("enqueuing run: %w", err)
	}
}

// ErrNoQueuedRuns signals that ClaimRun found nothing to do. It is an expected,
// non-error condition — the worker polls an empty queue constantly — so it is a
// sentinel to branch on rather than something to log.
var ErrNoQueuedRuns = errors.New("no queued runs")

// ClaimedRun is a run the worker has taken ownership of: enough to resolve the
// job spec from the source repository at the pushed commit.
type ClaimedRun struct {
	ID        int64
	Source    string // e.g. "github"
	Repo      string // "owner/repo"
	Ref       string // "refs/heads/main"
	CommitSHA string
}

// ClaimRun atomically hands one queued run to a single worker and marks it
// running. It returns ErrNoQueuedRuns when the queue is empty.
//
// FOR UPDATE SKIP LOCKED is the crux: it locks the selected row and makes
// concurrent claimers skip any row already locked, so N workers polling at once
// each get a distinct run with no double-execution and no external queue. The
// UPDATE ... WHERE id = (subquery) flips the claimed row to running in the same
// statement, so the claim and the state change are one atomic step.
func (s *Store) ClaimRun(ctx context.Context) (*ClaimedRun, error) {
	var r ClaimedRun
	err := s.pool.QueryRow(ctx,
		`UPDATE runs
		    SET status = $2, started_at = now()
		  WHERE id = (
		      SELECT id FROM runs
		       WHERE status = $1
		       ORDER BY id
		       FOR UPDATE SKIP LOCKED
		       LIMIT 1
		  )
		  RETURNING id, source, repo, ref, commit_sha`,
		StatusQueued, StatusRunning,
	).Scan(&r.ID, &r.Source, &r.Repo, &r.Ref, &r.CommitSHA)
	switch {
	case err == nil:
		return &r, nil
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNoQueuedRuns
	default:
		return nil, fmt.Errorf("claiming run: %w", err)
	}
}

// SetRunSpec attaches the job spec the worker resolved from the repo to a run
// that was enqueued (by a webhook) with a NULL spec. It is the step that fills
// the gap the webhook left open: a push carries a commit, not a spec, so the
// spec is only known once a worker fetches it at that commit.
func (s *Store) SetRunSpec(ctx context.Context, runID int64, jobName string, spec []byte) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE runs SET job_name = $2, spec = $3 WHERE id = $1`,
		runID, jobName, spec,
	)
	if err != nil {
		return fmt.Errorf("attaching run spec: %w", err)
	}
	return nil
}

// RunStarted inserts a new run in the "running" state and returns its id. spec
// is the job spec as JSON, stored verbatim for reproducibility.
func (s *Store) RunStarted(ctx context.Context, jobName string, spec []byte) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO runs (job_name, status, spec, started_at)
		 VALUES ($1, $2, $3, now())
		 RETURNING id`,
		jobName, StatusRunning, spec,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("recording run start: %w", err)
	}
	return id, nil
}

// StepStarted inserts a new step in the "running" state and returns its id.
func (s *Store) StepStarted(ctx context.Context, runID int64, idx int, name, image string) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO steps (run_id, idx, name, image, status, started_at)
		 VALUES ($1, $2, $3, $4, $5, now())
		 RETURNING id`,
		runID, idx, name, image, StatusRunning,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("recording step start: %w", err)
	}
	return id, nil
}

// StepFinished records a step's terminal state, exit code, and captured logs.
func (s *Store) StepFinished(ctx context.Context, stepID int64, status string, exitCode int, logs string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE steps
		    SET status = $2, exit_code = $3, logs = $4, finished_at = now()
		  WHERE id = $1`,
		stepID, status, nullableExit(status, exitCode), logs,
	)
	if err != nil {
		return fmt.Errorf("recording step finish: %w", err)
	}
	return nil
}

// StepSkipped records, in one insert, a step that never ran because an earlier
// step failed — so the run's step list is complete in the UI.
func (s *Store) StepSkipped(ctx context.Context, runID int64, idx int, name, image string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO steps (run_id, idx, name, image, status)
		 VALUES ($1, $2, $3, $4, $5)`,
		runID, idx, name, image, StatusSkipped,
	)
	if err != nil {
		return fmt.Errorf("recording skipped step: %w", err)
	}
	return nil
}

// RunFinished records a run's terminal state and exit code.
func (s *Store) RunFinished(ctx context.Context, runID int64, status string, exitCode int) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE runs
		    SET status = $2, exit_code = $3, finished_at = now()
		  WHERE id = $1`,
		runID, status, nullableExit(status, exitCode),
	)
	if err != nil {
		return fmt.Errorf("recording run finish: %w", err)
	}
	return nil
}

// nullableExit returns the exit code only for states where one is meaningful
// (passed/failed). Cancelled and errored runs never produced a job exit code,
// so they are stored as SQL NULL (a nil *int) rather than a misleading -1 or 0.
func nullableExit(status string, exitCode int) *int {
	if status == StatusPassed || status == StatusFailed {
		return &exitCode
	}
	return nil
}
