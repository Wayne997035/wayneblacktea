package sqlite

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

// proposalRow103 is one pending_proposals row with every column.
type proposalRow103 struct {
	ID, Type, Payload, Status, CreatedAt           string
	WorkspaceID, ProposedBy, ResolvedAt, ReasonVal sql.NullString
}

const (
	insertProposal103 = `INSERT INTO pending_proposals
		(id, workspace_id, type, payload, status, proposed_by, created_at, resolved_at, reason)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)`
	conceptStatusRowID103 = "p-concept-status"
)

func readProposals103(t *testing.T, conn *sql.DB) []proposalRow103 {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), `SELECT id, type, payload, status, created_at,
		workspace_id, proposed_by, resolved_at, reason FROM pending_proposals ORDER BY id`)
	if err != nil {
		t.Fatalf("query pending_proposals: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []proposalRow103
	for rows.Next() {
		var r proposalRow103
		if err := rows.Scan(&r.ID, &r.Type, &r.Payload, &r.Status, &r.CreatedAt,
			&r.WorkspaceID, &r.ProposedBy, &r.ResolvedAt, &r.ReasonVal); err != nil {
			t.Fatalf("scan pending_proposals: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pending_proposals: %v", err)
	}
	return out
}

func readProposalIndexes103(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), `SELECT name || ' => ' || sql FROM sqlite_master
		WHERE type = 'index' AND tbl_name = 'pending_proposals' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan index: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate indexes: %v", err)
	}
	return out
}

func insertProposalRow103(conn *sql.DB, id, typ, status string) error {
	_, err := conn.ExecContext(context.Background(), insertProposal103,
		id, nil, typ, `{}`, status, nil, "2026-01-01T00:00:00.000Z", nil, nil)
	return err
}

func seedSevenTypes103(t *testing.T, conn *sql.DB) {
	t.Helper()
	const stamp = "2026-02-03T04:05:06.789Z"
	const ws = "00000000-0000-0000-0000-000000000103"
	rows := [][]any{
		{"p-goal", nil, "goal", `{"title":"g"}`, "pending", "claude-code", stamp, nil, nil},
		{"p-project", ws, "project", `{"title":"p"}`, "accepted", "claude-code", stamp, stamp, nil},
		{"p-task", ws, "task", `{"source_entity_id":"x"}`, "rejected", "scheduler:stuck", stamp, stamp, "expired by scheduler"},
		{"p-concept", nil, "concept", `{"title":"c"}`, "pending", nil, stamp, nil, "why"},
		{"p-knowledge", ws, "knowledge", `not json at all`, "pending", "scheduler:reflect", stamp, nil, nil},
		{"p-playbook", ws, "playbook", `{}`, "rejected", nil, stamp, stamp, nil},
		{"p-decision", nil, "decision", `{}`, "accepted", "auto", stamp, stamp, "r"},
	}
	for _, r := range rows {
		if _, err := conn.ExecContext(context.Background(), insertProposal103, r...); err != nil {
			t.Fatalf("seed %v: %v", r[0], err)
		}
	}
}

// assertRejected103 proves the CHECK constraints still bite.
func assertRejected103(t *testing.T, conn *sql.DB, id, typ, status string) {
	t.Helper()
	if err := insertProposalRow103(conn, id, typ, status); err == nil {
		t.Errorf("insert type=%q status=%q succeeded, want a CHECK failure", typ, status)
	}
}

func migrateTo103(t *testing.T, m *migrate.Migrate, version uint) {
	t.Helper()
	if err := m.Migrate(version); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
}

func assertSameTable103(t *testing.T, conn *sql.DB, wantRows []proposalRow103, wantIndexes []string) {
	t.Helper()
	if got := readProposals103(t, conn); !slices.Equal(got, wantRows) {
		t.Errorf("rows changed:\n got: %+v\nwant: %+v", got, wantRows)
	}
	if got := readProposalIndexes103(t, conn); !slices.Equal(got, wantIndexes) {
		t.Errorf("indexes changed:\n got: %q\nwant: %q", got, wantIndexes)
	}
}

// [F1224-690] 000103 lets pending_proposals hold concept_status, keeps every
// row and index, and can be taken back and applied again.
func TestMigration000103_SQLite_AddsConceptStatus(t *testing.T) {
	t.Parallel()
	conn, m := openMigratorAt85(t)
	migrateTo103(t, m, 100)
	seedSevenTypes103(t, conn)
	rows, indexes := readProposals103(t, conn), readProposalIndexes103(t, conn)
	if len(rows) != 7 || len(indexes) != 5 {
		t.Fatalf("premise: %d rows and %d indexes, want 7 and 5", len(rows), len(indexes))
	}
	assertRejected103(t, conn, "early", "concept_status", "pending")

	migrateTo103(t, m, 103)
	assertSameTable103(t, conn, rows, indexes)
	assertRejected103(t, conn, "bad-type", "bogus", "pending")
	assertRejected103(t, conn, "bad-status", "concept_status", "bogus")
	if err := insertProposalRow103(conn, conceptStatusRowID103, "concept_status", "pending"); err != nil {
		t.Fatalf("insert concept_status after 000103: %v", err)
	}

	migrateTo103(t, m, 100)
	assertSameTable103(t, conn, rows, indexes)
	assertRejected103(t, conn, "late", "concept_status", "pending")

	migrateTo103(t, m, 103)
	assertSameTable103(t, conn, rows, indexes)
	if err := insertProposalRow103(conn, conceptStatusRowID103, "concept_status", "pending"); err != nil {
		t.Errorf("insert concept_status after re-up: %v", err)
	}
}
