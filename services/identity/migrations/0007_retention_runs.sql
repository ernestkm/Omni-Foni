-- Ledger for identity account-closure runs: one row per run, including dry
-- runs, held runs and failures. Counts are JSONB keyed by step; row values are
-- never stored.
CREATE TABLE retention_runs (
    run_id      bigserial PRIMARY KEY,
    class_id    text NOT NULL,
    actor       text NOT NULL,
    dry_run     boolean NOT NULL,
    held        boolean NOT NULL,
    deleted     jsonb NOT NULL,
    started_at  timestamptz NOT NULL,
    finished_at timestamptz NOT NULL,
    error       text
);
