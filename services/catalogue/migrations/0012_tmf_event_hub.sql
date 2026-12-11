-- TMF688 event hub: admin-registered callback subscriptions and a delivery
-- outbox. Events are fanned out per subscription at write time, so a slow or
-- failing callback never blocks the ticket transaction.
CREATE TABLE tmf_event_subscriptions (
    subscription_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL,
    callback        TEXT NOT NULL,
    event_types     TEXT[] NOT NULL,
    state           TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleted')),
    idempotency_key TEXT,
    request_hash    TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tmf_event_subscriptions_idem
    ON tmf_event_subscriptions(tenant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
CREATE INDEX tmf_event_subscriptions_tenant_idx
    ON tmf_event_subscriptions(tenant_id, state);

CREATE TABLE tmf_event_outbox (
    outbox_id       BIGSERIAL PRIMARY KEY,
    subscription_id UUID NOT NULL REFERENCES tmf_event_subscriptions(subscription_id),
    event_id        UUID NOT NULL,
    payload         JSONB NOT NULL,
    state           TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'delivered', 'failed')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX tmf_event_outbox_due_idx
    ON tmf_event_outbox(next_attempt_at) WHERE state = 'pending';
