-- Browser login sessions (GTD 212e2214): one row per logged-in device.
-- token_hash is hex(SHA-256(cookie value)); the cookie value itself is never
-- stored. key_fingerprint ties a row to the API key it was issued under.
--
-- Retention: rows expire 30 days after last use and are deleted daily once
-- expired for 24 hours (PrunerSpec "web_session", docs/retention-policy.md).
CREATE TABLE IF NOT EXISTS web_sessions (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash      TEXT        NOT NULL,
    key_fingerprint TEXT        NOT NULL,
    user_agent      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_web_sessions_token_hash ON web_sessions (token_hash);
CREATE INDEX IF NOT EXISTS idx_web_sessions_expires_at ON web_sessions (expires_at);
