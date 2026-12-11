-- MVNA wholesale pools: tenants are classified mvna/mvne/mvno, a commitment is
-- the pooled MNO capacity bought for a period, and allocations split it across
-- MVNO tenants with their tier and wholesale unit rate.
ALTER TABLE tenants ADD COLUMN tenant_class TEXT NOT NULL DEFAULT 'mvno'
    CHECK (tenant_class IN ('mvna', 'mvne', 'mvno'));

CREATE TABLE wholesale_commitments (
    commitment_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     UUID NOT NULL REFERENCES tenants(tenant_id) ON DELETE CASCADE,
    mno_code      TEXT NOT NULL,
    period        TEXT NOT NULL CHECK (period ~ '^[0-9]{4}-[0-9]{2}$'),
    committed_minor BIGINT NOT NULL CHECK (committed_minor >= 0),
    currency      TEXT NOT NULL DEFAULT 'ZAR',
    created_by    UUID REFERENCES users(user_id) ON DELETE SET NULL,
    idempotency_key TEXT,
    request_hash  TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, mno_code, period)
);
CREATE INDEX wholesale_commitments_period_idx ON wholesale_commitments(period);
CREATE UNIQUE INDEX wholesale_commitments_idempotency_idx
    ON wholesale_commitments(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;

CREATE TABLE wholesale_allocations (
    allocation_id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    commitment_id          UUID NOT NULL REFERENCES wholesale_commitments(commitment_id) ON DELETE CASCADE,
    mvno_tenant_id         UUID NOT NULL REFERENCES tenants(tenant_id) ON DELETE CASCADE,
    allocated_minor        BIGINT NOT NULL CHECK (allocated_minor >= 0),
    tier                   TEXT NOT NULL DEFAULT 'standard',
    wholesale_rate_per_unit NUMERIC(14,6) NOT NULL CHECK (wholesale_rate_per_unit >= 0),
    idempotency_key        TEXT,
    request_hash           TEXT,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (commitment_id, mvno_tenant_id)
);
CREATE INDEX wholesale_allocations_mvno_idx ON wholesale_allocations(mvno_tenant_id);
CREATE UNIQUE INDEX wholesale_allocations_idempotency_idx
    ON wholesale_allocations(commitment_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
