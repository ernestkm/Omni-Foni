-- Assurance: correlated faults, SLA targets and trouble tickets.
CREATE TABLE alarm_groups (
    alarm_group_id  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL,
    correlation_key TEXT NOT NULL,
    state           TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'resolved')),
    highest_severity TEXT NOT NULL CHECK (highest_severity IN ('info', 'minor', 'major', 'critical')),
    alarm_count     INTEGER NOT NULL CHECK (alarm_count >= 0),
    first_raised_at TIMESTAMPTZ NOT NULL,
    last_raised_at  TIMESTAMPTZ NOT NULL,
    resolved_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX alarm_groups_active_key
    ON alarm_groups(tenant_id, correlation_key) WHERE state = 'active';
CREATE INDEX alarm_groups_tenant_idx ON alarm_groups(tenant_id, correlation_key);

CREATE TABLE alarms (
    alarm_id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    alarm_group_id    UUID NOT NULL REFERENCES alarm_groups(alarm_group_id),
    source            TEXT NOT NULL,
    external_event_id TEXT NOT NULL,
    request_hash      TEXT NOT NULL,
    service_id        UUID REFERENCES services(service_id),
    resource_id       UUID REFERENCES resources(resource_id),
    severity          TEXT NOT NULL CHECK (severity IN ('info', 'minor', 'major', 'critical')),
    message           TEXT NOT NULL,
    state             TEXT NOT NULL DEFAULT 'raised' CHECK (state IN ('raised', 'cleared')),
    raised_at         TIMESTAMPTZ NOT NULL,
    cleared_at        TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (source, external_event_id)
);
CREATE INDEX alarms_group_idx ON alarms(alarm_group_id, raised_at);
CREATE INDEX alarms_service_resource_idx ON alarms(service_id, resource_id);

CREATE TABLE sla_policies (
    sla_policy_id     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name              TEXT NOT NULL UNIQUE,
    response_seconds  BIGINT NOT NULL CHECK (response_seconds > 0),
    resolution_seconds BIGINT NOT NULL CHECK (resolution_seconds > 0),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE trouble_tickets (
    trouble_ticket_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    alarm_group_id    UUID NOT NULL UNIQUE REFERENCES alarm_groups(alarm_group_id),
    sla_policy_id     UUID NOT NULL REFERENCES sla_policies(sla_policy_id),
    request_hash      TEXT NOT NULL,
    title             TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    owner             TEXT NOT NULL DEFAULT '',
    severity          TEXT NOT NULL CHECK (severity IN ('info', 'minor', 'major', 'critical')),
    state             TEXT NOT NULL DEFAULT 'new'
                      CHECK (state IN ('new', 'acknowledged', 'in_progress', 'resolved', 'closed')),
    response_due_at   TIMESTAMPTZ NOT NULL,
    resolution_due_at TIMESTAMPTZ NOT NULL,
    response_at       TIMESTAMPTZ,
    resolved_at       TIMESTAMPTZ,
    closed_at         TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX trouble_tickets_state_owner_idx ON trouble_tickets(state, owner);

CREATE TABLE trouble_ticket_events (
    trouble_ticket_event_id BIGSERIAL PRIMARY KEY,
    trouble_ticket_id       UUID NOT NULL REFERENCES trouble_tickets(trouble_ticket_id),
    from_state              TEXT,
    to_state                TEXT NOT NULL,
    reason                  TEXT,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX trouble_ticket_events_ticket_idx
    ON trouble_ticket_events(trouble_ticket_id, trouble_ticket_event_id);
