package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
)

// seedRun is one finished run as a test writes it.
func seedRun(t *testing.T, stores storage.ServerStores, r wbtruntime.Run) {
	t.Helper()
	store := newRunStore(stores)
	if store == nil {
		t.Fatal("no run store on this backend")
	}
	r.Trigger = wbtruntime.Trigger{Type: "user_intent", Ref: "ref"}
	r.Principal = wbtruntime.Principal{Kind: "human", ID: "web"}
	if err := store.PersistRun(context.Background(), r); err != nil {
		t.Fatalf("PersistRun: %v", err)
	}
}

// leftIDs reads the one id column of a SQLite query.
func leftIDs(t *testing.T, stores storage.ServerStores, q string) []string {
	t.Helper()
	rows, err := stores.SqliteDB().SqlConn().QueryContext(context.Background(), q)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// [F1224-569] wireScheduler registers the run prune on SQLite too, and running
// it deletes a run and its trace only after 30 days.
func TestRunHistoryPruner_SQLite(t *testing.T) {
	stores := wiringStores(t)
	old, young := uuid.New(), uuid.New()
	for id, days := range map[uuid.UUID]int{old: 31, young: 29} {
		at := time.Now().UTC().AddDate(0, 0, -days)
		seedRun(t, stores, wbtruntime.Run{ID: id, Status: wbtruntime.StatusCompleted, StartedAt: at})
		if err := newRunStore(stores).InsertSpans(context.Background(), []trace.Span{
			{ID: uuid.New(), RunID: id, Type: trace.SpanTrigger, StartedAt: at, FinishedAt: at},
		}); err != nil {
			t.Fatalf("InsertSpans: %v", err)
		}
	}
	runs := func() []string { return leftIDs(t, stores, `SELECT id FROM runtime_runs`) }
	runPrunerJob(t, stores, "daily-runtime_run_sqlite-prune", func() bool {
		return !slices.Contains(runs(), old.String())
	})
	want := []string{young.String()}
	if got := runs(); !slices.Equal(got, want) {
		t.Errorf("runs left = %v, want %v", got, want)
	}
	if got := leftIDs(t, stores, `SELECT run_id FROM trace_spans`); !slices.Equal(got, want) {
		t.Errorf("spans left of = %v, want %v", got, want)
	}
}
