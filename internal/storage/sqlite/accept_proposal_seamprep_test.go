package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

// seamPrepDeps builds a fully-populated AcceptDeps over one :memory: database.
func seamPrepDeps(ctx context.Context, t *testing.T) (*sqlite.DB, sqlite.AcceptDeps) {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d, sqlite.AcceptDeps{
		Proposal:  sqlite.NewProposalStore(d),
		GTD:       sqlite.NewGTDStore(d),
		Learning:  sqlite.NewLearningStore(d),
		Decision:  sqlite.NewDecisionStore(d),
		Knowledge: sqlite.NewKnowledgeStore(d),
	}
}

func seamPrepProposal(
	ctx context.Context, t *testing.T, deps sqlite.AcceptDeps,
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
	return prop
}

// TestAcceptAdapter_Decision_StampsActorSession_SQLite guards [F1208-122]:
// deps.ActorSessionID lands in decisions.actor_session_id; empty stays NULL.
func TestAcceptAdapter_Decision_StampsActorSession_SQLite(t *testing.T) {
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
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			d, deps := seamPrepDeps(ctx, t)
			deps.ActorSessionID = tc.sessionID
			prop := seamPrepProposal(ctx, t, deps, proposal.TypeDecision,
				map[string]any{"title": "stamp me", "decision": "adopt X", "rationale": "because"})

			adapter := sqlite.NewAcceptAdapter(prop.ID, deps)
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

			var got sql.NullString
			if err := d.QueryRowContext(ctx, `SELECT actor_session_id FROM decisions WHERE id = ?1`, dec.ID.String()).Scan(&got); err != nil {
				t.Fatalf("read actor_session_id: %v", err)
			}
			if got.Valid != tc.wantValid || got.String != tc.wantValue {
				t.Errorf("actor_session_id = %+v, want Valid=%v String=%q", got, tc.wantValid, tc.wantValue)
			}
		})
	}
}

// TestAcceptAdapter_OpError_SQLite guards [F1208-124]: each of the six
// materialize failure points returns a *proposal.OpError with the right Op,
// the text starts with "<Op>: ", and the driver error is still reachable.
// Failure is injected by rolling the tx back before Materialize, so the first
// DB call of the type fails. The knowledge PrepareOutOfBand wrap has no test:
// SQLite's Prepare only fails on a URL duplicate and PrepareOutOfBand sends no
// URL, so no input can reach it (guarded by the Op grep count instead).
func TestAcceptAdapter_OpError_SQLite(t *testing.T) {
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
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, deps := seamPrepDeps(ctx, t)
			prop := seamPrepProposal(ctx, t, deps, tc.typ, tc.payload)

			adapter := sqlite.NewAcceptAdapter(prop.ID, deps)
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
			if !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("errors.Is(err, sql.ErrTxDone) = false, driver error lost: %v", err)
			}
		})
	}
}
