package capability

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/risk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrActionNotFound is returned by Finish when no row has the id.
var ErrActionNotFound = errors.New("capability: action not found")

// Action is one row of runtime_actions.
type Action struct {
	ID                uuid.UUID
	RunID             uuid.UUID
	TurnID            *uuid.UUID
	Capability        string
	CapabilityVersion string
	EffectClass       EffectClass
	RiskTier          risk.Tier
	Status            Status
	ErrorCode         string
	StartedAt         time.Time
	FinishedAt        *time.Time
}

// ActionStore persists the audit rows.
type ActionStore interface {
	Create(ctx context.Context, a Action) error
	Finish(ctx context.Context, id uuid.UUID, status Status, errorCode string, finishedAt time.Time) error
	// ListByRun returns the run's actions ordered by started_at, then id.
	ListByRun(ctx context.Context, runID uuid.UUID) ([]Action, error)
}

// ParseEffectClass is the inverse of EffectClass.String; both ActionStore
// implementations read rows back with it.
func ParseEffectClass(s string) (EffectClass, bool) {
	for e := policy.EffectRead; e <= policy.EffectDestructive; e++ {
		if e.String() == s {
			return e, true
		}
	}
	return 0, false
}

// PGActionStore is the Postgres ActionStore. [F1224-20]
type PGActionStore struct {
	q *db.Queries
}

var _ ActionStore = (*PGActionStore)(nil)

// NewPGActionStore returns a PGActionStore backed by the given DBTX.
func NewPGActionStore(dbtx db.DBTX) *PGActionStore {
	return &PGActionStore{q: db.New(dbtx)}
}

// Create implements ActionStore. [F1224-11]
func (s *PGActionStore) Create(ctx context.Context, a Action) error {
	params := db.CreateRuntimeActionParams{
		ID:                a.ID,
		RunID:             a.RunID,
		Capability:        a.Capability,
		CapabilityVersion: a.CapabilityVersion,
		EffectClass:       a.EffectClass.String(),
		RiskTier:          int16(a.RiskTier),
		Status:            string(a.Status),
		ErrorCode:         pgtype.Text{String: a.ErrorCode, Valid: a.ErrorCode != ""},
		StartedAt:         pgTime(a.StartedAt),
	}
	if a.TurnID != nil {
		params.TurnID = pgtype.UUID{Bytes: *a.TurnID, Valid: true}
	}
	if a.FinishedAt != nil {
		params.FinishedAt = pgTime(*a.FinishedAt)
	}
	if err := s.q.CreateRuntimeAction(ctx, params); err != nil {
		return fmt.Errorf("capability store: create action: %w", err)
	}
	return nil
}

// Finish implements ActionStore. An id with no row is an error.
func (s *PGActionStore) Finish(ctx context.Context, id uuid.UUID, status Status, errorCode string,
	finishedAt time.Time,
) error {
	n, err := s.q.FinishRuntimeAction(ctx, db.FinishRuntimeActionParams{
		ID:         id,
		Status:     string(status),
		ErrorCode:  pgtype.Text{String: errorCode, Valid: errorCode != ""},
		FinishedAt: pgTime(finishedAt),
	})
	if err != nil {
		return fmt.Errorf("capability store: finish action: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("capability store: finish action %s: %w", id, ErrActionNotFound)
	}
	return nil
}

// ListByRun implements ActionStore.
func (s *PGActionStore) ListByRun(ctx context.Context, runID uuid.UUID) ([]Action, error) {
	rows, err := s.q.ListRuntimeActionsByRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("capability store: list actions: %w", err)
	}
	var out []Action
	for _, r := range rows {
		effect, ok := ParseEffectClass(r.EffectClass)
		if !ok {
			return nil, fmt.Errorf("capability store: list actions: unknown effect class in row %s", r.ID)
		}
		a := Action{
			ID:                r.ID,
			RunID:             r.RunID,
			Capability:        r.Capability,
			CapabilityVersion: r.CapabilityVersion,
			EffectClass:       effect,
			RiskTier:          risk.Tier(r.RiskTier), //nolint:gosec // G115: written from a risk.Tier (int8) by Create
			Status:            Status(r.Status),
			ErrorCode:         r.ErrorCode.String,
			StartedAt:         r.StartedAt.Time.UTC(),
		}
		if r.TurnID.Valid {
			turn := uuid.UUID(r.TurnID.Bytes)
			a.TurnID = &turn
		}
		if r.FinishedAt.Valid {
			finished := r.FinishedAt.Time.UTC()
			a.FinishedAt = &finished
		}
		out = append(out, a)
	}
	return out, nil
}

// pgTime truncates to milliseconds in UTC, like the SQLite twin.
func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC().Truncate(time.Millisecond), Valid: true}
}
