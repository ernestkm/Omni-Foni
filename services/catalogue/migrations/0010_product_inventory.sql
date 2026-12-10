-- TMF637 product inventory: one row per provisioned or manually created
-- product, linked to the SID service, offering and specification. Provisioning
-- creates one active product per service; the TMF637 API manages the rest.
CREATE TABLE product_inventory (
    product_id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id                UUID NOT NULL,
    account_id               TEXT,
    name                     TEXT NOT NULL,
    description              TEXT NOT NULL DEFAULT '',
    product_specification_id UUID REFERENCES product_specifications(product_specification_id),
    product_offering_id      UUID REFERENCES product_offerings(product_offering_id),
    service_id               UUID REFERENCES services(service_id),
    customer_order_id        UUID REFERENCES customer_orders(customer_order_id),
    state                    TEXT NOT NULL DEFAULT 'created'
                             CHECK (state IN ('created', 'active', 'suspended', 'terminated')),
    idempotency_key          TEXT,
    request_hash             TEXT,
    effective_from           TIMESTAMPTZ NOT NULL DEFAULT now(),
    effective_to             TIMESTAMPTZ,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- At most one product per realizing service; NULLs stay distinct.
    UNIQUE (service_id)
);
CREATE INDEX product_inventory_tenant_idx ON product_inventory(tenant_id, created_at);
CREATE UNIQUE INDEX product_inventory_idem_idx
    ON product_inventory(tenant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
