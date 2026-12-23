package mcp

// Postgres half of the knowledge accept-seam tests; uses newBaselinePgServer's
// fresh workspace and skips under -short.

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

// fixedEmbedder returns the same unit vector for every text, so any two items
// of one workspace are a 100% match.
type fixedEmbedder struct{}

func (fixedEmbedder) Embed(context.Context, string) ([]float32, error) {
	vec := make([]float32, 768)
	vec[0] = 1
	return vec, nil
}

// [F1223-54]
func TestAcceptProposal_Seam_Knowledge_PG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, wsID := newBaselinePgServer(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeKnowledge, seamKnowledgePayload)

	r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam pg knowledge", baselineCreated(t, r), baselinePgKnowledgeKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselinePgCount(t, "knowledge_items", wsID); n != 1 {
		t.Fatalf("knowledge_items rows = %d, want 1", n)
	}
	var itemType, source string
	var tags []string
	if err := mcpPlanTestPgPool.QueryRow(ctx,
		`SELECT type, tags, source FROM knowledge_items WHERE workspace_id = $1`, wsID).
		Scan(&itemType, &tags, &source); err != nil {
		t.Fatalf("read knowledge row: %v", err)
	}
	if itemType != string(knowledge.TypeTIL) {
		t.Errorf("type = %q, want %q", itemType, knowledge.TypeTIL)
	}
	if want := []string{"seam-a", "seam-b"}; !reflect.DeepEqual(tags, want) {
		t.Errorf("tags = %q, want %q", tags, want)
	}
	if source != "baseline-test" {
		t.Errorf("source = %q, want baseline-test", source)
	}
}

// [F1223-55]
func TestAcceptProposal_Seam_Knowledge_ResolveFailureRollsBack_PG(t *testing.T) {
	t.Parallel()
	s, wsID := newBaselinePgServer(t)
	stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
	id := baselineSeed(t, s, proposal.TypeKnowledge, seamKnowledgePayload)

	text := seamAccept(context.Background(), t, s, id, true)
	if !strings.HasPrefix(text, seamGenericText) {
		t.Errorf("text = %q, want prefix %q", text, seamGenericText)
	}
	if stats.materialize != 1 || len(stats.materializeErrs) != 1 || stats.materializeErrs[0] != nil {
		t.Errorf("Materialize calls = %d errs = %v, want one successful call", stats.materialize, stats.materializeErrs)
	}
	if stats.resolve != 1 {
		t.Errorf("ResolveAccepted calls = %d, want 1", stats.resolve)
	}
	if n := baselinePgCount(t, "knowledge_items", wsID); n != 0 {
		t.Errorf("knowledge_items rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}

// [F1223-57] A real vector-similarity duplicate, found before any transaction
// opens, names the existing item.
func TestAcceptProposal_Seam_Knowledge_DuplicateNamesExisting_PG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, wsID := newBaselinePgServer(t)
	s.pgKnowledge = knowledge.NewStore(mcpPlanTestPgPool, fixedEmbedder{}, &wsID)
	stats := recordSeam(s, seamFault{})
	if _, err := s.pgKnowledge.AddItem(ctx, knowledge.AddItemParams{
		Type: string(knowledge.TypeTIL), Title: seamDuplicateTitle, Content: "existing body",
	}); err != nil {
		t.Fatalf("seed existing item: %v", err)
	}
	id := baselineSeed(t, s, proposal.TypeKnowledge, seamKnowledgePayload)

	text := seamAccept(ctx, t, s, id, true)
	want := `creating knowledge item: similar content already saved: "My Notes" (100% match)`
	if text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	if stats.beginTx != 0 {
		t.Errorf("BeginTx calls = %d, want 0", stats.beginTx)
	}
	if n := baselinePgCount(t, "knowledge_items", wsID); n != 1 {
		t.Errorf("knowledge_items rows = %d, want 1", n)
	}
	baselineWantPending(t, s, id)
}
