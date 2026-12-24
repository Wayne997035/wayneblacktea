package handler_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

// [F1224-123] Every HTTP auto-capture path cuts a task title to 500 characters,
// which the accept side takes.
func TestAutologTaskTitle_CappedAt500Runes(t *testing.T) {
	long := strings.Repeat("あ", 600)
	want := strings.Repeat("あ", 500)
	const richNotes = "merged PR #42 at github.com/foo/bar with schema migration in migrations/000051.sql"
	const richRationale = "PR merge with schema change implies follow-up audit task at " +
		"internal/handler/audit.go:120 to add structured logging"
	ctx := context.Background()

	check := func(t *testing.T, got string) {
		t.Helper()
		if got != want {
			t.Errorf("stored title has %d characters, want exactly 500", len([]rune(got)))
		}
	}

	t.Run("direct create without a proposal store", func(t *testing.T) {
		gtdStore := &fakeAutologGTDStore{}
		h := handler.NewAutologHandlerForTest(gtdStore, &fakeAutologSessionStore{}, &fakeAutologDecisionStore{}, nil)
		if err := h.AutoCreateTaskForTest(ctx, long); err != nil {
			t.Fatalf("autoCreateTask: %v", err)
		}
		if len(gtdStore.createdTasks) != 1 {
			t.Fatalf("direct creates = %d, want 1", len(gtdStore.createdTasks))
		}
		check(t, gtdStore.createdTasks[0].Title)
	})

	t.Run("proposal path", func(t *testing.T) {
		gtdStore := &fakeAutologGTDStore{}
		propStore := &fakeAutologProposalStore{}
		h := handler.NewAutologHandlerWithClassifierAndProposalForTest(
			gtdStore, &fakeAutologSessionStore{}, &fakeAutologDecisionStore{}, nil, nil, propStore,
		)
		if err := h.AutoCreateTaskFromClassifierForTest(ctx, long, "bash-hook", "pr_merge", "notes", "", 0); err != nil {
			t.Fatalf("autoCreateTaskFromClassifier: %v", err)
		}
		if len(gtdStore.createdTasks) != 0 {
			t.Fatalf("direct creates = %d, want 0", len(gtdStore.createdTasks))
		}
		creates := propStore.snapshotCreates()
		if len(creates) != 1 {
			t.Fatalf("proposal creates = %d, want 1", len(creates))
		}
		var payload proposal.TaskPayload
		if err := json.Unmarshal(creates[0].Payload, &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		check(t, payload.Title)
	})

	t.Run("high confidence auto-accept", func(t *testing.T) {
		gtdStore := &fakeAutologGTDStore{}
		propStore := &fakeAutologProposalStore{}
		h := handler.NewAutologHandlerWithClassifierAndProposalForTest(
			gtdStore, &fakeAutologSessionStore{}, &fakeAutologDecisionStore{}, nil, nil, propStore,
		)
		err := h.AutoCreateTaskFromClassifierForTest(ctx, long, "bash-hook", "pr_merge", richNotes, richRationale, 0.95)
		if err != nil {
			t.Fatalf("autoCreateTaskFromClassifier: %v", err)
		}
		if creates := propStore.snapshotCreates(); len(creates) != 0 {
			t.Fatalf("proposal creates = %d, want 0", len(creates))
		}
		if len(gtdStore.createdTasks) != 1 {
			t.Fatalf("direct creates = %d, want 1", len(gtdStore.createdTasks))
		}
		check(t, gtdStore.createdTasks[0].Title)
	})
}
