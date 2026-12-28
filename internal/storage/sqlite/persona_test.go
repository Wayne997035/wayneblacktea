package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
)

// [F1224-373] A failed read is an error, not the defaults: the API must not
// show defaults as if they were stored.
func TestPersonaStore_SQLite_ClosedDBIsAnError(t *testing.T) {
	ctx := context.Background()
	d, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "persona.db"), "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s := sqlite.NewPersonaStore(d, nil)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := s.GetPersona(ctx); err == nil {
		t.Error("GetPersona err = nil")
	}
	if err := s.UpsertPersona(ctx, runtime.DefaultPersonaSettings()); err == nil {
		t.Error("UpsertPersona err = nil")
	}
}
