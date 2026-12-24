package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/google/uuid"
)

// ApprovalLedger is the SQLite capability.ApprovalLedger. The Postgres twin is
// capability.PGApprovalLedger. SQLite has one connection, so everything inside
// a transaction goes through that transaction. [F1224-297]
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

// The token row holds the principal the proposal was made for. [F1224-304]
const approvalSelect = `SELECT r.action_id, r.approval_id, r.presence_session_id, r.capability,
    r.capability_version, r.args_json, r.target_hash, r.state, r.result_id, r.created_at, r.expires_at,
    r.decided_at, a.principal_kind, a.principal_id
FROM action_approval_requests r LEFT JOIN action_approvals a ON a.id = r.approval_id
`

// Propose implements capability.ApprovalLedger: the token, the proposal and the
// audit row's approval_id, or none of them. [F1224-298]
func (l *ApprovalLedger) Propose(ctx context.Context, n capability.NewApproval) error {
	err := l.inTx(ctx, func(tx *sql.Tx) error {
		tok, err := NewApprovalStore(l.db, l.now).create(ctx, tx, n.Binding, n.ExpiresAt)
		if err != nil {
			return err
		}
		const q = `INSERT INTO action_approval_requests (
    action_id, approval_id, workspace_id, presence_session_id, capability, capability_version,
    args_json, target_hash, state, created_at, expires_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'awaiting', ?, ?)`
		if _, err := tx.ExecContext(ctx, q,
			n.ActionID.String(), tok.ID.String(), l.db.workspaceArg(), rtUUIDPtr(n.PresenceSessionID),
			n.Capability, n.CapabilityVersion, string(n.ArgsJSON), n.Binding.TargetHash,
			rtTime(n.CreatedAt), rtTime(n.ExpiresAt),
		); err != nil {
			return fmt.Errorf("insert proposal: %w", err)
		}
		return linkRuntimeActionApprovalTx(ctx, tx, n.ActionID, tok.ID)
	})
	return errWrap("ApprovalLedger.Propose", err)
}

// List implements capability.ApprovalLedger. [F1224-303] [F1224-306]
func (l *ApprovalLedger) List(
	ctx context.Context, since time.Time, limit int,
) ([]capability.StoredApproval, error) {
	const q = approvalSelect + `WHERE (?1 IS NULL OR r.workspace_id = ?1)
  AND ((r.state = 'awaiting' AND r.expires_at >= ?2) OR (r.state <> 'awaiting' AND r.decided_at >= ?2))
ORDER BY CASE WHEN r.state = 'awaiting' AND r.expires_at > ?3 THEN 0 ELSE 1 END,
  r.created_at DESC, r.action_id DESC
LIMIT ?4`
	rows, err := l.db.SqlConn().QueryContext(ctx, q, l.db.workspaceArg(), rtTime(since), rtTime(l.now()), limit)
	if err != nil {
		return nil, errWrap("ApprovalLedger.List", err)
	}
	defer func() { _ = rows.Close() }()
	var out []capability.StoredApproval
	for rows.Next() {
		rec, err := scanApproval(rows.Scan)
		if err != nil {
			return nil, errWrap("ApprovalLedger.List", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("ApprovalLedger.List", err)
	}
	return out, nil
}

// WithDecisionTx implements capability.ApprovalLedger.
func (l *ApprovalLedger) WithDecisionTx(ctx context.Context, fn func(capability.DecisionTx) error) error {
	err := l.inTx(ctx, func(tx *sql.Tx) error { return fn(&approvalDecisionTx{l: l, tx: tx}) })
	return errWrap("ApprovalLedger.WithDecisionTx", err)
}

// PruneOlderThan implements capability.ApprovalLedger and scheduler.PrunerStore.
func (l *ApprovalLedger) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := l.db.SqlConn().ExecContext(ctx,
		`DELETE FROM action_approval_requests WHERE created_at < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("ApprovalLedger.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errWrap("ApprovalLedger.PruneOlderThan", err)
	}
	return n, nil
}

// inTx commits only when fn returns nil.
func (l *ApprovalLedger) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := l.db.SqlConn().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

type approvalDecisionTx struct {
	l  *ApprovalLedger
	tx *sql.Tx
}

// CreateTask implements capability.TxWriter. [F1224-293]
func (d *approvalDecisionTx) CreateTask(ctx context.Context, p gtd.CreateTaskParams) (uuid.UUID, error) {
	return d.l.gtd.CreateTaskTx(ctx, d.tx, p)
}

// Lock implements capability.DecisionTx. The transaction itself is the lock:
// there is one connection.
func (d *approvalDecisionTx) Lock(ctx context.Context, actionID uuid.UUID) (capability.StoredApproval, error) {
	const q = approvalSelect + `WHERE r.action_id = ?1 AND (?2 IS NULL OR r.workspace_id = ?2)`
	rec, err := scanApproval(d.tx.QueryRowContext(ctx, q, actionID.String(), d.l.db.workspaceArg()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return capability.StoredApproval{}, capability.ErrApprovalNotFound
	}
	if err != nil {
		return capability.StoredApproval{}, errWrap("ApprovalLedger.Lock", err)
	}
	return rec, nil
}

// Consume implements capability.DecisionTx.
func (d *approvalDecisionTx) Consume(ctx context.Context, approvalID uuid.UUID, b policy.ApprovalBinding) error {
	return NewApprovalStore(d.l.db, d.l.now).consume(ctx, d.tx, approvalID, b)
}

// MarkExecuted implements capability.DecisionTx.
func (d *approvalDecisionTx) MarkExecuted(ctx context.Context, actionID, taskID uuid.UUID, at time.Time) error {
	return d.mark(ctx, actionID, capability.StateExecuted, &taskID, at)
}

// MarkRejected implements capability.DecisionTx.
func (d *approvalDecisionTx) MarkRejected(ctx context.Context, actionID uuid.UUID, at time.Time) error {
	return d.mark(ctx, actionID, capability.StateRejected, nil, at)
}

func (d *approvalDecisionTx) mark(
	ctx context.Context, actionID uuid.UUID, state capability.ApprovalState, resultID *uuid.UUID, at time.Time,
) error {
	res, err := d.tx.ExecContext(ctx,
		`UPDATE action_approval_requests SET state = ?, result_id = ?, decided_at = ?
WHERE action_id = ? AND state = 'awaiting'`,
		string(state), rtUUIDPtr(resultID), rtTime(at), actionID.String())
	if err != nil {
		return errWrap("ApprovalLedger.mark", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errWrap("ApprovalLedger.mark", err)
	}
	if n != 1 {
		return errWrap("ApprovalLedger.mark", capability.ErrAlreadyDecided)
	}
	return nil
}

// Audit implements capability.DecisionTx.
func (d *approvalDecisionTx) Audit(
	ctx context.Context, actionID uuid.UUID, s capability.Status, errorCode string, finishedAt *time.Time,
) error {
	return errWrap("ApprovalLedger.Audit", auditRuntimeActionTx(ctx, d.tx, actionID, s, errorCode, finishedAt))
}

func scanApproval(scan func(...any) error) (capability.StoredApproval, error) {
	var (
		rec                                        capability.StoredApproval
		actionID, approvalID, args, state          string
		created, expires                           string
		session, result, decided, prinKind, prinID sql.NullString
	)
	if err := scan(&actionID, &approvalID, &session, &rec.Capability, &rec.CapabilityVersion, &args,
		&rec.Binding.TargetHash, &state, &result, &created, &expires, &decided, &prinKind, &prinID); err != nil {
		return rec, fmt.Errorf("scan: %w", err)
	}
	rec.ArgsJSON, rec.State = []byte(args), capability.ApprovalState(state)
	rec.Binding.Capability, rec.Binding.CapabilityVersion = rec.Capability, rec.CapabilityVersion
	rec.Binding.PrincipalKind, rec.Binding.PrincipalID = prinKind.String, prinID.String
	var err error
	if rec.ActionID, err = uuid.Parse(actionID); err != nil {
		return rec, fmt.Errorf("parse action id: %w", err)
	}
	if rec.ApprovalID, err = uuid.Parse(approvalID); err != nil {
		return rec, fmt.Errorf("parse approval id: %w", err)
	}
	if err = rtParseUUIDPtr(session, &rec.PresenceSessionID); err != nil {
		return rec, err
	}
	if err = rtParseUUIDPtr(result, &rec.ResultID); err != nil {
		return rec, err
	}
	if rec.CreatedAt, err = rtParseTime(created); err != nil {
		return rec, err
	}
	if rec.ExpiresAt, err = rtParseTime(expires); err != nil {
		return rec, err
	}
	return rec, rtParseTimePtr(decided, &rec.DecidedAt)
}
