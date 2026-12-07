CREATE TABLE IF NOT EXISTS cdrs (
    call_id    TEXT PRIMARY KEY,
    published  BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
