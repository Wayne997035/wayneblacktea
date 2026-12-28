package operator_test

// The store contracts run against both backends: SQLite, and the package's
// Postgres container (postgres_test.go). -short drops the Postgres half.

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/operator"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v3/migrations"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v3/migrations/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// opOpen opens a new connection to one database, as a fresh process would, and
// returns the store of a workspace over it plus a close.
type opOpen func(t *testing.T) (store func(ws *uuid.UUID) operator.Store, closeDB func())

func opOpenSQLiteDB(t *testing.T, path string) *wbtsqlite.DB {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), path, "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func opSQLiteBackend(t *testing.T) opOpen {
	t.Helper()
	path := filepath.Join(t.TempDir(), "w.db")
	return func(t *testing.T) (func(*uuid.UUID) operator.Store, func()) {
		t.Helper()
		db := opOpenSQLiteDB(t, path)
		store := func(ws *uuid.UUID) operator.Store { return wbtsqlite.NewOperatorStore(db, ws) }
		return store, func() {
			if err := db.Close(); err != nil {
				t.Fatalf("close sqlite: %v", err)
			}
		}
	}
}

func opPGBackend(t *testing.T) opOpen {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	return func(t *testing.T) (func(*uuid.UUID) operator.Store, func()) {
		t.Helper()
		pool, err := pgxpool.New(context.Background(), pgPool.Config().ConnString())
		if err != nil {
			t.Fatalf("pgxpool.New: %v", err)
		}
		t.Cleanup(pool.Close)
		return func(ws *uuid.UUID) operator.Store { return operator.NewPGStore(pool, ws) }, pool.Close
	}
}

func opEachBackend(t *testing.T, run func(t *testing.T, open opOpen)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, opSQLiteBackend(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, opPGBackend(t)) })
}

var opColumns = map[string][]string{
	"operators": {"id", "workspace_id", "key", "version", "manifest_json", "created_at", "updated_at"},
	"operator_state": {
		"operator_id", "lifecycle", "failure_streak", "next_run_at", "backoff_until", "run_token", "run_trigger",
		"run_started_at", "lease_until", "cursor_json", "last_started_at", "last_finished_at", "last_success_at",
		"last_failure_at", "last_outcome", "last_error_code", "last_run_id", "last_proposals",
		"last_cost_micro_usd", "spend_day", "spend_micro_usd", "last_dry_run_json", "updated_at",
	},
}

type opSchema struct {
	exec    func(t *testing.T, query string)
	tables  func(t *testing.T) []string
	columns func(t *testing.T, table string) []string
}

func opReadMigration(t *testing.T, files fs.ReadFileFS, name string) string {
	t.Helper()
	body, err := files.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	for _, banned := range []string{"REFERENCES", "FOREIGN KEY", "ON DELETE"} {
		if strings.Contains(strings.ToUpper(string(body)), banned) {
			t.Fatalf("%s contains %q", name, banned)
		}
	}
	return string(body)
}

// opAssertDownUp takes both migrations down and up again and checks that only
// the two tables leave and come back with the same columns.
func opAssertDownUp(t *testing.T, files fs.ReadFileFS, s opSchema) {
	t.Helper()
	columns := func() {
		t.Helper()
		for table, want := range opColumns {
			if got := s.columns(t, table); !slices.Equal(got, want) {
				t.Fatalf("columns of %s = %v, want %v", table, got, want)
			}
		}
	}
	before := s.tables(t)
	columns()
	stateDown := opReadMigration(t, files, "000102_operator_state.down.sql")
	operatorsDown := opReadMigration(t, files, "000101_operators.down.sql")
	operatorsUp := opReadMigration(t, files, "000101_operators.up.sql")
	stateUp := opReadMigration(t, files, "000102_operator_state.up.sql")

	s.exec(t, stateDown)
	s.exec(t, operatorsDown)
	want := slices.DeleteFunc(slices.Clone(before), func(n string) bool { return opColumns[n] != nil })
	if len(want) != len(before)-2 {
		t.Fatalf("tables after the up migrations = %v", before)
	}
	if got := s.tables(t); !slices.Equal(got, want) {
		t.Fatalf("tables after down = %v, want %v", got, want)
	}
	s.exec(t, operatorsUp)
	s.exec(t, stateUp)
	if got := s.tables(t); !slices.Equal(got, before) {
		t.Fatalf("tables after up = %v, want %v", got, before)
	}
	columns()
}

func opSQLiteSchema(t *testing.T, db *wbtsqlite.DB) opSchema {
	t.Helper()
	query := func(t *testing.T, q string, args ...any) []string {
		t.Helper()
		rows, err := db.SqlConn().QueryContext(context.Background(), q, args...)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows: %v", err)
		}
		return out
	}
	return opSchema{
		exec: func(t *testing.T, q string) {
			t.Helper()
			if err := db.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("exec: %v", err)
			}
		},
		tables: func(t *testing.T) []string {
			t.Helper()
			return query(t, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
		},
		columns: func(t *testing.T, table string) []string {
			t.Helper()
			return query(t, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
		},
	}
}

func opPGSchema() opSchema {
	query := func(t *testing.T, q string, args ...any) []string {
		t.Helper()
		rows, err := pgPool.Query(context.Background(), q, args...)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows: %v", err)
		}
		return out
	}
	return opSchema{
		exec: func(t *testing.T, q string) {
			t.Helper()
			if _, err := pgPool.Exec(context.Background(), q); err != nil {
				t.Fatalf("exec: %v", err)
			}
		},
		tables: func(t *testing.T) []string {
			t.Helper()
			return query(t, `SELECT table_name::text FROM information_schema.tables WHERE table_schema = 'public' ORDER BY 1`)
		},
		columns: func(t *testing.T, table string) []string {
			t.Helper()
			return query(t, `SELECT column_name::text FROM information_schema.columns
WHERE table_schema = 'public' AND table_name = $1 ORDER BY ordinal_position`, table)
		},
	}
}

// [F1224-590] Both migrations go down and up again on both backends, carry no
// foreign keys, and give the same columns.
func TestOperatorMigrations_UpDown(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		db := opOpenSQLiteDB(t, filepath.Join(t.TempDir(), "w.db"))
		opAssertDownUp(t, sqlitemigrations.FS, opSQLiteSchema(t, db))
	})
	t.Run("postgres", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
		}
		opAssertDownUp(t, migrationfs.FS, opPGSchema())
		var foreign int
		if err := pgPool.QueryRow(context.Background(), `SELECT count(*) FROM pg_constraint
WHERE contype = 'f' AND conrelid IN ('operators'::regclass, 'operator_state'::regclass)`).Scan(&foreign); err != nil {
			t.Fatalf("count constraints: %v", err)
		}
		if foreign != 0 {
			t.Fatalf("the operator tables have %d foreign constraints", foreign)
		}
	})
}
