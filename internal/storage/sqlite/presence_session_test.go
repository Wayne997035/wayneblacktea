package sqlite_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/presence/store"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

func openPresenceStore(t *testing.T) (*wbtsqlite.DB, *wbtsqlite.PresenceSessionStore) {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "w.db"), "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db, wbtsqlite.NewPresenceSessionStore(db)
}

// [F1224-390] [F1224-393] Timestamps are fixed-width UTC TEXT, so the prune's
// string comparison follows time order.
func TestPresenceSessionStore_TimestampText(t *testing.T) {
	ctx := context.Background()
	db, s := openPresenceStore(t)
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("tpe", 8*3600))
	if err := s.Upsert(ctx, nil, store.Record{ID: uuid.New(), UpdatedAt: at}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var updated string
	if err := db.QueryRowContext(ctx, `SELECT updated_at FROM presence_sessions`).Scan(&updated); err != nil {
		t.Fatalf("read: %v", err)
	}
	if updated != "2026-01-01T04:00:00.000Z" {
		t.Fatalf("updated_at = %q, want fixed-width UTC", updated)
	}
}

// [F1224-390] A damaged row is an error, and the error quotes none of it.
func TestPresenceSessionStore_CorruptRowErrorHidesContent(t *testing.T) {
	ctx := context.Background()
	db, s := openPresenceStore(t)
	const damaged = `[{"secret-words`
	for column, corrupt := range map[string]func(id string) error{
		"summary_json": func(id string) error {
			_, err := db.SqlConn().ExecContext(ctx, `UPDATE presence_sessions SET summary_json = ? WHERE id = ?`, damaged, id)
			return err
		},
		"recent_runs_json": func(id string) error {
			_, err := db.SqlConn().ExecContext(ctx, `UPDATE presence_sessions SET recent_runs_json = ? WHERE id = ?`, damaged, id)
			return err
		},
	} {
		id := uuid.New()
		if err := s.Upsert(ctx, nil, store.Record{ID: id}); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		if err := corrupt(id.String()); err != nil {
			t.Fatalf("corrupt %s: %v", column, err)
		}
		_, ok, err := s.Get(ctx, nil, id)
		if err == nil || ok {
			t.Fatalf("Get of a corrupt %s = %v, %v; want an error", column, ok, err)
		}
		if strings.Contains(err.Error(), "secret-words") {
			t.Fatalf("error quotes the stored text: %v", err)
		}
	}
}
