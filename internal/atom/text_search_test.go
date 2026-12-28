package atom_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/testutil/conformance"
)

// textSearchOf names an atom by its keyword.
func textSearchOf(store atom.StoreIface, ws, other uuid.UUID) conformance.TextSearch {
	add := func(ws uuid.UUID) func(*testing.T, string, string) {
		return func(t *testing.T, title, body string) {
			t.Helper()
			if _, err := store.AddAtom(context.Background(), atom.AddAtomParams{
				WorkspaceID: &ws, ParentTable: "decisions", ParentID: uuid.New(), Content: body, Keywords: []string{title},
			}); err != nil {
				t.Fatalf("AddAtom: %v", err)
			}
		}
	}
	find := func(ws uuid.UUID) func(*testing.T, string, int) []string {
		return func(t *testing.T, text string, limit int) (titles []string) {
			t.Helper()
			atoms, err := store.SearchText(context.Background(), &ws, text, limit)
			if err != nil {
				t.Fatalf("SearchText: %v", err)
			}
			for _, a := range atoms {
				titles = append(titles, a.Keywords[0])
			}
			return titles
		}
	}
	return conformance.TextSearch{Add: add(ws), AddOther: add(other), Find: find(ws), FindOther: find(other)}
}

// checkTag finds an atom by its tag alone.
func checkTag(t *testing.T, store atom.StoreIface) {
	t.Helper()
	ws := uuid.New()
	if _, err := store.AddAtom(context.Background(), atom.AddAtomParams{
		WorkspaceID: &ws, ParentTable: "decisions", ParentID: uuid.New(), Content: "內網才連得到。", Tags: []string{"Grafana"},
	}); err != nil {
		t.Fatalf("AddAtom: %v", err)
	}
	if atoms, err := store.SearchText(context.Background(), &ws, "GRAFANA", 10); err != nil || len(atoms) != 1 {
		t.Errorf("by tag: %d atoms (%v), want 1", len(atoms), err)
	}
}

func TestAtomTextSearch_SQLite(t *testing.T) { // [F1224-733]
	d, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "text.db"), "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := sqlite.NewAtomStore(d)
	conformance.RunTextSearch(t, textSearchOf(store, uuid.New(), uuid.New()), "sqlite")
	checkTag(t, store)
}
