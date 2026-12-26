package knowledge_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/conformance"
	"github.com/Wayne997035/wayneblacktea/v2/internal/testutil/sqlitetemplate"
)

// [F1224-714] [F1224-715]
func TestKnowledgeTextSearch_SQLite(t *testing.T) {
	path := sqlitetemplate.Path(t, knowledgeParitySmokeTemplateKey, knowledgeParitySmokeMigrator, "knowledge-search.db")
	open := func() knowledge.StoreIface {
		d, err := sqlite.Open(context.Background(), path, uuid.NewString())
		if err != nil {
			t.Fatalf("sqlite.Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return sqlite.NewKnowledgeStore(d)
	}
	conformance.RunKnowledgeTextSearch(t, open(), open(), "sqlite")
}

// [F1224-713] [F1224-715]
func TestKnowledgeTextSearch_Postgres(t *testing.T) {
	pool := openKnowledgePgPool(t)
	a, b := uuid.New(), uuid.New()
	conformance.RunKnowledgeTextSearch(t, knowledge.NewStore(pool, nil, &a), knowledge.NewStore(pool, nil, &b), "postgres")
}
