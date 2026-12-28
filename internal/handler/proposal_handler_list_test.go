package handler_test

// [F1224-150] GET /api/proposals without ?type returns every proposal type,
// newest first, and fails as a whole when any one type cannot be read.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/google/uuid"
)

// seedProposal creates one proposal with the given status and created_at.
func seedProposal(
	t *testing.T, store *wbtsqlite.ProposalStore, sdb *wbtsqlite.DB,
	typ proposal.Type, status proposal.Status, createdAt string,
) string {
	t.Helper()
	ctx := context.Background()
	p, err := store.Create(ctx, proposal.CreateParams{Type: typ, Payload: []byte(`{}`)})
	if err != nil {
		t.Fatalf("Create %s: %v", typ, err)
	}
	if status != proposal.StatusPending {
		if _, err := store.Resolve(ctx, p.ID, status); err != nil {
			t.Fatalf("Resolve %s: %v", typ, err)
		}
	}
	if err := sdb.ExecContext(ctx, "UPDATE pending_proposals SET created_at = ? WHERE id = ?",
		createdAt, p.ID.String()); err != nil {
		t.Fatalf("set created_at: %v", err)
	}
	return p.ID.String()
}

func listProposals(t *testing.T, store *wbtsqlite.ProposalStore, query string) (string, []string, []string) {
	t.Helper()
	e := newEcho()
	e.GET("/api/proposals", handler.NewProposalHandler(store).ListProposals)
	rec := performRequest(e, http.MethodGet, "/api/proposals"+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var items []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var ids, types []string
	for _, it := range items {
		ids = append(ids, it.ID)
		types = append(types, it.Type)
	}
	return strings.TrimSpace(rec.Body.String()), ids, types
}

func TestListProposals_OmittedTypeReturnsAllTypes(t *testing.T) {
	_, store, sdb := openGoalProjectSQLiteHandler(t)
	accepted := proposal.StatusAccepted
	// [F1224-247] playbook is one of the types.
	book := seedProposal(t, store, sdb, proposal.TypePlaybook, accepted, "2026-01-07T00:00:00.000Z")
	// Insertion order, the fixed type order and the expected order all differ.
	task := seedProposal(t, store, sdb, proposal.TypeTask, accepted, "2026-01-05T00:00:00.000Z")
	concept := seedProposal(t, store, sdb, proposal.TypeConcept, accepted, "2026-01-02T00:00:00.000Z")
	knowledge := seedProposal(t, store, sdb, proposal.TypeKnowledge, accepted, "2026-01-06T00:00:00.000Z")
	goal := seedProposal(t, store, sdb, proposal.TypeGoal, accepted, "2026-01-01T00:00:00.000Z")
	decision := seedProposal(t, store, sdb, proposal.TypeDecision, accepted, "2026-01-03T00:00:00.000Z")
	project := seedProposal(t, store, sdb, proposal.TypeProject, accepted, "2026-01-04T00:00:00.000Z")

	_, ids, _ := listProposals(t, store, "?status=accepted")
	want := []string{book, knowledge, task, project, decision, concept, goal}
	if !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}
}

// [F1224-247] ?type=playbook is a filter like the others.
func TestListProposals_PlaybookFilter(t *testing.T) {
	_, store, sdb := openGoalProjectSQLiteHandler(t)
	book := seedProposal(t, store, sdb, proposal.TypePlaybook, proposal.StatusPending, "2026-01-01T00:00:00.000Z")
	seedProposal(t, store, sdb, proposal.TypeTask, proposal.StatusPending, "2026-01-02T00:00:00.000Z")

	_, ids, types := listProposals(t, store, "?type=playbook")
	if !slices.Equal(ids, []string{book}) {
		t.Errorf("ids = %v (types %v), want [%s]", ids, types, book)
	}

	e := newEcho()
	e.GET("/api/proposals", handler.NewProposalHandler(store).ListProposals)
	rec := performRequest(e, http.MethodGet, "/api/proposals?type=bogus", "")
	const want = "type must be concept, goal, project, task, decision, knowledge, playbook, or concept_status"
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("bogus type: %d %s", rec.Code, rec.Body.String())
	}
}

func TestListProposals_RejectedNonConceptVisible(t *testing.T) {
	_, store, sdb := openGoalProjectSQLiteHandler(t)
	task := seedProposal(t, store, sdb, proposal.TypeTask, proposal.StatusRejected, "2026-01-01T00:00:00.000Z")
	seedProposal(t, store, sdb, proposal.TypeGoal, proposal.StatusAccepted, "2026-01-02T00:00:00.000Z")

	_, ids, _ := listProposals(t, store, "?status=rejected")
	if !slices.Equal(ids, []string{task}) {
		t.Errorf("ids = %v, want [%s]", ids, task)
	}
}

func TestListProposals_ExplicitTypeUnchanged(t *testing.T) {
	_, store, sdb := openGoalProjectSQLiteHandler(t)
	concept := seedProposal(t, store, sdb, proposal.TypeConcept, proposal.StatusAccepted, "2026-01-01T00:00:00.000Z")
	seedProposal(t, store, sdb, proposal.TypeTask, proposal.StatusAccepted, "2026-01-02T00:00:00.000Z")

	_, ids, types := listProposals(t, store, "?status=all&type=concept")
	if !slices.Equal(ids, []string{concept}) {
		t.Errorf("ids = %v (types %v), want [%s]", ids, types, concept)
	}
}

// failingTypeStore returns one row per type and errors on the third call.
type failingTypeStore struct {
	*fakeProposalStore
	calls int
}

func (f *failingTypeStore) ListAll(_ context.Context, typ string, _ int32) ([]db.PendingProposal, error) {
	f.calls++
	if f.calls == 3 {
		return nil, errors.New("boom")
	}
	return []db.PendingProposal{{ID: uuid.New(), Type: typ, Status: "accepted", Payload: []byte(`{}`)}}, nil
}

func TestListProposals_PartialFailureIs500(t *testing.T) {
	store := &failingTypeStore{fakeProposalStore: newFakeProposalStore()}
	e := newEcho()
	e.GET("/api/proposals", handler.NewProposalHandler(store).ListProposals)
	rec := performRequest(e, http.MethodGet, "/api/proposals?status=all", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "payload") {
		t.Errorf("500 body carries partial rows: %s", rec.Body.String())
	}
}

func TestListProposals_EmptyIsArray(t *testing.T) {
	_, store, _ := openGoalProjectSQLiteHandler(t)
	body, _, _ := listProposals(t, store, "?status=all")
	if body != "[]" {
		t.Errorf("body = %q, want []", body)
	}
}
