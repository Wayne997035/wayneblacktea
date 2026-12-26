-- name: CreateConcept :one
INSERT INTO concepts (title, content, tags, workspace_id)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListDueReviews :many
SELECT c.id, c.title, c.content, c.tags, c.created_at, c.updated_at, c.status,
       rs.id as schedule_id, rs.stability, rs.difficulty, rs.due_date, rs.review_count
FROM concepts c
JOIN review_schedule rs ON rs.concept_id = c.id
WHERE rs.due_date <= NOW()
  AND c.status = 'active'
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR c.workspace_id = sqlc.narg('workspace_id'))
ORDER BY rs.due_date ASC
LIMIT sqlc.arg('limit_n');

-- name: CreateReviewSchedule :one
INSERT INTO review_schedule (concept_id, workspace_id)
VALUES ($1, $2)
RETURNING *;

-- name: UpdateReviewSchedule :one
UPDATE review_schedule
SET stability = sqlc.arg('stability'), difficulty = sqlc.arg('difficulty'), due_date = sqlc.arg('due_date'),
    last_review_at = NOW(), review_count = review_count + 1, updated_at = NOW()
WHERE id = sqlc.arg('id')
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR workspace_id = sqlc.narg('workspace_id'))
RETURNING *;

-- name: ListConceptsForAIReview :many
SELECT c.id, c.title, c.content, rs.review_count, rs.stability
FROM concepts c
JOIN review_schedule rs ON rs.concept_id = c.id
WHERE c.status = 'active'
  AND rs.review_count >= sqlc.arg('min_review_count')
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR c.workspace_id = sqlc.narg('workspace_id'))
ORDER BY rs.review_count DESC;

-- name: UpdateConceptStatus :one
UPDATE concepts
SET status = sqlc.arg('status'), updated_at = NOW()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: SetActiveConceptStatus :one
-- [F1224-695] Applies an accepted concept_status proposal. Only an active
-- concept of the caller's workspace changes.
UPDATE concepts
SET status = sqlc.arg('status'), updated_at = NOW()
WHERE id = sqlc.arg('id')
  AND status = 'active'
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR workspace_id = sqlc.narg('workspace_id'))
RETURNING *;

-- name: GetConcept :one
SELECT * FROM concepts
WHERE id = sqlc.arg('id')
  AND (sqlc.narg('workspace_id')::uuid IS NULL OR workspace_id = sqlc.narg('workspace_id'));

-- name: ListConcepts :many
SELECT * FROM concepts
WHERE (sqlc.narg('workspace_id')::uuid IS NULL OR workspace_id = sqlc.narg('workspace_id'))
ORDER BY created_at DESC
LIMIT sqlc.arg('limit_n');

-- name: ReviewedSince :many
SELECT rs.id, c.title, rs.due_date
FROM review_schedule rs
JOIN concepts c ON c.id = rs.concept_id
WHERE (sqlc.narg('workspace_id')::uuid IS NULL OR rs.workspace_id = sqlc.narg('workspace_id'))
  AND rs.last_review_at >= sqlc.arg('since')
  AND rs.last_review_at IS NOT NULL
ORDER BY rs.last_review_at DESC
LIMIT sqlc.arg('limit_n');
