-- 000100_activity_log_action_idx.up.sql (SQLite twin)
-- [F1224-527] LatestActionAt asks for the newest row of one action, and no index
-- led with action, so an action that never happened walked the whole table.
CREATE INDEX IF NOT EXISTS idx_activity_log_action_created_at
    ON activity_log(action, created_at DESC);
