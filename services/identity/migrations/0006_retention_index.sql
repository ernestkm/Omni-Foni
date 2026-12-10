-- Oldest-first batched session pruning scans by expiry and orders by
-- (expires_at, token): index both so each LIMIT batch stays cheap on a large
-- backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS sessions_expires_at_token ON sessions (expires_at, token);
