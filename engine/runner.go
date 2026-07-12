package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Viper1919/CI-CD-Pipeline/store"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// Labels stamped onto every container AND workspace volume we create. They are
// the mechanism behind the "zombie sweep": because the Docker daemon — not this
// process — owns their lifecycle, a crash or a hard kill can leave both
// containers and volumes behind. Tagging ours lets a later run find and reap
// them without touching resources that belong to other tools.
const (
	labelKey   = "io.cicd.runner"
	labelValue = "true"
)

// workspacePath is where the shared workspace volume is mounted inside every
// step's container, and also each step's working directory. This is what makes
// a job more than a bag of isolated containers: step 1 can write a build
// artifact and step 2 — even running a different image — finds it waiting in the
// current directory. Fixed rather than configurable to keep the v2 contract
// simple; can be made per-job later if a real need appears.
const workspacePath = "/workspace"

// stopTimeout is how long we let a container drain after SIGTERM (docker stop)
// before the daemon SIGKILLs it. Short, because a cancelled run should tear down
// promptly, but non-zero so well-behaved processes get to flush and exit.
const stopTimeout = 5 * time.Second

// Runner is the translation layer between the JobSpec (our schema) and the
// Docker Engine API (Docker's schema). It owns a connected Docker client and a
// Recorder for persistence — construct it with NewRunner, and always Close it.
type Runner struct {
	cli *client.Client
	rec Recorder
}

// NewRunner connects to the Docker daemon using the standard environment
// (DOCKER_HOST, etc.), negotiating the API version so we don't hard-fail against
// a daemon that is older or newer than the SDK we compiled with.
//
// rec receives run/step lifecycle events for persistence; pass nil to run
// without a database — it is replaced by a no-op so the rest of the runner stays
// unconditional.
func NewRunner(rec Recorder) (*Runner, error) {
	if rec == nil {
		rec = nopRecorder{}
	}
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("connecting to Docker daemon: %w", err)
	}
	return &Runner{cli: cli, rec: rec}, nil
}

// Close releases the underlying Docker client connection.
func (r *Runner) Close() error {
	return r.cli.Close()
}

// Run executes a full job: reap old zombies, provision a shared workspace
// volume, then run each step in sequence inside its own container — all mounting
// the same workspace — and tear everything down afterwards. It returns the exit
// code that decides the job's pass/fail (0 == success) plus an error for
// anything that prevented the job from completing.
//
// Stop-on-failure applies at two levels: within a step the commands run under
// `set -e` (first failing command aborts the step), and across steps the first
// step to exit non-zero aborts the remaining steps. That code is returned so the
// process exit code reflects the failing step.
//
// The run must already exist and be marked running (the CLI's caller inserts it;
// the worker claims a queued one) — Run records the run's *outcome* and its
// steps, never creates the run. runID identifies that row; pass 0 when there is
// no database (the recorder is then a no-op and the id is never read back).
//
// The passed ctx is the *cancellation* context (wired to Ctrl-C in main). When
// it is cancelled we still need to talk to the daemon to remove containers and
// the volume — so teardown deliberately runs on a fresh context, see cleanup()
// and removeWorkspace().
func (r *Runner) Run(ctx context.Context, runID int64, spec *JobSpec) (exitCode int, err error) {
	// rec is a local copy so that if a step record fails we can quietly downgrade
	// to a no-op for the rest of this run without mutating the shared Runner.
	rec := r.rec
	// Finalise the run record on every exit path. Runs on a fresh context because
	// ctx may already be cancelled (Ctrl-C), same reasoning as teardown. The
	// named returns (exitCode, err) are read here to derive the terminal status.
	defer func() {
		status := terminalStatus(exitCode, err)
		if ferr := rec.RunFinished(context.Background(), runID, status, exitCode); ferr != nil {
			fmt.Fprintf(os.Stderr, "[runner] warning: could not record run finish: %v\n", ferr)
		}
	}()

	// Reap containers and volumes left behind by a previous crashed/killed run
	// before we start a new one, so they don't accumulate.
	if containers, volumes, sweepErr := r.reapZombies(ctx); sweepErr != nil {
		// A failed sweep is not fatal — log and carry on with the real work.
		fmt.Fprintf(os.Stderr, "[runner] warning: zombie sweep failed: %v\n", sweepErr)
	} else if containers > 0 || volumes > 0 {
		fmt.Fprintf(os.Stderr, "[runner] reaped %d container(s) and %d volume(s) from a previous run\n", containers, volumes)
	}

	// Provision the workspace volume shared by every step, and guarantee its
	// removal on the way out (success, failure, error, or Ctrl-C).
	volName, err := r.createWorkspace(ctx)
	if err != nil {
		return -1, err
	}
	defer r.removeWorkspace(volName)

	for i, step := range spec.Steps {
		fmt.Fprintf(os.Stderr, "\n[runner] step %d/%d %q (image %s)\n",
			i+1, len(spec.Steps), stepLabel(step, i), step.Image)

		code, stepErr := r.runStep(ctx, rec, runID, i, step, volName)
		if stepErr != nil {
			return -1, stepErr
		}
		if code != 0 {
			// Stop-on-failure across steps: a failed step aborts the job so later
			// steps don't run against a half-built workspace. Record the remaining
			// steps as skipped so the persisted run is a complete picture.
			fmt.Fprintf(os.Stderr, "[runner] step %d %q failed (exit %d); skipping remaining steps\n",
				i+1, stepLabel(step, i), code)
			r.recordSkipped(rec, runID, spec.Steps[i+1:], i+1)
			return code, nil
		}
	}
	return 0, nil
}

// recordSkipped persists steps that never ran because an earlier step failed.
// baseIdx is the job-order index of the first skipped step (skipped[0]).
func (r *Runner) recordSkipped(rec Recorder, runID int64, skipped []Step, baseIdx int) {
	for j, step := range skipped {
		if err := rec.StepSkipped(context.Background(), runID, baseIdx+j, step.Name, step.Image); err != nil {
			fmt.Fprintf(os.Stderr, "[runner] warning: could not record skipped step: %v\n", err)
		}
	}
}

// terminalStatus maps a step or run outcome onto a store status string. The
// mapping is shared because a run's terminal state mirrors its decisive step:
// cancelled (operator Ctrl-C), errored (infrastructure failure, no exit code),
// or passed/failed by the exit code.
func terminalStatus(exitCode int, err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return store.StatusCancelled
	case err != nil:
		return store.StatusErrored
	case exitCode == 0:
		return store.StatusPassed
	default:
		return store.StatusFailed
	}
}

// runStep runs a single step to completion in its own container mounting the
// shared workspace, and returns the container's exit code. Everything specific
// to one container's lifecycle (create, start, stream, wait, teardown) lives
// here; Run owns the sequencing across steps.
//
// It also records the step: a "running" row on entry, updated to its terminal
// state (with captured logs) via a deferred finaliser, so the record is written
// on every exit path — including a Docker error or Ctrl-C.
func (r *Runner) runStep(ctx context.Context, rec Recorder, runID int64, idx int, step Step, volName string) (code int, err error) {
	stepID, serr := rec.StepStarted(ctx, runID, idx, step.Name, step.Image)
	if serr != nil {
		fmt.Fprintf(os.Stderr, "[runner] warning: could not record step start: %v\n", serr)
		rec = nopRecorder{}
	}
	// Tee of the step's combined stdout+stderr, persisted with the step record.
	var logs bytes.Buffer
	defer func() {
		status := terminalStatus(code, err)
		if ferr := rec.StepFinished(context.Background(), stepID, status, code, logs.String()); ferr != nil {
			fmt.Fprintf(os.Stderr, "[runner] warning: could not record step finish: %v\n", ferr)
		}
	}()

	if err := r.ensureImage(ctx, step.Image); err != nil {
		return -1, err
	}

	id, err := r.createContainer(ctx, step, volName)
	if err != nil {
		return -1, err
	}
	// Guaranteed cleanup: no matter how we leave this function (success, error,
	// or panic), the container is stopped and removed. Uses its own context so
	// it still works after ctx has been cancelled by Ctrl-C. The workspace volume
	// survives — it belongs to the job, not the step — and is removed by Run.
	defer r.cleanup(id)

	// Register interest in the container's exit *before* starting it. Doing this
	// first avoids a race where a very short-lived container exits before we
	// begin waiting; WaitConditionNotRunning also matches already-stopped
	// containers, so no exit is missed.
	statusCh, waitErrCh := r.cli.ContainerWait(ctx, id, container.WaitConditionNotRunning)

	if err := r.cli.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return -1, fmt.Errorf("starting container: %w", err)
	}

	// Stream logs live, teeing a copy into the buffer above for persistence. This
	// blocks until the container's output stream closes (i.e. the container
	// stops), which is also our signal that the step is over.
	if err := r.streamLogs(ctx, id, &logs); err != nil && ctx.Err() == nil {
		// Only surface a streaming error if we weren't cancelled — on Ctrl-C the
		// stream is expected to break.
		fmt.Fprintf(os.Stderr, "[runner] warning: log streaming ended early: %v\n", err)
	}

	// Collect the exit status the daemon recorded for the container.
	select {
	case werr := <-waitErrCh:
		if werr != nil {
			return -1, fmt.Errorf("waiting for container: %w", werr)
		}
		return -1, fmt.Errorf("waiting for container: channel closed without status")
	case status := <-statusCh:
		if status.Error != nil {
			return -1, fmt.Errorf("container wait reported: %s", status.Error.Message)
		}
		return int(status.StatusCode), nil
	case <-ctx.Done():
		// Cancelled (Ctrl-C). cleanup() will stop+remove; report interruption.
		return -1, ctx.Err()
	}
}

// createWorkspace provisions the per-job named volume that every step mounts.
// We let Docker generate the volume name (empty Name) so concurrent or repeated
// runs never collide on a fixed name, and label it so the zombie sweep can reap
// it if this run dies before removeWorkspace gets to it.
func (r *Runner) createWorkspace(ctx context.Context) (string, error) {
	vol, err := r.cli.VolumeCreate(ctx, volume.CreateOptions{
		Labels: map[string]string{labelKey: labelValue},
	})
	if err != nil {
		return "", fmt.Errorf("creating workspace volume: %w", err)
	}
	return vol.Name, nil
}

// removeWorkspace deletes the job's workspace volume. Like cleanup() it is meant
// to be deferred and uses a fresh context, so it still runs after the run
// context has been cancelled by Ctrl-C. force=true so a volume left referenced
// by a not-yet-removed container is still torn down.
func (r *Runner) removeWorkspace(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout+5*time.Second)
	defer cancel()

	if err := r.cli.VolumeRemove(ctx, name, true); err != nil {
		fmt.Fprintf(os.Stderr, "[runner] warning: removing workspace volume %s: %v\n", name, err)
	}
}

// ensureImage makes sure the requested image is available locally, pulling it
// if it is missing. We check first so the common case (image already cached)
// stays silent and fast, and only reach out to a registry when we have to.
func (r *Runner) ensureImage(ctx context.Context, ref string) error {
	images, err := r.cli.ImageList(ctx, image.ListOptions{
		Filters: filters.NewArgs(filters.Arg("reference", ref)),
	})
	if err != nil {
		return fmt.Errorf("listing local images: %w", err)
	}
	if len(images) > 0 {
		return nil // already present
	}

	fmt.Fprintf(os.Stderr, "[runner] image %q not found locally, pulling...\n", ref)
	rc, err := r.cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return fmt.Errorf("pulling image %q: %w", ref, err)
	}
	defer rc.Close()

	// The pull progress is a JSON stream; we must drain it to completion or the
	// pull is not actually finished. We discard the body rather than rendering
	// progress bars — the goal here is correctness, not a fancy UI.
	if _, err := io.Copy(io.Discard, rc); err != nil {
		return fmt.Errorf("reading image pull progress: %w", err)
	}
	return nil
}

// createContainer translates a single Step into a Docker container definition
// and creates it (without starting it). This is the heart of the translation
// layer. The shared workspace volume is mounted at workspacePath and made the
// working directory, so commands operate on the shared tree by default.
func (r *Runner) createContainer(ctx context.Context, step Step, volName string) (string, error) {
	cfg := &container.Config{
		Image: step.Image,
		User:  step.User, // empty => image default user
		// The runner owns the step's process: the entrypoint is forced to `sh -c`
		// and the image's own ENTRYPOINT is ignored (the CI norm — an image like
		// alpine/git, whose entrypoint is `git`, would otherwise hijack the
		// command into `git sh -c ...`). Images are step *environments* here, not
		// applications.
		Entrypoint: []string{"sh", "-c"},
		Cmd:        []string{buildScript(step.Commands)},
		Env:        buildEnv(step.Env),
		WorkingDir: workspacePath,
		Labels: map[string]string{
			labelKey: labelValue,
		},
		// No TTY so the two streams stay separately multiplexed and we can route
		// them to os.Stdout/Stderr.
		Tty: false,
	}

	hostCfg := &container.HostConfig{
		// Mount the job's shared workspace volume. Every step mounts the same
		// Source, which is how state persists across steps and across images.
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: volName,
			Target: workspacePath,
		}},
	}

	resp, err := r.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, "")
	if err != nil {
		return "", fmt.Errorf("creating container: %w", err)
	}
	return resp.ID, nil
}

// buildScript translates the user's list of shell command lines into the single
// script handed to `sh -c` (see the Entrypoint note in createContainer).
//
// Design decision (stop-on-failure semantics): the commands are joined with
// newlines and prefixed with `set -e`. This means the step halts at the first
// command that fails — the standard CI expectation — rather than plowing on and
// reporting success. Requires `sh` in the image.
func buildScript(commands []string) string {
	return "set -e\n" + strings.Join(commands, "\n")
}

// buildEnv translates a step's env map into Docker's NAME=value list, sorted so
// the container definition is deterministic for a given spec. nil in, nil out —
// an image's own environment is inherited either way; these are additions.
func buildEnv(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for name, value := range env {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out
}

// streamLogs follows the container's stdout/stderr and copies them to this
// process's stdout/stderr in real time. Because the container has no TTY, the
// log stream is multiplexed; stdcopy.StdCopy demultiplexes it back into the two
// separate streams. Blocks until the stream closes (container exit) or ctx ends.
//
// capture receives a copy of both streams (interleaved in write order) so the
// step's output can be persisted; pass io.Discard to capture nothing.
func (r *Runner) streamLogs(ctx context.Context, id string, capture io.Writer) error {
	out, err := r.cli.ContainerLogs(ctx, id, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
	})
	if err != nil {
		return fmt.Errorf("attaching to container logs: %w", err)
	}
	defer out.Close()

	// Tee each demultiplexed stream to the terminal and into the capture buffer.
	_, err = stdcopy.StdCopy(
		io.MultiWriter(os.Stdout, capture),
		io.MultiWriter(os.Stderr, capture),
		out,
	)
	return err
}

// reapZombies finds and force-removes any containers and workspace volumes this
// runner created in a previous run that were never cleaned up (e.g. after a
// crash or SIGKILL). It scopes strictly to our own label so it can never touch
// unrelated resources. It runs before this run creates anything of its own, so
// nothing it removes can belong to the current job. Returns how many of each it
// removed.
func (r *Runner) reapZombies(ctx context.Context) (containers int, volumes int, err error) {
	ourLabel := filters.NewArgs(filters.Arg("label", labelKey+"="+labelValue))

	list, err := r.cli.ContainerList(ctx, container.ListOptions{
		All:     true, // include stopped containers, not just running ones
		Filters: ourLabel,
	})
	if err != nil {
		return 0, 0, fmt.Errorf("listing leftover containers: %w", err)
	}
	for _, c := range list {
		if rmErr := r.cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true}); rmErr != nil {
			fmt.Fprintf(os.Stderr, "[runner] warning: could not remove zombie container %s: %v\n", short(c.ID), rmErr)
			continue
		}
		containers++
	}

	// Reap leftover workspace volumes after their containers, so a volume is no
	// longer referenced by the time we try to remove it.
	vlist, err := r.cli.VolumeList(ctx, volume.ListOptions{Filters: ourLabel})
	if err != nil {
		return containers, 0, fmt.Errorf("listing leftover volumes: %w", err)
	}
	for _, v := range vlist.Volumes {
		if rmErr := r.cli.VolumeRemove(ctx, v.Name, true); rmErr != nil {
			fmt.Fprintf(os.Stderr, "[runner] warning: could not remove zombie volume %s: %v\n", v.Name, rmErr)
			continue
		}
		volumes++
	}
	return containers, volumes, nil
}

// cleanup stops and removes a container. It is meant to be deferred, so it runs
// even on error, panic, or cancellation.
//
// It creates a *fresh* context rather than reusing the run context: on Ctrl-C
// the run context is already cancelled, and every Docker call made with it would
// fail instantly — leaking the very container we are trying to remove. A short
// independent timeout lets teardown talk to the daemon regardless.
func (r *Runner) cleanup(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout+5*time.Second)
	defer cancel()

	// Ask politely first (SIGTERM, then SIGKILL after stopTimeout). If the
	// container has already exited this is a no-op.
	secs := int(stopTimeout.Seconds())
	if err := r.cli.ContainerStop(ctx, id, container.StopOptions{Timeout: &secs}); err != nil {
		fmt.Fprintf(os.Stderr, "[runner] warning: stopping container %s: %v\n", short(id), err)
	}

	if err := r.cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true}); err != nil {
		fmt.Fprintf(os.Stderr, "[runner] warning: removing container %s: %v\n", short(id), err)
	}
}

// stepLabel returns a display name for a step: its explicit Name if set, else a
// positional fallback so log lines are never blank.
func stepLabel(step Step, index int) string {
	if step.Name != "" {
		return step.Name
	}
	return fmt.Sprintf("step-%d", index+1)
}

// short trims a container ID to the 12-char form Docker shows in its CLI, for
// tidier log lines.
func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
