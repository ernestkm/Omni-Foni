-- TMF party/customer write idempotency. Legacy parties have no key and are
-- unaffected; TMF clients scope keys by tenant.
ALTER TABLE parties ADD COLUMN idempotency_key TEXT;
ALTER TABLE parties ADD COLUMN request_hash TEXT;
ALTER TABLE parties ADD COLUMN effective_from TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE parties ADD COLUMN effective_to TIMESTAMPTZ;
ALTER TABLE parties ADD CONSTRAINT parties_effective_window_check
    CHECK (effective_to IS NULL OR effective_to > effective_from);
CREATE UNIQUE INDEX parties_tenant_idempotency_key
    ON parties(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
