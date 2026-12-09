-- Append-only change-control records, committed with each configuration mutation.
CREATE TABLE change_events (
    change_id   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    request_id  TEXT NOT NULL DEFAULT '',
    actor_type  TEXT NOT NULL CHECK (actor_type IN ('user', 'system')),
    actor_id    TEXT NOT NULL,
    actor_email TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL CHECK (source IN ('http', 'grpc')),
    action      TEXT NOT NULL CHECK (action IN ('create', 'update', 'delete')),
    entity_type TEXT NOT NULL,
    entity_key  TEXT NOT NULL,
    before_json JSONB,
    after_json  JSONB
);
CREATE INDEX change_events_time_idx ON change_events(occurred_at, change_id);
CREATE INDEX change_events_entity_idx ON change_events(entity_type, entity_key, occurred_at);
CREATE INDEX change_events_actor_idx ON change_events(actor_id, occurred_at);
