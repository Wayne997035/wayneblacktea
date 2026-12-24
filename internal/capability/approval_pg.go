package capability

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

// NewPGApprovalLedger returns a ledger on pool that creates tasks through g,
// which must be scoped to the same workspaceID. now must be the clock given to
// WithApprovals; nil means time.Now.
func NewPGApprovalLedger(
	pool *pgxpool.Pool, g *gtd.Store, workspaceID *uuid.UUID, now func() time.Time,
) *PGApprovalLedger {
	if now == nil {
		now = time.Now
	}
	return &PGApprovalLedger{pool: pool, gtd: g, workspaceID: workspaceID, now: now}
}

// The token row holds the principal the proposal was made for. [F1224-304]
const pgApprovalSelect = `SELECT r.action_id, r.approval_id, r.presence_session_id, r.capability,
    r.capability_version, r.args_json, r.target_hash, r.state, r.result_id, r.created_at, r.expires_at,
    r.decided_at, COALESCE(a.principal_kind, ''), COALESCE(a.principal_id, '')
FROM action_approval_requests r LEFT JOIN action_approvals a ON a.id = r.approval_id
`

// Propose implements ApprovalLedger: the token, the proposal and the audit
// row's approval_id, or none of them. [F1224-298]
func (l *PGApprovalLedger) Propose(ctx context.Context, n NewApproval) error {
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		tok, err := policy.NewPGApprovalStore(tx, l.now).Create(ctx, n.Binding, n.ExpiresAt)
		if err != nil {
			return fmt.Errorf("create token: %w", err)
		}
		const q = `INSERT INTO action_approval_requests (
    action_id, approval_id, workspace_id, presence_session_id, capability, capability_version,
    args_json, target_hash, state, created_at, expires_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'awaiting', $9, $10)`
		if _, err := tx.Exec(ctx, q,
			n.ActionID, tok.ID, l.workspaceID, n.PresenceSessionID, n.Capability, n.CapabilityVersion,
			string(n.ArgsJSON), n.Binding.TargetHash, pgTime(n.CreatedAt), pgTime(n.ExpiresAt),
		); err != nil {
			return fmt.Errorf("insert proposal: %w", err)
		}
		return pgOneActionRow(tx.Exec(ctx,
			`UPDATE runtime_actions SET approval_id = $2 WHERE id = $1`, n.ActionID, tok.ID))
	})
	if err != nil {
		return fmt.Errorf("capability ledger: propose: %w", err)
	}
	return nil
}

type pgResult interface{ RowsAffected() int64 }

func pgOneActionRow[R pgResult](res R, err error) error {
	if err != nil {
		return fmt.Errorf("update runtime action: %w", err)
	}
	if res.RowsAffected() != 1 {
		return ErrActionNotFound
	}
	return nil
}

// List implements ApprovalLedger. [F1224-303] [F1224-306]
func (l *PGApprovalLedger) List(ctx context.Context, since time.Time, limit int) ([]StoredApproval, error) {
	const q = pgApprovalSelect + `WHERE ($1::uuid IS NULL OR r.workspace_id = $1)
  AND ((r.state = 'awaiting' AND r.expires_at >= $2) OR (r.state <> 'awaiting' AND r.decided_at >= $2))
ORDER BY CASE WHEN r.state = 'awaiting' AND r.expires_at > $3 THEN 0 ELSE 1 END,
  r.created_at DESC, r.action_id DESC
LIMIT $4`
	rows, err := l.pool.Query(ctx, q, l.workspaceID, pgTime(since), pgTime(l.now()), limit)
	if err != nil {
		return nil, fmt.Errorf("capability ledger: list: %w", err)
	}
	defer rows.Close()
	var out []StoredApproval
	for rows.Next() {
		rec, err := scanPGApproval(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("capability ledger: list: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("capability ledger: list: %w", err)
	}
	return out, nil
}

// WithDecisionTx implements ApprovalLedger.
func (l *PGApprovalLedger) WithDecisionTx(ctx context.Context, fn func(DecisionTx) error) error {
	err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error { return fn(&pgDecisionTx{l: l, tx: tx}) })
	if err != nil {
		return fmt.Errorf("capability ledger: decision: %w", err)
	}
	return nil
}

// PruneOlderThan implements ApprovalLedger and scheduler.PrunerStore.
func (l *PGApprovalLedger) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := l.pool.Exec(ctx, `DELETE FROM action_approval_requests WHERE created_at < $1`, pgTime(cutoff))
	if err != nil {
		return 0, fmt.Errorf("capability ledger: prune: %w", err)
	}
	return tag.RowsAffected(), nil
}

type pgDecisionTx struct {
	l  *PGApprovalLedger
	tx pgx.Tx
}

// CreateTask implements TxWriter. [F1224-293]
func (d *pgDecisionTx) CreateTask(ctx context.Context, p gtd.CreateTaskParams) (uuid.UUID, error) {
	task, err := d.l.gtd.WithTx(d.tx).CreateTask(ctx, p)
	if err != nil {
		return uuid.Nil, fmt.Errorf("capability ledger: %w", err)
	}
	return task.ID, nil
}

// Lock implements DecisionTx: concurrent decisions on one proposal queue here.
// [F1224-294]
func (d *pgDecisionTx) Lock(ctx context.Context, actionID uuid.UUID) (StoredApproval, error) {
	const q = pgApprovalSelect + `WHERE r.action_id = $1 AND ($2::uuid IS NULL OR r.workspace_id = $2)
FOR UPDATE OF r`
	rec, err := scanPGApproval(d.tx.QueryRow(ctx, q, actionID, d.l.workspaceID).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredApproval{}, ErrApprovalNotFound
	}
	if err != nil {
		return StoredApproval{}, fmt.Errorf("capability ledger: lock: %w", err)
	}
	return rec, nil
}

// Consume implements DecisionTx.
func (d *pgDecisionTx) Consume(ctx context.Context, approvalID uuid.UUID, b policy.ApprovalBinding) error {
	if err := policy.NewPGApprovalStore(d.tx, d.l.now).Consume(ctx, approvalID, b); err != nil {
		return fmt.Errorf("capability ledger: %w", err)
	}
	return nil
}

// MarkExecuted implements DecisionTx.
func (d *pgDecisionTx) MarkExecuted(ctx context.Context, actionID, taskID uuid.UUID, at time.Time) error {
	return d.mark(ctx, actionID, StateExecuted, &taskID, at)
}

// MarkRejected implements DecisionTx.
func (d *pgDecisionTx) MarkRejected(ctx context.Context, actionID uuid.UUID, at time.Time) error {
	return d.mark(ctx, actionID, StateRejected, nil, at)
}

func (d *pgDecisionTx) mark(
	ctx context.Context, actionID uuid.UUID, state ApprovalState, resultID *uuid.UUID, at time.Time,
) error {
	tag, err := d.tx.Exec(ctx,
		`UPDATE action_approval_requests SET state = $2, result_id = $3, decided_at = $4
WHERE action_id = $1 AND state = 'awaiting'`,
		actionID, string(state), resultID, pgTime(at))
	if err != nil {
		return fmt.Errorf("capability ledger: mark: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("capability ledger: mark: %w", ErrAlreadyDecided)
	}
	return nil
}

// Audit implements DecisionTx.
func (d *pgDecisionTx) Audit(
	ctx context.Context, actionID uuid.UUID, s Status, errorCode string, finishedAt *time.Time,
) error {
	var finished pgtype.Timestamptz
	if finishedAt != nil {
		finished = pgTime(*finishedAt)
	}
	err := pgOneActionRow(d.tx.Exec(ctx,
		`UPDATE runtime_actions SET status = $2, error_code = $3, finished_at = $4 WHERE id = $1`,
		actionID, string(s), pgtype.Text{String: errorCode, Valid: errorCode != ""}, finished))
	if err != nil {
		return fmt.Errorf("capability ledger: audit: %w", err)
	}
	return nil
}

func scanPGApproval(scan func(...any) error) (StoredApproval, error) {
	var (
		rec         StoredApproval
		args, state string
	)
	if err := scan(&rec.ActionID, &rec.ApprovalID, &rec.PresenceSessionID, &rec.Capability, &rec.CapabilityVersion,
		&args, &rec.Binding.TargetHash, &state, &rec.ResultID, &rec.CreatedAt, &rec.ExpiresAt, &rec.DecidedAt,
		&rec.Binding.PrincipalKind, &rec.Binding.PrincipalID); err != nil {
		return rec, fmt.Errorf("scan: %w", err)
	}
	rec.ArgsJSON, rec.State = []byte(args), ApprovalState(state)
	rec.Binding.Capability, rec.Binding.CapabilityVersion = rec.Capability, rec.CapabilityVersion
	rec.CreatedAt, rec.ExpiresAt = rec.CreatedAt.UTC(), rec.ExpiresAt.UTC()
	if rec.DecidedAt != nil {
		decided := rec.DecidedAt.UTC()
		rec.DecidedAt = &decided
	}
	return rec, nil
}
