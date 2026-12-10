-- Oldest-first batched retention deletes scan by age and order by the same
-- columns: index every prune predicate so each LIMIT batch stays cheap on a
-- large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS auth_failures_failed_at_source_ip
    ON auth_failures (failed_at, source_ip);
CREATE INDEX IF NOT EXISTS active_calls_started_at_call_id
    ON active_calls (started_at, call_id);
