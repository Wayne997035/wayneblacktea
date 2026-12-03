package proposal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

// These three tests guard pgAcceptAdapter.materializeGoal/materializeProject/
// materializeConcept against a nil store dependency. Without the guard,
// a.deps.GTD.WithTx(a.tx) (or a.deps.Learning.WithTx(a.tx)) on a nil *Store
// receiver panics inside gtd.Store.WithTx / learning.Store.WithTx (both
// `return &Store{q: s.q.WithTx(tx)}`, which dereferences s.q on a nil
// receiver). materializeGoal/materializeProject are reachable in production
// since PR #17 wired AcceptOrchestration to the HTTP accept-proposal
// endpoint (see dispatch note); materializeConcept is reachable from the same
// endpoint now that TypeConcept accept goes through the seam. No real
// Postgres pool or open tx is needed here — the nil check fires before either
// is touched.
func TestPgAcceptAdapter_MaterializeGoal_NilGTDStore(t *testing.T) {
	a := &pgAcceptAdapter{deps: PgAcceptDeps{GTD: nil}}
	payload, err := json.Marshal(map[string]any{"title": "goal title", "area": "career"})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	prop := &db.PendingProposal{Payload: payload}

	_, err = a.materializeGoal(context.Background(), prop)
	if err == nil {
		t.Fatal("materializeGoal: want error for nil GTD store, got nil (would have panicked on WithTx)")
	}
	if !strings.Contains(err.Error(), "gtd store") {
		t.Errorf("error = %q, want substring %q", err.Error(), "gtd store")
	}
}

func TestPgAcceptAdapter_MaterializeProject_NilGTDStore(t *testing.T) {
	a := &pgAcceptAdapter{deps: PgAcceptDeps{GTD: nil}}
	payload, err := json.Marshal(map[string]any{"name": "proj", "title": "Project", "area": "projects"})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	prop := &db.PendingProposal{Payload: payload}

	_, err = a.materializeProject(context.Background(), prop)
	if err == nil {
		t.Fatal("materializeProject: want error for nil GTD store, got nil (would have panicked on WithTx)")
	}
	if !strings.Contains(err.Error(), "gtd store") {
		t.Errorf("error = %q, want substring %q", err.Error(), "gtd store")
	}
}

// TestPgAcceptAdapter_MaterializeDecision_NilDecisionStore guards
// pgAcceptAdapter.materializeDecision the same way: deleting its nil-store
// guard lets a.deps.Decision.WithTx(a.tx) run on a nil *decision.Store, which
// dereferences s.q and panics. TypeDecision is reachable from the HTTP accept
// path since it was routed through the seam, so a handler wired without a
// Decision dep must get an error back, not a crashed request.
func TestPgAcceptAdapter_MaterializeDecision_NilDecisionStore(t *testing.T) {
	// [F205-02] nil-store guard of the PG adapter's decision materialisation.
	a := &pgAcceptAdapter{deps: PgAcceptDeps{Decision: nil}}
	payload, err := json.Marshal(map[string]any{"title": "decision title", "decision": "adopt X"})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	prop := &db.PendingProposal{Payload: payload}

	_, err = a.materializeDecision(context.Background(), prop)
	if err == nil {
		t.Fatal("materializeDecision: want error for nil Decision store, got nil (would have panicked on WithTx)")
	}
	if !strings.Contains(err.Error(), "decision store") {
		t.Errorf("error = %q, want substring %q", err.Error(), "decision store")
	}
}

// TestPgAcceptAdapter_TypeTask_MaterializeTask_NilGTDStore guards
// pgAcceptAdapter.materializeTask: deleting its nil-store guard lets
// a.deps.GTD.WithTx(a.tx) run on a nil *gtd.Store, which dereferences s.q and
// panics. The payload carries a clean description so the decode that runs
// before the guard passes under any WBT_STRICT_VAGUENESS value (a vague
// payload under a strict environment would fail earlier, on the decode).
func TestPgAcceptAdapter_TypeTask_MaterializeTask_NilGTDStore(t *testing.T) {
	// [F205-15] nil-store guard of the PG adapter's task materialisation.
	a := &pgAcceptAdapter{deps: PgAcceptDeps{GTD: nil}}
	payload, err := json.Marshal(map[string]any{
		"title":       "task title",
		"description": "Add slog.Info audit row to confirm_proposal at internal/handler/proposal_handler.go:240 with proposal_id",
	})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	prop := &db.PendingProposal{Payload: payload}

	_, err = a.materializeTask(context.Background(), prop)
	if err == nil {
		t.Fatal("materializeTask: want error for nil GTD store, got nil (would have panicked on WithTx)")
	}
	if !strings.Contains(err.Error(), "gtd store") {
		t.Errorf("error = %q, want substring %q", err.Error(), "gtd store")
	}
}

func TestPgAcceptAdapter_MaterializeConcept_NilLearningStore(t *testing.T) {
	a := &pgAcceptAdapter{deps: PgAcceptDeps{Learning: nil}}
	payload, err := json.Marshal(map[string]any{"title": "concept title", "content": "concept content"})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	prop := &db.PendingProposal{Payload: payload}

	_, err = a.materializeConcept(context.Background(), prop)
	if err == nil {
		t.Fatal("materializeConcept: want error for nil Learning store, got nil (would have panicked on WithTx)")
	}
	if !strings.Contains(err.Error(), "learning store") {
		t.Errorf("error = %q, want substring %q", err.Error(), "learning store")
	}
}
