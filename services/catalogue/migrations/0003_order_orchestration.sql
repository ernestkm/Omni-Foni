-- Customer and service order orchestration. Provisioning is synchronous and
-- atomic; events retain every customer-order transition.
CREATE TABLE customer_orders (
    customer_order_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         UUID NOT NULL,
    account_id        TEXT NOT NULL,
    idempotency_key   TEXT NOT NULL,
    request_hash      TEXT NOT NULL,
    state             TEXT NOT NULL DEFAULT 'acknowledged'
                      CHECK (state IN ('acknowledged', 'in_progress', 'completed', 'failed', 'cancelled')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key)
);
CREATE INDEX customer_orders_account_idx ON customer_orders(tenant_id, account_id);

CREATE TABLE service_orders (
    service_order_id  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_order_id UUID NOT NULL REFERENCES customer_orders(customer_order_id),
    service_id        UUID NOT NULL REFERENCES services(service_id),
    position          INTEGER NOT NULL CHECK (position >= 0),
    name              TEXT NOT NULL,
    state             TEXT NOT NULL DEFAULT 'pending'
                      CHECK (state IN ('pending', 'provisioning', 'completed', 'failed', 'cancelled')),
    attempt_count     INTEGER NOT NULL DEFAULT 0,
    last_error        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (customer_order_id, service_id),
    UNIQUE (customer_order_id, position)
);

CREATE TABLE service_order_resources (
    service_order_id UUID NOT NULL REFERENCES service_orders(service_order_id),
    resource_id      UUID NOT NULL, -- validated at provisioning; missing resources are retryable failures
    PRIMARY KEY (service_order_id, resource_id)
);

CREATE TABLE order_events (
    order_event_id   BIGSERIAL PRIMARY KEY,
    customer_order_id UUID NOT NULL REFERENCES customer_orders(customer_order_id),
    from_state       TEXT,
    to_state         TEXT NOT NULL,
    reason           TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX order_events_order_idx ON order_events(customer_order_id, order_event_id);
