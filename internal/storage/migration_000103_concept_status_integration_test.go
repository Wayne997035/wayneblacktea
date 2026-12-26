//go:build integration

package storage

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// [F1224-690] Postgres coverage for migration 000103; the SQLite twin is
// internal/storage/sqlite/migration_000103_concept_status_test.go. Reuses
// TestMain / testAdminDSN / newIsolatedTestDB / migrateToVersion of the other
// integration files in this package.

const (
	insertProposal103PG = `INSERT INTO pending_proposals
		(workspace_id, type, payload, status, proposed_by, resolved_at, reason)
		VALUES ($1::uuid, $2, $3::jsonb, $4, $5, $6::timestamptz, $7)`
	dumpProposals103PG = `SELECT concat_ws('|', id::text, coalesce(workspace_id::text, '-'), type, payload::text,
		status, coalesce(proposed_by, '-'), created_at::text, coalesce(resolved_at::text, '-'),
		coalesce(reason, '-')) FROM pending_proposals ORDER BY id`
)

func readProposals103PG(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, dumpProposals103PG)
	if err != nil {
		t.Fatalf("query pending_proposals: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan pending_proposals: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pending_proposals: %v", err)
	}
	return out
}

func insertProposal103Row(ctx context.Context, pool *pgxpool.Pool, typ, status string) error {
	_, err := pool.Exec(ctx, insertProposal103PG, nil, typ, `{}`, status, nil, nil, nil)
	return err
}

func seedSevenTypes103PG(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	const stamp = "2026-02-03T04:05:06Z"
	const ws = "00000000-0000-0000-0000-000000000103"
	rows := [][]any{
		{nil, "goal", `{"title":"g"}`, "pending", "claude-code", nil, nil},
		{ws, "project", `{"title":"p"}`, "accepted", "claude-code", stamp, nil},
		{ws, "task", `{"source_entity_id":"x"}`, "rejected", "scheduler:stuck", stamp, "expired by scheduler"},
		{nil, "concept", `{"title":"c"}`, "pending", nil, nil, "why"},
		{ws, "knowledge", `"a bare string"`, "pending", "scheduler:reflect", nil, nil},
		{ws, "playbook", `{}`, "rejected", nil, stamp, nil},
		{nil, "decision", `{}`, "accepted", "auto", stamp, "r"},
	}
	for _, r := range rows {
		if _, err := pool.Exec(ctx, insertProposal103PG, r...); err != nil {
			t.Fatalf("seed %v: %v", r[1], err)
		}
	}
}

// TestMigration000103_PG_AddsConceptStatus: rows survive up, down and re-up,
// and only concept_status rows are removed by the down.
func TestMigration000103_PG_AddsConceptStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Docker")
	}
	ctx := context.Background()
	dsn := newIsolatedTestDB(t, testAdminDSN)
	migrateToVersion(t, dsn, 100)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	seedSevenTypes103PG(t, ctx, pool)
	before := readProposals103PG(t, ctx, pool)
	if len(before) != 7 {
		t.Fatalf("premise: %d rows, want 7", len(before))
	}
	if err := insertProposal103Row(ctx, pool, "concept_status", "pending"); err == nil {
		t.Fatal("concept_status accepted before 000103")
	}

	migrateToVersion(t, dsn, 103)
	if got := readProposals103PG(t, ctx, pool); !slices.Equal(got, before) {
		t.Errorf("rows changed by up:\n got: %q\nwant: %q", got, before)
	}
	if err := insertProposal103Row(ctx, pool, "bogus", "pending"); err == nil {
		t.Error("type bogus accepted after 000103")
	}
	if err := insertProposal103Row(ctx, pool, "concept_status", "bogus"); err == nil {
		t.Error("status bogus accepted after 000103")
	}
	if err := insertProposal103Row(ctx, pool, "concept_status", "pending"); err != nil {
		t.Fatalf("insert concept_status after 000103: %v", err)
	}

	migrateToVersion(t, dsn, 100)
	if got := readProposals103PG(t, ctx, pool); !slices.Equal(got, before) {
		t.Errorf("rows after down:\n got: %q\nwant: %q", got, before)
	}
	if err := insertProposal103Row(ctx, pool, "concept_status", "pending"); err == nil {
		t.Error("concept_status accepted after the down")
	}

	migrateToVersion(t, dsn, 103)
	if err := insertProposal103Row(ctx, pool, "concept_status", "pending"); err != nil {
		t.Errorf("insert concept_status after re-up: %v", err)
	}
}
