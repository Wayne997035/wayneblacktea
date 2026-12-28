package runtime_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	migrationfs "github.com/Wayne997035/wayneblacktea/v3/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// The Postgres container starts lazily on the first test that needs it. There
// is deliberately no TestMain: the pure unit tests of this package (budget,
// loop) must not wait for Docker. The container is reclaimed by the
// testcontainers reaper when the test process exits.
var (
	pgOnce sync.Once
	pgPool *pgxpool.Pool
	pgErr  error
)

// startRuntimePostgres runs postgres:16-alpine and applies ONLY the two up
// migrations of this slice (the full chain needs pgvector, which the alpine
// image lacks; these tables have no FK and depend on no other table).
func startRuntimePostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_test"),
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
	// [F1224-21] PruneOlderThan also reads runtime_actions.
	for _, f := range []string{
		"000089_runtime_runs.up.sql", "000090_runtime_turns.up.sql", "000092_trace_spans.up.sql",
		"000093_runtime_actions.up.sql",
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

func openRuntimePostgres(t *testing.T) backend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	pgOnce.Do(func() { pgPool, pgErr = startRuntimePostgres() })
	if pgErr != nil {
		t.Fatalf("start postgres: %v", pgErr)
	}
	ctx := context.Background()
	return backend{
		name:  "postgres",
		store: runtime.NewStore(pgPool),
		rawBudget: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			var s string
			if err := pgPool.QueryRow(ctx, `SELECT budget_json::text FROM runtime_runs WHERE id=$1`, id).Scan(&s); err != nil {
				t.Fatalf("raw budget_json: %v", err)
			}
			return s
		},
		count: func(t *testing.T, table string) int {
			t.Helper()
			var n int
			var q string
			switch table {
			case "runtime_runs":
				q = `SELECT COUNT(*) FROM runtime_runs`
			case "runtime_turns":
				q = `SELECT COUNT(*) FROM runtime_turns`
			default:
				t.Fatalf("unknown table %q", table)
			}
			if err := pgPool.QueryRow(ctx, q).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			return n
		},
		explainTurnsPrune: func(t *testing.T) string {
			t.Helper()
			tx, err := pgPool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// An empty table makes the planner pick a seq scan regardless of
			// indexes; SET LOCAL dies with the rollback.
			if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
				t.Fatalf("disable seqscan: %v", err)
			}
			rows, err := tx.Query(ctx, "EXPLAIN DELETE FROM runtime_turns WHERE started_at < now() - interval '30 days'")
			if err != nil {
				t.Fatalf("explain turns prune: %v", err)
			}
			defer rows.Close()
			var lines []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatalf("scan explain row: %v", err)
				}
				lines = append(lines, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("explain rows: %v", err)
			}
			return strings.Join(lines, "\n")
		},
	}
}

// [F1127-30] [F1127-33]
func TestRuntimeStore_Postgres_PersistRun(t *testing.T) {
	runPersistRunCases(t, openRuntimePostgres(t))
}

// [F1127-31]
func TestRuntimeStore_Postgres_PersistTurn_RecordsProviderAndUsage(t *testing.T) {
	runPersistTurnCases(t, openRuntimePostgres(t))
}

// [F1127-35]
func TestRuntimeStore_Postgres_PruneOlderThan_DeletesRunsAndTurns(t *testing.T) {
	b := openRuntimePostgres(t)
	// The pool is shared with the other Postgres tests; the prune cases
	// assert absolute row counts, so start from empty tables.
	if _, err := pgPool.Exec(context.Background(), `TRUNCATE runtime_runs, runtime_turns, trace_spans`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	runPruneCases(t, b)
}

func TestRuntimeStore_Postgres_TurnsPruneUsesStartedAtIndex(t *testing.T) {
	// [F1203-01] the 30-day turns prune must be index-served on Postgres.
	checkTurnsPruneUsesStartedAtIndex(t, openRuntimePostgres(t))
}
