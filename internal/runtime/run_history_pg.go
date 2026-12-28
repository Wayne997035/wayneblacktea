package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
)

// PGRunHistoryStore is the Postgres RunHistoryStore. The SQLite twin is
// sqlite.RunHistoryStore. [F1224-565]
type PGRunHistoryStore struct {
	dbtx        db.DBTX
	workspaceID *uuid.UUID
}

var _ RunHistoryStore = (*PGRunHistoryStore)(nil)

// NewPGRunHistoryStore reads the runs of workspaceID; nil reads every run.
func NewPGRunHistoryStore(dbtx db.DBTX, workspaceID *uuid.UUID) *PGRunHistoryStore {
	return &PGRunHistoryStore{dbtx: dbtx, workspaceID: workspaceID}
}

// A run with no workspace belongs to this one: the conversation writes none.
const pgRunHistoryListSQL = `SELECT r.id, r.trigger_type, r.status, COALESCE(r.finish_reason, ''),
    COALESCE(r.error_code, ''), r.started_at
FROM runtime_runs r
WHERE ($1::uuid IS NULL OR r.workspace_id IS NULL OR r.workspace_id = $1)
  AND ($2::timestamptz IS NULL OR (r.started_at <= $2 AND (r.started_at < $2 OR r.id < $3::uuid)))
  AND CASE $4::text
    WHEN 'failed' THEN r.status = 'failed'
    WHEN 'denied' THEN EXISTS (SELECT 1 FROM runtime_actions a WHERE a.run_id = r.id AND a.status = 'denied')
    WHEN 'awaiting' THEN EXISTS (SELECT 1 FROM runtime_actions a
      JOIN action_approval_requests q ON q.action_id = a.id
      WHERE a.run_id = r.id AND q.state = 'awaiting' AND q.expires_at > $5)
    ELSE TRUE END
ORDER BY r.started_at DESC, r.id DESC
LIMIT $6`

const pgRunHistorySpansSQL = `SELECT run_id, span_type, started_at, finished_at, metadata_json
FROM trace_spans
WHERE run_id = ANY($1)
ORDER BY run_id, sequence`

const pgRunHistoryActionsSQL = `SELECT a.run_id, a.capability, a.status, COALESCE(a.error_code, ''),
    COALESCE(q.state, ''), q.expires_at
FROM runtime_actions a LEFT JOIN action_approval_requests q ON q.action_id = a.id
WHERE a.run_id = ANY($1)
ORDER BY a.started_at, a.id`

// ListRuns implements RunHistoryStore.
func (s *PGRunHistoryStore) ListRuns(ctx context.Context, q RunQuery) ([]RunRow, error) {
	var (
		before   pgtype.Timestamptz
		beforeID *uuid.UUID
	)
	if q.Before != nil {
		before, beforeID = pgTime(q.Before.StartedAt), &q.Before.ID
	}
	rows, err := s.dbtx.Query(ctx, pgRunHistoryListSQL,
		s.workspaceID, before, beforeID, q.Filter, pgTime(q.Now), q.Limit)
	if err != nil {
		return nil, fmt.Errorf("run history store: list runs: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunRow, error) {
		var r RunRow
		if err := row.Scan(&r.ID, &r.TriggerType, &r.Status, &r.FinishReason, &r.ErrorCode, &r.StartedAt); err != nil {
			return r, fmt.Errorf("scan run: %w", err)
		}
		r.StartedAt = r.StartedAt.UTC()
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("run history store: list runs: %w", err)
	}
	return out, nil
}

// ListSpans implements RunHistoryStore.
func (s *PGRunHistoryStore) ListSpans(ctx context.Context, runIDs []uuid.UUID) ([]SpanRow, error) {
	rows, err := s.dbtx.Query(ctx, pgRunHistorySpansSQL, runIDs)
	if err != nil {
		return nil, fmt.Errorf("run history store: list spans: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SpanRow, error) {
		var (
			r        SpanRow
			metadata []byte
		)
		if err := row.Scan(&r.RunID, &r.Type, &r.StartedAt, &r.FinishedAt, &metadata); err != nil {
			return r, fmt.Errorf("scan span: %w", err)
		}
		if err := json.Unmarshal(metadata, &r.Metadata); err != nil {
			return r, fmt.Errorf("unmarshal span metadata: %w", err)
		}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("run history store: list spans: %w", err)
	}
	return out, nil
}

// ListActions implements RunHistoryStore.
func (s *PGRunHistoryStore) ListActions(ctx context.Context, runIDs []uuid.UUID) ([]ActionRow, error) {
	rows, err := s.dbtx.Query(ctx, pgRunHistoryActionsSQL, runIDs)
	if err != nil {
		return nil, fmt.Errorf("run history store: list actions: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActionRow, error) {
		var (
			r       ActionRow
			expires *time.Time
		)
		err := row.Scan(&r.RunID, &r.Capability, &r.Status, &r.ErrorCode, &r.ApprovalState, &expires)
		if err != nil {
			return r, fmt.Errorf("scan action: %w", err)
		}
		if expires != nil {
			r.ExpiresAt = expires.UTC()
		}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("run history store: list actions: %w", err)
	}
	return out, nil
}
