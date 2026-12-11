-- SIP subscriber credentials for the Kamailio edge.
--
-- Passwords are never stored: ha1 = md5(username:domain:password) and
-- ha1b = md5(username@domain:domain:password), the two digests Kamailio's
-- auth_db accepts. The *_auth view is what auth_db reads, so a disabled
-- subscriber cannot authenticate.
CREATE TABLE IF NOT EXISTS sip_subscribers (
    subscriber_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id     UUID NOT NULL REFERENCES tenants(tenant_id) ON DELETE CASCADE,
    account_id    TEXT NOT NULL REFERENCES accounts(account_id) ON DELETE CASCADE,
    username      TEXT NOT NULL,
    domain        TEXT NOT NULL,
    ha1           TEXT NOT NULL,
    ha1b          TEXT NOT NULL,
    enabled       BOOLEAN NOT NULL DEFAULT true,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (username, domain)
);
CREATE INDEX IF NOT EXISTS sip_subscribers_account_idx ON sip_subscribers(account_id);

CREATE OR REPLACE VIEW sip_subscribers_auth AS
    SELECT username, domain, ha1, ha1b, account_id
    FROM sip_subscribers
    WHERE enabled;
