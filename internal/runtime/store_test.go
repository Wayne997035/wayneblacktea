package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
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
	// explainTurnsPrune returns the query-plan text of the runtime_turns
	// retention DELETE.
	explainTurnsPrune func(t *testing.T) string
}

// checkTurnsPruneUsesStartedAtIndex asserts the retention DELETE on
// runtime_turns is served by the started_at index, not a full scan.
func checkTurnsPruneUsesStartedAtIndex(t *testing.T, b backend) {
	t.Helper()
	plan := b.explainTurnsPrune(t)
	t.Logf("%s: runtime_turns prune plan:\n%s", b.name, plan)
	if !strings.Contains(plan, "idx_runtime_turns_started_at") {
		t.Errorf("%s: runtime_turns prune does not use idx_runtime_turns_started_at; plan:\n%s", b.name, plan)
	}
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
		explainTurnsPrune: func(t *testing.T) string {
			t.Helper()
			rows, err := d.SqlConn().QueryContext(ctx,
				"EXPLAIN QUERY PLAN DELETE FROM runtime_turns WHERE started_at < '2026-01-01T00:00:00.000000000Z'")
			if err != nil {
				t.Fatalf("explain turns prune: %v", err)
			}
			var details []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					_ = rows.Close()
					t.Fatalf("scan explain row: %v", err)
				}
				details = append(details, detail)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				t.Fatalf("explain rows: %v", err)
			}
			if err := rows.Close(); err != nil {
				t.Fatalf("close explain rows: %v", err)
			}
			return strings.Join(details, "\n")
		},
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
	t.Run("text_with_nul_rejected", func(t *testing.T) {
		// [F1204-04]
		in := typicalRun()
		in.Trigger.Ref = "a\x00b"
		if err := checkRunTextRejected(b, in); err != "" {
			t.Error(err)
		}
	})
	t.Run("text_with_invalid_utf8_rejected", func(t *testing.T) {
		// [F1204-04]
		in := typicalRun()
		in.Trigger.Ref = "a\xffb"
		if err := checkRunTextRejected(b, in); err != "" {
			t.Error(err)
		}
	})
}

// checkRunTextRejected persists in and returns "" when the store answered
// ErrInvalidText and wrote no row; otherwise it returns the failure text.
// It never calls t.Fatalf so both halves of a parity test always run.
// [F1204-04]
func checkRunTextRejected(b backend, in runtime.Run) string {
	ctx := context.Background()
	err := b.store.PersistRun(ctx, in)
	if !errors.Is(err, runtime.ErrInvalidText) {
		return fmt.Sprintf("%s: PersistRun want ErrInvalidText, got %v", b.name, err)
	}
	if _, gerr := b.store.GetByID(ctx, in.ID); !errors.Is(gerr, runtime.ErrRunNotFound) {
		return fmt.Sprintf("%s: rejected run must not be stored, GetByID got %v", b.name, gerr)
	}
	return ""
}

// checkTurnTextRejected is the Turn counterpart of checkRunTextRejected.
// [F1204-04]
func checkTurnTextRejected(b backend, in runtime.Turn) string {
	ctx := context.Background()
	err := b.store.PersistTurn(ctx, in, "")
	if !errors.Is(err, runtime.ErrInvalidText) {
		return fmt.Sprintf("%s: PersistTurn want ErrInvalidText, got %v", b.name, err)
	}
	got, lerr := b.store.ListTurnsByRun(ctx, in.RunID)
	if lerr != nil || len(got) != 0 {
		return fmt.Sprintf("%s: rejected turn must not be stored: %v %+v", b.name, lerr, got)
	}
	return ""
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
	t.Run("text_with_nul_rejected", func(t *testing.T) {
		// [F1204-04]
		in := newTurn(uuid.New(), 1)
		in.ModelID = "a\x00b"
		if err := checkTurnTextRejected(b, in); err != "" {
			t.Error(err)
		}
	})
	t.Run("text_with_invalid_utf8_rejected", func(t *testing.T) {
		// [F1204-04]
		in := newTurn(uuid.New(), 1)
		in.ModelID = "a\xffb"
		if err := checkTurnTextRejected(b, in); err != "" {
			t.Error(err)
		}
	})
	runUsageAcceptanceCases(t, b)
}

// runUsageAcceptanceCases: input json.Valid accepts but Postgres JSONB cannot
// hold (or the normalised read-back cannot parse) is rejected up front on
// both backends; look-alike input that is fine is accepted.
// [F1127-91] [F1127-92] [F1127-93] [F1127-94]
func runUsageAcceptanceCases(t *testing.T, b backend) {
	t.Helper()
	rejected := []struct{ name, usage string }{
		{"number_outside_float64_is_rejected", `{"input_tokens":1e400}`},
		{"nul_escape_is_rejected", `{"note":"a` + ju("0000") + `b"}`},
		{"nul_escape_in_key_is_rejected", `{"` + ju("0000") + `k":1}`},
		{"lone_surrogate_escape_is_rejected", `{"note":"` + ju("d800") + `"}`},
		{"lone_low_surrogate_escape_is_rejected", `{"note":"` + ju("dc00") + `"}`},
		{"high_surrogate_then_text_is_rejected", `{"note":"` + ju("d800") + `x"}`},
		{"high_surrogate_then_non_low_escape_is_rejected", `{"note":"` + ju("d800", "0041") + `"}`},
		{"high_surrogate_then_high_surrogate_is_rejected", `{"note":"` + ju("d800", "d800") + `"}`},
		{"high_surrogate_at_end_of_string_is_rejected", `{"note":"x` + ju("dbff") + `"}`},
		{"invalid_utf8_is_rejected", "{\"note\":\"\xff\"}"},
		// [F1127-95] numbers whose read-back value would differ.
		{"integer_beyond_float64_precision_is_rejected", `{"input_tokens":9007199254740993}`},
		{"large_integer_rounded_is_rejected", `{"input_tokens":12345678901234567890}`},
		{"underflow_to_zero_is_rejected", `{"cost":1e-400}`},
		{"decimal_beyond_float64_digits_is_rejected", `{"cost":0.1000000000000000055511151231257827}`},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			checkTurnRejected(t, b, newTurn(uuid.New(), 1), tc.usage, runtime.ErrInvalidUsageJSON)
		})
	}
	accepted := []struct{ name, usage string }{
		{"escaped_backslash_u0000_text_is_accepted", `{"note":"\\u0000"}`},
		{"surrogate_pair_is_accepted", `{"note":"` + ju("d83d", "de00") + `"}`},
		{"escaped_backslash_ud800_text_is_accepted", `{"note":"\\ud800"}`},
		// [F1127-95] numbers float64 holds exactly.
		{"largest_exact_integer_is_accepted", `{"input_tokens":9007199254740992}`},
		{"short_decimal_is_accepted", `{"cost":0.1}`},
		{"zero_spellings_are_accepted", `{"a":0,"b":-0,"c":0.0e5,"d":-0.000}`},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			runID := uuid.New()
			if err := b.store.PersistTurn(ctx, newTurn(runID, 1), tc.usage); err != nil {
				t.Fatalf("PersistTurn(%s) must succeed: %v", tc.usage, err)
			}
			got, err := b.store.ListTurnsByRun(ctx, runID)
			if err != nil || len(got) != 1 {
				t.Fatalf("ListTurnsByRun: %v %+v", err, got)
			}
		})
	}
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
	// usage is already in normalised form, so both backends return it byte for byte.
	if got[0].UsageJSON != usage {
		t.Fatalf("usage not persisted: want %s got %s", usage, got[0].UsageJSON)
	}
}

// ju returns the JSON escapes \uXXXX for the given hex code units. They are
// assembled at run time so the source holds no literal escape that an editor
// or tool could decode into the character itself.
func ju(codes ...string) string {
	var b strings.Builder
	for _, c := range codes {
		b.WriteString(`\` + "u" + c)
	}
	return b.String()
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

func TestRuntimeStore_SQLite_TurnsPruneUsesStartedAtIndex(t *testing.T) {
	// [F1203-01] the 30-day turns prune must be index-served on SQLite.
	checkTurnsPruneUsesStartedAtIndex(t, openRuntimeSQLite(t))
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
	for _, tc := range []struct{ name, bad string }{
		{"text_with_nul_rejected_on_both_backends", "a\x00b"},
		{"text_with_invalid_utf8_rejected_on_both_backends", "a\xffb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// [F1204-04] each half reports on its own (Errorf, never Fatalf).
			run := typicalRun()
			run.Trigger.Ref = tc.bad
			turn := newTurn(uuid.New(), 1)
			turn.ModelID = tc.bad
			for _, b := range []backend{sq, pg} {
				if msg := checkRunTextRejected(b, run); msg != "" {
					t.Errorf("run: %s", msg)
				}
				if msg := checkTurnTextRejected(b, turn); msg != "" {
					t.Errorf("turn: %s", msg)
				}
			}
		})
	}
	t.Run("usage_json_reads_back_byte_identical", func(t *testing.T) { checkParityUsageJSON(t, sq, pg) })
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

// [F1127-90] The same usage input reads back byte-identical on both backends.
// want is the normalised form (keys sorted, no whitespace, no HTML escaping)
// where the decision fixes the spelling; number spelling is an implementation
// choice, so those rows assert parity and JSON value only (want "").
func checkParityUsageJSON(t *testing.T, sq, pg backend) {
	t.Helper()
	cases := []struct{ name, in, want string }{
		{
			"keys_sorted_whitespace_dropped",
			`{ "output_tokens": 45, "input_tokens": 120, "cache": {"z": 1, "a": 2} }`,
			`{"cache":{"a":2,"z":1},"input_tokens":120,"output_tokens":45}`,
		},
		{"array_order_kept", `[3, 1, 2]`, `[3,1,2]`},
		{"html_characters_not_escaped", `{"note": "café <b>&"}`, `{"note":"café <b>&"}`},
		{"top_level_null", ` null `, `null`},
		{"empty_input_is_empty_object", ``, `{}`},
		{"duplicate_key_last_wins", `{"a":1,"a":2}`, `{"a":2}`},
		{"surrogate_pair_decoded", `{"note":"` + ju("d83d", "de00") + `"}`, `{"note":"😀"}`},
		{"number_spellings", `{"n":1.0,"e":1e3,"f":1.5e-7,"m":9007199254740992}`, ``},
		{"negative_zero", `{"z":-0,"y":-0.0}`, ``},
	}
	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read := func(b backend) string {
				t.Helper()
				runID := uuid.New()
				if err := b.store.PersistTurn(ctx, newTurn(runID, 1), tc.in); err != nil {
					t.Fatalf("%s PersistTurn(%s): %v", b.name, tc.in, err)
				}
				got, err := b.store.ListTurnsByRun(ctx, runID)
				if err != nil || len(got) != 1 {
					t.Fatalf("%s ListTurnsByRun: %v %+v", b.name, err, got)
				}
				return got[0].UsageJSON
			}
			gotSQ, gotPG := read(sq), read(pg)
			if gotSQ != gotPG {
				t.Fatalf("backends diverge on %s\nsqlite:   %s\npostgres: %s", tc.in, gotSQ, gotPG)
			}
			if tc.want != "" && gotSQ != tc.want {
				t.Fatalf("usage %s read back %s, want %s", tc.in, gotSQ, tc.want)
			}
			if tc.want == "" {
				assertSameJSONValue(t, tc.in, gotSQ)
			}
		})
	}
}

// assertSameJSONValue: the normalised text decodes to the input's value.
func assertSameJSONValue(t *testing.T, in, got string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(in), &a); err != nil {
		t.Fatalf("decode input %s: %v", in, err)
	}
	if err := json.Unmarshal([]byte(got), &b); err != nil {
		t.Fatalf("decode read-back %s: %v", got, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("read-back %s is not the value of input %s", got, in)
	}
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
