-- 000097_interaction_profiles.up.sql (SQLite twin)
-- SQLite parity for migrations/000097_interaction_profiles.up.sql. TEXT/REAL
-- replace UUID/DOUBLE PRECISION; updated_at uses the fixed-width
-- sqliteTimestampLayout (see 000089 header).
CREATE TABLE IF NOT EXISTS interaction_profiles (
    workspace_id    TEXT PRIMARY KEY,
    directness      REAL NOT NULL CHECK (directness >= 0 AND directness <= 1),
    humor           REAL NOT NULL CHECK (humor >= 0 AND humor <= 1),
    verbosity       TEXT NOT NULL CHECK (verbosity IN ('minimal','adaptive','detailed')),
    initiative      REAL NOT NULL CHECK (initiative >= 0 AND initiative <= 1),
    challenge_level REAL NOT NULL CHECK (challenge_level >= 0 AND challenge_level <= 1),
    context_mode    TEXT NOT NULL CHECK (context_mode IN ('incident','exploration','execution')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
