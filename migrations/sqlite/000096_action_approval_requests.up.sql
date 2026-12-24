-- 000096_action_approval_requests.up.sql (SQLite twin)
-- SQLite parity for migrations/000096_action_approval_requests.up.sql. TEXT
-- replaces UUID/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
-- Retention: 30 days by created_at, ApprovalLedger.PruneOlderThan.

CREATE TABLE IF NOT EXISTS action_approval_requests (
    action_id           TEXT    PRIMARY KEY,
    approval_id         TEXT    NOT NULL,
    workspace_id        TEXT,
    presence_session_id TEXT,
    capability          TEXT    NOT NULL,
    capability_version  TEXT    NOT NULL DEFAULT '',
    args_json           TEXT    NOT NULL,
    target_hash         TEXT    NOT NULL,
    state               TEXT    NOT NULL CHECK (state IN ('awaiting','executed','rejected')),
    result_id           TEXT,
    created_at          TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    expires_at          TEXT    NOT NULL,
    decided_at          TEXT
);
CREATE INDEX IF NOT EXISTS idx_action_approval_requests_created ON action_approval_requests (created_at);
