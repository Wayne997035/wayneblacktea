package mcp

// Accept-seam tests for the concept and decision proposal types (SQLite). The
// recording adapter helpers are in tools_proposal_seam_test.go; the Postgres
// half is tools_proposal_seam_concept_decision_pg_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

const (
	seamConceptPayload = `{"title":"seam concept","content":"body","tags":["a"]}`
	// The forged "source" must be ignored: an accepted proposal stays auto.
	seamDecisionPayload = `{"title":"seam decision","decision":"do it","rationale":"because",` +
		`"session_id":"orig","trigger_tool":"t","source":"human"}`
	seamDecisionSession = "S2b-A"
)

// seamScheduleCount counts review_schedule rows; baselineCount has no key for it.
func seamScheduleCount(t *testing.T, fix *wbtsqlite.DB) int {
	t.Helper()
	var n int
	if err := fix.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM review_schedule`).Scan(&n); err != nil {
		t.Fatalf("count review_schedule: %v", err)
	}
	return n
}

// [F1223-30] A concept is accepted through the seam: the created object is the
// full concept and its review_schedule row exists.
func TestAcceptProposal_Seam_Concept_SQLite(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeConcept, seamConceptPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam concept", baselineCreated(t, r), baselinePgConceptKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselineCount(t, fix, "concepts"); n != 1 {
		t.Errorf("concepts rows = %d, want 1", n)
	}
	if n := seamScheduleCount(t, fix); n != 1 {
		t.Errorf("review_schedule rows = %d, want 1", n)
	}
}

// [F1223-31] The decision row records the accepting session (or the server's
// own id) as actor, keeps source=auto, and is returned as the full object.
func TestAcceptProposal_Seam_Decision_ActorSession_SQLite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, session string }{
		{"caller session", seamDecisionSession},
		{"no session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, fix := newTestWorkSessionServerWithDB(t)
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
			baselineWantKeys(t, "seam decision", baselineCreated(t, r), baselinePgDecisionKeys...)
			if stats.materialize != 1 {
				t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
			}
			var actor, source, decisionCtx sql.NullString
			if err := fix.QueryRowContext(context.Background(),
				`SELECT actor_session_id, source, context FROM decisions WHERE title = ?`, "seam decision").
				Scan(&actor, &source, &decisionCtx); err != nil {
				t.Fatalf("read decision row: %v", err)
			}
			if actor.String != want {
				t.Errorf("actor_session_id = %q, want %q", actor.String, want)
			}
			if source.String != "auto" {
				t.Errorf("source = %q, want auto", source.String)
			}
			if wantCtx := "auto-proposed by trigger_tool=t session=orig"; decisionCtx.String != wantCtx {
				t.Errorf("context = %q, want %q", decisionCtx.String, wantCtx)
			}
		})
	}
}

func seamDecisionWithAlternatives(t *testing.T, alternatives []string) string {
	t.Helper()
	return string(mustMarshal(t, proposal.DecisionProposerPayload{
		Title:        "alt decision",
		Decision:     "do it",
		Rationale:    "because",
		Alternatives: alternatives,
	}))
}

// [F1223-32] Alternatives are appended to the rationale; too many or too long
// ones are rejected with their own texts and nothing is written.
func TestAcceptProposal_Seam_Decision_Alternatives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("appended to rationale", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeDecision, seamDecisionWithAlternatives(t, []string{"a", "b"}))
		seamAccept(ctx, t, s, id, false)
		var rationale string
		if err := fix.QueryRowContext(ctx,
			`SELECT rationale FROM decisions WHERE title = ?`, "alt decision").Scan(&rationale); err != nil {
			t.Fatalf("read rationale: %v", err)
		}
		if want := "because\n\nAlternatives considered:\n- a\n- b"; rationale != want {
			t.Errorf("rationale = %q, want %q", rationale, want)
		}
	})

	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = "x"
	}
	for _, tc := range []struct {
		name         string
		alternatives []string
		want         string
	}{
		{"too many", tooMany, "too many alternatives (max 50)"},
		{"too long", []string{strings.Repeat("a", 101)}, "individual alternative exceeds 100 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, fix := newTestWorkSessionServerWithDB(t)
			id := baselineSeed(t, s, proposal.TypeDecision, seamDecisionWithAlternatives(t, tc.alternatives))
			if got := seamAccept(ctx, t, s, id, true); got != tc.want {
				t.Errorf("text = %q, want %q", got, tc.want)
			}
			baselineWantPending(t, s, id)
			if n := baselineCount(t, fix, "decisions"); n != 0 {
				t.Errorf("decisions rows = %d, want 0", n)
			}
		})
	}
}

// [F1223-33] A failed resolve rolls back the concept (with its review_schedule)
// and the decision.
func TestAcceptProposal_Seam_ConceptDecision_ResolveFailureRollsBack_SQLite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ            proposal.Type
		payload, table string
	}{
		{proposal.TypeConcept, seamConceptPayload, "concepts"},
		{proposal.TypeDecision, seamDecisionPayload, "decisions"},
	} {
		t.Run(string(tc.typ), func(t *testing.T) {
			t.Parallel()
			s, fix := newTestWorkSessionServerWithDB(t)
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
			if n := baselineCount(t, fix, tc.table); n != 0 {
				t.Errorf("%s rows = %d, want 0 after rollback", tc.table, n)
			}
			if n := seamScheduleCount(t, fix); n != 0 {
				t.Errorf("review_schedule rows = %d, want 0 after rollback", n)
			}
			baselineWantPending(t, s, id)
		})
	}
}

type seamGateCase struct {
	name, payload, want string
	prefix              bool
}

// runSeamGateCases asserts each payload is rejected before BeginTx.
func runSeamGateCases(t *testing.T, typ proposal.Type, table string, cases []seamGateCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, fix := newTestWorkSessionServerWithDB(t)
			stats := recordSeam(s, seamFault{})
			id := baselineSeed(t, s, typ, tc.payload)

			text := seamAccept(context.Background(), t, s, id, true)
			if tc.prefix && !strings.HasPrefix(text, tc.want) {
				t.Errorf("text = %q, want prefix %q", text, tc.want)
			}
			if !tc.prefix && text != tc.want {
				t.Errorf("text = %q, want %q", text, tc.want)
			}
			if stats.beginTx != 0 {
				t.Errorf("BeginTx calls = %d, want 0", stats.beginTx)
			}
			baselineWantPending(t, s, id)
			if n := baselineCount(t, fix, table); n != 0 {
				t.Errorf("%s rows = %d, want 0", table, n)
			}
		})
	}
}

// [F1223-34] A bad concept payload is rejected before any transaction opens.
func TestAcceptProposal_Seam_ConceptPayloadGate(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	const decodeFailed = "decoding concept payload failed (ref "
	runSeamGateCases(t, proposal.TypeConcept, "concepts", []seamGateCase{
		{"not json", `{not json`, decodeFailed, true},
		{"numeric source_item_id", `{"title":"t","source_item_id":1}`, decodeFailed, true},
		{"long title", `{"title":"` + strings.Repeat("a", 513) + `"}`, "concept title exceeds 512 bytes", false},
		{"long content", `{"content":"` + strings.Repeat("a", 65537) + `"}`, "concept content exceeds 64 KB", false},
		{"many tags", `{"tags":[` + strings.Repeat(`"t",`, 50) + `"t"]}`, "too many tags (max 50)", false},
	})
}

// [F1223-34] A bad decision payload is rejected before any transaction opens.
func TestAcceptProposal_Seam_DecisionPayloadGate(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	long := strings.Repeat("a", 65537)
	runSeamGateCases(t, proposal.TypeDecision, "decisions", []seamGateCase{
		{"not json", `{not json`, "decoding decision payload failed (ref ", true},
		{"missing title", `{"decision":"d"}`, "decision payload missing title", false},
		{"long title", `{"title":"` + strings.Repeat("a", 513) + `"}`, "decision title exceeds 512 bytes", false},
		{"long decision", `{"title":"t","decision":"` + long + `"}`, "decision text exceeds 64 KB", false},
		{"long rationale", `{"title":"t","rationale":"` + long + `"}`, "decision rationale exceeds 64 KB", false},
	})
}
