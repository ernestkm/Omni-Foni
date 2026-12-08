-- TMF638 service / TMF639 resource inventory write idempotency. Services are
-- tenant-owned, so service keys are scoped (tenant_id, idempotency_key);
-- resources have no tenant column, so resource keys are unique per table.
-- Legacy SID writes leave both columns NULL and are unaffected by the partial
-- indexes.
ALTER TABLE services ADD COLUMN idempotency_key TEXT;
ALTER TABLE services ADD COLUMN request_hash TEXT;
CREATE UNIQUE INDEX services_idempotency_key
    ON services(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;

ALTER TABLE resources ADD COLUMN idempotency_key TEXT;
ALTER TABLE resources ADD COLUMN request_hash TEXT;
CREATE UNIQUE INDEX resources_idempotency_key
    ON resources(idempotency_key) WHERE idempotency_key IS NOT NULL;
