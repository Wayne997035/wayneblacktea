-- 000102_operator_state.up.sql (SQLite twin)
-- What each operator is doing and did last (F1224-590), one row per operator.
-- The lease (run_token, lease_until) is what lets only one run exist at a time;
-- cursor_json holds digests of inputs already handled.
CREATE TABLE IF NOT EXISTS operator_state (
    operator_id         TEXT    PRIMARY KEY,
    lifecycle           TEXT    NOT NULL CHECK (lifecycle IN ('active','paused','degraded','disabled')),
    failure_streak      INTEGER NOT NULL DEFAULT 0,
    next_run_at         TEXT,
    backoff_until       TEXT,
    run_token           TEXT,
    run_trigger         TEXT    NOT NULL DEFAULT '',
    run_started_at      TEXT,
    lease_until         TEXT,
    cursor_json         TEXT    NOT NULL DEFAULT '[]',
    last_started_at     TEXT,
    last_finished_at    TEXT,
    last_success_at     TEXT,
    last_failure_at     TEXT,
    last_outcome        TEXT    NOT NULL DEFAULT '',
    last_error_code     TEXT    NOT NULL DEFAULT '',
    last_run_id         TEXT,
    last_proposals      INTEGER NOT NULL DEFAULT 0,
    last_cost_micro_usd INTEGER NOT NULL DEFAULT 0,
    spend_day           TEXT    NOT NULL DEFAULT '',
    spend_micro_usd     INTEGER NOT NULL DEFAULT 0,
    last_dry_run_json   TEXT,
    updated_at          TEXT    NOT NULL
);
