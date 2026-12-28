package skill_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/skill"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/testutil/conformance"
)

// textSearchOf is store seen from workspace ws, and other from otherWS.
func textSearchOf(store, other skill.StoreIface, ws, otherWS uuid.UUID) conformance.TextSearch {
	add := func(store skill.StoreIface) func(*testing.T, string, string) {
		return func(t *testing.T, title, body string) {
			t.Helper()
			if _, err := store.Add(context.Background(), skill.AddParams{Name: title, Description: body}); err != nil {
				t.Fatalf("Add: %v", err)
			}
		}
	}
	find := func(store skill.StoreIface, ws uuid.UUID) func(*testing.T, string, int) []string {
		id := ws.String()
		return func(t *testing.T, text string, limit int) (titles []string) {
			t.Helper()
			skills, err := store.SearchText(context.Background(),
				skill.SearchFilter{WorkspaceID: &id, Query: text, Limit: limit})
			if err != nil {
				t.Fatalf("SearchText: %v", err)
			}
			for _, sk := range skills {
				titles = append(titles, sk.Name)
			}
			return titles
		}
	}
	return conformance.TextSearch{
		Add: add(store), AddOther: add(other), Find: find(store, ws), FindOther: find(other, otherWS),
	}
}

func TestSkillTextSearch_SQLite(t *testing.T) { // [F1224-735]
	path := filepath.Join(t.TempDir(), "text.db")
	open := func(ws uuid.UUID) skill.StoreIface {
		d, err := sqlite.Open(context.Background(), path, ws.String())
		if err != nil {
			t.Fatalf("sqlite.Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return sqlite.NewSkillStore(d)
	}
	a, b := uuid.New(), uuid.New()
	conformance.RunTextSearch(t, textSearchOf(open(a), open(b), a, b), "sqlite")
}
