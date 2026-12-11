-- Mobile network inventory: SIM cards, eSIM profiles and MSISDNs layered on
-- the SID resource inventory (one mobile row per generic resource row). The
-- detailed mobile lifecycle is kept here; resources.state carries the SID
-- summary so existing service/resource links keep working.
CREATE TABLE mobile_resources (
    resource_id       UUID PRIMARY KEY REFERENCES resources(resource_id),
    resource_kind     TEXT NOT NULL CHECK (resource_kind IN ('sim_card', 'esim_profile', 'msisdn')),
    iccid             TEXT,
    imsi              TEXT,
    msisdn            TEXT,
    eid               TEXT,
    mno_code          TEXT NOT NULL DEFAULT '',
    port_in_status    TEXT NOT NULL DEFAULT 'none'
                      CHECK (port_in_status IN ('none', 'requested', 'in_progress', 'ported', 'rejected')),
    lifecycle_state   TEXT NOT NULL DEFAULT 'available'
                      CHECK (lifecycle_state IN ('available', 'reserved', 'rica_pending', 'active', 'suspended', 'retired')),
    tenant_id         UUID NOT NULL,
    account_id        TEXT,
    service_id        UUID REFERENCES services(service_id),
    idempotency_key   TEXT,
    request_hash      TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (resource_kind <> 'sim_card' OR (iccid IS NOT NULL AND imsi IS NOT NULL)),
    CHECK (resource_kind <> 'esim_profile' OR eid IS NOT NULL),
    CHECK (resource_kind <> 'msisdn' OR msisdn IS NOT NULL)
);
-- One row per identifier: an ICCID/IMSI/MSISDN/EID is never double-allocated.
CREATE UNIQUE INDEX mobile_resources_iccid_idx ON mobile_resources(iccid) WHERE iccid IS NOT NULL;
CREATE UNIQUE INDEX mobile_resources_imsi_idx ON mobile_resources(imsi) WHERE imsi IS NOT NULL;
CREATE UNIQUE INDEX mobile_resources_msisdn_idx ON mobile_resources(msisdn) WHERE msisdn IS NOT NULL;
CREATE UNIQUE INDEX mobile_resources_eid_idx ON mobile_resources(eid) WHERE eid IS NOT NULL;
CREATE UNIQUE INDEX mobile_resources_idempotency_idx
    ON mobile_resources(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX mobile_resources_tenant_idx ON mobile_resources(tenant_id, account_id);

-- Append-only lifecycle/porting log.
CREATE TABLE mobile_resource_events (
    event_id             BIGSERIAL PRIMARY KEY,
    resource_id          UUID NOT NULL REFERENCES mobile_resources(resource_id),
    from_state           TEXT,
    to_state             TEXT NOT NULL,
    from_port_in_status  TEXT,
    to_port_in_status    TEXT,
    reason               TEXT NOT NULL DEFAULT '',
    actor                TEXT NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX mobile_resource_events_resource_idx ON mobile_resource_events(resource_id, event_id);

-- RICA snapshot captured when a mobile order is accepted. Activation fails
-- closed (rica_unverified) when it is absent or expired.
ALTER TABLE customer_orders ADD COLUMN customer_party_id UUID;
ALTER TABLE customer_orders ADD COLUMN rica_verification_id UUID;
ALTER TABLE customer_orders ADD COLUMN rica_expires_at TIMESTAMPTZ;
