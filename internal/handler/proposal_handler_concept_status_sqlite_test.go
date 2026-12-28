package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/google/uuid"
)

func newSQLiteCSBackend(t *testing.T) csBackend {
	t.Helper()
	ctx := context.Background()
	sdb, err := wbtsqlite.Open(ctx, ":memory:", uuid.NewString())
	if err != nil {
		t.Fatalf("wbtsqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = sdb.Close() })

	propStore := wbtsqlite.NewProposalStore(sdb)
	learningStore := wbtsqlite.NewLearningStore(sdb)
	deps := wbtsqlite.AcceptDeps{Proposal: propStore, Learning: learningStore}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	return csBackend{
		newHandler: func(t *testing.T, wrap func(proposal.AcceptAdapter) proposal.AcceptAdapter) *handler.ProposalHandler {
			t.Helper()
			return handler.NewProposalHandler(propStore).
				WithGoalProjectAccept(func(id uuid.UUID) proposal.AcceptAdapter {
					a := wbtsqlite.NewAcceptAdapter(id, deps)
					if wrap != nil {
						return wrap(a)
					}
					return a
				})
		},
		seed: func(t *testing.T, status string, otherWorkspace bool) uuid.UUID {
			t.Helper()
			c, err := learningStore.CreateConcept(ctx, "concept", "content", []string{"a"})
			if err != nil {
				t.Fatalf("CreateConcept: %v", err)
			}
			must(t, sdb.ExecContext(ctx,
				`UPDATE concepts SET status = ?, updated_at = '2020-01-01T00:00:00.000Z' WHERE id = ?`,
				status, c.ID.String()))
			if otherWorkspace {
				must(t, sdb.ExecContext(ctx, `UPDATE concepts SET workspace_id = ? WHERE id = ?`,
					uuid.NewString(), c.ID.String()))
			}
			return c.ID
		},
		snapshot: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			return scanOneString(t, sdb.QueryRowContext(ctx, `SELECT json_object('id', id, 'title', title,
				'content', content, 'tags', tags, 'created_at', created_at, 'updated_at', updated_at,
				'workspace_id', workspace_id, 'status', status, 'importance', importance, 'recall_count', recall_count,
				'last_recalled_at', last_recalled_at, 'base_lambda', base_lambda, 'archived_at', archived_at)
				FROM concepts WHERE id = ?`, id.String()).Scan)
		},
		schedule: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			return scanOneString(t, sdb.QueryRowContext(ctx, `SELECT json_object('id', id, 'stability', stability,
				'difficulty', difficulty, 'due_date', due_date, 'last_review_at', last_review_at,
				'review_count', review_count, 'updated_at', updated_at)
				FROM review_schedule WHERE concept_id = ?`, id.String()).Scan)
		},
		remove: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			must(t, sdb.ExecContext(ctx, `DELETE FROM concepts WHERE id = ?`, id.String()))
		},
		archive: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			must(t, sdb.ExecContext(ctx,
				`UPDATE concepts SET archived_at = '2021-01-01T00:00:00.000Z' WHERE id = ?`, id.String()))
		},
		reviewed: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			must(t, sdb.ExecContext(ctx,
				`UPDATE review_schedule SET review_count = 99 WHERE concept_id = ?`, id.String()))
		},
		create: func(t *testing.T, typ proposal.Type, payload []byte) uuid.UUID {
			t.Helper()
			p, err := propStore.Create(ctx, proposal.CreateParams{Type: typ, Payload: payload})
			if err != nil {
				t.Fatalf("Create proposal: %v", err)
			}
			return p.ID
		},
		status: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			p, err := propStore.Get(ctx, id)
			if err != nil {
				t.Fatalf("Get proposal: %v", err)
			}
			return p.Status
		},
	}
}

func TestConceptStatus_Accept_SQLite(t *testing.T) { runCSAccept(t, newSQLiteCSBackend) }

func TestConceptStatus_Batch_SQLite(t *testing.T) { runCSBatch(t, newSQLiteCSBackend(t)) }

// csFakeStore holds one pending concept_status proposal and counts resolves.
type csFakeStore struct {
	row      db.PendingProposal
	resolves int
}

func (f *csFakeStore) ListPending(context.Context) ([]db.PendingProposal, error) { return nil, nil }

func (f *csFakeStore) ListAll(context.Context, string, int32) ([]db.PendingProposal, error) {
	return nil, nil
}

func (f *csFakeStore) Get(context.Context, uuid.UUID) (*db.PendingProposal, error) {
	row := f.row
	return &row, nil
}

func (f *csFakeStore) Resolve(context.Context, uuid.UUID, proposal.Status) (*db.PendingProposal, error) {
	f.resolves++
	row := f.row
	return &row, nil
}

// [F1224-696] without the accept adapter nothing is marked accepted: the
// status would never change.
func TestConceptStatus_AdapterNotWired_FailsClosed(t *testing.T) {
	id := uuid.New()
	store := &csFakeStore{row: db.PendingProposal{
		ID: id, Type: string(proposal.TypeConceptStatus), Status: proposalPending,
		Payload: []byte(`{"source_entity_id":"` + uuid.NewString() + `","new_status":"mastered"}`),
	}}
	h := handler.NewProposalHandler(store)

	requireErrorBody(t, postConfirm(h, id, acceptBody), http.StatusInternalServerError, taskBatchInternalError)

	entry := decodeBatchResultEntry(t, postConfirmBatch(t, h, batchActionAccept, id).Body.Bytes(), id.String())
	if entry.OK || entry.Skipped || entry.Error != taskBatchInternalError {
		t.Errorf("batch entry = %+v, want ok:false error %q", entry, taskBatchInternalError)
	}
	if store.resolves != 0 {
		t.Errorf("Resolve called %d times, want 0", store.resolves)
	}
}

// [F1224-696]
func TestConceptStatus_ListFilter(t *testing.T) {
	be := newSQLiteCSBackend(t)
	h := be.newHandler(t, nil)
	cs := be.propose(t, uuid.New(), csMastered)
	goal := be.create(t, proposal.TypeGoal, []byte(`{"title":"g"}`))
	e := newEcho()
	e.GET("/api/proposals", h.ListProposals)

	list := func(query string) map[string]bool {
		t.Helper()
		rec := performRequest(e, http.MethodGet, "/api/proposals"+query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", query, rec.Code, rec.Body.String())
		}
		var rows []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := map[string]bool{}
		for _, r := range rows {
			out[r.ID] = true
		}
		return out
	}

	if got := list("?type=concept_status"); len(got) != 1 || !got[cs.String()] {
		t.Errorf("?type=concept_status = %v, want only %s", got, cs)
	}
	if got := list(""); len(got) != 2 || !got[cs.String()] || !got[goal.String()] {
		t.Errorf("no type = %v, want %s and %s", got, cs, goal)
	}
}
