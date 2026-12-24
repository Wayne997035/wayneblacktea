package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGPersonaStore is the Postgres PersonaStore; the SQLite twin is
// sqlite.PersonaStore. [F1224-373]
type PGPersonaStore struct {
	pool        *pgxpool.Pool
	workspaceID uuid.UUID
}

var _ PersonaStore = (*PGPersonaStore)(nil)

// NewPGPersonaStore returns the store of one workspace; nil means uuid.Nil.
func NewPGPersonaStore(pool *pgxpool.Pool, workspaceID *uuid.UUID) *PGPersonaStore {
	s := &PGPersonaStore{pool: pool}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

// GetPersona implements PersonaStore. [F1224-373]
func (s *PGPersonaStore) GetPersona(ctx context.Context) (PersonaSettings, error) {
	var out PersonaSettings
	var mode string
	err := s.pool.QueryRow(ctx, `SELECT directness, humor, verbosity, initiative, challenge_level, context_mode
FROM interaction_profiles WHERE workspace_id = $1`, s.workspaceID).Scan(
		&out.Profile.Directness, &out.Profile.Humor, &out.Profile.Verbosity,
		&out.Profile.Initiative, &out.Profile.ChallengeLevel, &mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultPersonaSettings(), nil
	}
	if err != nil {
		return PersonaSettings{}, fmt.Errorf("runtime: read persona: %w", err)
	}
	out.Mode = ContextMode(mode)
	return out, nil
}

// UpsertPersona implements PersonaStore. [F1224-373]
func (s *PGPersonaStore) UpsertPersona(ctx context.Context, p PersonaSettings) error {
	if err := p.Validate(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO interaction_profiles
    (workspace_id, directness, humor, verbosity, initiative, challenge_level, context_mode, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
ON CONFLICT (workspace_id) DO UPDATE SET
    directness = EXCLUDED.directness, humor = EXCLUDED.humor, verbosity = EXCLUDED.verbosity,
    initiative = EXCLUDED.initiative, challenge_level = EXCLUDED.challenge_level,
    context_mode = EXCLUDED.context_mode, updated_at = EXCLUDED.updated_at`,
		s.workspaceID, p.Profile.Directness, p.Profile.Humor, p.Profile.Verbosity,
		p.Profile.Initiative, p.Profile.ChallengeLevel, string(p.Mode))
	if err != nil {
		return fmt.Errorf("runtime: write persona: %w", err)
	}
	return nil
}
