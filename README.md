# CI/CD Pipeline (from scratch)

A CI/CD pipeline built from scratch as a learning project — Go, Docker, Postgres,
React, and Kubernetes. The goal is to understand the fundamentals that govern
these systems, not to ship a product: a webhook triggers a pipeline, a **runner**
executes jobs in containers, results and logs are surfaced, and the whole thing
is deployable to a cluster.

> The **runner is the heart of the system** and was built first on purpose —
> working out what it means to "run a job" clarifies the data model, the webhook
> payload handling, and the frontend vocabulary that follow.

---

## Repository layout

```
engine/              The job runner engine (the core deliverable; importable)
  spec.go            The job spec schema (our user-facing contract) + parser
  runner.go          The Docker translation layer (spec -> Docker Engine API)
  record.go          The Recorder interface + no-op (persistence boundary)
runner/              CLI over the engine (run a spec from a file)
  main.go            Entry point + Ctrl-C / signal handling + store wiring
  examples/          Sample job specs you can run
    hello.json       Happy path (single step, v1 flat form)
    failing.json     Demonstrates stop-on-failure + non-zero exit code
    workspace.json   Multi-step job sharing a workspace across two images
worker/              Executes queued runs (the webhook server's other half)
  main.go            Config, store/engine wiring, the claim loop
  worker.go          Claim -> resolve spec -> execute -> record (orchestration)
  checkout.go        The implicit checkout step (repo tree -> /workspace)
  resolver.go        Fetches the pipeline spec from the repo at the commit
APIServer/           Read API: recorded runs/steps/logs as JSON (for the UI)
  main.go            Config, store wiring, static file serving, shutdown
  api.go             GET /api/runs and GET /api/runs/{id} handlers
web/                 React frontend (Vite): run list + run detail with logs
deploy/              Kubernetes deployment: multi-target Dockerfile + manifests
store/               Persistence layer (Postgres)
  store.go           Connection pool, schema apply, run/step recording, claiming
  schema.sql         Run/step tables (embedded and applied on connect)
WebhookServer/       HTTP webhook receiver (GitHub push -> queued run)
  main.go            Config, store wiring, graceful shutdown
  webhook.go         The /webhook handler + payload parsing
  signature.go       HMAC-SHA256 signature verification
docker-compose.yml   Local Postgres for development
CLAUDE.md            Design notes / project journal
go.mod
```

---

## The runner

### What it does

Given a JSON **job spec** (one or more **steps**), the runner:

1. Reaps any leftover ("zombie") containers and workspace volumes from a previous
   crashed run.
2. Creates one shared **workspace volume** for the job.
3. For each step in order: ensures the step's image is present (pulling if not),
   creates a container that mounts the workspace at `/workspace` (also its working
   directory) and runs the step's commands under `sh -c`, and streams the
   container's stdout/stderr to your terminal in real time.
4. Waits for each container to exit. A step exiting non-zero **aborts the job**
   (remaining steps are skipped); the failing exit code becomes the runner's.
5. Prints a clear **PASS/FAIL** line and exits with that code.
6. **Always** removes each step's container and the workspace volume on the way
   out — success, failure, error, or Ctrl-C.

### Architecture: a translation layer

The runner sits between two schemas:

- **The job spec** — the schema *we* author and expose to users (our contract).
- **The Docker Engine API** — the schema *Docker* exposes to us.

The runner's entire job is translating the first into the second. Keeping that
boundary clean (`spec.go` knows nothing about Docker; `runner.go` does all the
translating) is what will later let us swap the Docker backend for Kubernetes
pods by rewriting only `runner.go`.

Four concrete translation decisions worth knowing:

- **Commands → `sh -c` script.** A step's list of shell command lines is joined
  and run as a single script prefixed with `set -e`, so the step **stops at the
  first failing command** (the standard CI expectation). This requires `sh` in
  the image — so `scratch`/distroless images won't work (documented constraint).
- **The runner owns the step's process.** The container's *entrypoint* is forced
  to `sh -c` and the image's own `ENTRYPOINT` is ignored — images are step
  *environments*, not applications. (Without this, an image like `alpine/git`,
  whose entrypoint is `git`, would hijack the commands into `git sh -c …`.)
- **Steps → containers + a shared volume.** Each step runs in its own container,
  but all of a job's steps mount the same Docker **named volume** at `/workspace`
  (their working directory). That is how a build step's output survives into a
  later test step — even when the two steps use different images. The volume is
  created per job and removed on the way out.
- **Exit code passthrough.** The runner exits with the failing step's exit code
  (or `0`), so it composes with shells and other CI tooling (`0` == pass).

### Robustness (why the runner is "autonomous")

The Docker **daemon**, not the runner process, owns a container's lifecycle. That
creates two hazards this runner handles explicitly:

- **Ctrl-C / SIGTERM** are caught (`signal.NotifyContext`) and turned into context
  cancellation instead of an abrupt process kill. The runner then stops and
  removes the container itself rather than orphaning it. A *second* Ctrl-C still
  force-quits, so you're never stuck.
- **Guaranteed teardown** runs via `defer` on a **fresh context** — because the
  run context is already cancelled after Ctrl-C, reusing it would make every
  cleanup call fail and leak the container.
- **Zombie sweep.** Every container *and workspace volume* we create is tagged
  with the label `io.cicd.runner=true`. On startup the runner finds and removes
  any leftovers from a previous run that was hard-killed before cleanup could
  run. The label scope means it can never touch resources belonging to other
  tools.

### Job spec schema (v2)

A job is a list of **steps**, each its own image and commands, all sharing one
workspace:

```json
{
  "name": "build-and-test",
  "steps": [
    { "name": "build", "image": "alpine:3.20", "commands": ["echo hi > out.txt"] },
    { "name": "test",  "image": "busybox:1.36", "commands": ["cat out.txt"] }
  ]
}
```

| Field           | Meaning                                                       |
|-----------------|---------------------------------------------------------------|
| `name`          | Optional label for the job / step (used in logs).             |
| `steps`         | Ordered list of steps to run (required, at least one).        |
| `steps[].image` | Container image reference for the step (required).            |
| `steps[].user`  | Override the image's default user (`name`/`uid[:gid]`). Empty = image default (usually root). |
| `steps[].env`   | Optional `{ "NAME": "value" }` map of environment variables set inside the step's container. |
| `steps[].commands` | Ordered shell command lines to run in the step (required, at least one). |

Unknown fields are rejected (strict parsing) so a typo fails loudly instead of
being silently ignored.

> **Backward compatibility:** the old flat single-step form is still accepted and
> treated as a one-step job, so v1 specs keep working:
> ```json
> { "image": "alpine:3.20", "user": "", "commands": ["echo hello", "uname -a"] }
> ```

> **Security note (deferred, not fixed):** jobs run as the image's default user,
> usually root — matching most CI tools. User namespaces / rootless Docker are
> future work; see `CLAUDE.md`.

---

## Persistence (Postgres)

Runs, their steps, and captured step logs can be recorded to Postgres so a run
can be inspected after it finishes (and, later, streamed to a UI).

Persistence is **opt-in**: set `DATABASE_URL` and the runner records the run;
leave it unset and the runner behaves exactly as before, no database required.
This keeps the CLI usable standalone while the webhook server and frontend that
read these records are still being built.

The `store` package owns the boundary. It speaks only in primitives (ids, names,
status strings, log text), so it never imports the runner and the runner never
imports a database driver — the same clean separation that keeps the job spec
free of Docker. The schema (`store/schema.sql`) is embedded in the binary and
applied on connect (`CREATE TABLE IF NOT EXISTS`), so there is no separate
migration step yet.

**Data model:**

| Table   | One row per…      | Key columns                                                        |
|---------|-------------------|-------------------------------------------------------------------|
| `runs`  | job execution     | `status`, `exit_code`, `spec` (JSONB), `created/started/finished` |
| `steps` | step within a run | `run_id`, `idx`, `image`, `status`, `exit_code`, `logs`           |

**Status lifecycle** — runs: `queued → running → passed | failed | cancelled |
errored`; steps additionally use `skipped` (an earlier step failed). `queued`
is reserved for the webhook server; the CLI starts a run `running` immediately.
`exit_code` is stored only for `passed`/`failed`, where it is meaningful, and is
`NULL` otherwise.

```sh
# Start Postgres (see docker-compose.yml), then point the runner at it:
docker compose up -d
export DATABASE_URL='postgres://cicd:cicd@localhost:5432/cicd?sslmode=disable'

./runner runner/examples/workspace.json      # this run is now recorded

# Inspect what was persisted:
psql "$DATABASE_URL" -c 'SELECT id, job_name, status, exit_code FROM runs;'
psql "$DATABASE_URL" -c 'SELECT run_id, idx, name, status, exit_code FROM steps ORDER BY run_id, idx;'
```

If recording a run/step fails mid-run, the runner logs a warning and keeps
executing — persistence never breaks a build.

---

## Prerequisites

- **Go** 1.26+ (`go version`).
- A reachable **Docker daemon** to actually run jobs (the runner talks to it via
  the standard `DOCKER_HOST` environment; a local Docker Desktop / engine is
  fine). The runner builds without Docker, but running a job needs a daemon.
- **Postgres** *(optional)* — only to persist runs. Set `DATABASE_URL` to enable
  it; see [Persistence](#persistence-postgres). `docker compose up -d` brings up
  a local instance.

---

## Build

```sh
go build ./...                 # build everything
go build -o runner ./runner    # the CLI runner
go build -o whserver ./WebhookServer
go build -o worker ./worker
```

## Run

```sh
# Run a job spec:
./runner runner/examples/hello.json

# Demonstrate stop-on-failure + exit-code passthrough:
./runner runner/examples/failing.json ; echo "runner exit code: $?"

# Multi-step job: a build step writes a file, a later step (different image)
# reads it back from the shared workspace:
./runner runner/examples/workspace.json
```

Expected: `hello.json` prints its output and ends with
`[runner] PASS: job completed successfully (exit 0)`. `failing.json` runs the
first command, stops at `exit 7` (the third command never runs), and the runner
exits `7`. `workspace.json`'s `test` step prints the line the `build` step wrote,
proving the workspace persists across steps and across images.

### Webhook server

Receives GitHub **push** events, verifies their HMAC signature, and enqueues a
`queued` run in Postgres for a worker to pick up later.

```sh
go build -o whserver ./WebhookServer

export DATABASE_URL='postgres://cicd:cicd@localhost:5432/cicd?sslmode=disable'
export WEBHOOK_SECRET='choose-a-long-random-string'   # must match the GitHub webhook secret
./whserver                                            # listens on :8080, POST /webhook
```

Configuration (all via environment): `DATABASE_URL` and `WEBHOOK_SECRET` are
**required** (fail-closed — no unauthenticated webhooks, nowhere to enqueue
without a DB); `LISTEN_ADDR` defaults to `:8080`.

**What it does with a request:**

1. **Verify the signature.** GitHub signs each delivery with
   `HMAC-SHA256(secret, body)` in the `X-Hub-Signature-256` header; the server
   recomputes it over the raw body and compares in constant time. A bad or
   missing signature is `401` — this is what stops anyone who knows the URL from
   triggering runs.
2. **Route by event type** (`X-GitHub-Event`): `ping` (sent when the webhook is
   created) is acknowledged, other events are ignored, only `push` enqueues.
3. **Enqueue idempotently.** Webhook delivery is *at-least-once*, so the same
   push can arrive twice. The delivery's unique id (`X-GitHub-Delivery`) is
   stored with a unique index; a repeat delivery is recognised and returns the
   existing run instead of creating a duplicate (`200` vs `202`).

A queued run records its **source** (repo, ref, commit SHA) but no job spec — a
push carries a commit, not a pipeline definition. Resolving the spec at that
commit and actually running it is the **worker** (below).

**Test it locally** without GitHub, by signing a request the same way GitHub
would:

```sh
BODY='{"ref":"refs/heads/main","after":"abc123","repository":{"full_name":"acme/app"}}'
SIG="sha256=$(printf '%s' "$BODY" | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" | sed 's/^.* //')"

curl -sS -X POST http://localhost:8080/webhook \
  -H "X-GitHub-Event: push" \
  -H "X-GitHub-Delivery: $(uuidgen)" \
  -H "X-Hub-Signature-256: $SIG" \
  -H "Content-Type: application/json" \
  -d "$BODY"

psql "$DATABASE_URL" -c \
  'SELECT id, status, source, repo, ref, commit_sha FROM runs WHERE source = $$github$$;'
```

### Worker

The other half of the webhook server: it turns `queued` runs into executed ones.
The webhook knows only *where* a run came from (repo + commit); the worker fills
in the rest.

```sh
go build -o worker ./worker

export DATABASE_URL='postgres://cicd:cicd@localhost:5432/cicd?sslmode=disable'
export GITHUB_TOKEN='ghp_...'     # optional — only needed for private repos
./worker                          # polls for queued runs and executes them
```

Configuration (all via environment): `DATABASE_URL` is **required**;
`GITHUB_TOKEN` is optional (needed only for private repos — it authenticates both
the spec fetch and the checkout step's `git fetch`); `POLL_INTERVAL` defaults to
`2s` (how long to wait after finding an empty queue).

**What it does, per run:**

1. **Claim** one queued run atomically with `SELECT … FOR UPDATE SKIP LOCKED`,
   flipping it to `running` in the same statement. This is what lets several
   workers run at once against one database: each claims a distinct run, with no
   external queue and no double-execution — scaling out is just running more
   copies.
2. **Resolve the spec.** It fetches `.cicd.json` from the repo *at the claimed
   commit* (via GitHub's contents API, pinned to the SHA so the spec matches the
   code that triggered the run) and attaches it to the run — filling the `spec`
   the webhook left `NULL`.
3. **Check out the source.** An implicit `checkout` step is prepended to the
   job (`alpine/git`, pinned tag): it `git fetch`es the exact commit SHA at
   depth 1 into the shared `/workspace`, so the job's own steps operate on the
   real source tree — not an empty volume. The token (if any) travels as a
   container env variable referenced from the command as `$CICD_CHECKOUT_TOKEN`,
   so it never appears in logs or the persisted spec; fetching by URL (rather
   than configuring a remote) keeps it out of `.git/config` too. The persisted
   spec stays exactly what the user authored — the recorded *steps* lead with
   the synthetic step 0, the way real CI systems surface checkout.
4. **Execute** the expanded spec through the same engine the CLI uses, recording
   steps and the terminal status against the claimed run.

A run that can't be resolved (no `.cicd.json`, bad JSON, unreachable repo) is
marked `errored` rather than left stuck in `running`; one bad run never stops the
worker.

> **Deferred:** GitLab, whose webhook + fetch schemes differ from GitHub's.

### Read API + frontend

The API server is the pipeline's read side: it serves recorded runs, steps, and
logs out of Postgres as JSON, and the React frontend renders them.

```sh
go build -o apiserver ./APIServer
export DATABASE_URL='postgres://cicd:cicd@localhost:5432/cicd?sslmode=disable'
./apiserver                      # GET /api/runs, GET /api/runs/{id} on :8081
```

Two endpoints, both read-only: `GET /api/runs` (newest first, `?limit=` capped
at 200) and `GET /api/runs/{id}` (the run, its stored spec, and its steps with
logs — including the implicit checkout step). Databases errors stay in the
operator's logs; the browser gets a generic 500.

The frontend (`web/`) is a Vite + React app: a run list and a run detail page
with per-step status, durations, and logs. It **polls every 2s** — runs and
logs land in Postgres as jobs execute, so polling approximates live updates;
replacing it with real streaming (SSE/WebSocket) is deferred until the engine
itself streams logs.

```sh
cd web
npm install
npm run dev        # Vite dev server on :5173, proxying /api -> :8081
```

For production there is no second server: `npm run build`, then point the API
server at the result and it serves both from one origin (so no CORS involved):

```sh
STATIC_DIR=web/dist ./apiserver
```

### Deploying to Kubernetes

`deploy/` holds a multi-target `Dockerfile` (whserver / worker / apiserver —
the apiserver image bakes the built frontend in) and `kubectl apply -k`-able
manifests: Postgres as a StatefulSet, one Deployment per service, secrets from
a gitignored copy of `secrets.example.yaml`. The worker pod carries a
`docker:dind` sidecar as its private Docker daemon (privileged — a documented
tradeoff that the future "run jobs as pods" backend swap eliminates). Workers
scale with `kubectl scale` thanks to `FOR UPDATE SKIP LOCKED` claiming. See
[`deploy/README.md`](deploy/README.md) for the walkthrough.

---

## Development notes

```sh
go vet ./...        # static checks
go build ./...      # must stay green
```

Dependencies of note: the [Docker Engine SDK for Go](https://pkg.go.dev/github.com/docker/docker/client)
(`ContainerCreate/Start/Wait/Logs/Remove`, `ImagePull`, `VolumeCreate/List/Remove`)
and `pkg/stdcopy` for demultiplexing the container's combined stdout/stderr stream.

## Roadmap

See `CLAUDE.md` for the full journal. Next up, roughly in order:

1. ~~Multi-step jobs sharing a workspace volume between steps.~~ ✅ done.
2. ~~Persistence layer (Postgres) — job / step / run records.~~ ✅ done.
3. ~~Webhook server: HMAC verification + idempotent run enqueueing.~~ ✅ done.
4. ~~Worker: claim `queued` runs, resolve the job spec from the repo at the pushed
   commit, execute via the engine, record results.~~ ✅ done.
5. ~~Check the repository source out into the workspace at the pushed commit, so
   steps operate on real code.~~ ✅ done (implicit checkout step).
6. ~~Read API + frontend (React) — view runs and their step logs.~~ ✅ done.
7. ~~Kubernetes deployment (images + manifests, worker with dind sidecar).~~ ✅ done.
8. Run jobs *as* Kubernetes pods instead of Docker containers — swap the
   engine's translation layer, delete the dind sidecar, keep the job spec.
