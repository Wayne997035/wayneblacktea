-- 000099_attention_mutes.up.sql
-- Notices the user dismissed (F1224-450): one row per workspace (uuid zero
-- when the server runs without a workspace id) and mute key; until NULL means
-- forever. Without this table a dismissal could only live in the browser, so
-- the notice would come back on another device.
-- Rows that ended more than 30 days ago are pruned (docs/retention-policy.md).
CREATE TABLE attention_mutes (
    workspace_id UUID        NOT NULL,
    mute_key     TEXT        NOT NULL,
    until        TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (workspace_id, mute_key)
);
