package capability

import (
	"context"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGApprovalLedger is the Postgres ApprovalLedger. The SQLite twin is
// sqlite.ApprovalLedger.
type PGApprovalLedger struct {
	pool        *pgxpool.Pool
	gtd         *gtd.Store
	workspaceID *uuid.UUID
	now         func() time.Time
}

var _ ApprovalLedger = (*PGApprovalLedger)(nil)

// NewPGApprovalLedger returns a ledger on pool that creates tasks through g.
// now must be the clock given to WithApprovals; nil means time.Now.
func NewPGApprovalLedger(
	pool *pgxpool.Pool, g *gtd.Store, workspaceID *uuid.UUID, now func() time.Time,
) *PGApprovalLedger {
	if now == nil {
		now = time.Now
	}
	return &PGApprovalLedger{pool: pool, gtd: g, workspaceID: workspaceID, now: now}
}

// Propose implements ApprovalLedger.
func (l *PGApprovalLedger) Propose(context.Context, NewApproval) error { return ErrApprovalUnavailable }

// List implements ApprovalLedger.
func (l *PGApprovalLedger) List(context.Context, time.Time, int) ([]StoredApproval, error) {
	return nil, ErrApprovalUnavailable
}

// WithDecisionTx implements ApprovalLedger.
func (l *PGApprovalLedger) WithDecisionTx(context.Context, func(DecisionTx) error) error {
	return ErrApprovalUnavailable
}

// PruneOlderThan implements ApprovalLedger.
func (l *PGApprovalLedger) PruneOlderThan(context.Context, time.Time) (int64, error) {
	return 0, ErrApprovalUnavailable
}
