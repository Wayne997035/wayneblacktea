-- 000100_activity_log_action_idx.up.sql
-- [F1224-527] LatestActionAt asks for the newest row of one action (WHERE
-- action = $1 ORDER BY created_at DESC LIMIT 1), and no index led with action:
-- for an action that never happened Postgres walked the whole table (139 ms on
-- 17k production rows). GET /api/today asks for four such actions on every read.
--
-- IF NOT EXISTS: safe to rerun. No CONCURRENTLY: golang-migrate applies each
-- migration inside a transaction, and CREATE INDEX CONCURRENTLY cannot run
-- inside one (https://www.postgresql.org/docs/current/sql-createindex.html).
CREATE INDEX IF NOT EXISTS idx_activity_log_action_created_at
    ON activity_log(action, created_at DESC);
