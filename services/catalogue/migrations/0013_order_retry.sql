-- Bounded automatic retries: every provisioning attempt counts on the
-- customer order, so the worker can stop at a configured cap instead of
-- retrying a deterministic failure forever. Service orders keep their own
-- per-service attempt counter.
ALTER TABLE customer_orders
    ADD COLUMN IF NOT EXISTS attempt_count INTEGER NOT NULL DEFAULT 0;

-- The worker looks for acknowledged work and for failed orders that are due
-- another attempt; these partial indexes keep both scans cheap.
CREATE INDEX IF NOT EXISTS customer_orders_acknowledged_idx
    ON customer_orders (updated_at, customer_order_id) WHERE state = 'acknowledged';
CREATE INDEX IF NOT EXISTS customer_orders_failed_retry_idx
    ON customer_orders (updated_at, customer_order_id) WHERE state = 'failed';
