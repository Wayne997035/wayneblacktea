-- The multi-row INSERT is hand-written (internal/trace/store.go): one statement
-- through db.DBTX.Exec, which sqlc cannot express without widening DBTX.

-- name: ListTraceSpansByRun :many
-- [F1223-41]
SELECT * FROM trace_spans WHERE run_id = sqlc.arg('run_id') ORDER BY sequence ASC, started_at ASC;

-- name: DeleteTraceSpansOlderThan :execrows
-- [F1223-47] [F1223-70] Expired spans. A statement of its own so Postgres can
-- use idx_trace_spans_started_at: an OR with the subquery below forces a scan.
DELETE FROM trace_spans WHERE started_at < sqlc.arg('cutoff');

-- name: DeleteTraceSpansOfExpiredRuns :execrows
-- [F1223-47] [F1223-70] Every span of a run that is about to be pruned, so a
-- run straddling the cutoff leaves no orphan span.
DELETE FROM trace_spans
WHERE run_id IN (SELECT r.id FROM runtime_runs r WHERE r.started_at < sqlc.arg('cutoff'));
