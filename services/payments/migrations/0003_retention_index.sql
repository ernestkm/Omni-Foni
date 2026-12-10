-- Oldest-first batched payment pruning scans by age and orders by
-- (created_at, payment_id): index both so each LIMIT batch stays cheap on a
-- large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS payments_created_at_payment_id ON payments (created_at, payment_id);
