-- 000090_runtime_turns.up.sql (SQLite twin)
-- [F1127-31] SQLite parity for migrations/000090_runtime_turns.up.sql.
-- TEXT replaces UUID/JSONB/TIMESTAMPTZ; the store writes the application
-- generated id. Timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
--
-- Retention: 30 days by the turn's own started_at. RuntimeStore.PruneOlderThan
-- implements the prune, but no SQLite job is registered: the runtime_run
-- prune job is Postgres-only (docs/retention-policy.md, footnote 5).

CREATE TABLE IF NOT EXISTS runtime_turns (
    id             TEXT    PRIMARY KEY,
    run_id         TEXT    NOT NULL,
    sequence       INTEGER NOT NULL,
    model_provider TEXT    NOT NULL DEFAULT '',
    model_id       TEXT    NOT NULL DEFAULT '',
    input_digest   TEXT    NOT NULL DEFAULT '',
    output_digest  TEXT    NOT NULL DEFAULT '',
    started_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    finished_at    TEXT,
    finish_reason  TEXT,
    usage_json     TEXT    NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_runtime_turns_run_sequence ON runtime_turns (run_id, sequence);
-- [F1203-01] started_at index: the daily 30-day prune DELETEs by started_at.
CREATE INDEX IF NOT EXISTS idx_runtime_turns_started_at ON runtime_turns (started_at DESC);
