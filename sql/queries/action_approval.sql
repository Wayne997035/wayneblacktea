-- name: CreateActionApproval :exec
-- [F1224-40]
INSERT INTO action_approvals (
    id, capability, capability_version, target_hash, principal_kind, principal_id, expires_at, created_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('capability'), sqlc.arg('capability_version'), sqlc.arg('target_hash'),
    sqlc.arg('principal_kind'), sqlc.arg('principal_id'), sqlc.arg('expires_at'), sqlc.arg('created_at')
);

-- name: GetActionApproval :one
-- [F1224-47]
SELECT * FROM action_approvals WHERE id = sqlc.arg('id');

-- name: ConsumeActionApproval :execrows
-- [F1224-41] [F1224-43] [F1224-44] [F1224-45] [F1224-46] The single statement
-- that decides an approval: never read first and update afterwards.
UPDATE action_approvals SET consumed_at = sqlc.arg('now')::timestamptz
WHERE id = sqlc.arg('id')
  AND capability = sqlc.arg('capability')
  AND capability_version = sqlc.arg('capability_version')
  AND target_hash = sqlc.arg('target_hash')
  AND principal_kind = sqlc.arg('principal_kind')
  AND principal_id = sqlc.arg('principal_id')
  AND consumed_at IS NULL
  AND expires_at > sqlc.arg('now')::timestamptz;

-- name: DeleteActionApprovalsExpiredBefore :execrows
-- [F1224-48]
DELETE FROM action_approvals WHERE expires_at < sqlc.arg('cutoff');
