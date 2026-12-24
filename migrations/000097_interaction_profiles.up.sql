-- 000097_interaction_profiles.up.sql
-- WBT 3.0 adjustable persona (F1224-373): at most one row per workspace
-- (uuid zero when the server runs without a workspace id). Settings, not an
-- event log, so no retention job: a row is replaced in place.
CREATE TABLE interaction_profiles (
    workspace_id    UUID             PRIMARY KEY,
    directness      DOUBLE PRECISION NOT NULL CHECK (directness >= 0 AND directness <= 1),
    humor           DOUBLE PRECISION NOT NULL CHECK (humor >= 0 AND humor <= 1),
    verbosity       TEXT             NOT NULL CHECK (verbosity IN ('minimal','adaptive','detailed')),
    initiative      DOUBLE PRECISION NOT NULL CHECK (initiative >= 0 AND initiative <= 1),
    challenge_level DOUBLE PRECISION NOT NULL CHECK (challenge_level >= 0 AND challenge_level <= 1),
    context_mode    TEXT             NOT NULL CHECK (context_mode IN ('incident','exploration','execution')),
    updated_at      TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);
