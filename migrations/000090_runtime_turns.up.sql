-- 000090_runtime_turns.up.sql
-- [F1127-31] WBT 3.0 Runtime per-turn record, one row per model call within a
-- run. No FK (CLAUDE.md red-line #9): run_id is a plain UUID column.
-- Retention: same 30-day TTL tier as runtime_runs, pruned by the same job
-- (backend-security-design.md §1.3).
CREATE TABLE runtime_turns (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id         UUID        NOT NULL,
    sequence       INTEGER     NOT NULL,
    model_provider TEXT        NOT NULL DEFAULT '',
    model_id       TEXT        NOT NULL DEFAULT '',
    input_digest   TEXT        NOT NULL DEFAULT '',
    output_digest  TEXT        NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,
    finish_reason  TEXT,
    usage_json     JSONB       NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX idx_runtime_turns_run_sequence ON runtime_turns (run_id, sequence);
COMMENT ON TABLE runtime_turns IS 'WBT 3.0 Runtime per-turn record, one row per model call within a run. Same 30-day TTL tier as runtime_runs.';
