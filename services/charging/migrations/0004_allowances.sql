-- Allowance buckets (voice seconds, SMS units, data bytes) consumed before the
-- wallet, plus out-of-bundle spend caps. rate_per_sec keeps its name but is the
-- minor-unit price per session unit (second/message/kilobyte/event).
ALTER TABLE sessions ADD COLUMN service_type TEXT NOT NULL DEFAULT 'voice';
ALTER TABLE sessions ADD COLUMN unit TEXT NOT NULL DEFAULT 'second';
ALTER TABLE sessions ADD COLUMN allowance_used BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN oob_cap_minor BIGINT;
ALTER TABLE sessions ADD COLUMN msisdn TEXT NOT NULL DEFAULT '';

CREATE TABLE allowance_buckets (
    bucket_id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id         TEXT NOT NULL REFERENCES accounts(account_id),
    msisdn             TEXT NOT NULL DEFAULT '',
    bucket_type        TEXT NOT NULL CHECK (bucket_type IN ('voice_seconds', 'sms_units', 'data_bytes')),
    priority           INTEGER NOT NULL DEFAULT 100,
    granted_units      BIGINT NOT NULL CHECK (granted_units >= 0),
    used_units         BIGINT NOT NULL DEFAULT 0 CHECK (used_units >= 0),
    rollover_units     BIGINT NOT NULL DEFAULT 0 CHECK (rollover_units >= 0),
    rollover_policy    TEXT NOT NULL DEFAULT 'none'
                       CHECK (rollover_policy IN ('none', 'carry_over', 'carry_over_capped')),
    rollover_cap_units BIGINT NOT NULL DEFAULT 0 CHECK (rollover_cap_units >= 0),
    valid_from         TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at         TIMESTAMPTZ,
    expired_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (used_units <= granted_units + rollover_units)
);
CREATE INDEX allowance_buckets_spend_idx
    ON allowance_buckets(account_id, bucket_type, priority, expires_at)
    WHERE expired_at IS NULL;

CREATE TABLE oob_spend_caps (
    account_id   TEXT NOT NULL REFERENCES accounts(account_id),
    msisdn       TEXT NOT NULL DEFAULT '',
    cap_minor    BIGINT NOT NULL CHECK (cap_minor >= 0),
    spent_minor  BIGINT NOT NULL DEFAULT 0 CHECK (spent_minor >= 0),
    period_start TIMESTAMPTZ NOT NULL DEFAULT date_trunc('month', now()),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, msisdn)
);
