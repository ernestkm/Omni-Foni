-- FTTx access inventory: one row per FNO access line with the physical and
-- logical elements (ONT/CPE, OLT/splitter ports, cabinet/node/antenna link,
-- VLANs, PPPoE) and the premises it serves. Premises metadata is also carried
-- on FTTx services and customer orders so an order can be validated before a
-- line exists.
CREATE TABLE fttx_access_lines (
    access_id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         UUID NOT NULL,
    account_id        TEXT,
    service_id        UUID REFERENCES services(service_id),
    fttx_type         TEXT NOT NULL
                      CHECK (fttx_type IN ('ftth', 'fttp', 'fttb', 'fttc', 'fttn', 'ftta')),
    fno_code          TEXT NOT NULL,
    circuit_id        TEXT NOT NULL,
    ont_serial        TEXT,
    cpe_serial        TEXT,
    olt_port          TEXT,
    splitter_port     TEXT,
    cabinet_id        TEXT,
    node_id           TEXT,
    antenna_link_id   TEXT,
    svlan             INTEGER CHECK (svlan IS NULL OR (svlan >= 0 AND svlan <= 4094)),
    cvlan             INTEGER CHECK (cvlan IS NULL OR (cvlan >= 0 AND cvlan <= 4094)),
    pppoe_username    TEXT,
    access_status     TEXT NOT NULL DEFAULT 'available'
                      CHECK (access_status IN ('available', 'reserved', 'provisioning', 'active', 'suspended', 'ceased')),
    street_address    TEXT NOT NULL DEFAULT '',
    erf_or_stand      TEXT NOT NULL DEFAULT '',
    building_or_unit  TEXT NOT NULL DEFAULT '',
    coverage_status   TEXT NOT NULL DEFAULT 'unknown'
                      CHECK (coverage_status IN ('covered', 'uncovered', 'unknown', 'planned')),
    sla_tier          TEXT NOT NULL DEFAULT 'standard',
    idempotency_key   TEXT,
    request_hash      TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- A circuit belongs to one FNO once. Empty identifiers are never unique.
    UNIQUE (fno_code, circuit_id)
);
CREATE UNIQUE INDEX fttx_access_lines_idempotency_idx
    ON fttx_access_lines(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE UNIQUE INDEX fttx_access_lines_ont_idx
    ON fttx_access_lines(ont_serial) WHERE ont_serial IS NOT NULL AND ont_serial <> '';
CREATE INDEX fttx_access_lines_tenant_idx ON fttx_access_lines(tenant_id, account_id);
CREATE INDEX fttx_access_lines_service_idx ON fttx_access_lines(service_id) WHERE service_id IS NOT NULL;

-- Append-only access lifecycle/profile log.
CREATE TABLE fttx_access_events (
    event_id    BIGSERIAL PRIMARY KEY,
    access_id   UUID NOT NULL REFERENCES fttx_access_lines(access_id),
    from_status TEXT,
    to_status   TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT '',
    actor       TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX fttx_access_events_access_idx ON fttx_access_events(access_id, event_id);

-- Premises metadata on FTTx services and orders. The CHECKs keep a partially
-- filled FTTx record impossible; NULL means the row is not an FTTx one.
ALTER TABLE services ADD COLUMN fttx_type TEXT
    CHECK (fttx_type IS NULL OR fttx_type IN ('ftth', 'fttp', 'fttb', 'fttc', 'fttn', 'ftta'));
ALTER TABLE services ADD COLUMN fno_code TEXT;
ALTER TABLE services ADD COLUMN coverage_status TEXT
    CHECK (coverage_status IS NULL OR coverage_status IN ('covered', 'uncovered', 'unknown', 'planned'));
ALTER TABLE services ADD COLUMN sla_tier TEXT;
ALTER TABLE services ADD COLUMN street_address TEXT;
ALTER TABLE services ADD COLUMN erf_or_stand TEXT;
ALTER TABLE services ADD COLUMN building_or_unit TEXT;

ALTER TABLE customer_orders ADD COLUMN fttx_type TEXT
    CHECK (fttx_type IS NULL OR fttx_type IN ('ftth', 'fttp', 'fttb', 'fttc', 'fttn', 'ftta'));
ALTER TABLE customer_orders ADD COLUMN fno_code TEXT;
ALTER TABLE customer_orders ADD COLUMN coverage_status TEXT
    CHECK (coverage_status IS NULL OR coverage_status IN ('covered', 'uncovered', 'unknown', 'planned'));
ALTER TABLE customer_orders ADD COLUMN sla_tier TEXT;
ALTER TABLE customer_orders ADD COLUMN street_address TEXT;
ALTER TABLE customer_orders ADD COLUMN erf_or_stand TEXT;
ALTER TABLE customer_orders ADD COLUMN building_or_unit TEXT;
