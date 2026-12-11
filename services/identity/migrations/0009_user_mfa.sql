-- TOTP second factor: one row per user. Login requires a code only once
-- confirmed_at is set, so an abandoned enrollment never locks anyone out.
CREATE TABLE user_mfa (
    user_id      UUID PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    secret       TEXT NOT NULL,
    confirmed_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
