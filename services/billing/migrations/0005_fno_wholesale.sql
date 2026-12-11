-- FNO wholesale invoice summaries, the fixed-access counterpart of the host
-- MNO invoice table. Reconciliation compares them with the settlement totals
-- per FNO code.
CREATE TABLE fno_wholesale_invoices (
    invoice_id  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    fno_code    TEXT NOT NULL,
    period      TEXT NOT NULL,
    amount_minor BIGINT NOT NULL CHECK (amount_minor >= 0),
    source      TEXT NOT NULL DEFAULT 'manual',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (fno_code, period)
);
CREATE INDEX fno_wholesale_invoices_period_idx ON fno_wholesale_invoices(period, fno_code);
