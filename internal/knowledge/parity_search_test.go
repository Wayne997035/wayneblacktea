package knowledge_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/testutil/conformance"
	"github.com/Wayne997035/wayneblacktea/v3/internal/testutil/sqlitetemplate"
)

// openSearchDB returns how to open one new database, each time with a workspace
// of its own.
func openSearchDB(t *testing.T) func() knowledge.StoreIface {
	t.Helper()
	path := sqlitetemplate.Path(t, knowledgeParitySmokeTemplateKey, knowledgeParitySmokeMigrator, "knowledge-search.db")
	return func() knowledge.StoreIface {
		d, err := sqlite.Open(context.Background(), path, uuid.NewString())
		if err != nil {
			t.Fatalf("sqlite.Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return sqlite.NewKnowledgeStore(d)
	}
}

// [F1224-714] [F1224-715]
func TestKnowledgeTextSearch_SQLite(t *testing.T) {
	open := openSearchDB(t)
	conformance.RunKnowledgeTextSearch(t, open(), open(), "sqlite")
}

// [F1224-738]
func TestKnowledgeEnglishFoundUnchanged_SQLite(t *testing.T) {
	conformance.RunKnowledgeEnglishFound(t, openSearchDB(t)(), "sqlite")
}

// [F1224-738]
func TestKnowledgeEnglishFoundUnchanged_Postgres(t *testing.T) {
	ws := uuid.New()
	conformance.RunKnowledgeEnglishFound(t, knowledge.NewStore(openKnowledgePgPool(t), nil, &ws), "postgres")
}

// [F1224-738]
func TestKnowledgeEnglishFallback_SQLite(t *testing.T) {
	conformance.RunKnowledgeEnglishFallback(t, openSearchDB(t)(), "sqlite")
}

// [F1224-738]
func TestKnowledgeEnglishFallback_Postgres(t *testing.T) {
	ws := uuid.New()
	conformance.RunKnowledgeEnglishFallback(t, knowledge.NewStore(openKnowledgePgPool(t), nil, &ws), "postgres")
}

// [F1224-738] What only the vector search found is an answer too: nothing is
// added to it.
func TestKnowledgeVectorFoundUnchanged_Postgres(t *testing.T) {
	pool, ws, ctx := openKnowledgePgPool(t), uuid.New(), context.Background()
	plain := knowledge.NewStore(pool, nil, &ws)
	store := knowledge.NewStore(pool, fixedVecEmbedder{vec: parityQueryVec()}, &ws)
	signIn := knowledge.AddItemParams{Type: "til", Title: "Sign-in", Content: "near in meaning"}
	if _, err := store.AddItem(ctx, signIn); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	form := knowledge.AddItemParams{Type: "til", Title: "Login form", Content: "shares a word"}
	if _, err := plain.AddItem(ctx, form); err != nil {
		t.Fatalf("AddItem: %v", err)
	}
	got, err := store.Search(ctx, "How did we fix the login page timeout?", 10)
	if err != nil || len(got) != 1 || got[0].Title != "Sign-in" {
		t.Errorf("got %+v, %v, want only what the vector search found", got, err)
	}
}

// [F1224-713] [F1224-715]
func TestKnowledgeTextSearch_Postgres(t *testing.T) {
	pool := openKnowledgePgPool(t)
	a, b := uuid.New(), uuid.New()
	conformance.RunKnowledgeTextSearch(t, knowledge.NewStore(pool, nil, &a), knowledge.NewStore(pool, nil, &b), "postgres")
}
