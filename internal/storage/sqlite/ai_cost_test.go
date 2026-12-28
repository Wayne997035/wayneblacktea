package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
)

var aiCostParams = aicost.RecordParams{
	Caller: "runtime.conversation", Model: "claude-haiku-4-5", InputTokens: 1000, OutputTokens: 500,
}

func openAICostDB(t *testing.T) *wbtsqlite.DB {
	t.Helper()
	d, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func aiCostRows(t *testing.T, d *wbtsqlite.DB) int {
	t.Helper()
	var n int
	if err := d.SqlConn().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM ai_cost_ledger`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// [F1224-235] A dead database or a dead caller context never reaches the caller.
func TestAICostRecorder_NeverBlocksOrPanics(t *testing.T) {
	t.Run("closed database", func(t *testing.T) {
		d := openAICostDB(t)
		if err := d.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		r := wbtsqlite.NewAICostRecorder(d)
		r.Record(context.Background(), nil, aiCostParams)
		r.Wait()
	})
	t.Run("cancelled caller context still writes", func(t *testing.T) {
		d := openAICostDB(t)
		r := wbtsqlite.NewAICostRecorder(d)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ws := uuid.New()
		r.Record(ctx, &ws, aiCostParams)
		r.Wait()
		if n := aiCostRows(t, d); n != 1 {
			t.Errorf("rows = %d, want 1", n)
		}
	})
}

// [F1224-235] A busy database does not hold Record; past eight writes in flight
// the row is dropped.
func TestAICostRecorder_SlowDatabaseDoesNotBlock(t *testing.T) {
	d := openAICostDB(t)
	tx, err := d.BeginTx(context.Background()) // holds the only connection
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	r := wbtsqlite.NewAICostRecorder(d)
	start := time.Now()
	for range 9 {
		r.Record(context.Background(), nil, aiCostParams)
	}
	took := time.Since(start)
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	r.Wait()
	if took > time.Second {
		t.Errorf("9 Records took %s, want under 1s", took)
	}
	if n := aiCostRows(t, d); n != 8 {
		t.Errorf("rows = %d, want 8", n)
	}
}
