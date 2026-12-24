package today_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// sqliteStamp is the layout the SQLite stores write timestamps in.
const sqliteStamp = "2006-01-02T15:04:05.000Z07:00"

// newSQLiteBackend opens a fresh database with its own workspace.
func newSQLiteBackend(t *testing.T) backend {
	t.Helper()
	ctx := context.Background()
	d, err := wbtsqlite.Open(ctx, filepath.Join(t.TempDir(), "today.db"), uuid.NewString())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	exec := func(t *testing.T, stmt *sql.Stmt, args []any) {
		t.Helper()
		for i, a := range args {
			if at, ok := a.(time.Time); ok {
				args[i] = at.UTC().Format(sqliteStamp)
			}
			if id, ok := a.(uuid.UUID); ok {
				args[i] = id.String()
			}
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	prepare := func(stmt *sql.Stmt, err error) *sql.Stmt {
		t.Helper()
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		t.Cleanup(func() { _ = stmt.Close() })
		return stmt
	}
	task := prepare(d.SqlConn().PrepareContext(ctx, setTaskSQL))
	prop := prepare(d.SqlConn().PrepareContext(ctx, setProposalSQL))
	return backend{
		tasks:       wbtsqlite.NewGTDStore(d),
		proposals:   wbtsqlite.NewProposalStore(d),
		setTask:     func(t *testing.T, args ...any) { t.Helper(); exec(t, task, args) },
		setProposal: func(t *testing.T, args ...any) { t.Helper(); exec(t, prop, args) },
	}
}
