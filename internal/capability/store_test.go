package capability_test

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/risk"
	migrationfs "github.com/Wayne997035/wayneblacktea/v3/migrations"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v3/migrations/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	pgOnce sync.Once
	pgPool *pgxpool.Pool
	pgErr  error
)

// startActionPostgres runs postgres:16-alpine and applies only 000093: the
// table has no FK and depends on no other table.
func startActionPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_capability"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// up, down, up: the down file has to undo the up file completely.
	for _, f := range []string{
		"000093_runtime_actions.up.sql", "000093_runtime_actions.down.sql", "000093_runtime_actions.up.sql",
	} {
		body, err := migrationfs.FS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

// [F1224-20] The SQLite down file undoes the up file completely, and the up
// file can run again on the result. The database is this test's own.
func TestRuntimeActionMigration_SQLiteDownUp(t *testing.T) {
	ctx := context.Background()
	_, d := openStore(t)
	apply := func(name string) {
		t.Helper()
		body, err := sqlitemigrations.FS.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := d.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	want := func(step string, n int) {
		t.Helper()
		var got int
		q := `SELECT COUNT(*) FROM sqlite_master WHERE name IN ` +
			`('runtime_actions','idx_runtime_actions_run','idx_runtime_actions_started_at')`
		if err := d.QueryRowContext(ctx, q).Scan(&got); err != nil {
			t.Fatalf("count objects: %v", err)
		}
		if got != n {
			t.Fatalf("after %s: %d objects, want %d", step, got, n)
		}
	}
	want("open", 3)
	apply("000093_runtime_actions.down.sql")
	want("down", 0)
	apply("000093_runtime_actions.up.sql")
	want("up", 3)
}

type backends map[string]capability.ActionStore

func openBackends(t *testing.T) backends {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	pgOnce.Do(func() { pgPool, pgErr = startActionPostgres() })
	if pgErr != nil {
		t.Fatalf("start postgres: %v", pgErr)
	}
	sqliteStore, _ := openStore(t)
	return backends{"sqlite": sqliteStore, "postgres": capability.NewPGActionStore(pgPool)}
}

func (b backends) create(t *testing.T, actions ...capability.Action) {
	t.Helper()
	for name, s := range b {
		for _, a := range actions {
			if err := s.Create(context.Background(), a); err != nil {
				t.Fatalf("%s Create: %v", name, err)
			}
		}
	}
}

// expect reads runID back from both and compares with want and each other.
func (b backends) expect(t *testing.T, runID uuid.UUID, want ...capability.Action) {
	t.Helper()
	got := map[string][]capability.Action{}
	for name, s := range b {
		rows, err := s.ListByRun(context.Background(), runID)
		if err != nil {
			t.Fatalf("%s ListByRun: %v", name, err)
		}
		got[name] = rows
		if !reflect.DeepEqual(rows, want) {
			t.Errorf("%s rows:\n got  %+v\n want %+v", name, rows, want)
		}
	}
	if !reflect.DeepEqual(got["sqlite"], got["postgres"]) {
		t.Errorf("backends differ:\n sqlite   %+v\n postgres %+v", got["sqlite"], got["postgres"])
	}
}

// stored is what reading a back must give: UTC, whole milliseconds.
func stored(a capability.Action) capability.Action {
	a.StartedAt = a.StartedAt.UTC().Truncate(time.Millisecond)
	if a.FinishedAt != nil {
		finished := a.FinishedAt.UTC().Truncate(time.Millisecond)
		a.FinishedAt = &finished
	}
	return a
}

// [F1224-20]
func TestRuntimeActionStore_DualBackendParity(t *testing.T) {
	stores := openBackends(t)
	ctx := context.Background()

	runID, turn := uuid.New(), uuid.New()
	at := time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.FixedZone("x", 8*3600))
	done := at.Add(time.Second)
	full := capability.Action{
		ID: uuid.New(), RunID: runID, TurnID: &turn, Capability: "list_recent_decisions", CapabilityVersion: "1",
		EffectClass: policy.EffectWriteExternal, RiskTier: risk.T7, Status: capability.StatusDenied,
		ErrorCode: "policy_denied", StartedAt: at, FinishedAt: &done,
	}
	bare := capability.Action{
		ID: uuid.New(), RunID: runID, Capability: "send_email", EffectClass: policy.EffectRead, RiskTier: risk.T0,
		Status: capability.StatusPending, StartedAt: at.Add(-time.Hour),
	}

	// Written newest first; both must list oldest first.
	stores.create(t, full, bare)
	stores.expect(t, runID, stored(bare), stored(full))

	finishedAt := at.Add(2*time.Second + 999*time.Microsecond)
	for name, s := range stores {
		if err := s.Finish(ctx, bare.ID, capability.StatusFailed, wantExecution, finishedAt); err != nil {
			t.Fatalf("%s Finish: %v", name, err)
		}
		if err := s.Finish(ctx, uuid.New(), capability.StatusFailed, "", finishedAt); err == nil {
			t.Errorf("%s Finish of an unknown id: want an error", name)
		}
	}
	finished := bare
	finished.Status, finished.ErrorCode, finished.FinishedAt = capability.StatusFailed, wantExecution, &finishedAt
	stores.expect(t, runID, stored(finished), stored(full))

	// Equal started_at falls back to id order.
	lo, hi := bare, bare
	lo.ID = uuid.MustParse("00000000-0000-4000-8000-00000000000a")
	hi.ID = uuid.MustParse("f0000000-0000-4000-8000-000000000000")
	lo.RunID = uuid.New()
	hi.RunID = lo.RunID
	stores.create(t, hi, lo)
	stores.expect(t, lo.RunID, stored(lo), stored(hi))
}
