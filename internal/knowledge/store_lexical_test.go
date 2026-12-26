package knowledge_test

import (
	"context"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
)

type idleEmbedder struct{}

func (idleEmbedder) Embed(context.Context, string) ([]float32, error) { return nil, nil }

// [F1224-659] The lexical copy has no embedder and the original keeps its own.
// No database is touched.
func TestStore_WithoutEmbeddingKeepsOriginal(t *testing.T) {
	orig := knowledge.NewStore(nil, idleEmbedder{}, nil)
	lexical := orig.WithoutEmbedding()
	if lexical == orig {
		t.Fatal("WithoutEmbedding returned the original")
	}
	if lexical.Embeds() {
		t.Error("the copy still embeds")
	}
	if !orig.Embeds() {
		t.Error("the original lost its embedder")
	}
}
