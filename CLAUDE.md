# CLAUDE.md

Context file for AI assistants and future-me working on this repository.

---


## Project Goal

Build a CI/CD pipeline from scratch as a side project, for the purpose of understanding the fundamentals that govern these systems — not to ship a product. A webhook triggers a pipeline; a runner executes jobs in containers; results and logs are persisted and viewable in a UI; the whole thing is deployable to a cluster.

## Tech Stack

| Concern            | Technology                          |
|--------------------|-------------------------------------|
| Webhook server     | Go                                  |
| Pipeline runner    | Go + Docker SDK (`docker/docker`)   |
| Storage            | Postgres                            |
| Frontend           | React                               |
| Deployment         | Kubernetes                          |

## Architecture Notes

**The runner is the heart of the system** and was chosen as the starting feature deliberately — the data model, webhook payload handling, and frontend vocabulary all get clarified by first working out what it means to "run a job."

**The runner is a translation layer between two schemas.** There are two APIs in play:
1. The *job spec* — the schema I author and expose to users (my contract with them).
2. The *Docker Engine API* — the schema Docker exposes to me (`ContainerCreate`, etc.).

The runner's core job is translating (1) into (2). Getting this boundary clean is what will later let me swap the Docker backend for Kubernetes pods by replacing only the translator, leaving the job spec and everything upstream untouched.

**Schema authorship vs. consumption** — two opposite roles in this project:
- Upstream of the *runner*, I am the schema **author** (I define the job spec).
- Upstream of the *webhook server*, I am the schema **consumer** (GitHub/GitLab define the payload).

**Command translation** — user `Commands` (a list of shell command lines) are wrapped into Docker's `Cmd` as `["sh", "-c", "<joined script>"]`. The join strategy (`&&` vs `;` vs `set -e; …`) is a deliberate behavioral decision about stop-on-failure. Requires `sh` to exist in the image (documented constraint).

## Current State

- CLI runner works: reads a JSON job spec, runs its steps sequentially in containers via the Docker SDK, streams stdout/stderr to the terminal, prints a PASS/FAIL line, and exits with the failing step's exit code.
- Signal handling (`signal.NotifyContext`), guaranteed teardown on a fresh context, and a label-scoped zombie sweep (now covering **volumes** as well as containers) are in place.
- **Multi-step jobs (step 3) done:** a job is a list of steps, each its own image/user/commands. All steps of a job mount one Docker named volume at `/workspace` (also the working dir), so state persists across steps and across images. Stop-on-failure now applies both within a step (`set -e`) and across steps (a failed step aborts the job). Workspace volume is created per job and removed on the way out.
- Verified against a battery of fixtures: happy path, multi-command ordering, failing command, high-volume output (streaming confirmed), image-not-present (pull path), long-running + Ctrl-C, and non-default user. Schema parsing (v2 + v1 backward-compat + strictness) covered by `runner/spec_test.go`.

### Current Job Spec (v2)

A job is `{ name?, steps: [ { name?, image, user?, commands } ] }`. JSON keys are lowercase throughout (`image`/`user`/`commands`); the earlier `img`/`usr` tag-casing inconsistency was normalised before it calcified. The flat v1 form (`{ image, user, commands }`) is still accepted via a custom `UnmarshalJSON` and treated as a single-step job.

## Next Steps

Roughly in order:

1. **Runner-level status reporting** — a failed job (non-zero exit) currently produces no terminal signal. Read the exit code from `ContainerWait` and print a clear pass/fail status line. This is the seed of every CI tool's UI.
2. **Signal handling & cleanup** — Ctrl-C currently leaks the container (the daemon owns its lifecycle, not my process). Wire up `signal.NotifyContext`, thread the cancellable `context.Context` through all SDK calls, and ensure `ContainerStop` + `ContainerRemove` run on cancellation (with a fresh context for the deferred cleanup).
3. ~~**Multi-step jobs sharing a workspace volume** between steps.~~ ✅ done — see Current State.
4. **Persistence layer (Postgres)** — now that the job/step/run vocabulary is concrete.
5. **Webhook server** — receive GitHub/GitLab events, verify HMAC signature (`X-Hub-Signature-256`), enqueue runs. Mind at-least-once delivery → idempotency keys.
6. **Frontend (React)** — view runs, stream logs.
7. **Kubernetes deployment**, then eventually run jobs *as* pods instead of via the Docker SDK (swap the translation layer only).

## Known Limitations / Deferred Decisions

- **Jobs run as the image's default user (usually root).** Known security tradeoff, matches most CI tools. Future work: user namespaces (`userns-remap`) and/or rootless Docker. Deliberately *documented, not fixed* — solving it before a working pipeline exists would sink the project.
- Empty `usr` string behavior needs verifying (default user vs. root, version-dependent).
- Requires `sh` in the image (rules out `scratch`, distroless).

## Reference Shelf

- **Containers From Scratch** — Liz Rice (GOTO 2016). ✅ watched. Kernel-level mental model.
- **Docker Engine API reference** — `ContainerCreate` request body schema.
- **`docker/docker/client` godoc** — `ContainerCreate/Start/Attach/Wait/Logs`, `ImagePull`.
- **`docker/docker/api/types/container` godoc** — `Config`, `HostConfig`.
- **Drone `runner-go`** (GitHub) — study the `pipeline/`, `engine/`, `livelog/` packages. Read as architecture, not to copy.
- **Woodpecker CI architecture intro** — clean server/agent split.
- **The Go Programming Language** (Donovan & Kernighan) — ch. 4 (composite types), ch. 6 (methods). For value/pointer semantics.
- **100 Go Mistakes** (Harsanyi) — pointer/value chapters.
- **Container Security** (Rice) + **OWASP Docker Security Cheat Sheet** — for the root/least-privilege work later.




## Needs to be completed: ##

Runner needs more robustness. Zombie checks, SIGINT checks and stops, and more autonomy.

