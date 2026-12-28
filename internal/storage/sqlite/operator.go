package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/operator"
	"github.com/google/uuid"
)

// OperatorStore is the SQLite operator.Store. The Postgres twin is
// operator.PGStore; this is the dual-backend seam of ADR 0003. The database has
// one connection, so a transaction is the row lock. [F1224-590]
type OperatorStore struct {
	db          *DB
	workspaceID uuid.UUID
}

var _ operator.Store = (*OperatorStore)(nil)

// NewOperatorStore returns the store of one workspace; nil means uuid.Nil.
func NewOperatorStore(d *DB, workspaceID *uuid.UUID) *OperatorStore {
	s := &OperatorStore{db: d}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

const sqliteSelectState = `SELECT o.id, o.key,
    s.lifecycle, s.failure_streak, s.next_run_at, s.backoff_until, s.run_token, s.run_trigger,
    s.run_started_at, s.lease_until, s.cursor_json, s.last_started_at, s.last_finished_at,
    s.last_success_at, s.last_failure_at, s.last_outcome, s.last_error_code, s.last_run_id,
    s.last_proposals, s.last_cost_micro_usd, s.spend_day, s.spend_micro_usd, s.last_dry_run_json, s.updated_at
FROM operator_state s JOIN operators o ON o.id = s.operator_id
WHERE o.workspace_id = ?`

// operatorNulls holds the columns that need converting after a scan.
type operatorNulls struct {
	nextRun, backoff, runToken, runStarted, lease   sql.NullString
	lastStarted, lastFinished, lastOK, lastFail     sql.NullString
	lastRunID, dryRun                               sql.NullString
	lifecycle, trigger, outcome, cursor, id, update string
}

func scanOperator(scan func(...any) error) (operator.Record, error) {
	var r operator.Record
	var n operatorNulls
	st := &r.State
	err := scan(&n.id, &r.Key,
		&n.lifecycle, &st.FailureStreak, &n.nextRun, &n.backoff, &n.runToken, &n.trigger,
		&n.runStarted, &n.lease, &n.cursor, &n.lastStarted, &n.lastFinished,
		&n.lastOK, &n.lastFail, &n.outcome, &st.LastErrorCode, &n.lastRunID,
		&st.LastProposals, &st.LastCostMicroUSD, &st.SpendDay, &st.SpendMicroUSD, &n.dryRun, &n.update)
	if err != nil {
		return operator.Record{}, fmt.Errorf("scan operator: %w", err)
	}
	st.Lifecycle, st.RunTrigger = operator.Lifecycle(n.lifecycle), operator.Trigger(n.trigger)
	st.LastOutcome = operator.Outcome(n.outcome)
	if err := n.decode(&r); err != nil {
		return operator.Record{}, err
	}
	return r, nil
}

func (n operatorNulls) decode(r *operator.Record) error {
	st := &r.State
	id, err := uuid.Parse(n.id)
	if err != nil {
		return fmt.Errorf("parse operator id: %w", err)
	}
	r.ID = id
	err = errors.Join(
		rtParseTimePtr(n.nextRun, &st.NextRunAt),
		rtParseTimePtr(n.backoff, &st.BackoffUntil),
		rtParseUUIDPtr(n.runToken, &st.RunToken),
		rtParseTimePtr(n.runStarted, &st.RunStartedAt),
		rtParseTimePtr(n.lease, &st.LeaseUntil),
		rtParseTimePtr(n.lastStarted, &st.LastStartedAt),
		rtParseTimePtr(n.lastFinished, &st.LastFinishedAt),
		rtParseTimePtr(n.lastOK, &st.LastSuccessAt),
		rtParseTimePtr(n.lastFail, &st.LastFailureAt),
		rtParseUUIDPtr(n.lastRunID, &st.LastRunID),
		json.Unmarshal([]byte(n.cursor), &st.Cursor),
	)
	if err != nil {
		return fmt.Errorf("decode operator: %w", err)
	}
	if n.dryRun.Valid {
		if err := json.Unmarshal([]byte(n.dryRun.String), &st.LastDryRun); err != nil {
			return fmt.Errorf("decode dry run: %w", err)
		}
	}
	st.UpdatedAt, err = rtParseTime(n.update)
	return err
}

// inTx commits only when fn returns nil.
func (s *OperatorStore) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.SqlConn().BeginTx(ctx, nil)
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

// Sync implements operator.Store.
func (s *OperatorStore) Sync(
	ctx context.Context, ms []operator.Manifest, now time.Time, initial func(operator.Manifest) operator.State,
) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, m := range ms {
			if err := s.syncOne(ctx, tx, m, now, initial(m)); err != nil {
				return fmt.Errorf("%s: %w", m.Key, err)
			}
		}
		return nil
	})
	return errWrap("OperatorStore.Sync", err)
}

func (s *OperatorStore) syncOne(ctx context.Context, tx *sql.Tx, m operator.Manifest, now time.Time, st operator.State) error {
	manifest, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	id := operator.RowID(s.workspaceID, m.Key).String()
	_, err = tx.ExecContext(ctx, `INSERT INTO operators (id, workspace_id, key, version, manifest_json, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?6)
ON CONFLICT (workspace_id, key) DO UPDATE SET
    version = excluded.version, manifest_json = excluded.manifest_json, updated_at = excluded.updated_at`,
		id, s.workspaceID.String(), m.Key, m.Version, string(manifest), rtTime(now))
	if err != nil {
		return fmt.Errorf("put operator: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO operator_state (operator_id, lifecycle, next_run_at, updated_at)
VALUES (?, ?, ?, ?) ON CONFLICT (operator_id) DO NOTHING`,
		id, string(st.Lifecycle), rtTimePtr(st.NextRunAt), rtTime(st.UpdatedAt))
	if err != nil {
		return fmt.Errorf("put state: %w", err)
	}
	return nil
}

// List implements operator.Store.
func (s *OperatorStore) List(ctx context.Context) ([]operator.Record, error) {
	rows, err := s.db.SqlConn().QueryContext(ctx, sqliteSelectState+` ORDER BY o.key`, s.workspaceID.String())
	if err != nil {
		return nil, errWrap("OperatorStore.List", err)
	}
	defer func() { _ = rows.Close() }()

	var out []operator.Record
	for rows.Next() {
		r, err := scanOperator(rows.Scan)
		if err != nil {
			return nil, errWrap("OperatorStore.List", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("OperatorStore.List", err)
	}
	return out, nil
}

// Update implements operator.Store. An error from fn is returned as it is.
func (s *OperatorStore) Update(ctx context.Context, key string, fn func(*operator.State) error) error {
	var refused error
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, sqliteSelectState+` AND o.key = ?`, s.workspaceID.String(), key)
		r, err := scanOperator(row.Scan)
		if errors.Is(err, sql.ErrNoRows) {
			refused = operator.ErrUnknownOperator
			return refused
		}
		if err != nil {
			return err
		}
		if refused = fn(&r.State); refused != nil {
			return refused
		}
		return writeOperatorState(ctx, tx, r)
	})
	if refused != nil {
		return refused
	}
	return errWrap("OperatorStore.Update", err)
}

func writeOperatorState(ctx context.Context, tx *sql.Tx, r operator.Record) error {
	st := r.State
	cursor, err := json.Marshal(append([]string{}, st.Cursor...))
	if err != nil {
		return fmt.Errorf("encode cursor: %w", err)
	}
	var dryRun sql.NullString
	if st.LastDryRun != nil {
		body, err := json.Marshal(st.LastDryRun)
		if err != nil {
			return fmt.Errorf("encode dry run: %w", err)
		}
		dryRun = sql.NullString{String: string(body), Valid: true}
	}
	_, err = tx.ExecContext(ctx, `UPDATE operator_state SET
    lifecycle = ?, failure_streak = ?, next_run_at = ?, backoff_until = ?, run_token = ?,
    run_trigger = ?, run_started_at = ?, lease_until = ?, cursor_json = ?, last_started_at = ?,
    last_finished_at = ?, last_success_at = ?, last_failure_at = ?, last_outcome = ?,
    last_error_code = ?, last_run_id = ?, last_proposals = ?, last_cost_micro_usd = ?,
    spend_day = ?, spend_micro_usd = ?, last_dry_run_json = ?, updated_at = ?
WHERE operator_id = ?`,
		string(st.Lifecycle), st.FailureStreak, rtTimePtr(st.NextRunAt), rtTimePtr(st.BackoffUntil), rtUUIDPtr(st.RunToken),
		string(st.RunTrigger), rtTimePtr(st.RunStartedAt), rtTimePtr(st.LeaseUntil), string(cursor), rtTimePtr(st.LastStartedAt),
		rtTimePtr(st.LastFinishedAt), rtTimePtr(st.LastSuccessAt), rtTimePtr(st.LastFailureAt), string(st.LastOutcome),
		st.LastErrorCode, rtUUIDPtr(st.LastRunID), st.LastProposals, st.LastCostMicroUSD,
		st.SpendDay, st.SpendMicroUSD, dryRun, rtTime(st.UpdatedAt), r.ID.String())
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}
