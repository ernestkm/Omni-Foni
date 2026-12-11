-- Commission payouts: one frozen accrual per earning tenant and billing
-- period, settled or voided by an admin. A voided payout no longer blocks a
-- later accrual for the same period.
CREATE TABLE commission_payouts (
    payout_id    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID NOT NULL REFERENCES tenants(tenant_id),
    period       TEXT NOT NULL CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    amount_minor BIGINT NOT NULL CHECK (amount_minor >= 0),
    state        TEXT NOT NULL DEFAULT 'accrued' CHECK (state IN ('accrued', 'paid', 'void')),
    reference    TEXT NOT NULL DEFAULT '',
    created_by   TEXT NOT NULL DEFAULT '',
    paid_by      TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    paid_at      TIMESTAMPTZ
);
CREATE UNIQUE INDEX commission_payouts_active_period
    ON commission_payouts(tenant_id, period) WHERE state <> 'void';
CREATE INDEX commission_payouts_tenant_idx ON commission_payouts(tenant_id, period);
