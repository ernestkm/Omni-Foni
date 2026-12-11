-- Per-notification sender identity resolved from the tenant's MVNX sender
-- profile at ingest time. Empty means the service default.
ALTER TABLE outbox ADD COLUMN from_address TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN reply_to TEXT NOT NULL DEFAULT '';
