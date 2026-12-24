-- 000100_activity_log_action_idx.down.sql (SQLite twin)
-- Drops only the index [F1224-527] added; no data is touched.
DROP INDEX IF EXISTS idx_activity_log_action_created_at;
