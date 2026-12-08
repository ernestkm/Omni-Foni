-- SID catalogue and inventory. Cross-context tenant/account references are
-- identifiers only; same-database specification and offering links use FKs.
CREATE TABLE product_specifications (
    product_specification_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name             TEXT NOT NULL,
    description      TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'active', 'retired')),
    effective_from   TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);

CREATE TABLE product_offerings (
    product_offering_id      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    product_specification_id UUID NOT NULL REFERENCES product_specifications(product_specification_id),
    name                     TEXT NOT NULL,
    description              TEXT NOT NULL DEFAULT '',
    state                    TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'active', 'retired')),
    effective_from           TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to             TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX product_offerings_specification_idx ON product_offerings(product_specification_id);

CREATE TABLE service_specifications (
    service_specification_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name             TEXT NOT NULL,
    description      TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'active', 'retired')),
    effective_from   TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);

CREATE TABLE resource_specifications (
    resource_specification_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name             TEXT NOT NULL,
    description      TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'active', 'retired')),
    effective_from   TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);

CREATE TABLE services (
    service_id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    service_specification_id UUID NOT NULL REFERENCES service_specifications(service_specification_id),
    product_offering_id      UUID REFERENCES product_offerings(product_offering_id),
    tenant_id                UUID NOT NULL,
    account_id               TEXT,
    name                     TEXT NOT NULL,
    description              TEXT NOT NULL DEFAULT '',
    state                    TEXT NOT NULL DEFAULT 'pending'
                             CHECK (state IN ('pending', 'active', 'suspended', 'terminated')),
    effective_from           TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to             TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX services_specification_idx ON services(service_specification_id);
CREATE INDEX services_offering_idx ON services(product_offering_id);
CREATE INDEX services_tenant_account_idx ON services(tenant_id, account_id);

CREATE TABLE resources (
    resource_id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    resource_specification_id UUID NOT NULL REFERENCES resource_specifications(resource_specification_id),
    name                     TEXT NOT NULL,
    description              TEXT NOT NULL DEFAULT '',
    state                    TEXT NOT NULL DEFAULT 'available'
                             CHECK (state IN ('available', 'reserved', 'active', 'retired')),
    effective_from           TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to             TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX resources_specification_idx ON resources(resource_specification_id);

CREATE TABLE service_resources (
    service_id        UUID NOT NULL REFERENCES services(service_id),
    resource_id       UUID NOT NULL REFERENCES resources(resource_id),
    relationship_role TEXT NOT NULL CHECK (relationship_role IN ('primary', 'supporting')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (service_id, resource_id)
);
CREATE INDEX service_resources_resource_idx ON service_resources(resource_id);
