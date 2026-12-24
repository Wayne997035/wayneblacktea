-- 000098_presence_sessions.up.sql
-- WBT 3.0 reconnect (GTD 357b8a7d, F1224-394): one row per presence
-- conversation, holding a short redacted summary and the recent run results.
-- id is the presence session id; workspace_id is a value reference only.
--
-- Retention: 30 days by updated_at (the rows hold conversation text), pruned by
-- the presence store's PruneOlderThan (docs/retention-policy.md).
CREATE TABLE presence_sessions (
    id               UUID        PRIMARY KEY,
    workspace_id     UUID,
    last_seq         BIGINT      NOT NULL DEFAULT 0,
    summary_json     JSONB       NOT NULL DEFAULT '[]',
    recent_runs_json JSONB       NOT NULL DEFAULT '[]',
    created_at       TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_presence_sessions_updated_at ON presence_sessions (updated_at); -- TTL prune anchor
COMMENT ON TABLE presence_sessions IS 'WBT 3.0 presence conversation summaries. 30-day TTL counted from updated_at.';
