-- FTTx recurring and one-off tariff components. A rate card is per access
-- type and speed profile with both the wholesale (FNO) and retail price; the
-- data cap and FUP throttle drive the charging quota and shaping indicators.
CREATE TABLE fttx_rate_cards (
    rate_id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    fttx_type             TEXT NOT NULL
                          CHECK (fttx_type IN ('ftth', 'fttp', 'fttb', 'fttc', 'fttn', 'ftta')),
    speed_profile         TEXT NOT NULL DEFAULT 'standard',
    monthly_rental_minor  BIGINT NOT NULL CHECK (monthly_rental_minor >= 0),
    data_cap_bytes        BIGINT NOT NULL DEFAULT 0 CHECK (data_cap_bytes >= 0),
    fup_throttle_kbps     INTEGER NOT NULL DEFAULT 0 CHECK (fup_throttle_kbps >= 0),
    installation_minor    BIGINT NOT NULL DEFAULT 0 CHECK (installation_minor >= 0),
    activation_minor      BIGINT NOT NULL DEFAULT 0 CHECK (activation_minor >= 0),
    wholesale_rate_minor  NUMERIC(14,6) NOT NULL CHECK (wholesale_rate_minor >= 0),
    retail_rate_minor     NUMERIC(14,6) NOT NULL CHECK (retail_rate_minor >= 0),
    effective_from        TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to          TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from),
    UNIQUE (fttx_type, speed_profile, effective_from)
);
CREATE INDEX fttx_rate_cards_lookup_idx ON fttx_rate_cards(fttx_type, speed_profile);
