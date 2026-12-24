package sqlite

import (
	"context"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
)

// ApprovalLedger is the SQLite capability.ApprovalLedger. The Postgres twin is
// capability.PGApprovalLedger.
type ApprovalLedger struct {
	db  *DB
	gtd *GTDStore
	now func() time.Time
}

var _ capability.ApprovalLedger = (*ApprovalLedger)(nil)

// NewApprovalLedger returns a ledger on d that creates tasks through g, which
// must be on the same DB. now must be the clock given to WithApprovals; nil
// means time.Now.
func NewApprovalLedger(d *DB, g *GTDStore, now func() time.Time) *ApprovalLedger {
	if now == nil {
		now = time.Now
	}
	return &ApprovalLedger{db: d, gtd: g, now: now}
}

// Propose implements capability.ApprovalLedger.
func (l *ApprovalLedger) Propose(context.Context, capability.NewApproval) error {
	return capability.ErrApprovalUnavailable
}

// List implements capability.ApprovalLedger.
func (l *ApprovalLedger) List(context.Context, time.Time, int) ([]capability.StoredApproval, error) {
	return nil, capability.ErrApprovalUnavailable
}

// WithDecisionTx implements capability.ApprovalLedger.
func (l *ApprovalLedger) WithDecisionTx(context.Context, func(capability.DecisionTx) error) error {
	return capability.ErrApprovalUnavailable
}

// PruneOlderThan implements capability.ApprovalLedger.
func (l *ApprovalLedger) PruneOlderThan(context.Context, time.Time) (int64, error) {
	return 0, capability.ErrApprovalUnavailable
}
