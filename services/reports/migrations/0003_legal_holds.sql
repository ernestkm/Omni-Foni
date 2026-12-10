-- Legal-hold interlock for the retention pruner: an active hold pauses its class.
CREATE TABLE legal_holds (
    hold_id        bigserial PRIMARY KEY,
    class_id       text NOT NULL,
    storage_target text,
    reference      text NOT NULL,
    reason         text NOT NULL,
    started_at     timestamptz NOT NULL DEFAULT now(),
    released_at    timestamptz,
    created_by     text NOT NULL
);
CREATE INDEX legal_holds_active ON legal_holds (class_id, storage_target)
    WHERE released_at IS NULL;
