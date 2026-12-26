-- 000101_operators.up.sql (SQLite twin)
-- Standing operators (F1224-590): one row per workspace (uuid zero when the
-- server runs without a workspace id) and operator key. manifest_json records
-- what the code declared at the last start; it is never read back as settings.
-- Times are fixed-width UTC text, so text order equals time order.
CREATE TABLE IF NOT EXISTS operators (
    id            TEXT    PRIMARY KEY,
    workspace_id  TEXT    NOT NULL,
    key           TEXT    NOT NULL,
    version       INTEGER NOT NULL,
    manifest_json TEXT    NOT NULL,
    created_at    TEXT    NOT NULL,
    updated_at    TEXT    NOT NULL,
    UNIQUE (workspace_id, key)
);
