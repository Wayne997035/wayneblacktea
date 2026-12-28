-- runtime_actions: Capability Gateway audit (migrations/000093).

-- name: CreateRuntimeAction :exec
-- [F1224-11]
INSERT INTO runtime_actions (
    id, run_id, turn_id, capability, capability_version, effect_class,
    risk_tier, status, error_code, started_at, finished_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('run_id'), sqlc.arg('turn_id'), sqlc.arg('capability'),
    sqlc.arg('capability_version'), sqlc.arg('effect_class'), sqlc.arg('risk_tier'),
    sqlc.arg('status'), sqlc.arg('error_code'), sqlc.arg('started_at'), sqlc.arg('finished_at')
);

-- name: FinishRuntimeAction :execrows
-- [F1224-17]
UPDATE runtime_actions
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), finished_at = sqlc.arg('finished_at')
WHERE id = sqlc.arg('id');

-- name: ListRuntimeActionsByRun :many
-- [F1224-20]
SELECT * FROM runtime_actions WHERE run_id = sqlc.arg('run_id') ORDER BY started_at ASC, id ASC;

-- name: DeleteRuntimeActionsOlderThan :execrows
-- [F1224-21]
DELETE FROM runtime_actions WHERE started_at < sqlc.arg('cutoff');
