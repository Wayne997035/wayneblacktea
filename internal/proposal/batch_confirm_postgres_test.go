package proposal_test

import (
	"context"
	"flag"
	"log"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// batchSkipMigrations are .up.sql files that MUST NOT be applied by the proposal
// test runner — they contain psql metacommands that pgx cannot parse.
var batchSkipMigrations = map[string]bool{
	"000011_backfill_workspace_id.up.sql": true, // psql `\set` metacommand
}

var testPgPool *pgxpool.Pool

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if testing.Short() {
		return m.Run()
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx,
		"pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_batch_test"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres container: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Printf("get connection string: %v", err)
		return 1
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Printf("pgxpool.New: %v", err)
		return 1
	}
	defer pool.Close()

	applyBatchUpMigrationsOnce(ctx, pool)

	testPgPool = pool
	return m.Run()
}

func applyBatchUpMigrationsOnce(ctx context.Context, pool *pgxpool.Pool) {
	entries, err := migrationfs.FS.ReadDir(".")
	if err != nil {
		log.Fatalf("read embedded migrations dir: %v", err)
	}
	var ups []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		ups = append(ups, name)
	}
	sort.Strings(ups)

	for _, name := range ups {
		if batchSkipMigrations[name] {
			log.Printf("applyBatchUpMigrations: skipping %s (psql-metacommand-only file)", name)
			continue
		}
		body, err := migrationfs.FS.ReadFile(name)
		if err != nil {
			log.Fatalf("read %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			log.Fatalf("apply %s: %v", name, err)
		}
	}
}

// openBatchTestPgPool returns the package-level singleton pool initialised in TestMain.
// Skip with -short flag: requires Docker and adds ~5-10 s.
func openBatchTestPgPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	return testPgPool
}

func TestBatchConfirm_PG(t *testing.T) {
	pool := openBatchTestPgPool(t)
	t.Run("all accepted", func(t *testing.T) { testBatchConfirmPGAllAccepted(t, pool) })
	t.Run("single not found rolls back all", func(t *testing.T) { testBatchConfirmPGRollback(t, pool) })
	t.Run("cross workspace blocked", func(t *testing.T) { testBatchConfirmPGCrossWorkspace(t, pool) })
	t.Run("invalid status", func(t *testing.T) { testBatchConfirmPGInvalidStatus(t, pool) })
	t.Run("already resolved", func(t *testing.T) { testBatchConfirmPGAlreadyResolved(t, pool) })
}

func testBatchConfirmPGAllAccepted(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	store := proposal.NewStore(pool, nil)
	ctx := context.Background()

	ids := make([]uuid.UUID, 3)
	for i := range ids {
		p, err := store.Create(ctx, proposal.CreateParams{
			Type:       proposal.TypeGoal,
			Payload:    []byte(`{"title":"pg-batch-test"}`),
			ProposedBy: "test",
		})
		if err != nil {
			t.Fatalf("Create[%d]: %v", i, err)
		}
		ids[i] = p.ID
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", p.ID)
		})
	}

	result, err := store.BatchConfirm(ctx, ids, proposal.StatusAccepted)
	if err != nil {
		t.Fatalf("BatchConfirm: %v", err)
	}
	if result.Accepted != 3 || result.Failed != 0 {
		t.Errorf("expected 3 accepted 0 failed, got %+v", result)
	}
	for i, r := range result.Results {
		if !r.OK {
			t.Errorf("result[%d] should be OK, got %+v", i, r)
		}
	}

	pending, err := store.ListPending(ctx)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	for _, p := range pending {
		for _, id := range ids {
			if p.ID == id {
				t.Errorf("proposal %s should not remain pending after batch accept", id)
			}
		}
	}
}

func testBatchConfirmPGRollback(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	store := proposal.NewStore(pool, nil)
	ctx := context.Background()

	good, err := store.Create(ctx, proposal.CreateParams{
		Type:    proposal.TypeTask,
		Payload: []byte(`{"title":"rollback-test"}`),
	})
	if err != nil {
		t.Fatalf("Create good: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", good.ID)
	})

	result, err := store.BatchConfirm(ctx, []uuid.UUID{good.ID, uuid.New()}, proposal.StatusRejected)
	if err != nil {
		t.Fatalf("BatchConfirm returned unexpected error: %v", err)
	}
	if result.Failed != 2 || result.Accepted != 0 {
		t.Errorf("expected 2 failed 0 accepted (rollback), got %+v", result)
	}

	got, err := store.Get(ctx, good.ID)
	if err != nil {
		t.Fatalf("Get after rollback: %v", err)
	}
	if got.Status != string(proposal.StatusPending) {
		t.Errorf("good proposal should still be pending after rollback, got status=%s", got.Status)
	}
}

func testBatchConfirmPGCrossWorkspace(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	wsA := uuid.New()
	storeA := proposal.NewStore(pool, &wsA)

	p, err := storeA.Create(ctx, proposal.CreateParams{
		Type:    proposal.TypeConcept,
		Payload: []byte(`{"title":"workspace-a-proposal"}`),
	})
	if err != nil {
		t.Fatalf("Create in workspace A: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", p.ID)
	})

	wsB := uuid.New()
	storeB := proposal.NewStore(pool, &wsB)

	result, err := storeB.BatchConfirm(ctx, []uuid.UUID{p.ID}, proposal.StatusAccepted)
	if err != nil {
		t.Fatalf("BatchConfirm from workspace B: %v", err)
	}
	if result.Accepted != 0 || result.Failed != 1 {
		t.Errorf("workspace B should not resolve workspace A proposal; got accepted=%d failed=%d", result.Accepted, result.Failed)
	}

	got, err := storeA.Get(ctx, p.ID)
	if err != nil {
		t.Fatalf("Get from workspace A after cross-workspace attempt: %v", err)
	}
	if got.Status != string(proposal.StatusPending) {
		t.Errorf("proposal should still be pending in workspace A, got status=%s", got.Status)
	}
}

func testBatchConfirmPGInvalidStatus(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	store := proposal.NewStore(pool, nil)
	_, err := store.BatchConfirm(context.Background(), []uuid.UUID{uuid.New()}, proposal.StatusPending)
	if err == nil {
		t.Fatal("expected error for invalid status, got nil")
	}
}

func testBatchConfirmPGAlreadyResolved(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	store := proposal.NewStore(pool, nil)
	ctx := context.Background()

	p, err := store.Create(ctx, proposal.CreateParams{
		Type:    proposal.TypeConcept,
		Payload: []byte(`{"title":"already-done"}`),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", p.ID)
	})

	if _, err := store.Resolve(ctx, p.ID, proposal.StatusAccepted); err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	result, err := store.BatchConfirm(ctx, []uuid.UUID{p.ID}, proposal.StatusAccepted)
	if err != nil {
		t.Fatalf("BatchConfirm returned unexpected error: %v", err)
	}
	if result.Failed != 1 || result.Accepted != 0 {
		t.Errorf("expected 1 failed, got %+v", result)
	}
}
