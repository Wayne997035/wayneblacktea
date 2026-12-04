-- 000089_runtime_runs.up.sql
-- [F1127-30] [F1127-38] WBT 3.0 Runtime execution record, one row per run. No FK
-- ([F1203-02] see docs/wbt-3.0/50-data-api/50_DATA_MODEL.md, "No FK"); started_at
-- is the TTL-prune anchor. Retention:
-- 30 days via the daily runtime_run pruner (backend-security-design.md §1.3).
CREATE TABLE runtime_runs (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id        UUID,
    trigger_type        TEXT        NOT NULL
                            CHECK (trigger_type IN ('user_intent','operator','event','deep_analysis_delegation')),
    trigger_ref         TEXT        NOT NULL DEFAULT '',
    principal_kind      TEXT        NOT NULL,
    principal_id        TEXT        NOT NULL,
    presence_session_id UUID,
    work_session_id     UUID,
    operator_id         UUID,
    status              TEXT        NOT NULL DEFAULT 'running'
                            CHECK (status IN ('running','completed','failed','cancelled')),
    budget_json         JSONB       NOT NULL DEFAULT '{}'::jsonb,
    context_digest      TEXT        NOT NULL DEFAULT '',
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at         TIMESTAMPTZ,
    finish_reason       TEXT,
    error_code          TEXT
);
CREATE INDEX idx_runtime_runs_workspace_started ON runtime_runs (workspace_id, started_at DESC);
CREATE INDEX idx_runtime_runs_started_at ON runtime_runs (started_at DESC); -- TTL prune anchor
COMMENT ON TABLE runtime_runs IS 'WBT 3.0 Runtime execution record, one row per run. 30-day TTL via daily-runtime_run-prune (pruned daily by cmd/server wireScheduler runtime_run job).';
