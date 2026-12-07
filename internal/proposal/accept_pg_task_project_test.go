package proposal_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestAcceptTaskProposal_Postgres_PayloadProjectIDIgnored pins today's behaviour
// of the Postgres accept adapter for a task proposal: TaskPayload has no project
// field and the decoder is a plain json.Unmarshal, so a project_id key in the
// payload is dropped, the accept succeeds and the task row's project_id is
// exactly NULL. The adapter calls CreateTask under WithTx, which now checks a
// project it is given, so this also shows the accept never hands it one. A
// future change that starts reading project_id from the payload without
// validating it makes this red. [F1203-65]
func TestAcceptTaskProposal_Postgres_PayloadProjectIDIgnored(t *testing.T) {
	pool := openBatchTestPgPool(t)
	// Not parallel: t.Setenv (WBT_STRICT_VAGUENESS) panics in parallel tests.
	t.Setenv("WBT_STRICT_VAGUENESS", "")
	ctx := context.Background()
	wsID := uuid.New()
	store := proposal.NewStore(pool, &wsID)

	title := "pg payload project " + wsID.String()
	payload, err := json.Marshal(map[string]any{
		"title":       title,
		"description": "Pin the accept path at internal/proposal/accept_pg.go:193",
		"source_tool": "test",
		"project_id":  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	row, err := store.Create(ctx, proposal.CreateParams{Type: proposal.TypeTask, Payload: payload})
	if err != nil {
		t.Fatalf("Create proposal: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", row.ID)
		_, _ = pool.Exec(ctx, "DELETE FROM tasks WHERE workspace_id = $1", wsID)
	})

	adapter := proposal.NewPgAcceptAdapter(row.ID, proposal.PgAcceptDeps{
		Pool:     pool,
		Proposal: store,
		GTD:      gtd.NewStore(pool, &wsID),
	})
	if _, _, err := proposal.AcceptOrchestration(ctx, row.ID, adapter); err != nil {
		t.Fatalf("AcceptOrchestration: %v", err)
	}

	var projectID pgtype.UUID
	var n int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE workspace_id = $1 AND title = $2`, wsID, title).Scan(&n); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	if n != 1 {
		t.Fatalf("tasks titled %q = %d, want 1", title, n)
	}
	const projectIDByTitle = `SELECT project_id FROM tasks WHERE workspace_id = $1 AND title = $2`
	if err := pool.QueryRow(ctx, projectIDByTitle, wsID, title).Scan(&projectID); err != nil {
		t.Fatalf("read project_id: %v", err)
	}
	if projectID.Valid {
		t.Errorf("tasks.project_id = %s, want NULL (the payload's project_id must be ignored)", uuid.UUID(projectID.Bytes))
	}
}
