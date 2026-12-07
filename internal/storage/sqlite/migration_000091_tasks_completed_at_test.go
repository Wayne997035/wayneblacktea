package sqlite

import (
	"context"
	"database/sql"
	"testing"

	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v2/migrations/sqlite"
	"github.com/golang-migrate/migrate/v4"
	migratesqlite "github.com/golang-migrate/migrate/v4/database/sqlite"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	_ "modernc.org/sqlite"
)

// openMigratorBefore91 steps a fresh in-memory DB to the version immediately
// before 000091. It migrates up to 91 and then one step down, so it lands on
// whatever migration precedes 91 on the branch it runs on (88 before PR #217
// merges, 90 after), and the caller's Steps(1) always applies 000091 itself.
func openMigratorBefore91(t *testing.T) (*sql.DB, *migrate.Migrate) {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	src, err := iofs.New(sqlitemigrations.FS, ".")
	if err != nil {
		t.Fatalf("load embedded sqlite migrations: %v", err)
	}
	driver, err := migratesqlite.WithInstance(conn, &migratesqlite.Config{NoTxWrap: true})
	if err != nil {
		t.Fatalf("init sqlite migrate driver: %v", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "sqlite", driver)
	if err != nil {
		t.Fatalf("init migrate instance: %v", err)
	}
	if err := m.Migrate(91); err != nil {
		t.Fatalf("migrate to 91: %v", err)
	}
	if err := m.Steps(-1); err != nil {
		t.Fatalf("step down from 91: %v", err)
	}
	if tasksHasColumn(t, conn, "completed_at") {
		t.Fatal("completed_at still present one step below 91; premise broken")
	}
	return conn, m
}

func tasksHasColumn(t *testing.T, conn *sql.DB, col string) bool {
	t.Helper()
	var n int
	if err := conn.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name = ?1`, col).Scan(&n); err != nil {
		t.Fatalf("pragma_table_info: %v", err)
	}
	return n > 0
}

// TestSQLiteMigration000091_BackfillsCompletedAtFromUpdatedAt proves 000091
// adds a nullable completed_at, backfills it from updated_at for completed
// rows only, and that down removes the column (GTD:850ae3c8).
//
//nolint:gocyclo // seed, up, assert backfill, down, assert drop: one migration's lifecycle in order
func TestSQLiteMigration000091_BackfillsCompletedAtFromUpdatedAt(t *testing.T) {
	t.Parallel()
	// [F1203-75]
	ctx := context.Background()
	conn, m := openMigratorBefore91(t)
	if tasksHasColumn(t, conn, "completed_at") {
		t.Fatal("completed_at already exists before 000091 ran")
	}
	const stamp = "2026-02-03T04:05:06.789Z"
	for _, r := range []struct{ id, status string }{
		{"t-done", "completed"}, {"t-pending", "pending"}, {"t-progress", "in_progress"}, {"t-cancelled", "cancelled"},
	} {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO tasks (id, title, status, priority, created_at, updated_at) VALUES (?1, 't', ?2, 3, ?3, ?3)`,
			r.id, r.status, stamp); err != nil {
			t.Fatalf("seed %s: %v", r.id, err)
		}
	}

	if err := m.Steps(1); err != nil {
		t.Fatalf("apply 000091: %v", err)
	}
	if !tasksHasColumn(t, conn, "completed_at") {
		t.Fatal("completed_at missing after 000091")
	}
	got := map[string]sql.NullString{}
	rows, err := conn.QueryContext(ctx, `SELECT id, completed_at FROM tasks`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	for rows.Next() {
		var id string
		var c sql.NullString
		if err := rows.Scan(&id, &c); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got[id] = c
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close rows: %v", err)
	}
	if c := got["t-done"]; !c.Valid || c.String != stamp {
		t.Errorf("completed row completed_at = %+v, want %q (backfilled from updated_at)", c, stamp)
	}
	for _, id := range []string{"t-pending", "t-progress", "t-cancelled"} {
		if got[id].Valid {
			t.Errorf("%s completed_at = %q, want NULL (only completed rows are backfilled)", id, got[id].String)
		}
	}

	if err := m.Steps(-1); err != nil {
		t.Fatalf("apply 000091 down: %v", err)
	}
	if tasksHasColumn(t, conn, "completed_at") {
		t.Error("completed_at still exists after 000091 down")
	}
}
