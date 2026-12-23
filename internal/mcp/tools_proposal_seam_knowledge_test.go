package mcp

// Accept-seam tests for the knowledge proposal type (SQLite). The recording
// adapter helpers are in tools_proposal_seam_test.go; the Postgres half is
// tools_proposal_seam_knowledge_pg_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

const (
	// Two headings: the legacy AddItem path would have added a child per one.
	seamKnowledgePayload = `{"title":"seam knowledge","content":"# Alpha\nalpha body\n\n## Beta\nbeta body\n",` +
		`"tags":["seam-a","seam-b"]}`
	seamDuplicateTitle = "My Notes"
)

// [F1223-54] Knowledge is accepted through the seam as exactly one row that
// keeps type, tags and source.
func TestAcceptProposal_Seam_Knowledge_SQLite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeKnowledge, seamKnowledgePayload)

	r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam knowledge", baselineCreated(t, r), baselineKnowledgeKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselineCount(t, fix, "knowledge_items"); n != 1 {
		t.Fatalf("knowledge_items rows = %d, want 1", n)
	}
	var itemType, tags, source sql.NullString
	if err := fix.QueryRowContext(ctx, `SELECT type, tags, source FROM knowledge_items`).
		Scan(&itemType, &tags, &source); err != nil {
		t.Fatalf("read knowledge row: %v", err)
	}
	if itemType.String != string(knowledge.TypeTIL) {
		t.Errorf("type = %q, want %q", itemType.String, knowledge.TypeTIL)
	}
	if want := `["seam-a","seam-b"]`; tags.String != want {
		t.Errorf("tags = %q, want %q", tags.String, want)
	}
	if source.String != "baseline-test" {
		t.Errorf("source = %q, want baseline-test", source.String)
	}
}

// [F1223-55] A failed resolve rolls the knowledge row back.
func TestAcceptProposal_Seam_Knowledge_ResolveFailureRollsBack_SQLite(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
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
	if n := baselineCount(t, fix, "knowledge_items"); n != 0 {
		t.Errorf("knowledge_items rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}

// [F1223-56] A bad knowledge payload is rejected with its own text before any
// transaction opens.
func TestAcceptProposal_Seam_Knowledge_PayloadGate(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	runSeamGateCases(t, proposal.TypeKnowledge, "knowledge_items", []seamGateCase{
		{"not json", `{not json`, "decoding knowledge payload failed (ref ", true},
		{"missing title", `{"title":""}`, "knowledge payload missing title", false},
		{"long title", `{"title":"` + strings.Repeat("a", 513) + `"}`, "knowledge title exceeds 512 bytes", false},
		{
			"long content", `{"title":"t","content":"` + strings.Repeat("a", 65537) + `"}`,
			"knowledge content exceeds 64 KB", false,
		},
		{"many tags", `{"title":"t","tags":[` + strings.Repeat(`"t",`, 50) + `"t"]}`, "too many tags (max 50)", false},
		{
			"long tag", `{"title":"t","tags":["` + strings.Repeat("a", 101) + `"]}`,
			"individual tag exceeds 100 bytes", false,
		},
	})
}

// [F1223-57] A duplicate names the owner's existing item; the log keeps only
// the title length.
func TestAcceptProposal_Seam_Knowledge_DuplicateNamesExisting(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	buf := bufferLogger(t)
	s, fix := newTestWorkSessionServerWithDB(t)
	recordSeam(s, seamFault{materialize: &proposal.OpError{
		Op:  "creating knowledge item",
		Err: knowledge.ErrDuplicate{ExistingTitle: seamDuplicateTitle, Similarity: 0.88},
	}})
	id := baselineSeed(t, s, proposal.TypeKnowledge, seamKnowledgePayload)

	text := seamAccept(context.Background(), t, s, id, true)
	want := `creating knowledge item: similar content already saved: "My Notes" (88% match)`
	if text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	if logged := buf.String(); !strings.Contains(logged, "title_len=8") || strings.Contains(logged, seamDuplicateTitle) {
		t.Errorf("log must carry title_len=8 and not the title: %q", logged)
	}
	baselineWantPending(t, s, id)
	if n := baselineCount(t, fix, "knowledge_items"); n != 0 {
		t.Errorf("knowledge_items rows = %d, want 0", n)
	}
}
