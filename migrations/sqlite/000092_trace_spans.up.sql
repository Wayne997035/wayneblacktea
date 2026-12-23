-- 000092_trace_spans.up.sql (SQLite twin)
-- [F1223-42] SQLite parity for migrations/000092_trace_spans.up.sql. TEXT
-- replaces UUID/JSONB/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
--
-- Retention: 30 days. RuntimeStore.PruneOlderThan deletes spans with their
-- run, but no SQLite job is registered: the runtime_run prune job is
-- Postgres-only (docs/retention-policy.md, footnote 5).

CREATE TABLE IF NOT EXISTS trace_spans (
    id            TEXT    PRIMARY KEY,
    run_id        TEXT    NOT NULL,
    span_type     TEXT    NOT NULL,
    sequence      INTEGER NOT NULL,
    started_at    TEXT    NOT NULL,
    finished_at   TEXT    NOT NULL,
    input_digest  TEXT    NOT NULL DEFAULT '',
    output_digest TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '',
    metadata_json TEXT    NOT NULL DEFAULT '{}',
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_trace_spans_run_sequence ON trace_spans (run_id, sequence);
CREATE INDEX IF NOT EXISTS idx_trace_spans_started_at ON trace_spans (started_at DESC);
