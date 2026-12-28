package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/google/uuid"
)

// RuntimeActionStore is the SQLite implementation of capability.ActionStore.
// The Postgres twin is capability.PGActionStore. [F1224-20]
type RuntimeActionStore struct {
	db *DB
}

var _ capability.ActionStore = (*RuntimeActionStore)(nil)

// NewRuntimeActionStore returns a RuntimeActionStore backed by an open SQLite DB.
func NewRuntimeActionStore(d *DB) *RuntimeActionStore {
	return &RuntimeActionStore{db: d}
}

func nullText(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// Create implements capability.ActionStore. [F1224-11]
func (s *RuntimeActionStore) Create(ctx context.Context, a capability.Action) error {
	err := s.db.ExecContext(ctx, `INSERT INTO runtime_actions
(id, run_id, turn_id, capability, capability_version, effect_class, risk_tier, status, error_code,
 started_at, finished_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID.String(), a.RunID.String(), rtUUIDPtr(a.TurnID), a.Capability, a.CapabilityVersion,
		a.EffectClass.String(), int64(a.RiskTier), string(a.Status), nullText(a.ErrorCode),
		rtTime(a.StartedAt), rtTimePtr(a.FinishedAt))
	if err != nil {
		return errWrap("RuntimeActionStore.Create", err)
	}
	return nil
}

// Finish implements capability.ActionStore. An id with no row is an error.
func (s *RuntimeActionStore) Finish(ctx context.Context, id uuid.UUID, status capability.Status, errorCode string,
	finishedAt time.Time,
) error {
	res, err := s.db.SqlConn().ExecContext(ctx,
		`UPDATE runtime_actions SET status = ?, error_code = ?, finished_at = ? WHERE id = ?`,
		string(status), nullText(errorCode), rtTime(finishedAt), id.String())
	if err != nil {
		return errWrap("RuntimeActionStore.Finish", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errWrap("RuntimeActionStore.Finish", err)
	}
	if n == 0 {
		return errWrap("RuntimeActionStore.Finish", capability.ErrActionNotFound)
	}
	return nil
}

// auditRuntimeActionTx rewrites the outcome of one audit row inside tx; a nil
// finishedAt clears finished_at. An id with no row is an error. [F1224-295]
func auditRuntimeActionTx(
	ctx context.Context, tx *sql.Tx, id uuid.UUID, status capability.Status, errorCode string, finishedAt *time.Time,
) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE runtime_actions SET status = ?, error_code = ?, finished_at = ? WHERE id = ?`,
		string(status), nullText(errorCode), rtTimePtr(finishedAt), id.String())
	return requireActionRow(res, err)
}

// linkRuntimeActionApprovalTx records the approval token on the audit row
// inside tx. An id with no row is an error. [F1224-298]
func linkRuntimeActionApprovalTx(ctx context.Context, tx *sql.Tx, actionID, approvalID uuid.UUID) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE runtime_actions SET approval_id = ? WHERE id = ?`, approvalID.String(), actionID.String())
	return requireActionRow(res, err)
}

func requireActionRow(res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("update runtime action: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update runtime action: %w", err)
	}
	if n != 1 {
		return capability.ErrActionNotFound
	}
	return nil
}

// ListByRun implements capability.ActionStore.
func (s *RuntimeActionStore) ListByRun(ctx context.Context, runID uuid.UUID) ([]capability.Action, error) {
	rows, err := s.db.SqlConn().QueryContext(ctx, `SELECT id, run_id, turn_id, capability, capability_version,
effect_class, risk_tier, status, error_code, started_at, finished_at
FROM runtime_actions WHERE run_id = ? ORDER BY started_at ASC, id ASC`, runID.String())
	if err != nil {
		return nil, errWrap("RuntimeActionStore.ListByRun", err)
	}
	defer func() { _ = rows.Close() }()
	var out []capability.Action
	for rows.Next() {
		a, err := scanRuntimeAction(rows)
		if err != nil {
			return nil, errWrap("RuntimeActionStore.ListByRun", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("RuntimeActionStore.ListByRun", err)
	}
	return out, nil
}

func scanRuntimeAction(rows *sql.Rows) (capability.Action, error) {
	var (
		a                           capability.Action
		id, runID, effect, started  string
		status                      string
		turnID, errorCode, finished sql.NullString
	)
	if err := rows.Scan(&id, &runID, &turnID, &a.Capability, &a.CapabilityVersion, &effect, &a.RiskTier,
		&status, &errorCode, &started, &finished); err != nil {
		return a, fmt.Errorf("scan: %w", err)
	}
	var ok bool
	if a.EffectClass, ok = capability.ParseEffectClass(effect); !ok {
		return a, fmt.Errorf("unknown effect class in row %s", id)
	}
	a.Status, a.ErrorCode = capability.Status(status), errorCode.String
	var err error
	if a.ID, err = uuid.Parse(id); err != nil {
		return a, fmt.Errorf("parse id: %w", err)
	}
	if a.RunID, err = uuid.Parse(runID); err != nil {
		return a, fmt.Errorf("parse run id: %w", err)
	}
	if err = rtParseUUIDPtr(turnID, &a.TurnID); err != nil {
		return a, err
	}
	if a.StartedAt, err = rtParseTime(started); err != nil {
		return a, err
	}
	return a, rtParseTimePtr(finished, &a.FinishedAt)
}
