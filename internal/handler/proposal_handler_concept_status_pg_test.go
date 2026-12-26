package handler_test

import (
	"context"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

// newPGCSBackend uses the shared testcontainers pool (skipped under -short)
// with its own workspace id, and removes that workspace's rows afterwards.
func newPGCSBackend(t *testing.T) csBackend {
	t.Helper()
	pool := openGoalProjectTestPgPool(t)
	ctx := context.Background()
	ws, otherWS := uuid.New(), uuid.New()

	propStore := proposal.NewStore(pool, &ws)
	learningStore := learning.NewStore(pool, &ws)
	otherStore := learning.NewStore(pool, &otherWS)
	deps := proposal.PgAcceptDeps{Pool: pool, Proposal: propStore, Learning: learningStore}
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM review_schedule WHERE workspace_id = ANY($1)`,
			`DELETE FROM concepts WHERE workspace_id = ANY($1)`,
			`DELETE FROM pending_proposals WHERE workspace_id = ANY($1)`,
		} {
			if _, err := pool.Exec(ctx, q, []uuid.UUID{ws, otherWS}); err != nil {
				t.Logf("cleanup %q: %v", q, err)
			}
		}
	})
	one := func(t *testing.T, query string, id uuid.UUID) string {
		t.Helper()
		return scanOneString(t, pool.QueryRow(ctx, query, id).Scan)
	}
	return csBackend{
		newHandler: func(t *testing.T, wrap func(proposal.AcceptAdapter) proposal.AcceptAdapter) *handler.ProposalHandler {
			t.Helper()
			return handler.NewProposalHandler(propStore).
				WithGoalProjectAccept(func(id uuid.UUID) proposal.AcceptAdapter {
					a := proposal.NewPgAcceptAdapter(id, deps)
					if wrap != nil {
						return wrap(a)
					}
					return a
				})
		},
		seed: func(t *testing.T, status string, otherWorkspace bool) uuid.UUID {
			t.Helper()
			store := learningStore
			if otherWorkspace {
				store = otherStore
			}
			c, err := store.CreateConcept(ctx, "concept", "content", []string{"a"})
			if err != nil {
				t.Fatalf("CreateConcept: %v", err)
			}
			exec(t, `UPDATE concepts SET status = $1, updated_at = '2020-01-01T00:00:00Z' WHERE id = $2`, status, c.ID)
			return c.ID
		},
		snapshot: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			return one(t, `SELECT row_to_json(c)::text FROM concepts c WHERE id = $1`, id)
		},
		schedule: func(t *testing.T, id uuid.UUID) string {
			t.Helper()
			return one(t, `SELECT row_to_json(r)::text FROM review_schedule r WHERE concept_id = $1`, id)
		},
		remove: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			exec(t, `DELETE FROM concepts WHERE id = $1`, id)
		},
		archive: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			exec(t, `UPDATE concepts SET archived_at = '2021-01-01T00:00:00Z' WHERE id = $1`, id)
		},
		reviewed: func(t *testing.T, id uuid.UUID) {
			t.Helper()
			exec(t, `UPDATE review_schedule SET review_count = 99 WHERE concept_id = $1`, id)
		},
		create: func(t *testing.T, typ proposal.Type, payload []byte) uuid.UUID {
			t.Helper()
			p, err := propStore.Create(ctx, proposal.CreateParams{WorkspaceID: &ws, Type: typ, Payload: payload})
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

func TestConceptStatus_Accept_PG(t *testing.T) { runCSAccept(t, newPGCSBackend) }

func TestConceptStatus_Batch_PG(t *testing.T) { runCSBatch(t, newPGCSBackend(t)) }
