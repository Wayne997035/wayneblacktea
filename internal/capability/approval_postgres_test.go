package capability_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	ledgerPGOnce sync.Once
	ledgerPGPool *pgxpool.Pool
	errLedgerPG  error
)

// startLedgerPostgres runs one container with every up migration except 000011,
// which is psql-only: an approval writes to tasks, whose columns come from many
// of them.
func startLedgerPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_approval"),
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
	entries, err := migrationfs.FS.ReadDir(".")
	if err != nil {
		return nil, err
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
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	if _, err := pool.Exec(ctx, pgFailureTriggers); err != nil {
		return nil, err
	}
	return pool, nil
}

// pgFailureTriggers make the two writes a test can break fail for the values
// listed in injected_failure.
const pgFailureTriggers = `
CREATE TABLE injected_failure (v TEXT NOT NULL);
CREATE FUNCTION inject_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM injected_failure WHERE v = OLD.id::text) THEN RAISE EXCEPTION 'injected'; END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER inject_audit BEFORE UPDATE ON runtime_actions FOR EACH ROW EXECUTE FUNCTION inject_audit();
CREATE FUNCTION inject_token() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM injected_failure WHERE v = NEW.principal_id) THEN RAISE EXCEPTION 'injected'; END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER inject_token BEFORE INSERT ON action_approvals FOR EACH ROW EXECUTE FUNCTION inject_token();`

// pgPlaceholders rewrites the ? placeholders the shared queries use.
func pgPlaceholders(q string) string {
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// newPGEnv scopes the shared database to a fresh workspace.
func newPGEnv(t *testing.T) approvalEnv {
	t.Helper()
	ledgerPGOnce.Do(func() { ledgerPGPool, errLedgerPG = startLedgerPostgres() })
	if errLedgerPG != nil {
		t.Fatalf("start postgres: %v", errLedgerPG)
	}
	pool := ledgerPGPool
	build := func(ws uuid.UUID, now func() time.Time) (capability.ApprovalLedger, taskReader) {
		store := gtd.NewStore(pool, &ws)
		return capability.NewPGApprovalLedger(pool, store, &ws, now), store
	}
	return approvalEnv{
		ws:      uuid.New(),
		actions: capability.NewPGActionStore(pool),
		build:   build,
		exec: func(t *testing.T, q string, args ...any) {
			t.Helper()
			if _, err := pool.Exec(context.Background(), pgPlaceholders(q), args...); err != nil {
				t.Fatalf("exec %s: %v", q, err)
			}
		},
		row: func(t *testing.T, q string, args []any, dest ...any) {
			t.Helper()
			if err := pool.QueryRow(context.Background(), pgPlaceholders(q), args...).Scan(dest...); err != nil {
				t.Fatalf("query %s: %v", q, err)
			}
		},
		migration: func(t *testing.T, direction string) {
			t.Helper()
			body, err := migrationfs.FS.ReadFile("000096_action_approval_requests." + direction + ".sql")
			if err != nil {
				t.Fatalf("read migration: %v", err)
			}
			if _, err := pool.Exec(context.Background(), string(body)); err != nil {
				t.Fatalf("apply %s: %v", direction, err)
			}
		},
		objects: `SELECT COUNT(*) FROM pg_class WHERE relname IN ` +
			`('action_approval_requests','idx_action_approval_requests_created')`,
	}
}
