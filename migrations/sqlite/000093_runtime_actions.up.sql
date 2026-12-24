-- 000093_runtime_actions.up.sql (SQLite twin)
-- [F1224-20] SQLite parity for migrations/000093_runtime_actions.up.sql. TEXT
-- replaces UUID/TIMESTAMPTZ; timestamps are written in the fixed-width
-- sqliteTimestampLayout (see 000089 header).
--
-- [F1224-21] Retention: 30 days. RuntimeStore.PruneOlderThan deletes actions,
-- but no SQLite job is registered: the runtime_run prune job is Postgres-only
-- (docs/retention-policy.md, footnote 5).

CREATE TABLE IF NOT EXISTS runtime_actions (
    id                  TEXT    PRIMARY KEY,
    run_id              TEXT    NOT NULL,
    turn_id             TEXT,
    capability          TEXT    NOT NULL,
    capability_version  TEXT    NOT NULL DEFAULT '',
    effect_class        TEXT    NOT NULL CHECK (effect_class IN ('READ','COMPUTE','WRITE_REVERSIBLE','WRITE_EXTERNAL','DESTRUCTIVE')),
    risk_tier           INTEGER NOT NULL,
    status              TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','allowed','denied','executed','failed')),
    idempotency_key     TEXT,
    approval_id         TEXT,
    external_id         TEXT,
    verification_status TEXT,
    started_at          TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    finished_at         TEXT,
    error_code          TEXT
);
CREATE INDEX IF NOT EXISTS idx_runtime_actions_run ON runtime_actions (run_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_runtime_actions_started_at ON runtime_actions (started_at);
