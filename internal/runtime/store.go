package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrRunNotFound is returned by GetByID when no runtime_runs row has the id.
var ErrRunNotFound = errors.New("runtime: run not found")

// ErrInvalidUsageJSON is returned by PersistTurn when usageJSON is non-empty
// and ValidateUsageJSON rejects it: not JSON, or JSON that Postgres JSONB
// cannot hold or NormalizeUsageJSON cannot read back. Both backends reject it
// up front so SQLite (which would store any text) and Postgres behave the same.
var ErrInvalidUsageJSON = errors.New("runtime: usage json is not valid json")

// ErrInvalidTurnSequence is returned by PersistTurn when Sequence is outside
// 0..MaxInt32 (the Postgres INTEGER range); SQLite enforces the same bound so
// the two backends accept the same inputs.
var ErrInvalidTurnSequence = errors.New("runtime: turn sequence out of range")

// StoreIface persists runs and turns. The Postgres Store in this package and
// the SQLite RuntimeStore in internal/storage/sqlite both implement it.
//
// PruneOlderThan has exactly the signature of scheduler.PrunerStore; the
// compile-time assertions live in the test files because internal/scheduler
// imports internal/storage/sqlite, which imports this package.
type StoreIface interface {
	// PersistRun writes the run in one INSERT. FinalOutput, HadCapabilityWrite
	// and Turns are not persisted.
	PersistRun(ctx context.Context, r Run) error
	// GetByID reads a run back. Turns is always nil; use ListTurnsByRun.
	GetByID(ctx context.Context, id uuid.UUID) (*Run, error)
	// PruneOlderThan deletes trace spans, capability actions, then runs and
	// turns whose own started_at is before cutoff, and returns the total number
	// of rows removed from the four tables. A span also goes when its run does.
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
	// PersistTurn writes one turn; usageJSON is stored verbatim ("" -> "{}")
	// after ValidateUsageJSON accepts it.
	PersistTurn(ctx context.Context, t Turn, usageJSON string) error
	// ListTurnsByRun returns the run's turns ordered by Sequence, each with
	// its usage JSON in NormalizeUsageJSON form.
	ListTurnsByRun(ctx context.Context, runID uuid.UUID) ([]TurnRecord, error)
	// InsertSpans writes the trace spans of a run, all or nothing; every
	// implementation redacts them first (trace.Prepare). [F1223-44]
	InsertSpans(ctx context.Context, spans []trace.Span) error
}

// TurnRecord is a persisted Turn plus its usage_json column. Turn itself has
// no usage field (run.go is frozen for this slice), so the column travels
// beside it. UsageJSON is normalised on read, so the same input reads back
// byte-identical on both backends. [F1127-90]
type TurnRecord struct {
	Turn
	UsageJSON string
}

// Store is the Postgres implementation of StoreIface (sqlc wrapper).
type Store struct {
	q     *db.Queries
	spans *trace.Store
}

var _ StoreIface = (*Store)(nil)

// NewStore returns a Store backed by the given DBTX.
func NewStore(dbtx db.DBTX) *Store {
	return &Store{q: db.New(dbtx), spans: trace.NewStore(dbtx)}
}

// InsertSpans implements StoreIface. [F1223-44]
func (s *Store) InsertSpans(ctx context.Context, spans []trace.Span) error {
	if err := s.spans.InsertSpans(ctx, spans); err != nil {
		return fmt.Errorf("runtime store: %w", err)
	}
	return nil
}

// pgTime truncates to milliseconds in UTC so both backends hold the same
// precision [F1127-34] (SQLite is millisecond, Postgres TIMESTAMPTZ is microsecond).
func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC().Truncate(time.Millisecond), Valid: true}
}

func pgTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgTime(*t)
}

func pgUUIDPtr(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: [16]byte(*id), Valid: true}
}

func uuidPtrFromPg(v pgtype.UUID) *uuid.UUID {
	if !v.Valid {
		return nil
	}
	id := uuid.UUID(v.Bytes)
	return &id
}

func timePtrFromPg(v pgtype.Timestamptz) *time.Time {
	if !v.Valid {
		return nil
	}
	t := v.Time.UTC()
	return &t
}

// textOrNull maps "" to NULL; reads map NULL back to "". [F1127-39]
func textOrNull(s string) pgtype.Text {
	return pgtype.Text{String: s, Valid: s != ""}
}

// PersistRun implements StoreIface.
// [F1127-30] [F1127-33] budget_json is the Budget struct only; FinalOutput and
// HadCapabilityWrite are never written.
func (s *Store) PersistRun(ctx context.Context, r Run) error {
	// [F1204-04] reject NUL / invalid UTF-8 before any write, same sentinel as SQLite.
	if err := ValidateRunText(r); err != nil {
		return err
	}
	budget, err := json.Marshal(r.Budget)
	if err != nil {
		return fmt.Errorf("runtime store: marshal budget: %w", err)
	}
	_, err = s.q.CreateRuntimeRun(ctx, db.CreateRuntimeRunParams{
		ID:                r.ID,
		WorkspaceID:       pgUUIDPtr(r.WorkspaceID),
		TriggerType:       r.Trigger.Type,
		TriggerRef:        r.Trigger.Ref,
		PrincipalKind:     r.Principal.Kind,
		PrincipalID:       r.Principal.ID,
		PresenceSessionID: pgUUIDPtr(r.PresenceSessionID),
		WorkSessionID:     pgUUIDPtr(r.WorkSessionID),
		OperatorID:        pgUUIDPtr(r.OperatorID),
		Status:            string(r.Status),
		BudgetJson:        budget,
		ContextDigest:     r.ContextDigest,
		StartedAt:         pgTime(r.StartedAt),
		FinishedAt:        pgTimePtr(r.FinishedAt),
		FinishReason:      textOrNull(string(r.FinishReason)),
		ErrorCode:         textOrNull(r.ErrorCode),
	})
	if err != nil {
		return fmt.Errorf("runtime store: persist run: %w", err)
	}
	return nil
}

// GetByID implements StoreIface. [F1127-32] reads all 16 columns back.
func (s *Store) GetByID(ctx context.Context, id uuid.UUID) (*Run, error) {
	row, err := s.q.GetRuntimeRunByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("runtime store: get run %s: %w", id, ErrRunNotFound)
		}
		return nil, fmt.Errorf("runtime store: get run %s: %w", id, err)
	}
	var budget Budget
	if err := json.Unmarshal(row.BudgetJson, &budget); err != nil {
		return nil, fmt.Errorf("runtime store: unmarshal budget of run %s: %w", id, err)
	}
	return &Run{
		ID:                row.ID,
		WorkspaceID:       uuidPtrFromPg(row.WorkspaceID),
		Trigger:           Trigger{Type: row.TriggerType, Ref: row.TriggerRef},
		Principal:         Principal{Kind: row.PrincipalKind, ID: row.PrincipalID},
		PresenceSessionID: uuidPtrFromPg(row.PresenceSessionID),
		WorkSessionID:     uuidPtrFromPg(row.WorkSessionID),
		OperatorID:        uuidPtrFromPg(row.OperatorID),
		Status:            Status(row.Status),
		Budget:            budget,
		ContextDigest:     row.ContextDigest,
		StartedAt:         row.StartedAt.Time.UTC(),
		FinishedAt:        timePtrFromPg(row.FinishedAt),
		FinishReason:      FinishReason(row.FinishReason.String),
		ErrorCode:         row.ErrorCode.String,
	}, nil
}

// PruneOlderThan implements StoreIface (and scheduler.PrunerStore). [F1127-35]
// Each table is judged by its own started_at; a turn does not need its run.
// [F1223-47] [F1223-70] Spans go first, in two statements: the expired ones,
// then those of a run that is about to go. If either fails no run or turn is
// deleted, so no run loses the row its spans are found by. [F1224-21] Expired
// runtime_actions go next; if that fails no run or turn is deleted either.
func (s *Store) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	c := pgTime(cutoff)
	spans, err := s.q.DeleteTraceSpansOlderThan(ctx, c)
	if err != nil {
		return 0, fmt.Errorf("runtime store: prune trace spans: %w", err)
	}
	orphaned, err := s.q.DeleteTraceSpansOfExpiredRuns(ctx, c)
	if err != nil {
		return spans, fmt.Errorf("runtime store: prune trace spans of expired runs: %w", err)
	}
	spans += orphaned
	actions, err := s.q.DeleteRuntimeActionsOlderThan(ctx, c) // [F1224-21]
	if err != nil {
		return spans, fmt.Errorf("runtime store: prune actions: %w", err)
	}
	runs, err := s.q.DeleteRuntimeRunsOlderThan(ctx, c)
	if err != nil {
		return spans + actions, fmt.Errorf("runtime store: prune runs: %w", err)
	}
	turns, err := s.q.DeleteRuntimeTurnsOlderThan(ctx, c)
	if err != nil {
		return spans + actions + runs, fmt.Errorf("runtime store: prune turns: %w", err)
	}
	return spans + actions + runs + turns, nil
}

// PersistTurn implements StoreIface. [F1127-31] usageJSON "" is stored as "{}".
func (s *Store) PersistTurn(ctx context.Context, t Turn, usageJSON string) error {
	if err := ValidateTurnText(t); err != nil {
		return err
	}
	if usageJSON == "" {
		usageJSON = "{}"
	}
	if err := ValidateUsageJSON(usageJSON); err != nil {
		return err
	}
	if t.Sequence < 0 || t.Sequence > math.MaxInt32 {
		return ErrInvalidTurnSequence
	}
	id := t.ID
	if id == uuid.Nil {
		id = uuid.New()
	}
	_, err := s.q.CreateRuntimeTurn(ctx, db.CreateRuntimeTurnParams{
		ID:            id,
		RunID:         t.RunID,
		Sequence:      int32(t.Sequence), // range-checked above (G115)
		ModelProvider: t.ModelProvider,
		ModelID:       t.ModelID,
		InputDigest:   t.InputDigest,
		OutputDigest:  t.OutputDigest,
		StartedAt:     pgTime(t.StartedAt),
		FinishedAt:    pgTimePtr(t.FinishedAt),
		FinishReason:  textOrNull(string(t.FinishReason)),
		UsageJson:     []byte(usageJSON),
	})
	if err != nil {
		return fmt.Errorf("runtime store: persist turn: %w", err)
	}
	return nil
}

// ListTurnsByRun implements StoreIface.
func (s *Store) ListTurnsByRun(ctx context.Context, runID uuid.UUID) ([]TurnRecord, error) {
	rows, err := s.q.ListRuntimeTurnsByRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("runtime store: list turns: %w", err)
	}
	out := make([]TurnRecord, 0, len(rows))
	for _, r := range rows {
		usage, err := NormalizeUsageJSON(string(r.UsageJson))
		if err != nil {
			return nil, fmt.Errorf("runtime store: list turns: %w", err)
		}
		out = append(out, TurnRecord{
			Turn: Turn{
				ID:            r.ID,
				RunID:         r.RunID,
				Sequence:      int(r.Sequence),
				ModelProvider: r.ModelProvider,
				ModelID:       r.ModelID,
				InputDigest:   r.InputDigest,
				OutputDigest:  r.OutputDigest,
				StartedAt:     r.StartedAt.Time.UTC(),
				FinishedAt:    timePtrFromPg(r.FinishedAt),
				FinishReason:  FinishReason(r.FinishReason.String),
			},
			UsageJSON: usage,
		})
	}
	return out, nil
}
