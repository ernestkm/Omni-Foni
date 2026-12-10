-- Oldest-first batched artifact pruning scans by age and orders by
-- (created_at, artifact_id): index both so each LIMIT batch stays cheap on a
-- large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS report_artifacts_created_at_artifact_id
    ON report_artifacts (created_at, artifact_id);
