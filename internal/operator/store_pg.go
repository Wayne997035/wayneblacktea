package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore is the Postgres Store; the SQLite twin is sqlite.OperatorStore. It is
// the dual-backend seam of ADR 0003. [F1224-590]
type PGStore struct {
	pool        *pgxpool.Pool
	workspaceID uuid.UUID
}

var _ Store = (*PGStore)(nil)

// NewPGStore returns the store of one workspace; nil means uuid.Nil.
func NewPGStore(pool *pgxpool.Pool, workspaceID *uuid.UUID) *PGStore {
	s := &PGStore{pool: pool}
	if workspaceID != nil {
		s.workspaceID = *workspaceID
	}
	return s
}

const pgSelectState = `SELECT o.id, o.key,
    s.lifecycle, s.failure_streak, s.next_run_at, s.backoff_until, s.run_token, s.run_trigger,
    s.run_started_at, s.lease_until, s.cursor_json, s.last_started_at, s.last_finished_at,
    s.last_success_at, s.last_failure_at, s.last_outcome, s.last_error_code, s.last_run_id,
    s.last_proposals, s.last_cost_micro_usd, s.spend_day, s.spend_micro_usd, s.last_dry_run_json, s.updated_at
FROM operator_state s JOIN operators o ON o.id = s.operator_id
WHERE o.workspace_id = $1`

// pgStamp is the precision both backends store: UTC milliseconds.
func pgStamp(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	out := t.UTC().Truncate(time.Millisecond)
	return &out
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	out := t.UTC()
	return &out
}

func pgScanRecord(row pgx.Row) (Record, error) {
	var (
		r              Record
		st             = &r.State
		cursor, dryRun []byte
	)
	err := row.Scan(&r.ID, &r.Key,
		&st.Lifecycle, &st.FailureStreak, &st.NextRunAt, &st.BackoffUntil, &st.RunToken, &st.RunTrigger,
		&st.RunStartedAt, &st.LeaseUntil, &cursor, &st.LastStartedAt, &st.LastFinishedAt,
		&st.LastSuccessAt, &st.LastFailureAt, &st.LastOutcome, &st.LastErrorCode, &st.LastRunID,
		&st.LastProposals, &st.LastCostMicroUSD, &st.SpendDay, &st.SpendMicroUSD, &dryRun, &st.UpdatedAt)
	if err != nil {
		return Record{}, fmt.Errorf("scan operator: %w", err)
	}
	for _, t := range []**time.Time{
		&st.NextRunAt, &st.BackoffUntil, &st.RunStartedAt, &st.LeaseUntil,
		&st.LastStartedAt, &st.LastFinishedAt, &st.LastSuccessAt, &st.LastFailureAt,
	} {
		*t = utcPtr(*t)
	}
	st.UpdatedAt = st.UpdatedAt.UTC()
	if err := json.Unmarshal(cursor, &st.Cursor); err != nil {
		return Record{}, fmt.Errorf("decode cursor: %w", err)
	}
	if dryRun != nil {
		if err := json.Unmarshal(dryRun, &st.LastDryRun); err != nil {
			return Record{}, fmt.Errorf("decode dry run: %w", err)
		}
	}
	return r, nil
}

// Sync implements Store.
func (s *PGStore) Sync(ctx context.Context, ms []Manifest, now time.Time, initial func(Manifest) State) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, m := range ms {
			if err := s.syncOne(ctx, tx, m, now, initial(m)); err != nil {
				return fmt.Errorf("%s: %w", m.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("operator: sync: %w", err)
	}
	return nil
}

func (s *PGStore) syncOne(ctx context.Context, tx pgx.Tx, m Manifest, now time.Time, st State) error {
	manifest, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	id := RowID(s.workspaceID, m.Key)
	stamp := pgStamp(&now)
	_, err = tx.Exec(ctx, `INSERT INTO operators (id, workspace_id, key, version, manifest_json, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6)
ON CONFLICT (workspace_id, key) DO UPDATE SET
    version = EXCLUDED.version, manifest_json = EXCLUDED.manifest_json, updated_at = EXCLUDED.updated_at`,
		id, s.workspaceID, m.Key, m.Version, manifest, stamp)
	if err != nil {
		return fmt.Errorf("put operator: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO operator_state (operator_id, lifecycle, next_run_at, updated_at)
VALUES ($1, $2, $3, $4) ON CONFLICT (operator_id) DO NOTHING`,
		id, st.Lifecycle, pgStamp(st.NextRunAt), pgStamp(&st.UpdatedAt))
	if err != nil {
		return fmt.Errorf("put state: %w", err)
	}
	return nil
}

// List implements Store.
func (s *PGStore) List(ctx context.Context) ([]Record, error) {
	rows, err := s.pool.Query(ctx, pgSelectState+` ORDER BY o.key`, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("operator: list: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Record, error) { return pgScanRecord(row) })
	if err != nil {
		return nil, fmt.Errorf("operator: list: %w", err)
	}
	return out, nil
}

// Update implements Store: the row is locked from the read to the commit.
func (s *PGStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("operator: update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit
	r, err := pgScanRecord(tx.QueryRow(ctx, pgSelectState+` AND o.key = $2 FOR UPDATE OF s`, s.workspaceID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnknownOperator
	}
	if err != nil {
		return fmt.Errorf("operator: update: %w", err)
	}
	if err := fn(&r.State); err != nil {
		return err
	}
	if err := pgWrite(ctx, tx, r); err != nil {
		return fmt.Errorf("operator: update: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("operator: update: %w", err)
	}
	return nil
}

func pgWrite(ctx context.Context, tx pgx.Tx, r Record) error {
	st := r.State
	cursor, err := json.Marshal(append([]string{}, st.Cursor...))
	if err != nil {
		return fmt.Errorf("encode cursor: %w", err)
	}
	var dryRun []byte // nil stores NULL
	if st.LastDryRun != nil {
		if dryRun, err = json.Marshal(st.LastDryRun); err != nil {
			return fmt.Errorf("encode dry run: %w", err)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE operator_state SET
    lifecycle = $2, failure_streak = $3, next_run_at = $4, backoff_until = $5, run_token = $6,
    run_trigger = $7, run_started_at = $8, lease_until = $9, cursor_json = $10, last_started_at = $11,
    last_finished_at = $12, last_success_at = $13, last_failure_at = $14, last_outcome = $15,
    last_error_code = $16, last_run_id = $17, last_proposals = $18, last_cost_micro_usd = $19,
    spend_day = $20, spend_micro_usd = $21, last_dry_run_json = $22, updated_at = $23
WHERE operator_id = $1`,
		r.ID, st.Lifecycle, st.FailureStreak, pgStamp(st.NextRunAt), pgStamp(st.BackoffUntil), st.RunToken,
		st.RunTrigger, pgStamp(st.RunStartedAt), pgStamp(st.LeaseUntil), cursor, pgStamp(st.LastStartedAt),
		pgStamp(st.LastFinishedAt), pgStamp(st.LastSuccessAt), pgStamp(st.LastFailureAt), st.LastOutcome,
		st.LastErrorCode, st.LastRunID, st.LastProposals, st.LastCostMicroUSD,
		st.SpendDay, st.SpendMicroUSD, dryRun, pgStamp(&st.UpdatedAt))
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}
