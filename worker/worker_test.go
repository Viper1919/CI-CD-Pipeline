package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// --- fakes ---------------------------------------------------------------

type finish struct {
	runID    int64
	status   string
	exitCode int
}

// fakeStore records what the worker asked of the store and lets each call be
// steered to succeed or fail.
type fakeStore struct {
	claim    *store.ClaimedRun
	claimErr error

	setSpecName string
	setSpec     []byte
	setErr      error

	finished []finish
}

func (f *fakeStore) ClaimRun(context.Context) (*store.ClaimedRun, error) {
	return f.claim, f.claimErr
}

func (f *fakeStore) SetRunSpec(_ context.Context, _ int64, jobName string, spec []byte) error {
	f.setSpecName, f.setSpec = jobName, spec
	return f.setErr
}

func (f *fakeStore) RunFinished(_ context.Context, runID int64, status string, exitCode int) error {
	f.finished = append(f.finished, finish{runID, status, exitCode})
	return nil
}

// fakeRunner records that (and how) it was invoked.
type fakeRunner struct {
	called   bool
	gotRunID int64
	gotSpec  *engine.JobSpec
	ret      int
	err      error
}

func (f *fakeRunner) Run(_ context.Context, runID int64, spec *engine.JobSpec) (int, error) {
	f.called, f.gotRunID, f.gotSpec = true, runID, spec
	return f.ret, f.err
}

type fakeResolver struct {
	spec *engine.JobSpec
	err  error
}

func (f *fakeResolver) Resolve(context.Context, *store.ClaimedRun) (*engine.JobSpec, error) {
	return f.spec, f.err
}

func sampleSpec() *engine.JobSpec {
	return &engine.JobSpec{
		Name:  "build",
		Steps: []engine.Step{{Image: "alpine:3.20", Commands: []string{"echo hi"}}},
	}
}

func sampleRun() *store.ClaimedRun {
	return &store.ClaimedRun{ID: 7, Source: "github", Repo: "acme/app", CommitSHA: "abc123"}
}

// --- tests ---------------------------------------------------------------

func TestProcessOne_EmptyQueue(t *testing.T) {
	st := &fakeStore{claimErr: store.ErrNoQueuedRuns}
	runner := &fakeRunner{}
	w := &worker{store: st, runner: runner, resolver: &fakeResolver{}}

	claimed, err := w.processOne(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if claimed {
		t.Error("claimed a run from an empty queue")
	}
	if runner.called {
		t.Error("runner invoked with nothing claimed")
	}
}

func TestProcessOne_ClaimError(t *testing.T) {
	st := &fakeStore{claimErr: errors.New("db down")}
	w := &worker{store: st, runner: &fakeRunner{}, resolver: &fakeResolver{}}

	claimed, err := w.processOne(context.Background())
	if err == nil {
		t.Fatal("expected the claim error to surface")
	}
	if claimed {
		t.Error("claimed reported true despite a claim error")
	}
}

func TestProcessOne_HappyPath(t *testing.T) {
	spec := sampleSpec()
	st := &fakeStore{claim: sampleRun()}
	runner := &fakeRunner{}
	w := &worker{store: st, runner: runner, resolver: &fakeResolver{spec: spec}}

	claimed, err := w.processOne(context.Background())
	if err != nil || !claimed {
		t.Fatalf("processOne = (%v, %v), want (true, nil)", claimed, err)
	}
	if st.setSpecName != "build" || len(st.setSpec) == 0 {
		t.Errorf("spec not attached: name=%q bytes=%d", st.setSpecName, len(st.setSpec))
	}
	// The persisted spec is the user's; the checkout expansion must not be in it.
	if bytes.Contains(st.setSpec, []byte("checkout")) {
		t.Errorf("implicit checkout leaked into the persisted spec: %s", st.setSpec)
	}
	if !runner.called || runner.gotRunID != 7 {
		t.Fatalf("runner invoked wrong: called=%v runID=%d", runner.called, runner.gotRunID)
	}
	// The runner executes the expanded spec: implicit checkout first, then the
	// user's steps unchanged.
	if len(runner.gotSpec.Steps) != 2 || runner.gotSpec.Steps[0].Name != "checkout" ||
		runner.gotSpec.Steps[1].Image != spec.Steps[0].Image {
		t.Errorf("runner did not get checkout-expanded spec: %+v", runner.gotSpec.Steps)
	}
	// The runner owns the terminal status on the execute path; the worker must
	// not also finalise the run.
	if len(st.finished) != 0 {
		t.Errorf("worker finalised a run the runner owns: %+v", st.finished)
	}
}

func TestExecute_ResolveFailureMarksErrored(t *testing.T) {
	st := &fakeStore{}
	runner := &fakeRunner{}
	w := &worker{store: st, runner: runner, resolver: &fakeResolver{err: errors.New("404 no spec")}}

	w.execute(context.Background(), sampleRun())

	if runner.called {
		t.Error("runner invoked despite spec resolution failing")
	}
	if len(st.finished) != 1 || st.finished[0].status != store.StatusErrored || st.finished[0].runID != 7 {
		t.Errorf("run not marked errored: %+v", st.finished)
	}
}

func TestExecute_SetSpecFailureMarksErrored(t *testing.T) {
	st := &fakeStore{setErr: errors.New("db write failed")}
	runner := &fakeRunner{}
	w := &worker{store: st, runner: runner, resolver: &fakeResolver{spec: sampleSpec()}}

	w.execute(context.Background(), sampleRun())

	if runner.called {
		t.Error("runner invoked despite the spec failing to persist")
	}
	if len(st.finished) != 1 || st.finished[0].status != store.StatusErrored {
		t.Errorf("run not marked errored: %+v", st.finished)
	}
}

func TestExecute_RunnerErrorNotDoubleFinalised(t *testing.T) {
	st := &fakeStore{}
	runner := &fakeRunner{err: errors.New("docker unreachable")}
	w := &worker{store: st, runner: runner, resolver: &fakeResolver{spec: sampleSpec()}}

	w.execute(context.Background(), sampleRun())

	// The runner records the run's terminal status itself; the worker must not.
	if len(st.finished) != 0 {
		t.Errorf("worker finalised a run the runner already owns: %+v", st.finished)
	}
}
