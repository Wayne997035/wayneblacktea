//go:build integration

package db

import (
	"context"
	"testing"
	"time"

	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
)

// TestMigration000091_BackfillsCompletedAtFromUpdatedAt proves the up
// migration adds a nullable completed_at, backfills it from updated_at for
// completed rows only, and that down removes the column (GTD:850ae3c8).
//
// The shared container already has every migration applied, so the test runs
// the real down file, seeds rows against the pre-000091 schema, then runs the
// real up file — all inside one transaction (Postgres DDL is transactional)
// that is rolled back, leaving the shared schema untouched for other tests.
//
//nolint:gocyclo // down, seed, up, assert backfill, assert drop: one migration's lifecycle in one transaction
func TestMigration000091_BackfillsCompletedAtFromUpdatedAt(t *testing.T) {
	// [F1203-75]
	if testing.Short() {
		t.Skip("requires Docker")
	}
	ctx := context.Background()
	up, err := migrationfs.FS.ReadFile("000091_tasks_completed_at.up.sql")
	if err != nil {
		t.Fatalf("read up migration: %v", err)
	}
	down, err := migrationfs.FS.ReadFile("000091_tasks_completed_at.down.sql")
	if err != nil {
		t.Fatalf("read down migration: %v", err)
	}

	tx, err := testPgPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	hasColumn := func() bool {
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_name = 'tasks' AND column_name = 'completed_at' AND table_schema = current_schema()`).Scan(&n); err != nil {
			t.Fatalf("information_schema: %v", err)
		}
		return n > 0
	}
	if !hasColumn() {
		t.Fatal("completed_at is missing although every up migration was applied")
	}

	// down: column gone.
	if _, err := tx.Exec(ctx, string(down)); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	if hasColumn() {
		t.Fatal("completed_at still exists after the down migration")
	}

	// Seed against the pre-000091 schema.
	stamp := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	seeded := map[string]string{}
	for _, status := range []string{"completed", "pending", "in_progress", "cancelled"} {
		var id string
		if err := tx.QueryRow(ctx,
			`INSERT INTO tasks (title, status, priority, created_at, updated_at) VALUES ('t', $1, 3, $2, $2) RETURNING id::text`,
			status, stamp).Scan(&id); err != nil {
			t.Fatalf("seed %s: %v", status, err)
		}
		seeded[status] = id
	}

	// up: column back, completed row backfilled, the rest NULL.
	if _, err := tx.Exec(ctx, string(up)); err != nil {
		t.Fatalf("apply up: %v", err)
	}
	if !hasColumn() {
		t.Fatal("completed_at missing after the up migration")
	}
	for status, id := range seeded {
		var got *time.Time
		if err := tx.QueryRow(ctx, `SELECT completed_at FROM tasks WHERE id = $1::uuid`, id).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", status, err)
		}
		if status == "completed" {
			if got == nil || !got.Equal(stamp) {
				t.Errorf("completed row completed_at = %v, want %v (backfilled from updated_at)", got, stamp)
			}
			continue
		}
		if got != nil {
			t.Errorf("%s row completed_at = %v, want NULL (only completed rows are backfilled)", status, *got)
		}
	}
}
