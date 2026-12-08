-- TMF621 records the caller's idempotency key alongside the existing
-- alarm-group natural deduplication. Legacy rows keep a null key.
ALTER TABLE trouble_tickets ADD COLUMN idempotency_key TEXT;
