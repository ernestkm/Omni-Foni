-- Phase 4 slice three: ITIL configuration management (CMDB), incidents and
-- problems. Configuration items and their relationships are configuration and
-- are recorded in change_events; incidents and problems are operational
-- records with their own append-only event log.

CREATE TABLE configuration_items (
    ci_id       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   UUID NOT NULL,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    ci_type     TEXT NOT NULL CHECK (ci_type IN ('service', 'resource', 'network', 'application', 'hardware', 'other')),
    status      TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'maintenance', 'retired')),
    service_id  UUID REFERENCES services(service_id),
    resource_id UUID REFERENCES resources(resource_id),
    attributes  JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (service_id IS NULL OR resource_id IS NULL),
    UNIQUE (tenant_id, name),
    UNIQUE (ci_id, tenant_id)
);
CREATE INDEX configuration_items_tenant_status_idx ON configuration_items(tenant_id, status);
CREATE INDEX configuration_items_service_idx ON configuration_items(service_id);
CREATE INDEX configuration_items_resource_idx ON configuration_items(resource_id);

CREATE TABLE ci_relationships (
    relationship_id   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         UUID NOT NULL,
    from_ci_id        UUID NOT NULL,
    to_ci_id          UUID NOT NULL,
    relationship_type TEXT NOT NULL CHECK (relationship_type IN ('depends_on', 'part_of', 'connected_to')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (from_ci_id <> to_ci_id),
    UNIQUE (from_ci_id, to_ci_id, relationship_type),
    FOREIGN KEY (from_ci_id, tenant_id) REFERENCES configuration_items(ci_id, tenant_id),
    FOREIGN KEY (to_ci_id, tenant_id) REFERENCES configuration_items(ci_id, tenant_id)
);
CREATE INDEX ci_relationships_from_idx ON ci_relationships(from_ci_id, relationship_type);
CREATE INDEX ci_relationships_to_idx ON ci_relationships(to_ci_id, relationship_type);
CREATE INDEX ci_relationships_tenant_idx ON ci_relationships(tenant_id);

CREATE TABLE incidents (
    incident_id     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    severity        TEXT NOT NULL CHECK (severity IN ('info', 'minor', 'major', 'critical')),
    state           TEXT NOT NULL DEFAULT 'new'
                    CHECK (state IN ('new', 'acknowledged', 'in_progress', 'resolved', 'closed')),
    owner           TEXT NOT NULL DEFAULT '',
    origin          TEXT NOT NULL DEFAULT 'manual' CHECK (origin IN ('manual', 'alarm', 'monitoring')),
    idempotency_key TEXT,
    request_hash    TEXT NOT NULL,
    acknowledged_at TIMESTAMPTZ,
    resolved_at     TIMESTAMPTZ,
    closed_at       TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX incidents_idempotency_idx
    ON incidents(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX incidents_tenant_state_idx ON incidents(tenant_id, state, created_at);

CREATE TABLE incident_cis (
    incident_id UUID NOT NULL REFERENCES incidents(incident_id),
    ci_id       UUID NOT NULL REFERENCES configuration_items(ci_id),
    impact      TEXT NOT NULL DEFAULT 'affected' CHECK (impact IN ('primary', 'affected')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (incident_id, ci_id)
);
CREATE INDEX incident_cis_ci_idx ON incident_cis(ci_id);

CREATE TABLE incident_events (
    incident_event_id BIGSERIAL PRIMARY KEY,
    incident_id       UUID NOT NULL REFERENCES incidents(incident_id),
    from_state        TEXT,
    to_state          TEXT NOT NULL,
    reason            TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX incident_events_incident_idx ON incident_events(incident_id, incident_event_id);

CREATE TABLE problems (
    problem_id      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    severity        TEXT NOT NULL CHECK (severity IN ('info', 'minor', 'major', 'critical')),
    state           TEXT NOT NULL DEFAULT 'new'
                    CHECK (state IN ('new', 'investigating', 'known_error', 'resolved', 'closed')),
    owner           TEXT NOT NULL DEFAULT '',
    root_cause      TEXT NOT NULL DEFAULT '',
    workaround      TEXT NOT NULL DEFAULT '',
    idempotency_key TEXT,
    request_hash    TEXT NOT NULL,
    resolved_at     TIMESTAMPTZ,
    closed_at       TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX problems_idempotency_idx
    ON problems(tenant_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX problems_tenant_state_idx ON problems(tenant_id, state, created_at);

CREATE TABLE problem_incidents (
    problem_id  UUID NOT NULL REFERENCES problems(problem_id),
    incident_id UUID NOT NULL REFERENCES incidents(incident_id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (problem_id, incident_id)
);
CREATE INDEX problem_incidents_incident_idx ON problem_incidents(incident_id);

CREATE TABLE problem_events (
    problem_event_id BIGSERIAL PRIMARY KEY,
    problem_id       UUID NOT NULL REFERENCES problems(problem_id),
    from_state       TEXT,
    to_state         TEXT NOT NULL,
    reason           TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX problem_events_problem_idx ON problem_events(problem_id, problem_event_id);
