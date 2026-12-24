-- 000093_runtime_actions.up.sql
-- [F1224-11] WBT 3.0 Capability Gateway audit: one row per capability the model
-- proposed, whether it ran or not. Arguments and results are never stored.
-- run_id and turn_id are plain UUID columns pointing at runtime_runs.id and
-- runtime_turns.id; the application keeps them consistent.
-- [F1224-21] Retention: 30 days, pruned by the runtime_run job
-- (backend-security-design.md §1.3).
CREATE TABLE runtime_actions (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id              UUID        NOT NULL,
    turn_id             UUID,
    capability          TEXT        NOT NULL,
    capability_version  TEXT        NOT NULL DEFAULT '',
    effect_class        TEXT        NOT NULL CHECK (effect_class IN ('READ','COMPUTE','WRITE_REVERSIBLE','WRITE_EXTERNAL','DESTRUCTIVE')),
    risk_tier           SMALLINT    NOT NULL,
    status              TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','allowed','denied','executed','failed')),
    idempotency_key     TEXT,
    approval_id         UUID,
    external_id         TEXT,
    verification_status TEXT,
    started_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at         TIMESTAMPTZ,
    error_code          TEXT
);
CREATE INDEX idx_runtime_actions_run ON runtime_actions (run_id, started_at DESC);
CREATE INDEX idx_runtime_actions_started_at ON runtime_actions (started_at); -- TTL prune anchor
COMMENT ON TABLE runtime_actions IS 'WBT 3.0 Capability Gateway audit. No arguments or results. Same 30-day TTL tier as runtime_runs.';
