-- 000091_tasks_completed_at.down.sql
-- Drops tasks.completed_at. Rolling back loses every completion time written
-- after 000091 was applied; re-applying 000091 backfills from updated_at only.

ALTER TABLE tasks DROP COLUMN IF EXISTS completed_at;
