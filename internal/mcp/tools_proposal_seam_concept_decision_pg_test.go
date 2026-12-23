package mcp

// Postgres half of the concept / decision accept-seam tests; uses
// newBaselinePgServer's fresh workspace and skips under -short.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

// Closed set of workspace-scoped row counts the baseline map does not carry.
const (
	seamPgDecisionCountQuery = `SELECT COUNT(*) FROM decisions WHERE workspace_id = $1`
	seamPgScheduleCountQuery = `SELECT COUNT(*) FROM review_schedule WHERE workspace_id = $1`
)

func seamPgCount(t *testing.T, query string, wsID uuid.UUID) int {
	t.Helper()
	var n int
	if err := mcpPlanTestPgPool.QueryRow(context.Background(), query, wsID).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// [F1223-30]
func TestAcceptProposal_Seam_Concept_PG(t *testing.T) {
	t.Parallel()
	s, wsID := newBaselinePgServer(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeConcept, seamConceptPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam pg concept", baselineCreated(t, r), baselinePgConceptKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselinePgCount(t, "concepts", wsID); n != 1 {
		t.Errorf("concepts rows = %d, want 1", n)
	}
	if n := seamPgCount(t, seamPgScheduleCountQuery, wsID); n != 1 {
		t.Errorf("review_schedule rows = %d, want 1", n)
	}
}

// [F1223-31]
func TestAcceptProposal_Seam_Decision_ActorSession_PG(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, session string }{
		{"caller session", seamDecisionSession},
		{"no session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, wsID := newBaselinePgServer(t)
			stats := recordSeam(s, seamFault{})
			id := baselineSeed(t, s, proposal.TypeDecision, seamDecisionPayload)
			ctx, want := context.Background(), s.sessionID
			if tc.session != "" {
				ctx, want = s.MCPServer().WithContext(ctx, fakeClientSession{id: tc.session}), tc.session
			}
			if want == "" {
				t.Fatal("expected actor is empty; the assertion would be vacuous")
			}

			r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
			baselineWantKeys(t, "seam pg decision", baselineCreated(t, r), baselinePgDecisionKeys...)
			if stats.materialize != 1 {
				t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
			}
			var actor, source string
			if err := mcpPlanTestPgPool.QueryRow(context.Background(),
				`SELECT COALESCE(actor_session_id, ''), source FROM decisions WHERE workspace_id = $1`, wsID).
				Scan(&actor, &source); err != nil {
				t.Fatalf("read decision row: %v", err)
			}
			if actor != want {
				t.Errorf("actor_session_id = %q, want %q", actor, want)
			}
			if source != "auto" {
				t.Errorf("source = %q, want auto", source)
			}
		})
	}
}

// [F1223-33]
func TestAcceptProposal_Seam_ConceptDecision_ResolveFailureRollsBack_PG(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ     proposal.Type
		payload string
		count   string
	}{
		{proposal.TypeConcept, seamConceptPayload, `SELECT COUNT(*) FROM concepts WHERE workspace_id = $1`},
		{proposal.TypeDecision, seamDecisionPayload, seamPgDecisionCountQuery},
	} {
		t.Run(string(tc.typ), func(t *testing.T) {
			t.Parallel()
			s, wsID := newBaselinePgServer(t)
			stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
			id := baselineSeed(t, s, tc.typ, tc.payload)

			text := seamAccept(context.Background(), t, s, id, true)
			if !strings.HasPrefix(text, seamGenericText) {
				t.Errorf("text = %q, want prefix %q", text, seamGenericText)
			}
			if stats.materialize != 1 || len(stats.materializeErrs) != 1 || stats.materializeErrs[0] != nil {
				t.Errorf("Materialize calls = %d errs = %v, want one successful call",
					stats.materialize, stats.materializeErrs)
			}
			if stats.resolve != 1 {
				t.Errorf("ResolveAccepted calls = %d, want 1", stats.resolve)
			}
			if n := seamPgCount(t, tc.count, wsID); n != 0 {
				t.Errorf("%s rows = %d, want 0 after rollback", tc.typ, n)
			}
			if n := seamPgCount(t, seamPgScheduleCountQuery, wsID); n != 0 {
				t.Errorf("review_schedule rows = %d, want 0 after rollback", n)
			}
			baselineWantPending(t, s, id)
		})
	}
}
