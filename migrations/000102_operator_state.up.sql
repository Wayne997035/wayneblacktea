-- What each operator is doing and did last (F1224-590), one row per operator.
-- The lease (run_token, lease_until) is what lets only one run exist at a time;
-- cursor_json holds digests of inputs already handled. One row per operator, so
-- nothing is pruned.
CREATE TABLE operator_state (
    operator_id         UUID        PRIMARY KEY,
    lifecycle           TEXT        NOT NULL CHECK (lifecycle IN ('active','paused','degraded','disabled')),
    failure_streak      INTEGER     NOT NULL DEFAULT 0,
    next_run_at         TIMESTAMPTZ,
    backoff_until       TIMESTAMPTZ,
    run_token           UUID,
    run_trigger         TEXT        NOT NULL DEFAULT '',
    run_started_at      TIMESTAMPTZ,
    lease_until         TIMESTAMPTZ,
    cursor_json         JSONB       NOT NULL DEFAULT '[]',
    last_started_at     TIMESTAMPTZ,
    last_finished_at    TIMESTAMPTZ,
    last_success_at     TIMESTAMPTZ,
    last_failure_at     TIMESTAMPTZ,
    last_outcome        TEXT        NOT NULL DEFAULT '',
    last_error_code     TEXT        NOT NULL DEFAULT '',
    last_run_id         UUID,
    last_proposals      INTEGER     NOT NULL DEFAULT 0,
    last_cost_micro_usd BIGINT      NOT NULL DEFAULT 0,
    spend_day           TEXT        NOT NULL DEFAULT '',
    spend_micro_usd     BIGINT      NOT NULL DEFAULT 0,
    last_dry_run_json   JSONB,
    updated_at          TIMESTAMPTZ NOT NULL
);
