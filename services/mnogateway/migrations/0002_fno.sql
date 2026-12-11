-- FNO gateway: the fixed-access counterpart of the MNO outbox. One adapter
-- row per fibre network operator; the reference adapter is mock_sa_fno.
CREATE TABLE fno_adapters (
    fno_code     TEXT PRIMARY KEY,
    adapter_kind TEXT NOT NULL DEFAULT 'mock_sa_fno',
    enabled      BOOLEAN NOT NULL DEFAULT true,
    config       JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO fno_adapters (fno_code)
VALUES ('openserve'), ('vumatel'), ('octotel'), ('frogfoot'), ('metrofibre')
ON CONFLICT (fno_code) DO NOTHING;

-- The FNO outbox. (fno_code, idempotency_key) is the dedup: a retried
-- submission never creates a second request at the operator.
CREATE TABLE fno_requests (
    request_id      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    fno_code        TEXT NOT NULL REFERENCES fno_adapters(fno_code),
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    subject_id      TEXT NOT NULL DEFAULT '',
    payload         JSONB NOT NULL DEFAULT '{}'::jsonb,
    state           TEXT NOT NULL DEFAULT 'queued'
                    CHECK (state IN ('queued', 'in_flight', 'awaiting_callback', 'succeeded', 'failed', 'dead')),
    attempt_count   INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    external_ref    TEXT,
    last_error      TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (fno_code, idempotency_key)
);
CREATE INDEX fno_requests_due_idx
    ON fno_requests(next_attempt_at) WHERE state IN ('queued', 'in_flight');
CREATE INDEX fno_requests_external_ref_idx
    ON fno_requests(external_ref) WHERE external_ref IS NOT NULL;

CREATE TABLE fno_request_events (
    event_id   BIGSERIAL PRIMARY KEY,
    request_id UUID NOT NULL REFERENCES fno_requests(request_id),
    from_state TEXT,
    to_state   TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    actor      TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX fno_request_events_request_idx ON fno_request_events(request_id, event_id);

-- IPDR/fixed-access usage pulled from the FNO feed, deduped by the operator's
-- own event id so a re-fetch cannot double-count.
CREATE TABLE fno_usage_records (
    carrier_event_id TEXT PRIMARY KEY,
    fno_code         TEXT NOT NULL,
    circuit_id       TEXT NOT NULL DEFAULT '',
    record_type      TEXT NOT NULL CHECK (record_type IN ('ipdr', 'voice', 'event')),
    bytes_up         BIGINT NOT NULL DEFAULT 0,
    bytes_down       BIGINT NOT NULL DEFAULT 0,
    duration_seconds BIGINT NOT NULL DEFAULT 0,
    session_id       TEXT NOT NULL DEFAULT '',
    started_at       TIMESTAMPTZ NOT NULL,
    ingested_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX fno_usage_records_fno_idx ON fno_usage_records(fno_code, started_at);
