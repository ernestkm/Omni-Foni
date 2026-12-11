CREATE TABLE IF NOT EXISTS password_reset_tokens (
    token_hash TEXT PRIMARY KEY,       -- SHA-256 of the mailed token, never the token itself
    user_id    UUID NOT NULL REFERENCES users,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    used_at    TIMESTAMPTZ
);

CREATE INDEX password_reset_tokens_user_idx
    ON password_reset_tokens(user_id);
