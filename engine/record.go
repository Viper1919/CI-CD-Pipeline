package engine

import "context"

// Recorder persists the *progress* of a run and its steps — step lifecycle and
// the run's terminal state. It deliberately does not create runs: the run row
// already exists before Run is called (inserted by the CLI's caller, or enqueued
// by the webhook server and claimed by the worker), and Run only records what
// happens to it. So the runner never decides a run into existence — it executes
// one it was handed and reports the outcome.
//
// The runner depends only on this interface — never on Postgres directly — so
// the storage backend stays swappable and the Docker translation layer stays
// decoupled from it, the same way spec.go is decoupled from Docker.
//
// The methods speak in primitives (ids, names, images, status strings, log
// text) rather than JobSpec/Step, so the store package can satisfy this
// interface without importing the runner. The runner does the small
// domain->primitive translation at each call site — it is the translator
// anyway. Status strings are the store package's constants (store.StatusPassed
// etc.).
//
// A nil Recorder is never used: NewRunner substitutes the nopRecorder below when
// passed nil, so call sites stay unconditional.
type Recorder interface {
	// StepStarted records the beginning of a step and returns its id.
	StepStarted(ctx context.Context, runID int64, idx int, name, image string) (stepID int64, err error)

	// StepFinished records a step's terminal state, exit code, and captured logs.
	StepFinished(ctx context.Context, stepID int64, status string, exitCode int, logs string) error

	// StepSkipped records a step that never ran because an earlier step failed.
	StepSkipped(ctx context.Context, runID int64, idx int, name, image string) error

	// RunFinished records a run's terminal state and exit code.
	RunFinished(ctx context.Context, runID int64, status string, exitCode int) error
}

// nopRecorder is the Recorder used when no database is configured, so the runner
// works standalone (no Postgres required to run a job). Every method is a
// no-op; the returned ids are never persisted and never read back.
type nopRecorder struct{}

func (nopRecorder) StepStarted(context.Context, int64, int, string, string) (int64, error) {
	return 0, nil
}
func (nopRecorder) StepFinished(context.Context, int64, string, int, string) error { return nil }
func (nopRecorder) StepSkipped(context.Context, int64, int, string, string) error  { return nil }
func (nopRecorder) RunFinished(context.Context, int64, string, int) error          { return nil }
