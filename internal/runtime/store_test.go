package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/internal/scheduler"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/internal/storage/sqlite"
	"github.com/google/uuid"
)

// [F1127-35] Both implementations must satisfy the scheduler's pruner
// contract. The assertions live here because internal/scheduler imports
// internal/storage/sqlite, which imports internal/runtime.
var (
	_ scheduler.PrunerStore = (*runtime.Store)(nil)
	_ scheduler.PrunerStore = (*wbtsqlite.RuntimeStore)(nil)
)

const sentinelFinalOutput = "SENTINEL_FINAL_OUTPUT_9f3a7c"

// backend bundles one store with the raw-SQL probes the shared cases need.
type backend struct {
	name  string
	store runtime.StoreIface
	// rawBudget returns the budget_json column text of a run.
	rawBudget func(t *testing.T, id uuid.UUID) string
	// count returns the number of rows in runtime_runs or runtime_turns.
	count func(t *testing.T, table string) int
	// sameUsage compares a stored usage_json with the persisted input.
	sameUsage func(want, got string) bool
}

func openRuntimeSQLite(t *testing.T) backend {
	t.Helper()
	ctx := context.Background()
	d, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return backend{
		name:  "sqlite",
		store: wbtsqlite.NewRuntimeStore(d),
		rawBudget: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			var s string
			if err := d.QueryRowContext(ctx, `SELECT budget_json FROM runtime_runs WHERE id = ?`, id.String()).Scan(&s); err != nil {
				t.Fatalf("raw budget_json: %v", err)
			}
			return s
		},
		count: func(t *testing.T, table string) int {
			t.Helper()
			var n int
			var q string
			switch table {
			case "runtime_runs":
				q = `SELECT COUNT(*) FROM runtime_runs`
			case "runtime_turns":
				q = `SELECT COUNT(*) FROM runtime_turns`
			default:
				t.Fatalf("unknown table %q", table)
			}
			if err := d.QueryRowContext(ctx, q).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			return n
		},
		sameUsage: func(want, got string) bool { return want == got },
	}
}

// fullRun returns a run with every persisted field set to a distinct non-zero
// value. Timestamps are millisecond-aligned so a read-back must equal it.
func fullRun(status runtime.Status) runtime.Run {
	ws, presence, work, operator := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	started := time.Date(2026, 11, 20, 10, 0, 0, 123_000_000, time.UTC)
	finished := started.Add(5*time.Second + 456*time.Millisecond)
	return runtime.Run{
		ID:                uuid.New(),
		WorkspaceID:       &ws,
		Trigger:           runtime.Trigger{Type: "user_intent", Ref: "discord:msg-42"},
		Principal:         runtime.Principal{Kind: "human", ID: "wayne"},
		PresenceSessionID: &presence,
		WorkSessionID:     &work,
		OperatorID:        &operator,
		Status:            status,
		Budget: runtime.Budget{
			MaxTurns:          7,
			MaxToolCalls:      11,
			MaxDuration:       93 * time.Second,
			MaxCostMicroUSD:   12345,
			MaxExternalWrites: 3,
		},
		ContextDigest: "sha256:ctx",
		StartedAt:     started,
		FinishedAt:    &finished,
		FinishReason:  runtime.FinishReason("stop"),
		ErrorCode:     "E_TEST",
	}
}

// typicalRun is the shape most runs have after slice 3e: no error code, no
// presence / work-session / operator ids.
func typicalRun() runtime.Run {
	started := time.Date(2026, 11, 20, 11, 0, 0, 250_000_000, time.UTC)
	finished := started.Add(2 * time.Second)
	ws := uuid.New()
	return runtime.Run{
		ID:           uuid.New(),
		WorkspaceID:  &ws,
		Trigger:      runtime.Trigger{Type: "operator", Ref: ""},
		Principal:    runtime.Principal{Kind: "agent", ID: "operator-1"},
		Status:       runtime.StatusCompleted,
		Budget:       runtime.Budget{MaxTurns: 12},
		StartedAt:    started,
		FinishedAt:   &finished,
		FinishReason: runtime.FinishReason("stop"),
		ErrorCode:    "",
	}
}

func requireRunEqual(t *testing.T, want runtime.Run, got *runtime.Run) {
	t.Helper()
	if got == nil {
		t.Fatalf("GetByID returned nil run")
	}
	if !reflect.DeepEqual(want, *got) {
		t.Fatalf("run mismatch\nwant: %+v\n got: %+v", want, *got)
	}
}

// runPersistRunCases is the shared body of the two PersistRun tests.
// [F1127-30] [F1127-32] [F1127-33]
func runPersistRunCases(t *testing.T, b backend) {
	t.Helper()
	// [F1127-30] every Status value, including 'cancelled' from slice 3e,
	// must be accepted by the CHECK and read back.
	for _, st := range []runtime.Status{
		runtime.StatusRunning, runtime.StatusCompleted, runtime.StatusFailed, runtime.StatusCancelled,
	} {
		t.Run("status_"+string(st), func(t *testing.T) { checkStatusRoundTrip(t, b, st) })
	}
	t.Run("all_fields_round_trip", func(t *testing.T) { checkAllFieldsRoundTrip(t, b) })
	t.Run("get_missing_run_is_not_found", func(t *testing.T) {
		_, err := b.store.GetByID(context.Background(), uuid.New())
		if !errors.Is(err, runtime.ErrRunNotFound) {
			t.Fatalf("want ErrRunNotFound, got %v", err)
		}
	})
	t.Run("final_output_not_persisted", func(t *testing.T) { checkFinalOutputNotPersisted(t, b) })
}

func checkStatusRoundTrip(t *testing.T, b backend, st runtime.Status) {
	t.Helper()
	ctx := context.Background()
	want := fullRun(st)
	if err := b.store.PersistRun(ctx, want); err != nil {
		t.Fatalf("PersistRun(%s): %v", st, err)
	}
	got, err := b.store.GetByID(ctx, want.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	requireRunEqual(t, want, got)
}

// [F1127-32] 16 columns all set; the Budget struct compares with ==.
func checkAllFieldsRoundTrip(t *testing.T, b backend) {
	t.Helper()
	ctx := context.Background()
	want := fullRun(runtime.StatusCompleted)
	if err := b.store.PersistRun(ctx, want); err != nil {
		t.Fatalf("PersistRun: %v", err)
	}
	got, err := b.store.GetByID(ctx, want.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Budget != want.Budget {
		t.Fatalf("budget mismatch: want %+v got %+v", want.Budget, got.Budget)
	}
	if got.OperatorID == nil || got.WorkSessionID == nil || got.PresenceSessionID == nil || got.WorkspaceID == nil {
		t.Fatalf("pointer ids lost: %+v", got)
	}
	requireRunEqual(t, want, got)
}

// [F1127-33] FinalOutput / HadCapabilityWrite are never persisted, and must
// not be smuggled into budget_json either.
func checkFinalOutputNotPersisted(t *testing.T, b backend) {
	t.Helper()
	ctx := context.Background()
	in := fullRun(runtime.StatusCompleted)
	in.FinalOutput = sentinelFinalOutput
	in.HadCapabilityWrite = true
	if err := b.store.PersistRun(ctx, in); err != nil {
		t.Fatalf("PersistRun: %v", err)
	}
	got, err := b.store.GetByID(ctx, in.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.FinalOutput != "" || got.HadCapabilityWrite {
		t.Fatalf("in-memory-only fields came back: %q %v", got.FinalOutput, got.HadCapabilityWrite)
	}
	raw := b.rawBudget(t, in.ID)
	for _, bad := range []string{"SENTINEL", "FinalOutput", "HadCapabilityWrite"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("budget_json contains %q: %s", bad, raw)
		}
	}
	if !strings.Contains(raw, "MaxExternalWrites") {
		t.Fatalf("budget_json lost MaxExternalWrites: %s", raw)
	}
}

func newTurn(runID uuid.UUID, seq int) runtime.Turn {
	started := time.Date(2026, 11, 20, 10, 0, seq%60, 500_000_000, time.UTC)
	finished := started.Add(time.Second)
	return runtime.Turn{
		ID:            uuid.New(),
		RunID:         runID,
		Sequence:      seq,
		ModelProvider: "anthropic",
		ModelID:       "claude-opus-5",
		InputDigest:   "sha256:in",
		OutputDigest:  "sha256:out",
		StartedAt:     started,
		FinishedAt:    &finished,
		FinishReason:  runtime.FinishReason("stop"),
	}
}

// runPersistTurnCases is the shared body of the two PersistTurn tests.
// [F1127-31]
func runPersistTurnCases(t *testing.T, b backend) {
	t.Helper()
	t.Run("provider_model_and_usage_round_trip", func(t *testing.T) { checkTurnRoundTrip(t, b) })
	t.Run("empty_usage_is_stored_as_empty_object", func(t *testing.T) {
		ctx := context.Background()
		runID := uuid.New()
		if err := b.store.PersistTurn(ctx, newTurn(runID, 1), ""); err != nil {
			t.Fatalf("PersistTurn with empty usage must succeed: %v", err)
		}
		got, err := b.store.ListTurnsByRun(ctx, runID)
		if err != nil || len(got) != 1 {
			t.Fatalf("ListTurnsByRun: %v %+v", err, got)
		}
		if got[0].UsageJSON != "{}" {
			t.Fatalf("empty usage must read back as {}, got %q", got[0].UsageJSON)
		}
	})
	t.Run("invalid_usage_json_is_rejected_and_not_stored", func(t *testing.T) {
		checkTurnRejected(t, b, newTurn(uuid.New(), 1), "not json", runtime.ErrInvalidUsageJSON)
	})
	t.Run("out_of_range_sequence_is_rejected_and_not_stored", func(t *testing.T) {
		checkTurnRejected(t, b, newTurn(uuid.New(), -1), "{}", runtime.ErrInvalidTurnSequence)
		checkTurnRejected(t, b, newTurn(uuid.New(), math.MaxInt32+1), "{}", runtime.ErrInvalidTurnSequence)
	})
}

func checkTurnRoundTrip(t *testing.T, b backend) {
	t.Helper()
	ctx := context.Background()
	const usage = `{"input_tokens":120,"output_tokens":45}`
	runID := uuid.New()
	t2, t1 := newTurn(runID, 2), newTurn(runID, 1)
	// Insert out of order: ListTurnsByRun must sort by sequence.
	if err := b.store.PersistTurn(ctx, t2, `{"input_tokens":1}`); err != nil {
		t.Fatalf("PersistTurn 2: %v", err)
	}
	if err := b.store.PersistTurn(ctx, t1, usage); err != nil {
		t.Fatalf("PersistTurn 1: %v", err)
	}
	got, err := b.store.ListTurnsByRun(ctx, runID)
	if err != nil {
		t.Fatalf("ListTurnsByRun: %v", err)
	}
	if len(got) != 2 || got[0].Sequence != 1 || got[1].Sequence != 2 {
		t.Fatalf("want 2 turns ordered 1,2 got %+v", got)
	}
	if !reflect.DeepEqual(got[0].Turn, t1) {
		t.Fatalf("turn mismatch\nwant: %+v\n got: %+v", t1, got[0].Turn)
	}
	if got[0].ModelProvider != "anthropic" || got[0].ModelID != "claude-opus-5" {
		t.Fatalf("provider/model not persisted: %+v", got[0].Turn)
	}
	if !b.sameUsage(usage, got[0].UsageJSON) {
		t.Fatalf("usage not persisted: want %s got %s", usage, got[0].UsageJSON)
	}
}

func checkTurnRejected(t *testing.T, b backend, turn runtime.Turn, usage string, want error) {
	t.Helper()
	ctx := context.Background()
	if err := b.store.PersistTurn(ctx, turn, usage); !errors.Is(err, want) {
		t.Fatalf("want %v, got %v", want, err)
	}
	got, err := b.store.ListTurnsByRun(ctx, turn.RunID)
	if err != nil || len(got) != 0 {
		t.Fatalf("rejected turn must not be stored: %v %+v", err, got)
	}
}

// runPruneCases is the shared body of the two prune tests. The tables must be
// empty on entry. [F1127-35]
func runPruneCases(t *testing.T, b backend) {
	t.Helper()
	ctx := context.Background()
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	old := cutoff.Add(-48 * time.Hour)
	fresh := cutoff.Add(48 * time.Hour)

	oldRun := fullRun(runtime.StatusCompleted)
	oldRun.StartedAt = old
	freshRun := fullRun(runtime.StatusCompleted)
	freshRun.StartedAt = fresh
	for _, r := range []runtime.Run{oldRun, freshRun} {
		if err := b.store.PersistRun(ctx, r); err != nil {
			t.Fatalf("PersistRun: %v", err)
		}
	}
	turn := func(runID uuid.UUID, seq int, at time.Time) runtime.Turn {
		return runtime.Turn{ID: uuid.New(), RunID: runID, Sequence: seq, StartedAt: at}
	}
	orphanRunID := uuid.New() // no runtime_runs row has this id
	turns := []runtime.Turn{
		turn(oldRun.ID, 1, old),     // old run + old turn: deleted
		turn(freshRun.ID, 1, fresh), // new run + new turn: kept
		turn(orphanRunID, 1, old),   // orphan old turn: deleted by its own started_at
		turn(freshRun.ID, 2, old),   // run new, turn old: deleted by its own started_at
		turn(oldRun.ID, 2, fresh),   // run old, turn new: kept (turn is judged alone)
	}
	for _, tr := range turns {
		if err := b.store.PersistTurn(ctx, tr, ""); err != nil {
			t.Fatalf("PersistTurn: %v", err)
		}
	}

	n, err := b.store.PruneOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	// 1 old run + 3 old turns (old/old, orphan, fresh-run/old-turn).
	if n != 4 {
		t.Fatalf("PruneOlderThan returned %d, want 4 (1 run + 3 turns)", n)
	}
	verifyPruned(t, b, oldRun.ID, freshRun.ID)
}

func verifyPruned(t *testing.T, b backend, oldID, freshID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	if got := b.count(t, "runtime_runs"); got != 1 {
		t.Fatalf("runtime_runs left %d, want 1", got)
	}
	if got := b.count(t, "runtime_turns"); got != 2 {
		t.Fatalf("runtime_turns left %d, want 2", got)
	}
	if _, err := b.store.GetByID(ctx, freshID); err != nil {
		t.Fatalf("fresh run must survive: %v", err)
	}
	if _, err := b.store.GetByID(ctx, oldID); !errors.Is(err, runtime.ErrRunNotFound) {
		t.Fatalf("old run must be gone, got %v", err)
	}
	kept, err := b.store.ListTurnsByRun(ctx, freshID)
	if err != nil || len(kept) != 1 || kept[0].Sequence != 1 {
		t.Fatalf("fresh run's new turn must survive alone: %v %+v", err, kept)
	}
	keptOld, err := b.store.ListTurnsByRun(ctx, oldID)
	if err != nil || len(keptOld) != 1 || keptOld[0].Sequence != 2 {
		t.Fatalf("new turn of an old run must survive: %v %+v", err, keptOld)
	}
}

// [F1127-30] [F1127-32] [F1127-33]
func TestRuntimeStore_SQLite_PersistRun(t *testing.T) {
	runPersistRunCases(t, openRuntimeSQLite(t))
}

// [F1127-31]
func TestRuntimeStore_SQLite_PersistTurn_RecordsProviderAndUsage(t *testing.T) {
	runPersistTurnCases(t, openRuntimeSQLite(t))
}

// [F1127-35]
func TestRuntimeStore_SQLite_PruneOlderThan_DeletesRunsAndTurns(t *testing.T) {
	runPruneCases(t, openRuntimeSQLite(t))
}

// [F1127-34] [F1127-38] [F1127-39] The same Run written to both backends must
// read back identical; both must reject what the CHECK constraints forbid.
func TestRuntimeStore_DualBackendParity(t *testing.T) {
	pg := openRuntimePostgres(t) // skips under -short
	sq := openRuntimeSQLite(t)

	t.Run("sub_millisecond_timestamps_read_back_identical", func(t *testing.T) { checkParitySubMillisecond(t, sq, pg) })
	t.Run("typical_run", func(t *testing.T) { checkParityTypicalRun(t, sq, pg) })
	t.Run("unknown_trigger_type_errors_on_both", func(t *testing.T) {
		in := typicalRun()
		in.Trigger.Type = "not_a_trigger"
		requireBothReject(t, sq, pg, in)
	})
	t.Run("unknown_status_errors_on_both", func(t *testing.T) {
		in := typicalRun()
		in.Status = runtime.Status("paused")
		requireBothReject(t, sq, pg, in)
	})
	t.Run("budget_json_identical_keys", func(t *testing.T) {
		in := fullRun(runtime.StatusFailed)
		_, _ = persistAndReadBoth(t, sq, pg, in)
		var a, c map[string]any
		if err := json.Unmarshal([]byte(sq.rawBudget(t, in.ID)), &a); err != nil {
			t.Fatalf("sqlite budget json: %v", err)
		}
		if err := json.Unmarshal([]byte(pg.rawBudget(t, in.ID)), &c); err != nil {
			t.Fatalf("postgres budget json: %v", err)
		}
		if !reflect.DeepEqual(a, c) {
			t.Fatalf("budget_json differs: %v vs %v", a, c)
		}
	})
}

func persistAndReadBoth(t *testing.T, sq, pg backend, r runtime.Run) (gotSQ, gotPG *runtime.Run) {
	t.Helper()
	ctx := context.Background()
	if err := sq.store.PersistRun(ctx, r); err != nil {
		t.Fatalf("sqlite PersistRun: %v", err)
	}
	if err := pg.store.PersistRun(ctx, r); err != nil {
		t.Fatalf("postgres PersistRun: %v", err)
	}
	gotSQ, err := sq.store.GetByID(ctx, r.ID)
	if err != nil {
		t.Fatalf("sqlite GetByID: %v", err)
	}
	gotPG, err = pg.store.GetByID(ctx, r.ID)
	if err != nil {
		t.Fatalf("postgres GetByID: %v", err)
	}
	return gotSQ, gotPG
}

// [F1127-34] sub-millisecond input: both backends hold milliseconds.
func checkParitySubMillisecond(t *testing.T, sq, pg backend) {
	t.Helper()
	in := fullRun(runtime.StatusCompleted)
	in.StartedAt = time.Date(2026, 11, 20, 10, 0, 0, 123_456_789, time.UTC)
	fin := in.StartedAt.Add(5*time.Second + 987_654_321*time.Nanosecond)
	in.FinishedAt = &fin
	in.FinalOutput = sentinelFinalOutput
	in.HadCapabilityWrite = true
	gotSQ, gotPG := persistAndReadBoth(t, sq, pg, in)
	if !reflect.DeepEqual(gotSQ, gotPG) {
		t.Fatalf("backends diverge\nsqlite:   %+v\npostgres: %+v", *gotSQ, *gotPG)
	}
	want := in
	want.StartedAt = in.StartedAt.Truncate(time.Millisecond)
	wantFin := fin.Truncate(time.Millisecond)
	want.FinishedAt = &wantFin
	want.FinalOutput, want.HadCapabilityWrite = "", false
	requireRunEqual(t, want, gotSQ)
	if gotSQ.Turns != nil || gotPG.Turns != nil {
		t.Fatalf("GetByID must not load Turns")
	}
}

// [F1127-39] the common post-3e shape: empty ErrorCode, nil ids.
func checkParityTypicalRun(t *testing.T, sq, pg backend) {
	t.Helper()
	in := typicalRun()
	gotSQ, gotPG := persistAndReadBoth(t, sq, pg, in)
	requireRunEqual(t, in, gotSQ)
	requireRunEqual(t, in, gotPG)
	if gotSQ.OperatorID != nil || gotSQ.PresenceSessionID != nil || gotSQ.WorkSessionID != nil {
		t.Fatalf("NULL ids must read back nil: %+v", gotSQ)
	}
}

// [F1127-38] CHECK constraints behave the same on both backends.
func requireBothReject(t *testing.T, sq, pg backend, in runtime.Run) {
	t.Helper()
	ctx := context.Background()
	if err := sq.store.PersistRun(ctx, in); err == nil {
		t.Fatalf("sqlite accepted %+v", in)
	}
	if err := pg.store.PersistRun(ctx, in); err == nil {
		t.Fatalf("postgres accepted %+v", in)
	}
}
