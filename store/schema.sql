-- Persistence schema for the CI/CD pipeline.
--
-- Applied idempotently on every Store.Open (all statements are IF NOT EXISTS),
-- so there is no separate migration step yet — fine while the schema is small
-- and additive. A real migration tool can replace this once columns start
-- changing shape rather than only being added.
--
-- The vocabulary here (run / step) is deliberately the same as the runner's
-- job spec: a "run" is one execution of a job, a "step" is one execution of a
-- step within it. Status strings are written by the Go layer; see store.go for
-- the authoritative list.

CREATE TABLE IF NOT EXISTS runs (
    id          BIGSERIAL   PRIMARY KEY,
    job_name    TEXT        NOT NULL DEFAULT '',
    -- Lifecycle: queued -> running -> passed | failed | cancelled | errored.
    status      TEXT        NOT NULL,
    -- The failing step's exit code (0 on success). NULL until the run finishes,
    -- and left NULL for cancelled/errored runs where no exit code is meaningful.
    exit_code   INTEGER,
    -- The submitted job spec, stored verbatim so a run is reproducible and the
    -- UI can show what actually ran even if the source spec later changes.
    spec        JSONB       NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at  TIMESTAMPTZ,
    finished_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS steps (
    id          BIGSERIAL   PRIMARY KEY,
    -- ON DELETE CASCADE: deleting a run discards its steps too, so there are no
    -- orphaned step rows to clean up separately.
    run_id      BIGINT      NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    -- 0-based position of the step within the job, so the UI can render steps
    -- in job order regardless of insertion timing.
    idx         INTEGER     NOT NULL,
    name        TEXT        NOT NULL DEFAULT '',
    image       TEXT        NOT NULL,
    -- Lifecycle: running -> passed | failed | skipped | cancelled | errored.
    -- "skipped" marks steps that never ran because an earlier step failed.
    status      TEXT        NOT NULL,
    exit_code   INTEGER,
    -- Combined stdout+stderr captured during the step. Kept inline for now
    -- (simplest thing that lets the UI show logs); can move to its own table or
    -- object storage if step output grows large.
    logs        TEXT        NOT NULL DEFAULT '',
    started_at  TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    -- One row per (run, position). Also lets a retry upsert a step by position.
    UNIQUE (run_id, idx)
);

-- Steps are almost always queried by their run, so index that foreign key.
CREATE INDEX IF NOT EXISTS steps_run_id_idx ON steps (run_id);
