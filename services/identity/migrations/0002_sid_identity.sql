-- SID identity foundation: parties and roles own the commercial relationship,
-- billing accounts carry lifecycle, and charging accounts link to them without
-- disturbing the legacy tenant registry.
ALTER TABLE tenants ADD COLUMN parent_tenant_id UUID REFERENCES tenants(tenant_id);
CREATE INDEX tenants_parent_tenant_id_idx ON tenants(parent_tenant_id);

CREATE TABLE parties (
    party_id     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID NOT NULL REFERENCES tenants(tenant_id),
    party_type   TEXT NOT NULL CHECK (party_type IN ('individual', 'organisation')),
    display_name TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (party_id, tenant_id)
);
CREATE INDEX parties_tenant_id_idx ON parties(tenant_id);

CREATE TABLE party_roles (
    party_role_id  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    party_id       UUID NOT NULL,
    tenant_id      UUID NOT NULL,
    role_type      TEXT NOT NULL CHECK (role_type IN ('customer', 'reseller', 'supplier')),
    effective_from TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (party_id, tenant_id) REFERENCES parties(party_id, tenant_id),
    UNIQUE (party_id, role_type),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX party_roles_tenant_id_idx ON party_roles(tenant_id);

CREATE TABLE billing_accounts (
    billing_account_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          UUID NOT NULL REFERENCES tenants(tenant_id),
    party_id           UUID NOT NULL,
    name               TEXT NOT NULL,
    state              TEXT NOT NULL DEFAULT 'active'
                       CHECK (state IN ('active', 'suspended', 'closed')),
    effective_from     TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (party_id, tenant_id) REFERENCES parties(party_id, tenant_id),
    UNIQUE (billing_account_id, tenant_id),
    CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX billing_accounts_tenant_party_idx ON billing_accounts(tenant_id, party_id);

ALTER TABLE users ADD CONSTRAINT users_user_tenant_key UNIQUE (user_id, tenant_id);

ALTER TABLE accounts ADD COLUMN billing_account_id UUID;
ALTER TABLE accounts ADD CONSTRAINT accounts_account_tenant_key UNIQUE (account_id, tenant_id);
ALTER TABLE accounts ADD CONSTRAINT accounts_billing_account_fk
    FOREIGN KEY (billing_account_id, tenant_id)
    REFERENCES billing_accounts(billing_account_id, tenant_id);
CREATE INDEX accounts_billing_account_id_idx ON accounts(billing_account_id);

-- Composite foreign keys make a cross-tenant grant impossible even if a
-- handler scope check regresses.
CREATE TABLE account_access (
    account_id  TEXT NOT NULL,
    user_id     UUID NOT NULL,
    tenant_id   UUID NOT NULL REFERENCES tenants(tenant_id),
    access_role TEXT NOT NULL CHECK (access_role IN ('owner', 'viewer')),
    granted_by  UUID NOT NULL REFERENCES users(user_id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, user_id),
    FOREIGN KEY (account_id, tenant_id) REFERENCES accounts(account_id, tenant_id),
    FOREIGN KEY (user_id, tenant_id) REFERENCES users(user_id, tenant_id)
);
CREATE INDEX account_access_user_id_idx ON account_access(user_id);
