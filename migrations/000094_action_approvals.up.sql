-- 000094_action_approvals.up.sql
-- WBT 3.0 policy approval tokens (slice 7b): one row per server-side grant,
-- bound to capability, version, argument hash, principal and expiry, usable
-- once (internal/policy/approval.go).
-- Retention: 30 days by expires_at, pruned by the action_approval job
-- (backend-security-design.md §1.3).
CREATE TABLE action_approvals (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    capability          TEXT        NOT NULL,
    capability_version  TEXT        NOT NULL DEFAULT '',
    target_hash         TEXT        NOT NULL,
    principal_kind      TEXT        NOT NULL,
    principal_id        TEXT        NOT NULL,
    expires_at          TIMESTAMPTZ NOT NULL,
    consumed_at         TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_action_approvals_expiry ON action_approvals (expires_at); -- TTL prune anchor
COMMENT ON TABLE action_approvals IS 'WBT 3.0 single-use approval tokens. 30-day TTL counted from expires_at.';
