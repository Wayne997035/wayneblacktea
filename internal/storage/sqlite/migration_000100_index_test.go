package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// queryPlan returns what an EXPLAIN QUERY PLAN statement says, one step per line.
func queryPlan(t *testing.T, conn *sql.DB, explain string, args ...any) string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), explain, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read plan: %v", err)
	}
	return plan.String()
}

// [F1224-527] LatestActionAt goes straight to its row, also for an action that
// never happened; without 000100 it does not, and 000100 can be taken back.
func TestMigration000100_LatestActionAtUsesTheIndex(t *testing.T) {
	t.Parallel()
	const step = "SEARCH activity_log USING INDEX idx_activity_log_action_created_at (action=?)"
	conn, m := openMigratorAt85(t)
	for _, tc := range []struct {
		version uint
		want    bool
	}{{99, false}, {100, true}, {99, false}, {100, true}} {
		if err := m.Migrate(tc.version); err != nil {
			t.Fatalf("migrate to %d: %v", tc.version, err)
		}
		for _, workspace := range []any{nil, "00000000-0000-0000-0000-000000000001"} {
			plan := queryPlan(t, conn, "EXPLAIN QUERY PLAN "+latestActionAtQuery,
				"job_failed:daily-notion-briefing", workspace)
			got := strings.Contains(plan, step) && !strings.Contains(plan, "TEMP B-TREE")
			if got != tc.want {
				t.Errorf("version %d, workspace %v: served by the index = %v, want %v; plan:\n%s",
					tc.version, workspace, got, tc.want, plan)
			}
		}
	}
}
