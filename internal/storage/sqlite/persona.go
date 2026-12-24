package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/google/uuid"
)

// PersonaStore is the SQLite runtime.PersonaStore. The Postgres twin is
// runtime.PGPersonaStore. [F1224-373]
type PersonaStore struct {
	db          *DB
	workspaceID uuid.UUID
}

var _ runtime.PersonaStore = (*PersonaStore)(nil)

// NewPersonaStore returns the store of one workspace; nil means uuid.Nil.
func NewPersonaStore(d *DB, workspaceID *uuid.UUID) *PersonaStore {
	s := &PersonaStore{db: d}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

// GetPersona implements runtime.PersonaStore. [F1224-373]
func (s *PersonaStore) GetPersona(ctx context.Context) (runtime.PersonaSettings, error) {
	var out runtime.PersonaSettings
	var mode string
	err := s.db.QueryRowContext(ctx, `SELECT directness, humor, verbosity, initiative, challenge_level, context_mode
FROM interaction_profiles WHERE workspace_id = ?`, s.workspaceID.String()).Scan(
		&out.Profile.Directness, &out.Profile.Humor, &out.Profile.Verbosity,
		&out.Profile.Initiative, &out.Profile.ChallengeLevel, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return runtime.DefaultPersonaSettings(), nil
	}
	if err != nil {
		return runtime.PersonaSettings{}, errWrap("PersonaStore.GetPersona", err)
	}
	out.Mode = runtime.ContextMode(mode)
	return out, nil
}

// UpsertPersona implements runtime.PersonaStore. [F1224-373]
func (s *PersonaStore) UpsertPersona(ctx context.Context, p runtime.PersonaSettings) error {
	if err := p.Validate(); err != nil {
		return errWrap("PersonaStore.UpsertPersona", err)
	}
	err := s.db.ExecContext(ctx, `INSERT INTO interaction_profiles
    (workspace_id, directness, humor, verbosity, initiative, challenge_level, context_mode, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (workspace_id) DO UPDATE SET
    directness = excluded.directness, humor = excluded.humor, verbosity = excluded.verbosity,
    initiative = excluded.initiative, challenge_level = excluded.challenge_level,
    context_mode = excluded.context_mode, updated_at = excluded.updated_at`,
		s.workspaceID.String(), p.Profile.Directness, p.Profile.Humor, p.Profile.Verbosity,
		p.Profile.Initiative, p.Profile.ChallengeLevel, string(p.Mode), rtTime(time.Now()))
	return errWrap("PersonaStore.UpsertPersona", err)
}
