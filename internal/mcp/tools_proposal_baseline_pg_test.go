package mcp

// Postgres half of the confirm_proposal accept golden tests; the SQLite half
// and the shared helpers are in tools_proposal_baseline_test.go. Uses only the
// shared mcpPlanTestPgPool (tools_plan_pg_test.go) and a fresh uuid workspace,
// and skips under -short like every internal/mcp Postgres test.

import (
	"context"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/server"
)

// newBaselinePgServer wires the stores a Postgres accept touches, all scoped to
// one fresh workspace so concurrent tests on the shared pool cannot collide.
// As in New(), knowledge and pgKnowledge are the same store.
func newBaselinePgServer(t *testing.T) (*Server, uuid.UUID) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	wsID := uuid.New()
	pgGTD := gtd.NewStore(mcpPlanTestPgPool, &wsID)
	pgProposal := proposal.NewStore(mcpPlanTestPgPool, &wsID)
	pgKnowledge := knowledge.NewStore(mcpPlanTestPgPool, nil, &wsID)
	return &Server{
		pool:        mcpPlanTestPgPool,
		pgGTD:       pgGTD,
		gtd:         pgGTD,
		pgProposal:  pgProposal,
		proposal:    pgProposal,
		pgLearning:  learning.NewStore(mcpPlanTestPgPool, &wsID),
		pgDecision:  decision.NewStore(mcpPlanTestPgPool, &wsID),
		knowledge:   pgKnowledge,
		pgKnowledge: pgKnowledge,
		playbook:    playbook.NewStore(mcpPlanTestPgPool, &wsID),
		sessionID:   "baseline-pg-fallback-" + wsID.String(),
	}, wsID
}

// baselinePgCountQueries is the closed set of workspace-scoped row counts.
var baselinePgCountQueries = map[string]string{
	"goals":           `SELECT COUNT(*) FROM goals WHERE workspace_id = $1`,
	"projects":        `SELECT COUNT(*) FROM projects WHERE workspace_id = $1`,
	"concepts":        `SELECT COUNT(*) FROM concepts WHERE workspace_id = $1`,
	"tasks":           `SELECT COUNT(*) FROM tasks WHERE workspace_id = $1`,
	"knowledge_items": `SELECT COUNT(*) FROM knowledge_items WHERE workspace_id = $1`,
	"playbooks":       `SELECT COUNT(*) FROM playbooks WHERE workspace_id = $1`,
}

func baselinePgCount(t *testing.T, table string, wsID uuid.UUID) int {
	t.Helper()
	q, ok := baselinePgCountQueries[table]
	if !ok {
		t.Fatalf("baselinePgCount: unknown table %q", table)
	}
	var n int
	if err := mcpPlanTestPgPool.QueryRow(context.Background(), q, wsID).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// [F1208-115] Postgres accept for all six entity types plus playbook: created
// key sets (the typed structs' JSON, observed with an un-shortened run at
// 39d4d13), and the decision actor rule (session ctx wins, else s.sessionID).
// Not parallel: t.Setenv pins the warn-mode task path.
func TestBaseline_Accept_PG(t *testing.T) {
	t.Setenv("WBT_STRICT_VAGUENESS", "false")
	ctx := context.Background()
	s, wsID := newBaselinePgServer(t)

	cases := []struct {
		name    string
		typ     proposal.Type
		payload string
		table   string
		keys    []string
	}{
		{"goal", proposal.TypeGoal, `{"title":"PG goal","area":"engineering"}`, "goals", baselinePgGoalKeys},
		{
			"project", proposal.TypeProject, `{"name":"pg-proj","title":"PG project","area":"engineering"}`,
			"projects", baselinePgProjectKeys,
		},
		{"concept", proposal.TypeConcept, `{"title":"PG concept","content":"body"}`, "concepts", baselinePgConceptKeys},
		{
			"task warn", proposal.TypeTask,
			`{"title":"PG task","source_tool":"t","suggested_kind":"bogus",` +
				`"description":"Fix kind coercion at internal/handler/proposal_handler.go:240"}`,
			"tasks",
			[]string{"task", "warnings"},
		},
		{
			"knowledge", proposal.TypeKnowledge, `{"title":"PG knowledge","content":"flat body"}`,
			"knowledge_items", baselinePgKnowledgeKeys,
		},
		{
			"playbook", proposal.TypePlaybook, `{"trigger_pattern":"when X","action_template":"do Y"}`,
			"playbooks", baselinePgPlaybookKeys,
		},
	}
	for _, c := range cases {
		id := baselineSeed(t, s, c.typ, c.payload)
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		baselineWantKeys(t, "pg "+c.name, baselineCreated(t, r), c.keys...)
		if got := baselineStatus(t, s, id); got != baselineStatusAccept {
			t.Errorf("pg %s: status = %q, want accepted", c.name, got)
		}
		if n := baselinePgCount(t, c.table, wsID); n != 1 {
			t.Errorf("pg %s: %s rows = %d, want 1", c.name, c.table, n)
		}
	}

	mcpSrv := server.NewMCPServer("baseline", "0")
	actorOf := func(title string) string {
		t.Helper()
		var actor *string
		if err := mcpPlanTestPgPool.QueryRow(ctx,
			`SELECT actor_session_id FROM decisions WHERE workspace_id = $1 AND title = $2`, wsID, title).Scan(&actor); err != nil {
			t.Fatalf("read actor_session_id for %q: %v", title, err)
		}
		if actor == nil {
			return ""
		}
		return *actor
	}

	withSession := mcpSrv.WithContext(ctx, fakeClientSession{id: baselineSessionA})
	idA := baselineSeed(t, s, proposal.TypeDecision, `{"title":"PG decision A","decision":"do it",`+
		`"rationale":"because","session_id":"orig","trigger_tool":"t"}`)
	rA := baselineConfirm(withSession, t, s, idA.String(), baselineActionAccept)
	baselineWantKeys(t, "pg decision", baselineCreated(t, rA), baselinePgDecisionKeys...)
	if got := actorOf("PG decision A"); got != baselineSessionA { // M2 target
		t.Errorf("pg decision with session: actor_session_id = %q, want %q", got, baselineSessionA)
	}

	idB := baselineSeed(t, s, proposal.TypeDecision, `{"title":"PG decision B","decision":"do it",`+
		`"rationale":"because","session_id":"orig","trigger_tool":"t"}`)
	if rB := baselineConfirm(ctx, t, s, idB.String(), baselineActionAccept); rB.IsError {
		t.Fatalf("pg decision without session failed: %s", resultText(rB))
	}
	if got := actorOf("PG decision B"); got != s.sessionID { // M2 target
		t.Errorf("pg decision without session: actor_session_id = %q, want s.sessionID %q", got, s.sessionID)
	}
}

// Observed JSON key sets (see TestBaseline_Accept_PG doc). The playbook keys
// are Go field names because playbook.Playbook has no json tags.
var (
	baselinePgGoalKeys = []string{
		"area", "created_at", "description", "due_date", "id", "status", "title", "updated_at", "workspace_id",
	}
	baselinePgProjectKeys = []string{
		"area", "created_at", "description", "goal_id", "id", "name", "priority", "repo_name", "status",
		"title", "updated_at", "workspace_id",
	}
	baselinePgConceptKeys = []string{
		"archived_at", "base_lambda", "content", "created_at", "id", "importance", "last_recalled_at",
		"recall_count", "status", "tags", "title", "updated_at", "workspace_id",
	}
	baselinePgKnowledgeKeys = []string{
		"archived_at", "base_lambda", "content", "created_at", "decision_id", "embedding", "heading_level",
		"heading_path", "id", "importance", "last_recalled_at", "learning_value", "parent_id", "project_id",
		"recall_count", "source", "tags", "task_id", "title", "type", "updated_at", "url", "workspace_id",
	}
	baselinePgPlaybookKeys = []string{
		"ActionTemplate", "Confidence", "CreatedAt", "Hits", "ID", "LastUsedAt", "SourceDecisionIDs",
		"TriggerPattern", "UpdatedAt", "WorkspaceID",
	}
	baselinePgDecisionKeys = []string{
		"alternatives", "context", "created_at", "decision", "id", "project_id", "rationale", "repo_name",
		"source", "task_id", "title", "workspace_id",
	}
)
