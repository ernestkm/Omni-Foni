-- Turnkey MVNX tenant onboarding: one idempotent record per onboarding and the
-- per-tenant notification sender profile it creates.
CREATE TABLE notification_sender_profiles (
    tenant_id    UUID PRIMARY KEY REFERENCES tenants(tenant_id) ON DELETE CASCADE,
    from_address TEXT NOT NULL,
    reply_to     TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE mvnx_onboardings (
    onboarding_id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id               UUID NOT NULL REFERENCES tenants(tenant_id) ON DELETE CASCADE,
    parent_tenant_id        UUID,
    admin_user_id           UUID NOT NULL REFERENCES users(user_id),
    commission_rule_id      UUID,
    wholesale_allocation_id UUID,
    from_address            TEXT NOT NULL DEFAULT '',
    idempotency_key         TEXT NOT NULL UNIQUE,
    request_hash            TEXT NOT NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX mvnx_onboardings_tenant_idx ON mvnx_onboardings(tenant_id);
