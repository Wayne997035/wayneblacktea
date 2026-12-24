-- 000099_attention_mutes.up.sql (SQLite twin)
-- Notices the user dismissed (F1224-450): one row per workspace (uuid zero
-- when the server runs without a workspace id) and mute key; until NULL means
-- forever. Without this table a dismissal could only live in the browser, so
-- the notice would come back on another device.
-- Times are fixed-width UTC text, so text order equals time order.
CREATE TABLE IF NOT EXISTS attention_mutes (
    workspace_id TEXT NOT NULL,
    mute_key     TEXT NOT NULL,
    until        TEXT,
    created_at   TEXT NOT NULL,
    PRIMARY KEY (workspace_id, mute_key)
);
