package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	"github.com/google/uuid"
)

// RuntimeStore is the SQLite implementation of runtime.StoreIface for the
// runtime_runs and runtime_turns tables (trace_spans through TraceStore). The
// Postgres twin is runtime.Store.
// (The scheduler.PrunerStore assertion lives in internal/runtime's tests:
// internal/scheduler imports this package, so it cannot be imported here.)
type RuntimeStore struct {
	db    *DB
	spans *TraceStore
}

var _ runtime.StoreIface = (*RuntimeStore)(nil)

// NewRuntimeStore returns a RuntimeStore backed by an open SQLite DB.
func NewRuntimeStore(d *DB) *RuntimeStore {
	return &RuntimeStore{db: d, spans: NewTraceStore(d)}
}

// InsertSpans implements runtime.StoreIface. [F1223-44]
func (s *RuntimeStore) InsertSpans(ctx context.Context, spans []trace.Span) error {
	return s.spans.InsertSpans(ctx, spans)
}

// rtTime [F1127-34] truncates to milliseconds in UTC (Postgres twin: pgTime) and formats
// with the fixed-width layout, so TEXT comparison equals time order.
func rtTime(t time.Time) string {
	return t.UTC().Truncate(time.Millisecond).Format(sqliteTimestampLayout)
}

func rtTimePtr(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: rtTime(*t), Valid: true}
}

func rtUUIDPtr(id *uuid.UUID) sql.NullString {
	if id == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: id.String(), Valid: true}
}

func rtParseUUIDPtr(v sql.NullString, dst **uuid.UUID) error {
	if !v.Valid {
		*dst = nil
		return nil
	}
	id, err := uuid.Parse(v.String)
	if err != nil {
		return fmt.Errorf("parse uuid %q: %w", v.String, err)
	}
	*dst = &id
	return nil
}

func rtParseTime(s string) (time.Time, error) {
	t, err := time.Parse(sqliteTimestampLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", s, err)
	}
	return t.UTC(), nil
}

func rtParseTimePtr(v sql.NullString, dst **time.Time) error {
	if !v.Valid {
		*dst = nil
		return nil
	}
	t, err := rtParseTime(v.String)
	if err != nil {
		return err
	}
	*dst = &t
	return nil
}

// PersistRun implements runtime.StoreIface. [F1127-30] [F1127-33]
// budget_json is the Budget struct only; FinalOutput / HadCapabilityWrite are
// never written.
func (s *RuntimeStore) PersistRun(ctx context.Context, r runtime.Run) error {
	if err := runtime.ValidateRunText(r); err != nil {
		return errWrap("RuntimeStore.PersistRun", err)
	}
	budget, err := json.Marshal(r.Budget)
	if err != nil {
		return errWrap("RuntimeStore.PersistRun", err)
	}
	const q = `INSERT INTO runtime_runs (
    id, workspace_id, trigger_type, trigger_ref, principal_kind, principal_id,
    presence_session_id, work_session_id, operator_id, status, budget_json,
    context_digest, started_at, finished_at, finish_reason, error_code
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	err = s.db.ExecContext(ctx, q,
		r.ID.String(), rtUUIDPtr(r.WorkspaceID), r.Trigger.Type, r.Trigger.Ref,
		r.Principal.Kind, r.Principal.ID,
		rtUUIDPtr(r.PresenceSessionID), rtUUIDPtr(r.WorkSessionID), rtUUIDPtr(r.OperatorID),
		string(r.Status), string(budget), r.ContextDigest,
		rtTime(r.StartedAt), rtTimePtr(r.FinishedAt),
		nullableStr(string(r.FinishReason)), nullableStr(r.ErrorCode),
	)
	return errWrap("RuntimeStore.PersistRun", err)
}

// GetByID implements runtime.StoreIface. [F1127-32] [F1127-39] NULL ids read
// back as nil pointers, NULL text as "".
func (s *RuntimeStore) GetByID(ctx context.Context, id uuid.UUID) (*runtime.Run, error) {
	const q = `SELECT id, workspace_id, trigger_type, trigger_ref, principal_kind, principal_id,
    presence_session_id, work_session_id, operator_id, status, budget_json,
    context_digest, started_at, finished_at, finish_reason, error_code
FROM runtime_runs WHERE id = ?`
	var (
		rowID, trigType, trigRef, pKind, pID, status, budgetJSON, digest, started string
		ws, presence, workSess, operator, finished, finishReason, errorCode       sql.NullString
	)
	err := s.db.QueryRowContext(ctx, q, id.String()).Scan(
		&rowID, &ws, &trigType, &trigRef, &pKind, &pID,
		&presence, &workSess, &operator, &status, &budgetJSON,
		&digest, &started, &finished, &finishReason, &errorCode,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errWrap("RuntimeStore.GetByID", fmt.Errorf("run %s: %w", id, runtime.ErrRunNotFound))
		}
		return nil, errWrap("RuntimeStore.GetByID", err)
	}
	run := &runtime.Run{
		Trigger:       runtime.Trigger{Type: trigType, Ref: trigRef},
		Principal:     runtime.Principal{Kind: pKind, ID: pID},
		Status:        runtime.Status(status),
		ContextDigest: digest,
		FinishReason:  runtime.FinishReason(finishReason.String),
		ErrorCode:     errorCode.String,
	}
	if run.ID, err = uuid.Parse(rowID); err != nil {
		return nil, errWrap("RuntimeStore.GetByID", err)
	}
	for _, step := range []error{
		rtParseUUIDPtr(ws, &run.WorkspaceID),
		rtParseUUIDPtr(presence, &run.PresenceSessionID),
		rtParseUUIDPtr(workSess, &run.WorkSessionID),
		rtParseUUIDPtr(operator, &run.OperatorID),
		rtParseTimePtr(finished, &run.FinishedAt),
	} {
		if step != nil {
			return nil, errWrap("RuntimeStore.GetByID", step)
		}
	}
	if err = json.Unmarshal([]byte(budgetJSON), &run.Budget); err != nil {
		return nil, errWrap("RuntimeStore.GetByID", fmt.Errorf("unmarshal budget: %w", err))
	}
	if run.StartedAt, err = rtParseTime(started); err != nil {
		return nil, errWrap("RuntimeStore.GetByID", err)
	}
	return run, nil
}

// PruneOlderThan implements runtime.StoreIface (and scheduler.PrunerStore).
// [F1127-35] Each table is judged by its own started_at; a turn does not need
// its run to exist. cutoff is formatted with the same fixed-width layout as
// the stored values. [F1223-47] [F1223-70] Spans go first, in two statements:
// the expired ones, then those of a run that is about to go. If either fails no
// run or turn is deleted. [F1224-21] Expired runtime_actions go next; if that
// fails no run or turn is deleted either.
func (s *RuntimeStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	c := rtTime(cutoff)
	conn := s.db.SqlConn()
	spanRes, err := conn.ExecContext(ctx, `DELETE FROM trace_spans WHERE started_at < ?`, c)
	if err != nil {
		return 0, errWrap("RuntimeStore.PruneOlderThan trace spans", err)
	}
	spans, err := spanRes.RowsAffected()
	if err != nil {
		return 0, errWrap("RuntimeStore.PruneOlderThan trace spans", err)
	}
	orphanRes, err := conn.ExecContext(ctx, `DELETE FROM trace_spans
WHERE run_id IN (SELECT id FROM runtime_runs WHERE started_at < ?)`, c)
	if err != nil {
		return spans, errWrap("RuntimeStore.PruneOlderThan trace spans of expired runs", err)
	}
	orphaned, err := orphanRes.RowsAffected()
	if err != nil {
		return spans, errWrap("RuntimeStore.PruneOlderThan trace spans of expired runs", err)
	}
	spans += orphaned
	actionRes, err := conn.ExecContext(ctx, `DELETE FROM runtime_actions WHERE started_at < ?`, c) // [F1224-21]
	if err != nil {
		return spans, errWrap("RuntimeStore.PruneOlderThan actions", err)
	}
	actions, err := actionRes.RowsAffected()
	if err != nil {
		return spans, errWrap("RuntimeStore.PruneOlderThan actions", err)
	}
	runRes, err := conn.ExecContext(ctx, `DELETE FROM runtime_runs WHERE started_at < ?`, c)
	if err != nil {
		return spans + actions, errWrap("RuntimeStore.PruneOlderThan runs", err)
	}
	runs, err := runRes.RowsAffected()
	if err != nil {
		return spans + actions, errWrap("RuntimeStore.PruneOlderThan runs", err)
	}
	turnRes, err := conn.ExecContext(ctx, `DELETE FROM runtime_turns WHERE started_at < ?`, c)
	if err != nil {
		return spans + actions + runs, errWrap("RuntimeStore.PruneOlderThan turns", err)
	}
	turns, err := turnRes.RowsAffected()
	if err != nil {
		return spans + actions + runs, errWrap("RuntimeStore.PruneOlderThan turns", err)
	}
	return spans + actions + runs + turns, nil
}

// PersistTurn implements runtime.StoreIface. [F1127-31] usageJSON "" is stored
// as "{}"; text runtime.ValidateUsageJSON rejects is not stored, so SQLite
// accepts exactly what Postgres JSONB accepts.
func (s *RuntimeStore) PersistTurn(ctx context.Context, t runtime.Turn, usageJSON string) error {
	if err := runtime.ValidateTurnText(t); err != nil {
		return errWrap("RuntimeStore.PersistTurn", err)
	}
	if usageJSON == "" {
		usageJSON = "{}"
	}
	if err := runtime.ValidateUsageJSON(usageJSON); err != nil {
		return errWrap("RuntimeStore.PersistTurn", err)
	}
	if t.Sequence < 0 || t.Sequence > math.MaxInt32 {
		return runtime.ErrInvalidTurnSequence
	}
	id := t.ID
	if id == uuid.Nil {
		id = uuid.New()
	}
	const q = `INSERT INTO runtime_turns (
    id, run_id, sequence, model_provider, model_id, input_digest, output_digest,
    started_at, finished_at, finish_reason, usage_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	err := s.db.ExecContext(ctx, q,
		id.String(), t.RunID.String(), t.Sequence, t.ModelProvider, t.ModelID,
		t.InputDigest, t.OutputDigest, rtTime(t.StartedAt), rtTimePtr(t.FinishedAt),
		nullableStr(string(t.FinishReason)), usageJSON,
	)
	return errWrap("RuntimeStore.PersistTurn", err)
}

// ListTurnsByRun implements runtime.StoreIface.
func (s *RuntimeStore) ListTurnsByRun(ctx context.Context, runID uuid.UUID) ([]runtime.TurnRecord, error) {
	const q = `SELECT id, run_id, sequence, model_provider, model_id, input_digest, output_digest,
    started_at, finished_at, finish_reason, usage_json
FROM runtime_turns WHERE run_id = ? ORDER BY sequence ASC, started_at ASC`
	rows, err := s.db.SqlConn().QueryContext(ctx, q, runID.String())
	if err != nil {
		return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
	}
	defer func() { _ = rows.Close() }()

	out := []runtime.TurnRecord{}
	for rows.Next() {
		var (
			idS, runS, provider, modelID, inDigest, outDigest, started, usage string
			seq                                                               int
			finished, finishReason                                            sql.NullString
		)
		if err := rows.Scan(&idS, &runS, &seq, &provider, &modelID, &inDigest, &outDigest,
			&started, &finished, &finishReason, &usage); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		rec := runtime.TurnRecord{}
		if rec.UsageJSON, err = runtime.NormalizeUsageJSON(usage); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		rec.Sequence = seq
		rec.ModelProvider, rec.ModelID = provider, modelID
		rec.InputDigest, rec.OutputDigest = inDigest, outDigest
		rec.FinishReason = runtime.FinishReason(finishReason.String)
		if rec.ID, err = uuid.Parse(idS); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		if rec.RunID, err = uuid.Parse(runS); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		if rec.StartedAt, err = rtParseTime(started); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		if err = rtParseTimePtr(finished, &rec.FinishedAt); err != nil {
			return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("RuntimeStore.ListTurnsByRun", err)
	}
	return out, nil
}
