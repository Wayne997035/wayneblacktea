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
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v2/migrations/sqlite"
	"github.com/google/uuid"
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

type muteBackend struct {
	// store returns the store of one workspace over the shared database.
	store func(ws *uuid.UUID) today.MuteStore
}

func muteSQLiteBackend(t *testing.T) muteBackend {
	t.Helper()
	db := muteOpenSQLite(t, filepath.Join(t.TempDir(), "w.db"))
	return muteBackend{store: func(ws *uuid.UUID) today.MuteStore { return wbtsqlite.NewAttentionMuteStore(db, ws) }}
}

// mutePGBackend empties the table first: PruneOlderThan spans workspaces, so
// its count would include rows other tests left behind.
func mutePGBackend(t *testing.T) muteBackend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	if _, err := pgPool.Exec(context.Background(), `DELETE FROM attention_mutes`); err != nil {
		t.Fatalf("empty table: %v", err)
	}
	return muteBackend{store: func(ws *uuid.UUID) today.MuteStore { return today.NewPGMuteStore(pgPool, ws) }}
}

func muteEachBackend(t *testing.T, run func(t *testing.T, b muteBackend)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, muteSQLiteBackend(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, mutePGBackend(t)) })
}

var (
	muteTaipei = time.FixedZone("tpe", 8*60*60)
	muteWest   = time.FixedZone("west", -10*60*60)
	muteBase   = time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
)

func mutePut(t *testing.T, s today.MuteStore, key string, until *time.Time, now time.Time) {
	t.Helper()
	if err := s.PutMute(context.Background(), key, until, now); err != nil {
		t.Fatalf("PutMute(%s): %v", key, err)
	}
}

func muteDelete(t *testing.T, s today.MuteStore, key string) {
	t.Helper()
	if err := s.DeleteMute(context.Background(), key); err != nil {
		t.Fatalf("DeleteMute(%s): %v", key, err)
	}
}

// muteRows renders every mute as "key until created_at", in list order. A time
// that is not read back as UTC shows its zone and fails the comparison.
func muteRows(t *testing.T, s today.MuteStore) []string {
	t.Helper()
	mutes, err := s.ListMutes(context.Background())
	if err != nil {
		t.Fatalf("ListMutes: %v", err)
	}
	out := []string{}
	for _, m := range mutes {
		until := "forever"
		if m.Until != nil {
			until = muteStamp(*m.Until)
		}
		out = append(out, m.Key+" "+until+" "+muteStamp(m.CreatedAt))
	}
	return out
}

func muteStamp(t time.Time) string {
	s := t.Format(time.RFC3339Nano)
	if t.Location() != time.UTC {
		s += "(" + t.Location().String() + ")"
	}
	return s
}

func muteWant(t *testing.T, s today.MuteStore, want ...string) {
	t.Helper()
	if got := muteRows(t, s); !slices.Equal(got, want) {
		t.Fatalf("mutes = %q, want %q", got, want)
	}
}

// [F1224-447] Both backends read back what was written, and putting a key again
// replaces until and created_at instead of adding a row.
func TestAttentionMuteStore_Upsert(t *testing.T) {
	muteEachBackend(t, func(t *testing.T, b muteBackend) {
		ws := uuid.New()
		s := b.store(&ws)
		muteWant(t, s)

		// Sub-millisecond digits are cut, not rounded.
		until := time.Date(2026, 12, 25, 8, 0, 0, 123999000, muteTaipei)
		mutePut(t, s, "all", &until, muteBase.Add(456999*time.Microsecond).In(muteTaipei))
		muteWant(t, s, "all 2026-12-25T00:00:00.123Z 2026-12-24T06:00:00.456Z")

		mutePut(t, s, "all", nil, muteBase.Add(time.Hour))
		muteWant(t, s, "all forever 2026-12-24T07:00:00Z")

		later := muteBase.Add(48 * time.Hour)
		mutePut(t, s, "all", &later, muteBase.Add(2*time.Hour))
		muteWant(t, s, "all 2026-12-26T06:00:00Z 2026-12-24T08:00:00Z")

		// Newest created_at first, expired rows included, whatever zone the
		// caller used; equal times fall back to byte order of the key.
		past := muteBase.Add(-time.Hour)
		mutePut(t, s, "old", &past, muteBase.Add(-24*time.Hour).In(muteTaipei))
		mutePut(t, s, "new", nil, muteBase.Add(3*time.Hour).In(muteWest))
		mutePut(t, s, "Z-tie", nil, muteBase.Add(2*time.Hour))
		muteWant(t, s,
			"new forever 2026-12-24T09:00:00Z",
			"Z-tie forever 2026-12-24T08:00:00Z",
			"all 2026-12-26T06:00:00Z 2026-12-24T08:00:00Z",
			"old 2026-12-24T05:00:00Z 2026-12-23T06:00:00Z")

		muteDelete(t, s, "unknown")
		muteDelete(t, s, "all")
		muteDelete(t, s, "Z-tie")
		muteWant(t, s,
			"new forever 2026-12-24T09:00:00Z",
			"old 2026-12-24T05:00:00Z 2026-12-23T06:00:00Z")
	})
}

// [F1224-448] Another workspace can neither read, replace nor delete a mute.
func TestAttentionMuteStore_WorkspaceIsolation(t *testing.T) {
	muteEachBackend(t, func(t *testing.T, b muteBackend) {
		first, second := uuid.New(), uuid.New()
		others := map[string]*uuid.UUID{"another workspace": &second, "no workspace": nil}
		mine := b.store(&first)
		mutePut(t, mine, "all", nil, muteBase)
		const kept = "all forever 2026-12-24T06:00:00Z"

		for name, ws := range others {
			t.Run(name, func(t *testing.T) {
				theirs := b.store(ws)
				muteWant(t, theirs)
				until := muteBase.Add(time.Hour)
				mutePut(t, theirs, "all", &until, muteBase.Add(time.Minute))
				muteWant(t, theirs, "all 2026-12-24T07:00:00Z 2026-12-24T06:01:00Z")
				muteWant(t, mine, kept)
				muteDelete(t, theirs, "all")
				muteWant(t, theirs)
				muteWant(t, mine, kept)
			})
		}

		// No workspace id and the zero id are the same workspace.
		mutePut(t, b.store(nil), "zero", nil, muteBase)
		muteWant(t, b.store(&uuid.Nil), "zero forever 2026-12-24T06:00:00Z")
	})
}

// [F1224-449] Prune deletes only mutes that ended before the cutoff, in every
// workspace, and never one without an end.
func TestAttentionMuteStore_PruneKeepsForever(t *testing.T) {
	muteEachBackend(t, func(t *testing.T, b muteBackend) {
		first, second := uuid.New(), uuid.New()
		a, c := b.store(&first), b.store(&second)
		cutoff := muteBase.Add(-30 * 24 * time.Hour)
		// Zones are chosen so that comparing the unconverted local text would
		// give the opposite answer.
		justBefore := cutoff.Add(-time.Millisecond).In(muteTaipei)
		longBefore := cutoff.Add(-time.Hour).In(muteTaipei)
		atCutoff := cutoff.In(muteWest)
		justAfter := cutoff.Add(time.Hour).In(muteWest)

		mutePut(t, a, "just-before", &justBefore, muteBase)
		mutePut(t, c, "long-before", &longBefore, muteBase)
		mutePut(t, a, "at-cutoff", &atCutoff, muteBase.Add(2*time.Second))
		mutePut(t, c, "just-after", &justAfter, muteBase.Add(time.Second))
		mutePut(t, a, "forever", nil, muteBase.Add(time.Second))

		for i, want := range []int64{2, 0} {
			n, err := a.PruneOlderThan(context.Background(), cutoff.In(muteTaipei))
			if err != nil || n != want {
				t.Fatalf("PruneOlderThan #%d = %d, %v; want %d", i+1, n, err, want)
			}
		}
		muteWant(t, a,
			"at-cutoff 2026-11-24T06:00:00Z 2026-12-24T06:00:02Z",
			"forever forever 2026-12-24T06:00:01Z")
		muteWant(t, c, "just-after 2026-11-24T07:00:00Z 2026-12-24T06:00:01Z")
	})
}

// muteAssertServerStores writes through one bundle and reads through a second
// one, as after a restart, then checks which workspace the row landed in.
func muteAssertServerStores(t *testing.T, cfg storage.FactoryConfig, direct func(ws *uuid.UUID) today.MuteStore) {
	t.Helper()
	ws, other := uuid.New(), uuid.New()
	t.Setenv("WORKSPACE_ID", ws.String())
	open := func() storage.ServerStores {
		stores, err := storage.NewServerStores(context.Background(), cfg)
		if err != nil {
			t.Fatalf("NewServerStores: %v", err)
		}
		return stores
	}
	first := open()
	mutePut(t, first.AttentionMute(), "all", nil, muteBase)
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second := open()
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	const kept = "all forever 2026-12-24T06:00:00Z"
	muteWant(t, second.AttentionMute(), kept)
	muteWant(t, direct(&ws), kept)
	muteWant(t, direct(&other))
}

// [F1224-451] Both ServerStores bundles hand out a mute store of their own
// backend and workspace.
func TestServerStores_AttentionMute(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "w.db")
		db := muteOpenSQLite(t, path)
		muteAssertServerStores(t, storage.FactoryConfig{Backend: storage.BackendSQLite, SQLitePath: path},
			func(ws *uuid.UUID) today.MuteStore { return wbtsqlite.NewAttentionMuteStore(db, ws) })
	})
	t.Run("postgres", func(t *testing.T) {
		b := mutePGBackend(t)
		muteAssertServerStores(t, storage.FactoryConfig{
			Backend: storage.BackendPostgres, PostgresDSN: pgPool.Config().ConnString(),
		}, b.store)
	})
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
