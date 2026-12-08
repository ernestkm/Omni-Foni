-- TMF620 product catalog write idempotency. The catalogue is global (no tenant
-- column), so keys are unique per table. Legacy SID writes leave both columns
-- NULL and are unaffected by the partial indexes.
ALTER TABLE product_specifications ADD COLUMN idempotency_key TEXT;
ALTER TABLE product_specifications ADD COLUMN request_hash TEXT;
CREATE UNIQUE INDEX product_specifications_idempotency_key
    ON product_specifications(idempotency_key) WHERE idempotency_key IS NOT NULL;

ALTER TABLE product_offerings ADD COLUMN idempotency_key TEXT;
ALTER TABLE product_offerings ADD COLUMN request_hash TEXT;
CREATE UNIQUE INDEX product_offerings_idempotency_key
    ON product_offerings(idempotency_key) WHERE idempotency_key IS NOT NULL;
