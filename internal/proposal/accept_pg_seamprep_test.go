package proposal_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seamPrepPgDeps builds a fully-populated PgAcceptDeps scoped to a fresh
// workspace, so concurrent tests on the shared container never see each
// other's rows.
func seamPrepPgDeps(pool *pgxpool.Pool, wsID uuid.UUID) proposal.PgAcceptDeps {
	return proposal.PgAcceptDeps{
		Pool:      pool,
		Proposal:  proposal.NewStore(pool, &wsID),
		GTD:       gtd.NewStore(pool, &wsID),
		Learning:  learning.NewStore(pool, &wsID),
		Decision:  decision.NewStore(pool, &wsID),
		Knowledge: knowledge.NewStore(pool, nil, &wsID),
	}
}

func seamPrepPgProposal(
	ctx context.Context, t *testing.T, pool *pgxpool.Pool, deps proposal.PgAcceptDeps,
	typ proposal.Type, payload map[string]any,
) *db.PendingProposal {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	prop, err := deps.Proposal.Create(ctx, proposal.CreateParams{Type: typ, Payload: raw, ProposedBy: "test"})
	if err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM pending_proposals WHERE id = $1", prop.ID)
	})
	return prop
}

// TestAcceptAdapter_Decision_StampsActorSession_PG guards [F1208-121]:
// deps.ActorSessionID lands in decisions.actor_session_id; empty stays NULL.
func TestAcceptAdapter_Decision_StampsActorSession_PG(t *testing.T) {
	pool := openBatchTestPgPool(t)
	cases := []struct {
		name      string
		sessionID string
		wantValid bool
		wantValue string
	}{
		{name: "non-empty session is stamped", sessionID: "sess-A", wantValid: true, wantValue: "sess-A"},
		{name: "empty session stays NULL", sessionID: "", wantValid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			wsID := uuid.New()
			deps := seamPrepPgDeps(pool, wsID)
			deps.ActorSessionID = tc.sessionID
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), "DELETE FROM decisions WHERE workspace_id = $1", wsID)
			})
			prop := seamPrepPgProposal(ctx, t, pool, deps, proposal.TypeDecision,
				map[string]any{"title": "stamp me", "decision": "adopt X", "rationale": "because"})

			adapter := proposal.NewPgAcceptAdapter(prop.ID, deps)
			if err := adapter.BeginTx(ctx); err != nil {
				t.Fatalf("BeginTx: %v", err)
			}
			out, err := adapter.Materialize(ctx, prop, nil)
			if err != nil {
				adapter.Rollback(ctx)
				t.Fatalf("Materialize: %v", err)
			}
			if err := adapter.Commit(ctx); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			dec, ok := out.(*db.Decision)
			if !ok {
				t.Fatalf("Materialize returned %T, want *db.Decision", out)
			}

			var got pgtype.Text
			if err := pool.QueryRow(ctx, `SELECT actor_session_id FROM decisions WHERE id = $1`, dec.ID).Scan(&got); err != nil {
				t.Fatalf("read actor_session_id: %v", err)
			}
			if got.Valid != tc.wantValid || got.String != tc.wantValue {
				t.Errorf("actor_session_id = %+v, want Valid=%v String=%q", got, tc.wantValid, tc.wantValue)
			}
		})
	}
}

// TestAcceptAdapter_OpError_PG guards [F1208-123]: each of the six
// materialize failure points returns a *proposal.OpError with the right Op and
// a text starting "<Op>: ". Failure is injected by rolling the tx back before
// Materialize. The underlying pgx error is not asserted (not verified what pgx
// returns for a finished tx). The knowledge PrepareOutOfBand wrap is tested by
// internal/mcp's TestAcceptProposal_Seam_Knowledge_DuplicateNamesExisting_PG.
func TestAcceptAdapter_OpError_PG(t *testing.T) {
	pool := openBatchTestPgPool(t)
	cases := []struct {
		name    string
		typ     proposal.Type
		payload map[string]any
		wantOp  string
	}{
		{"goal", proposal.TypeGoal, map[string]any{"title": "g", "area": "career"}, "creating goal"},
		{"project", proposal.TypeProject, map[string]any{"name": "p", "title": "P", "area": "projects"}, "creating project"},
		{"concept", proposal.TypeConcept, map[string]any{"title": "c", "content": "body"}, "creating concept"},
		{"decision", proposal.TypeDecision, map[string]any{"title": "d", "decision": "x"}, "creating decision"},
		{"task", proposal.TypeTask, map[string]any{
			"title":       "t",
			"description": "Add slog.Info audit row at internal/handler/proposal_handler.go:240 with proposal_id",
			"source_tool": "test",
		}, "creating task"},
		{"knowledge", proposal.TypeKnowledge, map[string]any{"title": "k", "content": "body"}, "creating knowledge item"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WBT_STRICT_VAGUENESS", "")
			ctx := context.Background()
			deps := seamPrepPgDeps(pool, uuid.New())
			prop := seamPrepPgProposal(ctx, t, pool, deps, tc.typ, tc.payload)

			adapter := proposal.NewPgAcceptAdapter(prop.ID, deps)
			prepared, err := adapter.PrepareOutOfBand(ctx, prop)
			if err != nil {
				t.Fatalf("PrepareOutOfBand: %v", err)
			}
			if err := adapter.BeginTx(ctx); err != nil {
				t.Fatalf("BeginTx: %v", err)
			}
			adapter.Rollback(ctx) // tx is now finished: the first DB call fails

			_, err = adapter.Materialize(ctx, prop, prepared)
			if err == nil {
				t.Fatal("Materialize on a rolled-back tx returned nil error")
			}
			var opErr *proposal.OpError
			if !errors.As(err, &opErr) {
				t.Fatalf("errors.As(*proposal.OpError) = false for %T: %v", err, err)
			}
			if opErr.Op != tc.wantOp {
				t.Errorf("OpError.Op = %q, want %q", opErr.Op, tc.wantOp)
			}
			if !strings.HasPrefix(err.Error(), tc.wantOp+": ") {
				t.Errorf("err.Error() = %q, want prefix %q", err.Error(), tc.wantOp+": ")
			}
		})
	}
}
