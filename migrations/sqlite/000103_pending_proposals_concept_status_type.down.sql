-- SQLite Migration 000103 down: take 'concept_status' out of the type list.
-- Rows of that type cannot satisfy the old CHECK, so they are not copied.
-- [F1224-690]

BEGIN TRANSACTION;

CREATE TABLE pending_proposals_new (
    id            TEXT PRIMARY KEY,
    workspace_id  TEXT,
    type          TEXT NOT NULL CHECK (type IN ('goal','project','task','concept','knowledge','playbook','decision')),
    payload       TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','accepted','rejected')),
    proposed_by   TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    resolved_at   TEXT,
    reason        TEXT
);

INSERT INTO pending_proposals_new
    (id, workspace_id, type, payload, status, proposed_by, created_at, resolved_at, reason)
SELECT id, workspace_id, type, payload, status, proposed_by, created_at, resolved_at, reason
FROM pending_proposals
WHERE type <> 'concept_status';

DROP TABLE pending_proposals;
ALTER TABLE pending_proposals_new RENAME TO pending_proposals;

CREATE INDEX IF NOT EXISTS idx_pending_proposals_status_pending
    ON pending_proposals(created_at DESC, id DESC)
    WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_pending_proposals_workspace_pending_sort
    ON pending_proposals(workspace_id, created_at DESC, id DESC)
    WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_pending_proposals_workspace_id   ON pending_proposals(workspace_id) WHERE workspace_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_pending_proposals_type           ON pending_proposals(type);
CREATE INDEX IF NOT EXISTS idx_pending_proposals_type_proposer_source
    ON pending_proposals(type, proposed_by, json_extract(payload, '$.source_entity_id'))
    WHERE type = 'task';

COMMIT;
