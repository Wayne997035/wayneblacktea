-- 000096_action_approval_requests.up.sql
-- WBT 3.0 writes that wait for the user (F1224-291): one row per proposed
-- action, keyed by runtime_actions.id, pointing at its action_approvals token.
-- args_json is TEXT on purpose: the card, the hash and the execution read the
-- same bytes, and JSONB would reorder keys.
-- Retention: 30 days by created_at (the rows hold user text), pruned by
-- ApprovalLedger.PruneOlderThan.
CREATE TABLE action_approval_requests (
    action_id           UUID        PRIMARY KEY,
    approval_id         UUID        NOT NULL,
    workspace_id        UUID,
    presence_session_id UUID,
    capability          TEXT        NOT NULL,
    capability_version  TEXT        NOT NULL DEFAULT '',
    args_json           TEXT        NOT NULL,
    target_hash         TEXT        NOT NULL,
    state               TEXT        NOT NULL CHECK (state IN ('awaiting','executed','rejected')),
    result_id           UUID,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at          TIMESTAMPTZ NOT NULL,
    decided_at          TIMESTAMPTZ
);
CREATE INDEX idx_action_approval_requests_created ON action_approval_requests (created_at); -- TTL prune anchor
COMMENT ON TABLE action_approval_requests IS 'WBT 3.0 writes awaiting user approval. 30-day TTL counted from created_at.';
