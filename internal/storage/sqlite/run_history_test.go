package sqlite

import (
	"strings"
	"testing"
)

// [F1224-565] The three history queries walk the indexes there already are.
func TestRunHistoryQueries_UseIndexes(t *testing.T) {
	t.Parallel()
	conn := openTraceDB(t).SqlConn()
	const id = "7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11"
	plan := func(q string, args ...any) string { return queryPlan(t, conn, "EXPLAIN QUERY PLAN "+q, args...) }
	const sorted = "USE TEMP B-TREE FOR ORDER BY"

	list := plan(runHistoryListSQL, nil, nil, nil, "", "2026-12-26T00:00:00.000Z", 21)
	for _, index := range []string{"idx_runtime_runs_started_at", "idx_runtime_actions_run"} {
		if !strings.Contains(list, index) {
			t.Errorf("list plan lacks %s:\n%s", index, list)
		}
	}
	if strings.Contains(list, sorted) {
		t.Errorf("the list is sorted after reading:\n%s", list)
	}
	other := strings.Replace(runHistoryListSQL, "ORDER BY r.started_at DESC", "ORDER BY r.status DESC", 1)
	if other == runHistoryListSQL {
		t.Fatal("control: the ORDER BY replacement did not apply")
	}
	if got := plan(other, nil, nil, nil, "", "2026-12-26T00:00:00.000Z", 21); !strings.Contains(got, sorted) {
		t.Fatalf("control: the plan never says it sorts:\n%s", got)
	}

	ids := `["` + id + `"]`
	if got := plan(runHistorySpansSQL, ids); !strings.Contains(got, "idx_trace_spans_run_sequence") {
		t.Errorf("spans plan:\n%s", got)
	}
	if got := plan(runHistoryActionsSQL, ids); !strings.Contains(got, "idx_runtime_actions_run") {
		t.Errorf("actions plan:\n%s", got)
	}
}
