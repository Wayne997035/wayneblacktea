package handler_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

// [F1224-243] The Postgres twin of TestConfirmProposal_Playbook_CreatesRow_SQLite.
func TestConfirmProposal_Playbook_CreatesRow_PG(t *testing.T) {
	pool := openGoalProjectTestPgPool(t)
	ctx := context.Background()
	h, propStore := newGoalProjectPGHandler(pool)
	books := playbook.NewStore(pool, nil)
	h.WithPlaybookStore(books)

	src := uuid.New()
	trigger := "pg-playbook-" + uuid.NewString()
	p, err := propStore.Create(ctx, proposal.CreateParams{
		Type: proposal.TypePlaybook, Payload: []byte(pbPayload(t, trigger, "do Y", src.String())),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", p.ID)
		_, _ = pool.Exec(ctx, "DELETE FROM playbooks WHERE trigger_pattern = $1", trigger)
	})

	code, body := pbConfirm(h, p.ID, "accept")
	if code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", code, body)
	}
	got, err := propStore.Get(ctx, p.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != string(proposal.StatusAccepted) {
		t.Errorf("proposal status = %q, want accepted", got.Status)
	}
	var (
		n      int
		action string
		ids    []uuid.UUID
	)
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM playbooks WHERE trigger_pattern = $1", trigger).Scan(&n); err != nil {
		t.Fatalf("count playbooks: %v", err)
	}
	if n != 1 {
		t.Fatalf("playbooks rows = %d, want 1", n)
	}
	if err := pool.QueryRow(ctx,
		"SELECT action_template, source_decision_ids FROM playbooks WHERE trigger_pattern = $1", trigger,
	).Scan(&action, &ids); err != nil {
		t.Fatalf("read playbook: %v", err)
	}
	if action != "do Y" || !slices.Equal(ids, []uuid.UUID{src}) {
		t.Errorf("playbook = %q / %v", action, ids)
	}
}
