-- Runtime payment-gateway switches. Credentials stay in the environment (the
-- admin facade reports only whether they are present); this table records
-- whether a gateway accepts events at all.
CREATE TABLE payment_gateway_settings (
    gateway    TEXT PRIMARY KEY CHECK (gateway IN ('stripe', 'payfast', 'paystack', 'paypal')),
    enabled    BOOLEAN NOT NULL DEFAULT true,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO payment_gateway_settings (gateway)
VALUES ('stripe'), ('payfast'), ('paystack'), ('paypal')
ON CONFLICT (gateway) DO NOTHING;
