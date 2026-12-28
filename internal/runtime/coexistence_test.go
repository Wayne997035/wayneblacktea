package runtime_test

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
)

// traceTables are the only tables a traced run may add rows to.
var traceTables = map[string]bool{"runtime_runs": true, "runtime_turns": true, "trace_spans": true}

type scriptedCaller struct{ err error }

func (c scriptedCaller) Generate(context.Context, runtime.GenerateRequest) (runtime.GenerateResponse, error) {
	if c.err != nil {
		return runtime.GenerateResponse{}, c.err
	}
	return runtime.GenerateResponse{Output: "hello", FinishReason: "stop"}, nil
}

// noisyStore also logs an activity when the trace is written.
type noisyStore struct {
	runtime.StoreIface
	activity *wbtsqlite.GTDStore
}

func (s noisyStore) InsertSpans(ctx context.Context, spans []trace.Span) error {
	if err := s.activity.LogActivity(ctx, "test", "noise", nil, ""); err != nil {
		return err
	}
	return s.StoreIface.InsertSpans(ctx, spans)
}

// rowCounts counts every table the database lists.
func rowCounts(t *testing.T, d *wbtsqlite.DB) map[string]int {
	t.Helper()
	ctx := context.Background()
	rows, err := d.SqlConn().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		names = append(names, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	counts := make(map[string]int, len(names))
	for _, name := range names {
		var n int
		// The name comes from sqlite_master, not from input.
		if err := d.SqlConn().QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+name+`"`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		counts[name] = n
	}
	return counts
}

// unexpectedChanges is the change in rows of every table a trace must leave
// alone, plus any trace table that lost rows.
func unexpectedChanges(before, after map[string]int) map[string]int {
	names := maps.Clone(before)
	maps.Copy(names, after)
	out := map[string]int{}
	for name := range names {
		delta := after[name] - before[name]
		if delta < 0 || (delta > 0 && !traceTables[name]) {
			out[name] = delta
		}
	}
	return out
}

func runOnce(t *testing.T, store runtime.StoreIface, caller runtime.ModelCaller) (runtime.Run, error) {
	t.Helper()
	r := runtime.NewRunner(caller, runtime.LoopOptions{ContextAssembler: runtime.NewFakeAssembler(t)}, store)
	return r.Run(context.Background(), runtime.RunParams{
		Trigger:   runtime.Trigger{Type: "user_intent", Ref: "r1"},
		Principal: runtime.Principal{Kind: "user", ID: "u1"},
		Budget:    runtime.Budget{MaxTurns: 3, MaxDuration: 30 * time.Second},
	})
}

func openMemory(t *testing.T) *wbtsqlite.DB {
	t.Helper()
	d, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// Writing the trace adds rows to the runtime tables and to nothing else. Row
// counts only: the contents are not compared. [F1224-456]
func TestRunner_TraceOn_LeavesObservabilityTablesUnchanged(t *testing.T) {
	t.Run("successful and failed run", func(t *testing.T) {
		d := openMemory(t)
		store := wbtsqlite.NewRuntimeStore(d)
		before := rowCounts(t, d)

		ok, err := runOnce(t, store, scriptedCaller{})
		if err != nil || ok.Status != runtime.StatusCompleted {
			t.Fatalf("successful run = %s, %v", ok.Status, err)
		}
		// The error of a failed run is the model's; the status is what counts.
		failed, err := runOnce(t, store, scriptedCaller{err: errors.New("model down")})
		if failed.Status != runtime.StatusFailed {
			t.Fatalf("failed run = %s, %v", failed.Status, err)
		}
		after := rowCounts(t, d)
		if got := unexpectedChanges(before, after); len(got) != 0 {
			t.Errorf("unexpected changes: %v", got)
		}
		if after["trace_spans"] <= before["trace_spans"] {
			t.Errorf("trace_spans = %d, want more than %d", after["trace_spans"], before["trace_spans"])
		}
	})

	// Positive control: the comparison above does notice another table.
	t.Run("comparison sees an extra write", func(t *testing.T) {
		d := openMemory(t)
		store := noisyStore{StoreIface: wbtsqlite.NewRuntimeStore(d), activity: wbtsqlite.NewGTDStore(d)}
		before := rowCounts(t, d)

		if _, err := runOnce(t, store, scriptedCaller{}); err != nil {
			t.Fatalf("Run: %v", err)
		}

		want := map[string]int{"activity_log": 1}
		if got := unexpectedChanges(before, rowCounts(t, d)); !maps.Equal(got, want) {
			t.Errorf("unexpected changes = %v, want %v", got, want)
		}
	})
}
