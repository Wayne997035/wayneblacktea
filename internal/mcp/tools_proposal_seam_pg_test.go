package mcp

// Postgres half of the accept-seam tests; the shared helpers are in
// tools_proposal_seam_test.go. Uses the package's mcpPlanTestPgPool container
// and a fresh uuid workspace per test, and skips under -short.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/google/uuid"
)

// newSeamPgServer wires only the stores a goal / project accept needs; the
// other pg* fields stay nil, which the adapter factory must tolerate.
func newSeamPgServer(t *testing.T) (*Server, uuid.UUID) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	wsID := uuid.New()
	pgProposal := proposal.NewStore(mcpPlanTestPgPool, &wsID)
	return &Server{
		pool:       mcpPlanTestPgPool,
		proposal:   pgProposal,
		pgProposal: pgProposal,
		pgGTD:      gtd.NewStore(mcpPlanTestPgPool, &wsID),
	}, wsID
}

// [F1223-20]
func TestAcceptProposal_Seam_Goal_PG(t *testing.T) {
	t.Parallel()
	s, wsID := newSeamPgServer(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam pg goal", baselineCreated(t, r), baselinePgGoalKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselinePgCount(t, "goals", wsID); n != 1 {
		t.Errorf("goals rows = %d, want 1", n)
	}
}

// [F1223-21]
func TestAcceptProposal_Seam_Project_PG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, wsID := newSeamPgServer(t)
	stats := recordSeam(s, seamFault{})
	payload := `{"name":"seam-` + wsID.String() + `","title":"Seam project","area":"engineering"}`

	first := baselineSeed(t, s, proposal.TypeProject, payload)
	r := baselineConfirm(ctx, t, s, first.String(), baselineActionAccept)
	baselineWantKeys(t, "seam pg project", baselineCreated(t, r), baselinePgProjectKeys...)
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}

	second := baselineSeed(t, s, proposal.TypeProject, payload)
	text := seamAccept(ctx, t, s, second, true)
	if !strings.HasPrefix(text, "creating project failed (ref ") {
		t.Errorf("duplicate name text = %q, want prefix %q", text, "creating project failed (ref ")
	}
	assertNoConstraintDetail(t, text)
	baselineWantPending(t, s, second)
	if n := baselinePgCount(t, "projects", wsID); n != 1 {
		t.Errorf("projects rows = %d, want 1", n)
	}
}

// [F1223-22]
func TestAcceptProposal_Seam_Goal_ResolveFailureRollsBack_PG(t *testing.T) {
	t.Parallel()
	s, wsID := newSeamPgServer(t)
	stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
	id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)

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
	if n := baselinePgCount(t, "goals", wsID); n != 0 {
		t.Errorf("goals rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}

// [F1223-28] New() wires the concrete Postgres knowledge store. Not parallel:
// t.Setenv.
func TestNewServer_WiresConcreteKnowledgeStore_PG(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	t.Setenv("WORKSPACE_ID", uuid.New().String())
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:     storage.BackendPostgres,
		PostgresDSN: mcpPlanTestPgPool.Config().ConnString(),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	s, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	concrete, ok := stores.Knowledge().(*knowledge.Store)
	if !ok {
		t.Fatalf("stores.Knowledge() = %T, want *knowledge.Store", stores.Knowledge())
	}
	if s.pgKnowledge == nil || s.pgKnowledge != concrete {
		t.Errorf("pgKnowledge = %p, want %p", s.pgKnowledge, concrete)
	}
	if s.sqliteKnowledge != nil {
		t.Errorf("sqliteKnowledge = %p, want nil on Postgres", s.sqliteKnowledge)
	}
}
