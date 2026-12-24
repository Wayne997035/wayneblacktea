package today_test

// The store contracts run against both backends: SQLite, and the package's
// Postgres container (today_postgres_test.go). -short drops the Postgres half.

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v2/migrations/sqlite"
)

const (
	muteUpFile   = "000099_attention_mutes.up.sql"
	muteDownFile = "000099_attention_mutes.down.sql"
	muteTable    = "attention_mutes"
)

func muteOpenSQLite(t *testing.T, path string) *wbtsqlite.DB {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), path, "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close sqlite: %v", err)
		}
	})
	return db
}

func muteMigration(t *testing.T, files fs.ReadFileFS, name string) string {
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

// muteAssertDownUp runs down then up (twice on SQLite, whose file is
// idempotent) and checks that only attention_mutes leaves and comes back.
func muteAssertDownUp(t *testing.T, up, down string, exec func(*testing.T, string), tables func(*testing.T) []string) {
	t.Helper()
	before := tables(t)
	if !slices.Contains(before, muteTable) {
		t.Fatalf("%s is missing after the up migrations: %v", muteTable, before)
	}
	exec(t, down)
	want := slices.DeleteFunc(slices.Clone(before), func(n string) bool { return n == muteTable })
	if got := tables(t); !slices.Equal(got, want) {
		t.Fatalf("tables after down = %v, want %v", got, want)
	}
	exec(t, up)
	if got := tables(t); !slices.Equal(got, before) {
		t.Fatalf("tables after up = %v, want %v", got, before)
	}
}

func muteStrings(t *testing.T, query func() (next func() bool, scan func(...any) error, err error)) []string {
	t.Helper()
	next, scan, err := query()
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	var out []string
	for next() {
		var s string
		if err := scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, s)
	}
	return out
}

// [F1224-450] The migration goes down and up again, on both backends.
func TestAttentionMutesMigration_DownUp(t *testing.T) {
	ctx := context.Background()
	t.Run("sqlite", func(t *testing.T) {
		up := muteMigration(t, sqlitemigrations.FS, muteUpFile)
		down := muteMigration(t, sqlitemigrations.FS, muteDownFile)
		db := muteOpenSQLite(t, filepath.Join(t.TempDir(), "w.db"))
		exec := func(t *testing.T, q string) {
			t.Helper()
			if err := db.ExecContext(ctx, q); err != nil {
				t.Fatalf("exec: %v", err)
			}
		}
		tables := func(t *testing.T) []string {
			t.Helper()
			return muteStrings(t, func() (func() bool, func(...any) error, error) {
				rows, err := db.SqlConn().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
				if err != nil {
					return nil, nil, err
				}
				t.Cleanup(func() { _ = rows.Close() })
				return rows.Next, rows.Scan, nil
			})
		}
		muteAssertDownUp(t, up, down, exec, tables)
		exec(t, up)
	})
	t.Run("postgres", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
		}
		up := muteMigration(t, migrationfs.FS, muteUpFile)
		down := muteMigration(t, migrationfs.FS, muteDownFile)
		exec := func(t *testing.T, q string) {
			t.Helper()
			if _, err := pgPool.Exec(ctx, q); err != nil {
				t.Fatalf("exec: %v", err)
			}
		}
		tables := func(t *testing.T) []string {
			t.Helper()
			return muteStrings(t, func() (func() bool, func(...any) error, error) {
				rows, err := pgPool.Query(ctx,
					`SELECT table_name::text FROM information_schema.tables WHERE table_schema = 'public' ORDER BY 1`)
				if err != nil {
					return nil, nil, err
				}
				t.Cleanup(rows.Close)
				return rows.Next, rows.Scan, nil
			})
		}
		muteAssertDownUp(t, up, down, exec, tables)
		var foreign int
		if err := pgPool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
WHERE contype = 'f' AND conrelid = 'attention_mutes'::regclass`).Scan(&foreign); err != nil {
			t.Fatalf("count constraints: %v", err)
		}
		if foreign != 0 {
			t.Fatalf("%s has %d foreign constraints", muteTable, foreign)
		}
	})
}
