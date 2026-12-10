-- Oldest-first batched CDR pruning scans by age and orders by (created_at,
-- call_id): index both so each LIMIT batch stays cheap on a large backlog.
CREATE INDEX cdrs_created_at_call_id ON cdrs (created_at, call_id);
