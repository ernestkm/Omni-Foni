-- MVNA-to-MVNO wholesale settlement statements (derived from retail invoice
-- lines at the wholesale rate) and the host MNO's own invoice summaries for
-- carrier reconciliation.
CREATE TABLE wholesale_settlements (
    settlement_id  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    mvna_tenant_id UUID NOT NULL,
    mvno_tenant_id UUID NOT NULL,
    mno_code       TEXT NOT NULL DEFAULT '',
    period         TEXT NOT NULL,
    total_units    BIGINT NOT NULL DEFAULT 0,
    wholesale_rate NUMERIC(14,6) NOT NULL DEFAULT 0,
    amount_minor   BIGINT NOT NULL DEFAULT 0,
    state          TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'finalized')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (mvna_tenant_id, mvno_tenant_id, mno_code, period)
);
CREATE INDEX wholesale_settlements_period_idx ON wholesale_settlements(period, mno_code);

CREATE TABLE wholesale_settlement_lines (
    line_id       BIGSERIAL PRIMARY KEY,
    settlement_id UUID NOT NULL REFERENCES wholesale_settlements(settlement_id) ON DELETE CASCADE,
    call_id       TEXT NOT NULL,
    account_id    TEXT NOT NULL,
    units         BIGINT NOT NULL,
    amount_minor  BIGINT NOT NULL,
    UNIQUE (settlement_id, call_id)
);

CREATE TABLE mno_wholesale_invoices (
    invoice_id   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    mno_code     TEXT NOT NULL,
    period       TEXT NOT NULL,
    amount_minor BIGINT NOT NULL CHECK (amount_minor >= 0),
    source       TEXT NOT NULL DEFAULT 'manual',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (mno_code, period)
);
