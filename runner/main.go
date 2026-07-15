// It reads a JSON job spec, boots a container via the Docker SDK, streams the
// container's stdout/stderr to the terminal, and exits with the container's own
// exit code — so it composes with shell/CI conventions (0 == pass).
//
// Usage:
//
//	runner <job-spec.json>
//
// The runner talks to the Docker daemon through the standard environment
// (DOCKER_HOST etc.), so a reachable daemon is the only prerequisite.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <job-spec.json>\n", os.Args[0])
		os.Exit(2)
	}

	spec, err := engine.LoadJobSpec(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "[runner] %v\n", err)
		os.Exit(1)
	}

	// Wire Ctrl-C (SIGINT) and SIGTERM to context cancellation.

	// Runner "autonomy" over teardown: instead of the shell killing us
	// and orphaning the container, we
	// catch the signal, cancel the context, and let deferred cleanup stop and
	// remove the container ourselves.

	// NotifyContext also restores default signal
	// behaviour on a second Ctrl-C, so an impatient user can still force-quit.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Persistence is opt-in: when DATABASE_URL is set the run is recorded to
	// Postgres, otherwise the runner works exactly as before with no database.
	// This keeps the CLI usable standalone while the rest of the pipeline (a
	// webhook server enqueuing runs, a UI reading them back) is still being built.
	//
	// The runner records progress against an *existing* run rather than creating
	// one, so on the CLI path we insert the run here (running, with its spec) and
	// hand its id to Run. With no database runID stays 0 and the recorder is a
	// no-op, so the id is never read back.
	var rec engine.Recorder
	var runID int64
	if url := os.Getenv("DATABASE_URL"); url != "" {
		st, err := store.Open(ctx, url)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[runner] %v\n", err)
			os.Exit(1)
		}
		defer st.Close()
		rec = st

		specJSON, _ := json.Marshal(spec) // JobSpec has no custom marshaller; can't fail
		runID, err = st.RunStarted(ctx, spec.Name, specJSON)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[runner] %v\n", err)
			os.Exit(1)
		}
	}

	r, err := engine.NewRunner(rec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[runner] %v\n", err)
		os.Exit(1)
	}
	defer r.Close()

	exitCode, err := r.Run(ctx, runID, spec)
	if err != nil {
		// A transport/lifecycle failure (couldn't create, couldn't wait, was
		// cancelled). Distinct from "the job ran and failed", which is reported
		// via exitCode below.
		fmt.Fprintf(os.Stderr, "\n[runner] FAIL: %v\n", err)
		os.Exit(1)
	}

	// The seed of every CI tool's UI: a clear, unambiguous pass/fail line, driven
	// by the container's real exit code.
	if exitCode == 0 {
		fmt.Fprintf(os.Stderr, "\n[runner] PASS: job completed successfully (exit 0)\n")
	} else {
		fmt.Fprintf(os.Stderr, "\n[runner] FAIL: job exited with code %d\n", exitCode)
	}

	// Mirror the container's exit code so callers/scripts can branch on it.
	os.Exit(exitCode)
}
