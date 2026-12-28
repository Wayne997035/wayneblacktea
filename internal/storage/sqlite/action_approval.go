package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/google/uuid"
)

// ApprovalStore is the SQLite implementation of policy.ApprovalStore. The
// Postgres twin is policy.PGApprovalStore.
type ApprovalStore struct {
	db  *DB
	now func() time.Time
}

var _ policy.ApprovalStore = (*ApprovalStore)(nil)

// NewApprovalStore returns a store on an open SQLite DB. A nil now means
// time.Now.
func NewApprovalStore(d *DB, now func() time.Time) *ApprovalStore {
	if now == nil {
		now = time.Now
	}
	return &ApprovalStore{db: d, now: now}
}

// Create implements policy.ApprovalStore. [F1224-40]
func (s *ApprovalStore) Create(
	ctx context.Context, b policy.ApprovalBinding, expiresAt time.Time,
) (policy.ApprovalToken, error) {
	return s.create(ctx, s.db.SqlConn(), b, expiresAt)
}

// sqlExecer is what Create and Consume write through: the pool, or the caller's
// transaction. SQLite has one connection, so a caller holding a transaction
// MUST pass it or the statement waits forever. [F1224-298]
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *ApprovalStore) create(
	ctx context.Context, x sqlExecer, b policy.ApprovalBinding, expiresAt time.Time,
) (policy.ApprovalToken, error) {
	tok, err := policy.NewApprovalToken(b, expiresAt, s.now())
	if err != nil {
		return policy.ApprovalToken{}, errWrap("ApprovalStore.Create", err)
	}
	const q = `INSERT INTO action_approvals (
    id, capability, capability_version, target_hash, principal_kind, principal_id, expires_at, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	_, err = x.ExecContext(ctx, q,
		tok.ID.String(), tok.Capability, tok.CapabilityVersion, tok.TargetHash,
		tok.PrincipalKind, tok.PrincipalID, rtTime(tok.ExpiresAt), rtTime(tok.CreatedAt),
	)
	if err != nil {
		return policy.ApprovalToken{}, errWrap("ApprovalStore.Create", err)
	}
	return tok, nil
}

// Validate implements policy.ApprovalStore; it changes nothing. [F1224-47]
func (s *ApprovalStore) Validate(ctx context.Context, id uuid.UUID, b policy.ApprovalBinding) error {
	const q = `SELECT capability, capability_version, target_hash, principal_kind, principal_id,
    expires_at, consumed_at
FROM action_approvals WHERE id = ?`
	tok := policy.ApprovalToken{ID: id}
	var (
		expires  string
		consumed sql.NullString
	)
	err := s.db.QueryRowContext(ctx, q, id.String()).Scan(
		&tok.Capability, &tok.CapabilityVersion, &tok.TargetHash, &tok.PrincipalKind, &tok.PrincipalID,
		&expires, &consumed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.ErrApprovalRejected
	}
	if err != nil {
		return errWrap("ApprovalStore.Validate", err)
	}
	if tok.ExpiresAt, err = rtParseTime(expires); err != nil {
		return errWrap("ApprovalStore.Validate", err)
	}
	if err = rtParseTimePtr(consumed, &tok.ConsumedAt); err != nil {
		return errWrap("ApprovalStore.Validate", err)
	}
	return errWrap("ApprovalStore.Validate", policy.CheckApproval(tok, b, s.now()))
}

// Consume implements policy.ApprovalStore. One UPDATE decides; the timestamps
// are fixed-width TEXT, so comparison equals time order.
// [F1224-41] [F1224-42] [F1224-43] [F1224-44] [F1224-45] [F1224-46]
func (s *ApprovalStore) Consume(ctx context.Context, id uuid.UUID, b policy.ApprovalBinding) error {
	return s.consume(ctx, s.db.SqlConn(), id, b)
}

func (s *ApprovalStore) consume(ctx context.Context, x sqlExecer, id uuid.UUID, b policy.ApprovalBinding) error {
	if !b.Valid() {
		return policy.ErrApprovalRejected
	}
	const q = `UPDATE action_approvals SET consumed_at = ?
WHERE id = ?
  AND capability = ?
  AND capability_version = ?
  AND target_hash = ?
  AND principal_kind = ?
  AND principal_id = ?
  AND consumed_at IS NULL
  AND expires_at > ?`
	now := rtTime(s.now())
	res, err := x.ExecContext(ctx, q,
		now, id.String(), b.Capability, b.CapabilityVersion, b.TargetHash,
		b.PrincipalKind, b.PrincipalID, now,
	)
	if err != nil {
		return errWrap("ApprovalStore.Consume", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errWrap("ApprovalStore.Consume", err)
	}
	if n != 1 {
		return policy.ErrApprovalRejected
	}
	return nil
}

// PruneOlderThan deletes tokens that expired before cutoff. [F1224-48]
func (s *ApprovalStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.SqlConn().ExecContext(ctx,
		`DELETE FROM action_approvals WHERE expires_at < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("ApprovalStore.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errWrap("ApprovalStore.PruneOlderThan", err)
	}
	return n, nil
}
