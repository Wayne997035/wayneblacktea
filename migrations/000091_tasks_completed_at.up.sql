-- 000091_tasks_completed_at.up.sql
-- GTD:850ae3c8 (decisions 42737ab9, bd9be1e4, 278cb935). Adds tasks.completed_at
-- so the completion time stops being tasks.updated_at, which every edit of a
-- completed task overwrites. Invariant kept by the write paths in
-- internal/gtd/store.go and internal/worksession/store.go:
-- completed_at IS NOT NULL <=> status = 'completed'.
--
-- Nullable, no default, no index (personal scale; TasksForTimeline is already
-- LIMITed), no FK constraint (red line #9). The real completion time of rows
-- completed before this migration is not recoverable; updated_at is the
-- closest value left, so the backfill below uses it.

ALTER TABLE tasks ADD COLUMN IF NOT EXISTS completed_at TIMESTAMPTZ;

UPDATE tasks SET completed_at = updated_at WHERE status = 'completed' AND completed_at IS NULL; -- [F1203-75]
