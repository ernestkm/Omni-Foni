-- Mobile xDR idempotency: the carrier's own event id is unique across the
-- ledger, so a re-delivered or re-keyed record is never counted twice.
ALTER TABLE cdrs ADD COLUMN carrier_event_id TEXT;
CREATE UNIQUE INDEX cdrs_carrier_event_id_idx ON cdrs(carrier_event_id) WHERE carrier_event_id IS NOT NULL;
