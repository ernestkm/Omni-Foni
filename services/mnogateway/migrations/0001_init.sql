-- MNO gateway: durable operation outbox, carrier callbacks and usage records.
-- One adapter row per host MNO; the reference adapter is mock_sa_mno.
CREATE TABLE IF NOT EXISTS mno_adapters (
    mno_code     TEXT PRIMARY KEY,
    adapter_kind TEXT NOT NULL DEFAULT 'mock_sa_mno',
    enabled      BOOLEAN NOT NULL DEFAULT true,
    config       JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO mno_adapters (mno_code) VALUES ('cellc'), ('mtn'), ('vodacom'), ('telkom'), ('rain')
ON CONFLICT (mno_code) DO NOTHING;

-- The outbox. (mno_code, idempotency_key) is the dedup: a retried submission
-- never creates a second request, so the adapter is never asked twice.
CREATE TABLE IF NOT EXISTS mno_requests (
    request_id      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    mno_code        TEXT NOT NULL REFERENCES mno_adapters(mno_code),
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
    UNIQUE (mno_code, idempotency_key)
);
CREATE INDEX IF NOT EXISTS mno_requests_due_idx
    ON mno_requests(next_attempt_at) WHERE state IN ('queued', 'in_flight');
CREATE INDEX IF NOT EXISTS mno_requests_external_ref_idx
    ON mno_requests(external_ref) WHERE external_ref IS NOT NULL;

-- Append-only request state log.
CREATE TABLE IF NOT EXISTS mno_request_events (
    event_id   BIGSERIAL PRIMARY KEY,
    request_id UUID NOT NULL REFERENCES mno_requests(request_id),
    from_state TEXT,
    to_state   TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    actor      TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS mno_request_events_request_idx ON mno_request_events(request_id, event_id);

-- Async carrier callbacks. A carrier may repeat one; the unique index makes
-- that a no-op instead of a second state change.
CREATE TABLE IF NOT EXISTS mno_callbacks (
    callback_id  BIGSERIAL PRIMARY KEY,
    mno_code     TEXT NOT NULL,
    external_ref TEXT NOT NULL,
    status       TEXT NOT NULL,
    detail       TEXT NOT NULL DEFAULT '',
    payload      JSONB NOT NULL DEFAULT '{}'::jsonb,
    request_id   UUID,
    received_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (mno_code, external_ref, status)
);

-- Usage/CDR records pulled from the carrier feed, deduped by the carrier's
-- own event id so a re-fetch or a dropped-batch retry cannot double-count.
CREATE TABLE IF NOT EXISTS mno_usage_records (
    carrier_event_id TEXT PRIMARY KEY,
    mno_code         TEXT NOT NULL,
    msisdn           TEXT,
    imsi             TEXT,
    iccid            TEXT,
    record_type      TEXT NOT NULL CHECK (record_type IN ('voice', 'sms', 'data')),
    bytes_up         BIGINT NOT NULL DEFAULT 0,
    bytes_down       BIGINT NOT NULL DEFAULT 0,
    sms_count        INTEGER NOT NULL DEFAULT 0,
    duration_seconds BIGINT NOT NULL DEFAULT 0,
    apn              TEXT NOT NULL DEFAULT '',
    cell_id          TEXT NOT NULL DEFAULT '',
    started_at       TIMESTAMPTZ NOT NULL,
    ingested_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS mno_usage_records_mno_idx ON mno_usage_records(mno_code, started_at);
