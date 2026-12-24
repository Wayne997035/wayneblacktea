-- 000094_action_approvals.up.sql (SQLite twin)
-- SQLite parity for migrations/000094_action_approvals.up.sql. TEXT replaces
-- UUID/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
--
-- Retention: 30 days by expires_at. ApprovalStore.PruneOlderThan implements it,
-- but no SQLite job is registered: the action_approval prune job is
-- Postgres-only (docs/retention-policy.md).

CREATE TABLE IF NOT EXISTS action_approvals (
    id                  TEXT    PRIMARY KEY,
    capability          TEXT    NOT NULL,
    capability_version  TEXT    NOT NULL DEFAULT '',
    target_hash         TEXT    NOT NULL,
    principal_kind      TEXT    NOT NULL,
    principal_id        TEXT    NOT NULL,
    expires_at          TEXT    NOT NULL,
    consumed_at         TEXT,
    created_at          TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_action_approvals_expiry ON action_approvals (expires_at);
