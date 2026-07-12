package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// runStore is the slice of the store the worker needs: claim a queued run, attach
// the resolved spec, and finalise a run that failed before it could execute.
// Depending on this narrow interface (not *store.Store) keeps the orchestration
// testable with a fake and mirrors the webhook's Enqueuer discipline.
type runStore interface {
	ClaimRun(ctx context.Context) (*store.ClaimedRun, error)
	SetRunSpec(ctx context.Context, runID int64, jobName string, spec []byte) error
	RunFinished(ctx context.Context, runID int64, status string, exitCode int) error
}

// jobRunner executes a resolved spec against an existing run, recording its steps
// and terminal status. *engine.Runner satisfies this; a fake stands in for tests.
type jobRunner interface {
	Run(ctx context.Context, runID int64, spec *engine.JobSpec) (exitCode int, err error)
}

// SpecResolver fetches the job spec for a claimed run from its source repository
// at the pushed commit. The webhook enqueues a run knowing only where it came
// from (repo + commit); the resolver turns that into an executable spec. It is an
// interface so the GitHub implementation can be swapped (GitLab, a git checkout)
// and faked in tests.
type SpecResolver interface {
	Resolve(ctx context.Context, run *store.ClaimedRun) (*engine.JobSpec, error)
}

// worker ties the three collaborators together. It owns no state of its own — one
// worker can process runs forever — so several can run concurrently against the
// same database, each claiming distinct runs via ClaimRun's SKIP LOCKED.
type worker struct {
	store    runStore
	runner   jobRunner
	resolver SpecResolver

	// githubToken authenticates the implicit checkout step for private repos
	// (see checkout.go). Empty is fine for public ones.
	githubToken string
}

// processOne claims and executes a single queued run. It reports whether a run
// was claimed (false ⇒ the queue was empty, so the caller should back off) and
// an error only for a claim-level failure (e.g. the database is unreachable) —
// a failure *within* a run is recorded against that run, not returned, so one
// bad run never stops the worker.
func (w *worker) processOne(ctx context.Context) (claimed bool, err error) {
	run, err := w.store.ClaimRun(ctx)
	if errors.Is(err, store.ErrNoQueuedRuns) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	w.execute(ctx, run)
	return true, nil
}

// execute runs one claimed run end to end. Every path that ends before the runner
// takes over must finalise the run itself — otherwise a run that fails to resolve
// would sit in "running" forever. Once the runner is invoked it owns the run's
// terminal status (via its own deferred finaliser), so we only log its error.
func (w *worker) execute(ctx context.Context, run *store.ClaimedRun) {
	spec, err := w.resolver.Resolve(ctx, run)
	if err != nil {
		w.fail(run.ID, "resolving spec for run %d (%s@%.7s): %v", run.ID, run.Repo, run.CommitSHA, err)
		return
	}

	// Store the spec verbatim, filling the NULL the webhook left, so the run is
	// reproducible and the UI can show what actually ran.
	specJSON, _ := json.Marshal(spec) // JobSpec has no custom marshaller; can't fail
	if err := w.store.SetRunSpec(ctx, run.ID, spec.Name, specJSON); err != nil {
		w.fail(run.ID, "attaching spec to run %d: %v", run.ID, err)
		return
	}

	// Execute an expanded spec: an implicit checkout step first, so the job's
	// own steps run against the repository tree at the pushed commit rather
	// than an empty workspace. The expansion happens after SetRunSpec — the
	// persisted spec stays exactly what the user authored.
	if _, err := w.runner.Run(ctx, run.ID, withCheckout(spec, run, w.githubToken)); err != nil {
		// The runner already recorded the run as errored/cancelled through its
		// deferred finaliser; a returned error is a transport/lifecycle failure,
		// not the job failing its own commands. Nothing to finalise here.
		log.Printf("worker: run %d ended with error: %v", run.ID, err)
	}
}

// fail logs why a run could not be executed and marks it errored so it leaves the
// "running" state. It uses a background context: the run context may already be
// cancelled by shutdown, but we still want the terminal state to land. exit_code
// is stored NULL for errored runs (see store.nullableExit), so 0 here is ignored.
func (w *worker) fail(runID int64, format string, args ...any) {
	log.Printf("worker: "+format, args...)
	if err := w.store.RunFinished(context.Background(), runID, store.StatusErrored, 0); err != nil {
		log.Printf("worker: could not mark run %d errored: %v", runID, err)
	}
}
