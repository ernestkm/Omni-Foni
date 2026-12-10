-- Oldest-first batched retention deletes scan by age and order by the same
-- columns: index every prune predicate so each LIMIT batch stays cheap on a
-- large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS alerts_created_at_alert_id
    ON alerts (created_at, alert_id);
CREATE INDEX IF NOT EXISTS processed_cdrs_processed_at_call_id
    ON processed_cdrs (processed_at, call_id);
CREATE INDEX IF NOT EXISTS reservations_created_at_call_id
    ON reservations (created_at, call_id);
CREATE INDEX IF NOT EXISTS daily_usage_day_account_prefix
    ON daily_usage (day, account_id, prefix);
