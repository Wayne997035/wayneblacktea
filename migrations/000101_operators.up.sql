-- Standing operators (F1224-590): one row per workspace (uuid zero when the
-- server runs without a workspace id) and operator key. manifest_json records
-- what the code declared at the last start; it is never read back as settings.
-- Four fixed rows per workspace, so nothing is pruned.
CREATE TABLE operators (
    id            UUID        PRIMARY KEY,
    workspace_id  UUID        NOT NULL,
    key           TEXT        NOT NULL,
    version       INTEGER     NOT NULL,
    manifest_json JSONB       NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    UNIQUE (workspace_id, key)
);
