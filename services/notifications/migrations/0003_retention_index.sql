-- Oldest-first batched outbox pruning scans by age and orders by
-- (created_at, notification_id): index both so each LIMIT batch stays cheap on
-- a large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS outbox_created_at_notification_id
    ON outbox (created_at, notification_id);
