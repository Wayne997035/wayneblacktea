package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// PGApprovalStore is the Postgres ApprovalStore. The SQLite twin is
// sqlite.ApprovalStore.
type PGApprovalStore struct {
	q   *db.Queries
	now func() time.Time
}

var _ ApprovalStore = (*PGApprovalStore)(nil)

// NewPGApprovalStore returns a store on dbtx. A nil now means time.Now.
func NewPGApprovalStore(dbtx db.DBTX, now func() time.Time) *PGApprovalStore {
	if now == nil {
		now = time.Now
	}
	return &PGApprovalStore{q: db.New(dbtx), now: now}
}

func pgApprovalTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: approvalTime(t), Valid: true}
}

// Create implements ApprovalStore. [F1224-40]
func (s *PGApprovalStore) Create(ctx context.Context, b ApprovalBinding, expiresAt time.Time) (ApprovalToken, error) {
	tok, err := NewApprovalToken(b, expiresAt, s.now())
	if err != nil {
		return ApprovalToken{}, err
	}
	err = s.q.CreateActionApproval(ctx, db.CreateActionApprovalParams{
		ID:                tok.ID,
		Capability:        tok.Capability,
		CapabilityVersion: tok.CapabilityVersion,
		TargetHash:        tok.TargetHash,
		PrincipalKind:     tok.PrincipalKind,
		PrincipalID:       tok.PrincipalID,
		ExpiresAt:         pgApprovalTime(tok.ExpiresAt),
		CreatedAt:         pgApprovalTime(tok.CreatedAt),
	})
	if err != nil {
		return ApprovalToken{}, fmt.Errorf("policy: create approval: %w", err)
	}
	return tok, nil
}

// Validate implements ApprovalStore; it changes nothing. [F1224-47]
func (s *PGApprovalStore) Validate(ctx context.Context, id uuid.UUID, b ApprovalBinding) error {
	row, err := s.q.GetActionApproval(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrApprovalRejected
	}
	if err != nil {
		return fmt.Errorf("policy: validate approval: %w", err)
	}
	tok := ApprovalToken{
		ID: row.ID,
		ApprovalBinding: ApprovalBinding{
			Capability:        row.Capability,
			CapabilityVersion: row.CapabilityVersion,
			TargetHash:        row.TargetHash,
			PrincipalKind:     row.PrincipalKind,
			PrincipalID:       row.PrincipalID,
		},
		ExpiresAt: row.ExpiresAt.Time,
		CreatedAt: row.CreatedAt.Time,
	}
	if row.ConsumedAt.Valid {
		tok.ConsumedAt = &row.ConsumedAt.Time
	}
	return CheckApproval(tok, b, s.now())
}

// Consume implements ApprovalStore. One UPDATE decides. [F1224-41] [F1224-45]
func (s *PGApprovalStore) Consume(ctx context.Context, id uuid.UUID, b ApprovalBinding) error {
	// Postgres would answer NUL or invalid UTF-8 with an error, not zero rows.
	if !b.Valid() {
		return ErrApprovalRejected
	}
	n, err := s.q.ConsumeActionApproval(ctx, db.ConsumeActionApprovalParams{
		Now:               pgApprovalTime(s.now()),
		ID:                id,
		Capability:        b.Capability,
		CapabilityVersion: b.CapabilityVersion,
		TargetHash:        b.TargetHash,
		PrincipalKind:     b.PrincipalKind,
		PrincipalID:       b.PrincipalID,
	})
	if err != nil {
		return fmt.Errorf("policy: consume approval: %w", err)
	}
	if n != 1 {
		return ErrApprovalRejected
	}
	return nil
}

// PruneOlderThan deletes tokens that expired before cutoff. It implements
// scheduler.PrunerStore. [F1224-48]
func (s *PGApprovalStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := s.q.DeleteActionApprovalsExpiredBefore(ctx, pgApprovalTime(cutoff))
	if err != nil {
		return 0, fmt.Errorf("policy: prune approvals: %w", err)
	}
	return n, nil
}
