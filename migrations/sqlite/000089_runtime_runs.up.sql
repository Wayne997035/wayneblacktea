-- 000089_runtime_runs.up.sql (SQLite twin)
-- [F1127-30] [F1127-38] SQLite parity for migrations/000089_runtime_runs.up.sql.
-- TEXT replaces UUID/JSONB/TIMESTAMPTZ; no gen_random_uuid() (the store
-- writes the application-generated Run.ID). started_at / finished_at are
-- written by RuntimeStore in the fixed-width sqliteTimestampLayout so the
-- TEXT comparison in the prune DELETE is a time-order comparison.
-- The CHECK string lists are identical to the Postgres file.
--
-- Retention: 30 days by started_at. RuntimeStore.PruneOlderThan implements
-- the prune, but no SQLite job is registered: the runtime_run prune job is
-- Postgres-only (docs/retention-policy.md, footnote 5).

CREATE TABLE IF NOT EXISTS runtime_runs (
    id                  TEXT    PRIMARY KEY,
    workspace_id        TEXT,
    trigger_type        TEXT    NOT NULL
                            CHECK (trigger_type IN ('user_intent','operator','event','deep_analysis_delegation')),
    trigger_ref         TEXT    NOT NULL DEFAULT '',
    principal_kind      TEXT    NOT NULL,
    principal_id        TEXT    NOT NULL,
    presence_session_id TEXT,
    work_session_id     TEXT,
    operator_id         TEXT,
    status              TEXT    NOT NULL DEFAULT 'running'
                            CHECK (status IN ('running','completed','failed','cancelled')),
    budget_json         TEXT    NOT NULL DEFAULT '{}',
    context_digest      TEXT    NOT NULL DEFAULT '',
    started_at          TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    finished_at         TEXT,
    finish_reason       TEXT,
    error_code          TEXT
);
CREATE INDEX IF NOT EXISTS idx_runtime_runs_workspace_started ON runtime_runs (workspace_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_runtime_runs_started_at ON runtime_runs (started_at DESC);
