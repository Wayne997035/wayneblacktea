package mcp

import (
	"context"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

// TestHandleAcceptProposal_TaskPayloadProjectIDIgnored pins today's behaviour of
// confirm_proposal(accept) for a task proposal: proposal.TaskPayload has no
// project field and the decoder is a plain json.Unmarshal, so a project_id key
// in the payload is dropped, the accept succeeds, and the created task's
// project_id is exactly NULL. A future change that starts reading project_id
// from the payload without validating it makes this red. [F1203-65]
func TestHandleAcceptProposal_TaskPayloadProjectIDIgnored(t *testing.T) {
	// Not parallel: uses t.Setenv(WBT_STRICT_VAGUENESS), which panics in parallel tests.
	t.Setenv("WBT_STRICT_VAGUENESS", "")
	s := newProposalTestServer(t)
	ctx := context.Background()

	title := "payload project MCP task"
	payload := mustMarshal(t, map[string]any{
		"title":       title,
		"description": invalidKindTestDescription,
		"source_tool": "test",
		"project_id":  uuid.NewString(),
	})
	row, err := s.proposal.Create(ctx, proposal.CreateParams{Type: proposal.TypeTask, Payload: payload})
	if err != nil {
		t.Fatalf("create task proposal: %v", err)
	}

	result := callConfirmProposal(t, s, row.ID.String(), "accept")
	if result.IsError {
		t.Fatalf("expected the accept to succeed, got error: %s", resultText(result))
	}

	tasks, err := s.gtd.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	found := 0
	for i := range tasks {
		if tasks[i].Title != title {
			continue
		}
		found++
		if tasks[i].ProjectID.Valid {
			t.Errorf("task project_id = %s, want NULL (the payload's project_id must be ignored)", uuid.UUID(tasks[i].ProjectID.Bytes))
		}
	}
	if found != 1 {
		t.Errorf("tasks titled %q = %d, want 1", title, found)
	}
}
