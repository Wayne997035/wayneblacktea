package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// RunHistoryStore is the SQLite runtime.RunHistoryStore. The Postgres twin is
// runtime.PGRunHistoryStore. SQLite has one connection, so every method closes
// its rows before the next query is sent. [F1224-565]
type RunHistoryStore struct {
	db *DB
}

var _ runtime.RunHistoryStore = (*RunHistoryStore)(nil)

// NewRunHistoryStore reads the runs of d's workspace.
func NewRunHistoryStore(d *DB) *RunHistoryStore {
	return &RunHistoryStore{db: d}
}

// A run with no workspace belongs to this one: the conversation writes none.
const runHistoryListSQL = `SELECT r.id, r.trigger_type, r.status, COALESCE(r.finish_reason, ''),
    COALESCE(r.error_code, ''), r.started_at
FROM runtime_runs r
WHERE (?1 IS NULL OR r.workspace_id IS NULL OR r.workspace_id = ?1)
  AND (?2 IS NULL OR (r.started_at <= ?2 AND (r.started_at < ?2 OR r.id < ?3)))
  AND CASE ?4
    WHEN 'failed' THEN r.status = 'failed'
    WHEN 'denied' THEN EXISTS (SELECT 1 FROM runtime_actions a WHERE a.run_id = r.id AND a.status = 'denied')
    WHEN 'awaiting' THEN EXISTS (SELECT 1 FROM runtime_actions a
      JOIN action_approval_requests q ON q.action_id = a.id
      WHERE a.run_id = r.id AND q.state = 'awaiting' AND q.expires_at > ?5)
    ELSE 1 END
ORDER BY r.started_at DESC, r.id DESC
LIMIT ?6`

const runHistorySpansSQL = `SELECT run_id, span_type, started_at, finished_at, metadata_json
FROM trace_spans
WHERE run_id IN (SELECT value FROM json_each(?1))
ORDER BY run_id, sequence`

const runHistoryActionsSQL = `SELECT a.run_id, a.capability, a.status, COALESCE(a.error_code, ''),
    COALESCE(q.state, ''), q.expires_at
FROM runtime_actions a LEFT JOIN action_approval_requests q ON q.action_id = a.id
WHERE a.run_id IN (SELECT value FROM json_each(?1))
ORDER BY a.started_at, a.id`

// ListRuns implements runtime.RunHistoryStore.
func (s *RunHistoryStore) ListRuns(ctx context.Context, q runtime.RunQuery) ([]runtime.RunRow, error) {
	var before, beforeID sql.NullString
	if q.Before != nil {
		before = sql.NullString{String: rtTime(q.Before.StartedAt), Valid: true}
		beforeID = sql.NullString{String: q.Before.ID.String(), Valid: true}
	}
	var out []runtime.RunRow
	err := s.each(ctx, func(scan func(...any) error) error {
		var (
			r           runtime.RunRow
			id, started string
			err         error
		)
		if err = scan(&id, &r.TriggerType, &r.Status, &r.FinishReason, &r.ErrorCode, &started); err != nil {
			return err
		}
		if r.ID, err = uuid.Parse(id); err != nil {
			return fmt.Errorf("parse run id: %w", err)
		}
		if r.StartedAt, err = rtParseTime(started); err != nil {
			return err
		}
		out = append(out, r)
		return nil
	}, runHistoryListSQL, s.db.workspaceArg(), before, beforeID, q.Filter, rtTime(q.Now), q.Limit)
	return out, errWrap("RunHistoryStore.ListRuns", err)
}

// ListSpans implements runtime.RunHistoryStore.
func (s *RunHistoryStore) ListSpans(ctx context.Context, runIDs []uuid.UUID) ([]runtime.SpanRow, error) {
	ids, err := json.Marshal(runIDs)
	if err != nil {
		return nil, errWrap("RunHistoryStore.ListSpans", err)
	}
	var out []runtime.SpanRow
	err = s.each(ctx, func(scan func(...any) error) error {
		var (
			r                               runtime.SpanRow
			id, started, finished, metadata string
			err                             error
		)
		if err = scan(&id, &r.Type, &started, &finished, &metadata); err != nil {
			return err
		}
		if r.RunID, err = uuid.Parse(id); err != nil {
			return fmt.Errorf("parse run id: %w", err)
		}
		if r.StartedAt, err = rtParseTime(started); err != nil {
			return err
		}
		if r.FinishedAt, err = rtParseTime(finished); err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(metadata), &r.Metadata); err != nil {
			return fmt.Errorf("unmarshal span metadata: %w", err)
		}
		out = append(out, r)
		return nil
	}, runHistorySpansSQL, string(ids))
	return out, errWrap("RunHistoryStore.ListSpans", err)
}

// ListActions implements runtime.RunHistoryStore.
func (s *RunHistoryStore) ListActions(ctx context.Context, runIDs []uuid.UUID) ([]runtime.ActionRow, error) {
	ids, err := json.Marshal(runIDs)
	if err != nil {
		return nil, errWrap("RunHistoryStore.ListActions", err)
	}
	var out []runtime.ActionRow
	err = s.each(ctx, func(scan func(...any) error) error {
		var (
			r       runtime.ActionRow
			id      string
			expires sql.NullString
			err     error
		)
		if err = scan(&id, &r.Capability, &r.Status, &r.ErrorCode, &r.ApprovalState, &expires); err != nil {
			return err
		}
		if r.RunID, err = uuid.Parse(id); err != nil {
			return fmt.Errorf("parse run id: %w", err)
		}
		if expires.Valid {
			if r.ExpiresAt, err = rtParseTime(expires.String); err != nil {
				return err
			}
		}
		out = append(out, r)
		return nil
	}, runHistoryActionsSQL, string(ids))
	return out, errWrap("RunHistoryStore.ListActions", err)
}

// each runs q and hands every row's Scan to row; the rows are closed on return.
func (s *RunHistoryStore) each(
	ctx context.Context, row func(scan func(...any) error) error, q string, args ...any,
) error {
	rows, err := s.db.SqlConn().QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("rows: %w", err)
	}
	return nil
}
