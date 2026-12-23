package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v2/migrations/sqlite"
	"github.com/google/uuid"
)

func openTraceDB(t *testing.T) *DB {
	t.Helper()
	d, err := openTemplated(t, context.Background(), memoryDSN, "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// [F1223-42] The down file undoes the up file completely, and the up file can
// run again on the result.
func TestMigration000092_TraceSpansDownUp(t *testing.T) {
	ctx := context.Background()
	d := openTraceDB(t)
	apply := func(name string) {
		t.Helper()
		body, err := sqlitemigrations.FS.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := d.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	objects := func() int {
		t.Helper()
		var n int
		q := `SELECT COUNT(*) FROM sqlite_master WHERE name IN ` +
			`('trace_spans','idx_trace_spans_run_sequence','idx_trace_spans_started_at')`
		if err := d.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("count objects: %v", err)
		}
		return n
	}
	if n := objects(); n != 3 {
		t.Fatalf("after open: %d objects, want 3", n)
	}
	apply("000092_trace_spans.down.sql")
	if n := objects(); n != 0 {
		t.Fatalf("after down: %d objects, want 0", n)
	}
	apply("000092_trace_spans.up.sql")
	if n := objects(); n != 3 {
		t.Fatalf("after up: %d objects, want 3", n)
	}
}

// [F1223-41] A closed database reports an error on both calls.
func TestTraceStore_ClosedDB(t *testing.T) {
	ctx := context.Background()
	d := openTraceDB(t)
	store := NewTraceStore(d)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	span := trace.Span{RunID: uuid.New(), Type: trace.SpanResult, StartedAt: time.Now(), FinishedAt: time.Now()}
	if err := store.InsertSpans(ctx, []trace.Span{span}); err == nil {
		t.Error("InsertSpans on a closed db: want an error")
	}
	if _, err := store.ListByRunID(ctx, span.RunID); err == nil {
		t.Error("ListByRunID on a closed db: want an error")
	}
}
