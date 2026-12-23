-- 000092_trace_spans.up.sql
-- [F1223-42] WBT 3.0 Runtime execution trace: one row per span (trigger,
-- context compile, model call, result) of a run. run_id is a plain UUID column
-- pointing at runtime_runs.id; the application keeps the two consistent.
-- Every text value is redacted by the application before the INSERT.
-- Retention: 30 days, pruned by the runtime_run job together with the run
-- (backend-security-design.md §1.3).
CREATE TABLE trace_spans (
    id            UUID        PRIMARY KEY,
    run_id        UUID        NOT NULL,
    span_type     TEXT        NOT NULL,
    sequence      INTEGER     NOT NULL,
    started_at    TIMESTAMPTZ NOT NULL,
    finished_at   TIMESTAMPTZ NOT NULL,
    input_digest  TEXT        NOT NULL DEFAULT '',
    output_digest TEXT        NOT NULL DEFAULT '',
    summary       TEXT        NOT NULL DEFAULT '',
    metadata_json JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_trace_spans_run_sequence ON trace_spans (run_id, sequence);
CREATE INDEX idx_trace_spans_started_at ON trace_spans (started_at DESC); -- TTL prune anchor
COMMENT ON TABLE trace_spans IS 'WBT 3.0 Runtime execution trace, redacted before insert. Same 30-day TTL tier as runtime_runs.';
