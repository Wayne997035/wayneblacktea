-- SQLite parity for migrations/000098_presence_sessions.up.sql. TEXT replaces
-- UUID/JSONB/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header). [F1224-394]
--
-- Retention: 30 days by updated_at, the presence store's PruneOlderThan.
CREATE TABLE IF NOT EXISTS presence_sessions (
    id               TEXT    PRIMARY KEY,
    workspace_id     TEXT,
    last_seq         INTEGER NOT NULL DEFAULT 0,
    summary_json     TEXT    NOT NULL DEFAULT '[]',
    recent_runs_json TEXT    NOT NULL DEFAULT '[]',
    created_at       TEXT    NOT NULL,
    updated_at       TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_presence_sessions_updated_at ON presence_sessions (updated_at);
