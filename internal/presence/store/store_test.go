package store_test

// Every contract below runs against both backends: Postgres (testcontainers)
// and SQLite. -short drops the Postgres half.

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v2/migrations/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	upFile   = "000098_presence_sessions.up.sql"
	downFile = "000098_presence_sessions.down.sql"

	nameSQLite   = "sqlite"
	namePostgres = "postgres"
)

var (
	pgOnce sync.Once
	pgPool *pgxpool.Pool
	pgDSN  string
	pgErr  error
)

// startPostgres applies only 000098: the table has no FK and depends on no
// other table. The image and the extension are for NewServerStores, whose pool
// needs the vector type on every connection. [F1224-766]
func startPostgres() (*pgxpool.Pool, string, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_presence"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, "", err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, "", err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, "", err
	}
	body, err := migrationfs.FS.ReadFile(upFile)
	if err != nil {
		return nil, "", err
	}
	for _, q := range []string{`CREATE EXTENSION IF NOT EXISTS vector`, string(body)} {
		if _, err := pool.Exec(ctx, q); err != nil {
			return nil, "", err
		}
	}
	return pool, dsn, nil
}

func requirePostgres(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	pgOnce.Do(func() { pgPool, pgDSN, pgErr = startPostgres() })
	if pgErr != nil {
		t.Fatalf("start postgres: %v", pgErr)
	}
	if _, err := pgPool.Exec(context.Background(), `TRUNCATE presence_sessions`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
}

type backend struct {
	store store.Store
	// raw returns the two stored JSON documents and created_at as text.
	raw func(t *testing.T, id uuid.UUID) (summary, runs, createdAt string)
}

func sqliteBackend(t *testing.T) backend {
	t.Helper()
	db := openSQLite(t)
	return backend{
		store: wbtsqlite.NewPresenceSessionStore(db),
		raw: func(t *testing.T, id uuid.UUID) (summary, runs, createdAt string) {
			t.Helper()
			err := db.QueryRowContext(context.Background(),
				`SELECT summary_json, recent_runs_json, created_at FROM presence_sessions WHERE id = ?`, id.String()).
				Scan(&summary, &runs, &createdAt)
			if err != nil {
				t.Fatalf("raw row: %v", err)
			}
			return summary, runs, createdAt
		},
	}
}

func postgresBackend(t *testing.T) backend {
	t.Helper()
	requirePostgres(t)
	return backend{
		store: store.NewPGStore(pgPool),
		raw: func(t *testing.T, id uuid.UUID) (summary, runs, createdAt string) {
			t.Helper()
			err := pgPool.QueryRow(context.Background(),
				`SELECT summary_json::text, recent_runs_json::text, created_at::text FROM presence_sessions WHERE id = $1`, id).
				Scan(&summary, &runs, &createdAt)
			if err != nil {
				t.Fatalf("raw row: %v", err)
			}
			return summary, runs, createdAt
		},
	}
}

func openSQLite(t *testing.T) *wbtsqlite.DB {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "w.db"), "")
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

func eachBackend(t *testing.T, run func(t *testing.T, b backend)) {
	t.Helper()
	t.Run(nameSQLite, func(t *testing.T) { run(t, sqliteBackend(t)) })
	t.Run(namePostgres, func(t *testing.T) { run(t, postgresBackend(t)) })
}

func testNow() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func record(id uuid.UUID, seq int64, user string, updatedAt time.Time) store.Record {
	return store.Record{
		ID:      id,
		LastSeq: seq,
		Turns: []store.Turn{{
			User: user, Assistant: "answer", Proposal: "proposal", Notes: []string{"note one", "note two"},
		}},
		Runs:      []store.RecentRun{{RunID: "run-1", Status: "completed", FinishedAt: testNow().Add(-time.Hour)}},
		UpdatedAt: updatedAt,
	}
}

func upsert(t *testing.T, s store.Store, ws *uuid.UUID, r store.Record) {
	t.Helper()
	if err := s.Upsert(context.Background(), ws, r); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
}

func get(t *testing.T, s store.Store, ws *uuid.UUID, id uuid.UUID) (store.Record, bool) {
	t.Helper()
	r, ok, err := s.Get(context.Background(), ws, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return r, ok
}

func mustGet(t *testing.T, s store.Store, ws *uuid.UUID, id uuid.UUID) store.Record {
	t.Helper()
	r, ok := get(t, s, ws, id)
	if !ok {
		t.Fatal("row not found")
	}
	return r
}

// assertSame compares every field of two records.
func assertSame(t *testing.T, got, want store.Record) {
	t.Helper()
	if got.ID != want.ID || got.LastSeq != want.LastSeq || !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Fatalf("record = %v/%d/%v, want %v/%d/%v", got.ID, got.LastSeq, got.UpdatedAt, want.ID, want.LastSeq, want.UpdatedAt)
	}
	if !reflect.DeepEqual(got.Turns, want.Turns) {
		t.Fatalf("turns = %#v, want %#v", got.Turns, want.Turns)
	}
	if !reflect.DeepEqual(got.Runs, want.Runs) {
		t.Fatalf("runs = %#v, want %#v", got.Runs, want.Runs)
	}
}

// [F1224-390] Round trip, overwrite, empty arrays and timestamps.
func TestPresenceStore_Contract_DualBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		assertRoundTripAndOverwrite(t, b)
		assertEmptyArrays(t, b)
		assertTimestamps(t, b)
	})
}

func assertRoundTripAndOverwrite(t *testing.T, b backend) {
	t.Helper()
	ws, id := uuid.New(), uuid.New()
	if r, ok := get(t, b.store, &ws, id); ok {
		t.Fatalf("Get of a missing row = %+v", r)
	}
	// Older than any retention window: Get does not judge expiry.
	first := record(id, 1, "first", testNow().Add(-90*24*time.Hour))
	upsert(t, b.store, &ws, first)
	assertSame(t, mustGet(t, b.store, &ws, id), first)
	_, _, created := b.raw(t, id)

	time.Sleep(5 * time.Millisecond)
	second := record(id, 2, "second", testNow())
	upsert(t, b.store, &ws, second)
	assertSame(t, mustGet(t, b.store, &ws, id), second)
	if _, _, after := b.raw(t, id); after != created {
		t.Fatalf("created_at changed on overwrite: %s -> %s", created, after)
	}
}

func assertEmptyArrays(t *testing.T, b backend) {
	t.Helper()
	ws := uuid.New()
	for name, r := range map[string]store.Record{
		"nil":   {ID: uuid.New(), LastSeq: 1},
		"empty": {ID: uuid.New(), LastSeq: 1, Turns: []store.Turn{}, Runs: []store.RecentRun{}},
	} {
		upsert(t, b.store, &ws, r)
		if summary, runs, _ := b.raw(t, r.ID); summary != "[]" || runs != "[]" {
			t.Fatalf("%s arrays stored as %q and %q, want []", name, summary, runs)
		}
		got := mustGet(t, b.store, &ws, r.ID)
		if got.Turns == nil || len(got.Turns) != 0 || got.Runs == nil || len(got.Runs) != 0 {
			t.Fatalf("%s arrays read back as %#v and %#v, want empty non-nil", name, got.Turns, got.Runs)
		}
	}
}

func assertTimestamps(t *testing.T, b backend) {
	t.Helper()
	ws := uuid.New()
	in := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.FixedZone("tpe", 8*3600))
	r := record(uuid.New(), 1, "time", in)
	upsert(t, b.store, &ws, r)
	got := mustGet(t, b.store, &ws, r.ID)
	if want := time.Date(2026, 3, 3, 21, 6, 7, 123000000, time.UTC); !got.UpdatedAt.Equal(want) || got.UpdatedAt.Location() != time.UTC {
		t.Fatalf("UpdatedAt = %v, want %v", got.UpdatedAt, want)
	}

	zero := record(uuid.New(), 1, "zero", time.Time{})
	before := time.Now().Add(-time.Minute)
	upsert(t, b.store, &ws, zero)
	got = mustGet(t, b.store, &ws, zero.ID)
	if got.UpdatedAt.Before(before) || got.UpdatedAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("zero UpdatedAt read back as %v, want about now", got.UpdatedAt)
	}
}

// [F1224-391] Another workspace can neither read, change nor delete a row; a
// row without a workspace stays reachable.
func TestPresenceStore_WorkspaceIsolation_DualBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		assertOtherWorkspaceShutOut(t, b)
		assertNullWorkspace(t, b)
	})
}

func assertOtherWorkspaceShutOut(t *testing.T, b backend) {
	t.Helper()
	owner, other := uuid.New(), uuid.New()
	mine := record(uuid.New(), 5, "mine", testNow())
	upsert(t, b.store, &owner, mine)

	for name, ws := range map[string]*uuid.UUID{"another workspace": &other, "no workspace": nil} {
		if r, ok := get(t, b.store, ws, mine.ID); ok {
			t.Fatalf("%s reads the row: %+v", name, r)
		}
		for _, seq := range []int64{9, 1} {
			err := b.store.Upsert(context.Background(), ws, record(mine.ID, seq, "theirs", testNow()))
			if !errors.Is(err, store.ErrOtherWorkspace) {
				t.Fatalf("%s Upsert with seq %d = %v, want ErrOtherWorkspace", name, seq, err)
			}
			assertSame(t, mustGet(t, b.store, &owner, mine.ID), mine)
		}
		if err := b.store.Delete(context.Background(), ws, mine.ID); err != nil {
			t.Fatalf("%s Delete: %v", name, err)
		}
		assertSame(t, mustGet(t, b.store, &owner, mine.ID), mine)
	}

	if err := b.store.Delete(context.Background(), &owner, mine.ID); err != nil {
		t.Fatalf("owner Delete: %v", err)
	}
	if _, ok := get(t, b.store, &owner, mine.ID); ok {
		t.Fatal("the owner's Delete left the row")
	}
}

func assertNullWorkspace(t *testing.T, b backend) {
	t.Helper()
	other := uuid.New()
	first := record(uuid.New(), 1, "null", testNow())
	upsert(t, b.store, nil, first)
	assertSame(t, mustGet(t, b.store, nil, first.ID), first)

	second := record(first.ID, 2, "null again", testNow())
	upsert(t, b.store, nil, second)
	assertSame(t, mustGet(t, b.store, nil, first.ID), second)

	if _, ok := get(t, b.store, &other, first.ID); ok {
		t.Fatal("a workspace reads the row without a workspace")
	}
	if err := b.store.Delete(context.Background(), &other, first.ID); err != nil {
		t.Fatalf("other Delete: %v", err)
	}
	assertSame(t, mustGet(t, b.store, nil, first.ID), second)
	if err := b.store.Delete(context.Background(), nil, first.ID); err != nil {
		t.Fatalf("Delete without workspace: %v", err)
	}
	if _, ok := get(t, b.store, nil, first.ID); ok {
		t.Fatal("Delete without workspace left the row")
	}
}

// [F1224-392] A late write with an older LastSeq changes nothing, and among
// concurrent writers the largest LastSeq wins.
func TestPresenceStore_OlderSeqDoesNotOverwrite_DualBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ws, id := uuid.New(), uuid.New()
		newest := record(id, 5, "newest", testNow().Add(-time.Hour))
		upsert(t, b.store, &ws, newest)
		upsert(t, b.store, &ws, record(id, 4, "stale", testNow()))
		assertSame(t, mustGet(t, b.store, &ws, id), newest)

		same := record(id, 5, "same seq", testNow())
		upsert(t, b.store, &ws, same)
		assertSame(t, mustGet(t, b.store, &ws, id), same)

		assertConcurrentLargestSeqWins(t, b.store, &ws)
	})
}

func assertConcurrentLargestSeqWins(t *testing.T, s store.Store, ws *uuid.UUID) {
	t.Helper()
	const writers = 20
	id := uuid.New()
	records := make([]store.Record, writers)
	for i := range records {
		records[i] = record(id, int64(i+1), uuid.NewString(), testNow())
	}
	var wg sync.WaitGroup
	for _, r := range records {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Upsert(context.Background(), ws, r); err != nil {
				t.Errorf("Upsert seq %d: %v", r.LastSeq, err)
			}
		}()
	}
	wg.Wait()
	assertSame(t, mustGet(t, s, ws, id), records[writers-1])
}

// [F1224-393] Prune deletes only rows updated before the cutoff, in every
// workspace.
func TestPresenceStore_Prune_DualBackend(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ws := uuid.New()
		now := testNow()
		cutoff := now.Add(-30 * 24 * time.Hour)
		rows := []struct {
			name string
			ws   *uuid.UUID
			at   time.Time
			kept bool
		}{
			{"expired", &ws, cutoff.Add(-time.Millisecond), false},
			{"expired without workspace", nil, cutoff.Add(-24 * time.Hour), false},
			{"at the cutoff", &ws, cutoff, true},
			{"recent", nil, now.Add(-24 * time.Hour), true},
		}
		ids := make([]uuid.UUID, len(rows))
		for i, row := range rows {
			ids[i] = uuid.New()
			upsert(t, b.store, row.ws, record(ids[i], 1, row.name, row.at))
		}
		n, err := b.store.PruneOlderThan(context.Background(), cutoff)
		if err != nil || n != 2 {
			t.Fatalf("PruneOlderThan = %d, %v; want 2", n, err)
		}
		for i, row := range rows {
			if _, ok := get(t, b.store, row.ws, ids[i]); ok != row.kept {
				t.Errorf("%s: present = %v, want %v", row.name, ok, row.kept)
			}
		}
	})
}

// schema is what the down/up test needs from a backend.
type schema struct {
	exec func(t *testing.T, script string)
	// objects counts the table and its index.
	objects func(t *testing.T) int
	// foreignKeys counts the foreign keys declared on the table.
	foreignKeys func(t *testing.T) int
}

func scanCount(t *testing.T, row interface{ Scan(...any) error }) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func assertDownUp(t *testing.T, s schema, read func(string) ([]byte, error)) {
	t.Helper()
	apply := func(name string) {
		body, err := read(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		s.exec(t, string(body))
	}
	if n := s.objects(t); n != 2 {
		t.Fatalf("objects before = %d, want table and index", n)
	}
	apply(downFile)
	if n := s.objects(t); n != 0 {
		t.Fatalf("objects after down = %d, want 0", n)
	}
	apply(upFile)
	if n := s.objects(t); n != 2 {
		t.Fatalf("objects after up = %d, want table and index", n)
	}
	if n := s.foreignKeys(t); n != 0 {
		t.Fatalf("foreign keys = %d, want none", n)
	}
}

// [F1224-394] The down file undoes the up file and there is no foreign key.
func TestPresenceSessionsMigration_DownUp_DualBackend(t *testing.T) {
	ctx := context.Background()
	t.Run(nameSQLite, func(t *testing.T) {
		db := openSQLite(t)
		assertDownUp(t, schema{
			exec: func(t *testing.T, script string) {
				t.Helper()
				if _, err := db.SqlConn().ExecContext(ctx, script); err != nil {
					t.Fatalf("exec: %v", err)
				}
			},
			objects: func(t *testing.T) int {
				t.Helper()
				return scanCount(t, db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master
WHERE name IN ('presence_sessions', 'idx_presence_sessions_updated_at')`))
			},
			foreignKeys: func(t *testing.T) int {
				t.Helper()
				return scanCount(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_list('presence_sessions')`))
			},
		}, sqlitemigrations.FS.ReadFile)
	})
	t.Run(namePostgres, func(t *testing.T) {
		requirePostgres(t)
		assertDownUp(t, schema{
			exec: func(t *testing.T, script string) {
				t.Helper()
				if _, err := pgPool.Exec(ctx, script); err != nil {
					t.Fatalf("exec: %v", err)
				}
			},
			objects: func(t *testing.T) int {
				t.Helper()
				return scanCount(t, pgPool.QueryRow(ctx, `SELECT count(*) FROM pg_class
WHERE relname IN ('presence_sessions', 'idx_presence_sessions_updated_at')`))
			},
			foreignKeys: func(t *testing.T) int {
				t.Helper()
				return scanCount(t, pgPool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
WHERE contype = 'f' AND conrelid = 'presence_sessions'::regclass`))
			},
		}, migrationfs.FS.ReadFile)
	})
}

// [F1224-395] Each ServerStores bundle hands out its own backend's store.
func TestServerStores_PresenceSession(t *testing.T) {
	t.Run(nameSQLite, func(t *testing.T) {
		t.Setenv("WORKSPACE_ID", "")
		assertBundle(t, storage.FactoryConfig{
			Backend:    storage.BackendSQLite,
			SQLitePath: filepath.Join(t.TempDir(), "w.db"),
		}, &wbtsqlite.PresenceSessionStore{})
	})
	t.Run(namePostgres, func(t *testing.T) {
		requirePostgres(t)
		t.Setenv("WORKSPACE_ID", uuid.NewString())
		assertBundle(t, storage.FactoryConfig{Backend: storage.BackendPostgres, PostgresDSN: pgDSN}, &store.PGStore{})
	})
}

// assertBundle opens the bundle and writes and reads one row through it.
func assertBundle(t *testing.T, cfg storage.FactoryConfig, want store.Store) {
	t.Helper()
	stores, err := storage.NewServerStores(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() {
		if err := stores.Close(); err != nil {
			t.Errorf("close stores: %v", err)
		}
	})
	s := stores.PresenceSession()
	if reflect.TypeOf(s) != reflect.TypeOf(want) {
		t.Fatalf("PresenceSession() is %T, want %T", s, want)
	}
	r := record(uuid.New(), 1, "bundle", testNow())
	upsert(t, s, stores.WorkspaceID(), r)
	assertSame(t, mustGet(t, s, stores.WorkspaceID(), r.ID), r)
}
