-- name: CreateRuntimeRun :one
-- [F1127-30] One INSERT per run; the caller supplies id (Run.ID) so GetByID can find it.
INSERT INTO runtime_runs (
    id, workspace_id, trigger_type, trigger_ref, principal_kind, principal_id,
    presence_session_id, work_session_id, operator_id, status, budget_json,
    context_digest, started_at, finished_at, finish_reason, error_code
) VALUES (
    sqlc.arg('id'), sqlc.narg('workspace_id'), sqlc.arg('trigger_type'), sqlc.arg('trigger_ref'),
    sqlc.arg('principal_kind'), sqlc.arg('principal_id'),
    sqlc.narg('presence_session_id'), sqlc.narg('work_session_id'), sqlc.narg('operator_id'),
    sqlc.arg('status'), sqlc.arg('budget_json')::jsonb,
    sqlc.arg('context_digest'), sqlc.arg('started_at'), sqlc.narg('finished_at'),
    sqlc.narg('finish_reason'), sqlc.narg('error_code')
)
RETURNING *;

-- name: GetRuntimeRunByID :one
SELECT * FROM runtime_runs WHERE id = sqlc.arg('id');

-- name: DeleteRuntimeRunsOlderThan :execrows
DELETE FROM runtime_runs WHERE started_at < sqlc.arg('cutoff');

-- name: CreateRuntimeTurn :one
-- [F1127-31] usage_json is passed through as its own parameter ('{}' for empty, decided by the store).
INSERT INTO runtime_turns (
    id, run_id, sequence, model_provider, model_id, input_digest, output_digest,
    started_at, finished_at, finish_reason, usage_json
) VALUES (
    sqlc.arg('id'), sqlc.arg('run_id'), sqlc.arg('sequence'), sqlc.arg('model_provider'),
    sqlc.arg('model_id'), sqlc.arg('input_digest'), sqlc.arg('output_digest'),
    sqlc.arg('started_at'), sqlc.narg('finished_at'), sqlc.narg('finish_reason'),
    sqlc.arg('usage_json')::jsonb
)
RETURNING *;

-- name: ListRuntimeTurnsByRun :many
SELECT * FROM runtime_turns WHERE run_id = sqlc.arg('run_id') ORDER BY sequence ASC, started_at ASC;

-- name: DeleteRuntimeTurnsOlderThan :execrows
DELETE FROM runtime_turns WHERE started_at < sqlc.arg('cutoff');
