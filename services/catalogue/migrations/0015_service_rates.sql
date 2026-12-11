-- Multi-service rating dimensions. The legacy `rates` table stays the
-- voice/second default so every existing consumer keeps its exact behaviour;
-- service_rates adds service type, unit of measure, network zone and
-- time-of-day windows plus a separate wholesale price.
CREATE TABLE service_rates (
    rate_id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    prefix                 TEXT NOT NULL,
    service_type           TEXT NOT NULL CHECK (service_type IN ('voice', 'sms', 'data', 'vas')),
    unit                   TEXT NOT NULL CHECK (unit IN ('second', 'message', 'kilobyte', 'event')),
    network_zone           TEXT NOT NULL DEFAULT 'any'
                           CHECK (network_zone IN ('any', 'on_net', 'off_net', 'national', 'international', 'roaming')),
    tod_window             TEXT NOT NULL DEFAULT 'any' CHECK (tod_window IN ('any', 'peak', 'off_peak')),
    rate_minor             NUMERIC(14,6) NOT NULL CHECK (rate_minor >= 0),
    wholesale_rate_minor   NUMERIC(14,6) CHECK (wholesale_rate_minor IS NULL OR wholesale_rate_minor >= 0),
    effective_from         TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to           TIMESTAMPTZ,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from),
    UNIQUE (prefix, service_type, network_zone, tod_window, effective_from)
);
CREATE INDEX service_rates_lookup_idx ON service_rates(prefix text_pattern_ops, service_type);

ALTER TABLE product_offerings ADD COLUMN service_type TEXT NOT NULL DEFAULT 'voice'
    CHECK (service_type IN ('voice', 'sms', 'data', 'vas'));
ALTER TABLE product_offerings ADD COLUMN unit TEXT NOT NULL DEFAULT 'second'
    CHECK (unit IN ('second', 'message', 'kilobyte', 'event'));
