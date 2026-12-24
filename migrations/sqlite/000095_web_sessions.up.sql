-- SQLite parity for migrations/000095_web_sessions.up.sql. TEXT replaces
-- UUID/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
--
-- Retention: rows expire 30 days after last use and are deleted daily once
-- expired for 24 hours (PrunerSpec "web_session", docs/retention-policy.md).
CREATE TABLE IF NOT EXISTS web_sessions (
    id              TEXT PRIMARY KEY,
    token_hash      TEXT NOT NULL,
    key_fingerprint TEXT NOT NULL,
    user_agent      TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    last_seen_at    TEXT NOT NULL,
    expires_at      TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_web_sessions_token_hash ON web_sessions (token_hash);
CREATE INDEX IF NOT EXISTS idx_web_sessions_expires_at ON web_sessions (expires_at);
