-- RICA subscriber verification. The document number itself is never stored:
-- only a masked display value and a peppered SHA-256 digest, so the record can
-- be matched later without retaining the ID/passport number in plaintext.
CREATE TABLE rica_verifications (
    rica_verification_id     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id                UUID NOT NULL REFERENCES tenants(tenant_id),
    party_id                 UUID NOT NULL,
    status                   TEXT NOT NULL DEFAULT 'pending'
                             CHECK (status IN ('pending', 'verified', 'rejected', 'expired')),
    document_type            TEXT NOT NULL CHECK (document_type IN ('sa_id', 'passport')),
    document_reference_masked TEXT NOT NULL,
    document_reference_hash  TEXT NOT NULL,
    proof_of_address_status  TEXT NOT NULL DEFAULT 'pending'
                             CHECK (proof_of_address_status IN ('pending', 'verified', 'rejected')),
    verified_at              TIMESTAMPTZ,
    expires_at               TIMESTAMPTZ,
    verifier_actor           TEXT NOT NULL DEFAULT '',
    retention_class          TEXT NOT NULL DEFAULT 'identity',
    idempotency_key          TEXT,
    request_hash             TEXT,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (party_id, tenant_id) REFERENCES parties(party_id, tenant_id) ON DELETE CASCADE,
    -- verified_at is set by the transition to verified and kept afterwards
    -- (an expired record still shows when it was verified).
    CHECK (status <> 'verified' OR verified_at IS NOT NULL),
    CHECK (expires_at IS NULL OR verified_at IS NULL OR expires_at > verified_at)
);
CREATE INDEX rica_verifications_party_idx ON rica_verifications(tenant_id, party_id, status);
CREATE UNIQUE INDEX rica_verifications_idempotency_idx
    ON rica_verifications(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;

-- Append-only transition log; rows are never updated or deleted by the API.
CREATE TABLE rica_verification_events (
    event_id             BIGSERIAL PRIMARY KEY,
    rica_verification_id UUID NOT NULL REFERENCES rica_verifications(rica_verification_id) ON DELETE CASCADE,
    from_status          TEXT,
    to_status            TEXT NOT NULL,
    reason               TEXT NOT NULL DEFAULT '',
    actor                TEXT NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX rica_verification_events_verification_idx
    ON rica_verification_events(rica_verification_id, event_id);
