package today_test

import (
	"context"
	"flag"
	"log"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	migrationfs "github.com/Wayne997035/wayneblacktea/v3/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var pgPool *pgxpool.Pool

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(run(m))
}

// run starts one Postgres container for the package and applies every up
// migration except 000011, which is psql-only. Skipped under -short.
func run(m *testing.M) int {
	if testing.Short() {
		return m.Run()
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_today"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Printf("start postgres: %v", err)
		return 1
	}
	defer func() { _ = c.Terminate(ctx) }()

	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Printf("connection string: %v", err)
		return 1
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Printf("pgxpool.New: %v", err)
		return 1
	}
	defer pool.Close()
	if err := migrate(ctx, pool); err != nil {
		log.Printf("migrate: %v", err)
		return 1
	}
	pgPool = pool
	return m.Run()
}

func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	entries, err := migrationfs.FS.ReadDir(".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".up.sql") && !strings.HasPrefix(e.Name(), "000011_") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	for _, name := range names {
		body, err := migrationfs.FS.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return err
		}
	}
	return nil
}

// newPGBackend scopes the shared pool to a fresh workspace, so tests do not see
// each other's rows.
func newPGBackend(t *testing.T) backend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	ws := uuid.New()
	exec := func(t *testing.T, query string, args []any) {
		t.Helper()
		if _, err := pgPool.Exec(context.Background(), query, args...); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	return backend{
		tasks:       gtd.NewStore(pgPool, &ws),
		proposals:   proposal.NewStore(pgPool, &ws),
		setTask:     func(t *testing.T, args ...any) { t.Helper(); exec(t, setTaskSQL, args) },
		setProposal: func(t *testing.T, args ...any) { t.Helper(); exec(t, setProposalSQL, args) },
	}
}
