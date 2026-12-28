package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v3/migrations/sqlite"
)

// Timestamps are fixed-width TEXT, so a millisecond difference orders
// correctly even across a whole second. [F1224-250]
func TestWebSessionStore_TimestampTextOrder(t *testing.T) {
	ctx := context.Background()
	db, err := wbtsqlite.Open(ctx, filepath.Join(t.TempDir(), "w.db"), "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := wbtsqlite.NewWebSessionStore(db)

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("tpe", 8*3600))
	sess, err := s.Create(ctx, websession.NewSession{TokenHash: "h", Fingerprint: "fp"}, "", base)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	var expires string
	if err := db.QueryRowContext(ctx, `SELECT expires_at FROM web_sessions`).Scan(&expires); err != nil {
		t.Fatalf("read: %v", err)
	}
	if expires != "2026-01-31T04:00:00.000Z" {
		t.Fatalf("expires_at = %q, want fixed-width UTC", expires)
	}
	for at, want := range map[time.Time]bool{
		sess.ExpiresAt.Add(-time.Millisecond): true,
		sess.ExpiresAt:                        false,
		sess.ExpiresAt.Add(time.Millisecond):  false,
	} {
		_, ok, err := s.Lookup(ctx, "h", "fp", at)
		if err != nil || ok != want {
			t.Errorf("Lookup at %v = %v, %v; want %v", at, ok, err, want)
		}
	}
}

// The SQLite down file undoes the up file completely.
func TestWebSessionStore_MigrationDownUp(t *testing.T) {
	ctx := context.Background()
	db, err := wbtsqlite.Open(ctx, filepath.Join(t.TempDir(), "w.db"), "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, f := range []string{"000095_web_sessions.down.sql", "000095_web_sessions.up.sql"} {
		body, err := sqlitemigrations.FS.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := db.SqlConn().ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	if _, err := wbtsqlite.NewWebSessionStore(db).List(ctx, "fp", time.Now()); err != nil {
		t.Fatalf("List after down/up: %v", err)
	}
}
