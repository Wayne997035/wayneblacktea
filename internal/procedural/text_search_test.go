package procedural_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/conformance"
)

func textSearchOf(store, other procedural.StoreIface) conformance.TextSearch {
	add := func(store procedural.StoreIface) func(*testing.T, string, string) {
		return func(t *testing.T, title, body string) {
			t.Helper()
			addProcedure(t, store, procedural.AddParams{Title: title, WhenToUse: "-", ApproachMD: body})
		}
	}
	find := func(store procedural.StoreIface) func(*testing.T, string, int) []string {
		return func(t *testing.T, text string, limit int) []string {
			t.Helper()
			return findProcedures(t, store, procedural.QueryFilter{Keywords: text, Limit: limit})
		}
	}
	return conformance.TextSearch{Add: add(store), AddOther: add(other), Find: find(store), FindOther: find(other)}
}

func addProcedure(t *testing.T, store procedural.StoreIface, p procedural.AddParams) {
	t.Helper()
	if _, err := store.Add(context.Background(), p); err != nil {
		t.Fatalf("Add: %v", err)
	}
}

func findProcedures(t *testing.T, store procedural.StoreIface, f procedural.QueryFilter) (titles []string) {
	t.Helper()
	mems, err := store.SearchText(context.Background(), f)
	if err != nil {
		t.Fatalf("SearchText: %v", err)
	}
	for _, m := range mems {
		titles = append(titles, m.Title)
	}
	return titles
}

// runTextSearch adds what only this store has: a repo to stay in, and two
// fields that make up the content.
func runTextSearch(t *testing.T, store, other procedural.StoreIface, backend string) {
	t.Helper()
	conformance.RunTextSearch(t, textSearchOf(store, other), backend)
	addProcedure(t, store, procedural.AddParams{RepoName: "api", Title: "換憑證", WhenToUse: "-", ApproachMD: "先備份舊的。"})
	addProcedure(t, store, procedural.AddParams{RepoName: "web", Title: "換憑證的畫面", WhenToUse: "-", ApproachMD: "先備份舊的。"})
	got := findProcedures(t, store, procedural.QueryFilter{Keywords: "憑證要怎麼換", RepoName: "api"})
	if !slices.Equal(got, []string{"換憑證"}) {
		t.Errorf("%s: in repo api found %q", backend, got)
	}
	addProcedure(t, store, procedural.AddParams{Title: "x", WhenToUse: "磁碟滿了", ApproachMD: "-"})
	got = findProcedures(t, store, procedural.QueryFilter{Keywords: "磁碟滿了怎麼辦"})
	if !slices.Equal(got, []string{"x"}) {
		t.Errorf("%s: by when to use found %q", backend, got)
	}
}

func TestProceduralTextSearch_SQLite(t *testing.T) { // [F1224-734]
	path := filepath.Join(t.TempDir(), "text.db")
	open := func(ws uuid.UUID) procedural.StoreIface {
		d, err := sqlite.Open(context.Background(), path, ws.String())
		if err != nil {
			t.Fatalf("sqlite.Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return sqlite.NewProceduralStore(d)
	}
	runTextSearch(t, open(uuid.New()), open(uuid.New()), "sqlite")
}
