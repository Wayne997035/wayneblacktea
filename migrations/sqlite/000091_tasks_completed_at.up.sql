-- 000091_tasks_completed_at.up.sql (SQLite twin)
-- GTD:850ae3c8. SQLite twin of migrations/000091_tasks_completed_at.up.sql:
-- same column and backfill, see that file for the why. completed_at is TEXT in
-- the same layout as updated_at (sqliteTimestampLayout) so string comparison
-- orders correctly. No FK constraint (red line #9).

ALTER TABLE tasks ADD COLUMN completed_at TEXT;

UPDATE tasks SET completed_at = updated_at WHERE status = 'completed' AND completed_at IS NULL; -- [F1203-75]
