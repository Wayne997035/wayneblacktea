package gtd_test

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/conformance"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/sqlitetemplate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestGTDConformance_Postgres runs conformance.RunGTDSmoke against the real
// Postgres backend, closing the F0929-73 parity gap: 0 shared behaviour
// assertions ran against both backends before this ticket. Skips under
// -short (openTestPgPool, store_postgres_test.go).
// [F1124-45] RunGTDSmoke row 14 (DeleteProject_CrossWorkspaceTaskIgnored)
// runs here as subtest postgres/DeleteProject_CrossWorkspaceTaskIgnored.
func TestGTDConformance_Postgres(t *testing.T) {
	pool := openTestPgPool(t)
	wsA := uuid.New()
	wsB := uuid.New()
	storeA := gtd.NewStore(pool, &wsA)
	storeB := gtd.NewStore(pool, &wsB)
	// [F1203-66] CreateTask now refuses another workspace's project, so the
	// cross-workspace fixture task is planted with a raw INSERT through the pool.
	plant := func(t *testing.T, ctx context.Context, projectID uuid.UUID, title string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx,
			`INSERT INTO tasks (id, project_id, title, status, priority, kind, workspace_id)
			 VALUES ($1, $2, $3, 'pending', 3, 'general', $4)`,
			id, projectID, title, wsB); err != nil {
			t.Fatalf("raw INSERT of the foreign task %q: %v", title, err)
		}
		return id
	}
	conformance.RunGTDSmoke(t, storeA, storeB, "postgres", plant)
	conformance.RunGTDAreaSeedSmoke(t, storeA, "postgres") // [F1011-01]
}

// gtdParitySmokeTemplateKey is this file's own sqlitetemplate registry key
// (F0925-05) — distinct from internal/storage/sqlite's own "internal/storage/sqlite"
// key, since sqlitetemplate's contract requires one key map to exactly one
// Migrator for the process's lifetime and internal/gtd's test binary is a
// different process-lifetime scope than internal/storage/sqlite's.
const gtdParitySmokeTemplateKey = "internal/gtd/parity_smoke_test"

// gtdParitySmokeMigrator builds a fully-migrated SQLite database by running
// the real production Open/Close path once, then closing it so the template
// file is a plain, checkpointed copy source (same shape as
// internal/storage/sqlite/template_helper_test.go's templateMigrator).
func gtdParitySmokeMigrator(ctx context.Context, path string) error {
	d, err := sqlite.Open(ctx, path, "")
	if err != nil {
		return err
	}
	return d.Close()
}

// TestGTDConformance_SQLite runs conformance.RunGTDSmoke against the SQLite
// backend. Unlike the Postgres twin, this always runs (no -short gate) —
// SQLite needs no Docker.
// [F1124-45] RunGTDSmoke row 14 runs here as subtest
// sqlite/DeleteProject_CrossWorkspaceTaskIgnored.
func TestGTDConformance_SQLite(t *testing.T) {
	ctx := context.Background()
	path := sqlitetemplate.Path(t, gtdParitySmokeTemplateKey, gtdParitySmokeMigrator, "gtd-parity.db")

	wsA := uuid.New()
	wsB := uuid.New()

	dA, err := sqlite.Open(ctx, path, wsA.String())
	if err != nil {
		t.Fatalf("sqlite.Open (wsA): %v", err)
	}
	t.Cleanup(func() { _ = dA.Close() })

	dB, err := sqlite.Open(ctx, path, wsB.String())
	if err != nil {
		t.Fatalf("sqlite.Open (wsB): %v", err)
	}
	t.Cleanup(func() { _ = dB.Close() })

	storeA := sqlite.NewGTDStore(dA)
	storeB := sqlite.NewGTDStore(dB)
	// [F1203-66] CreateTask now refuses another workspace's project, so the
	// cross-workspace fixture task is planted through ImportTask.
	plant := func(t *testing.T, ctx context.Context, projectID uuid.UUID, title string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		if err := storeB.ImportTask(ctx, db.Task{
			ID:          id,
			ProjectID:   pgtype.UUID{Bytes: projectID, Valid: true},
			WorkspaceID: pgtype.UUID{Bytes: wsB, Valid: true},
			Title:       title,
			Status:      "pending",
			Priority:    3,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			t.Fatalf("ImportTask of the foreign task %q: %v", title, err)
		}
		return id
	}
	conformance.RunGTDSmoke(t, storeA, storeB, "sqlite", plant)
	conformance.RunGTDAreaSeedSmoke(t, storeA, "sqlite") // [F1011-01]
}
