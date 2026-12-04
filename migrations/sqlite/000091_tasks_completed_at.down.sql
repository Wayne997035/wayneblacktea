-- 000091_tasks_completed_at.down.sql (SQLite twin)
-- Drops tasks.completed_at (ALTER TABLE ... DROP COLUMN, SQLite 3.35+). Rolling
-- back loses every completion time written after 000091 was applied.

ALTER TABLE tasks DROP COLUMN completed_at;
