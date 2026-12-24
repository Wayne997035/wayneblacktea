package outcome_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

const mergedSuccess = "success"

// firstCreateFails errors on the first CreateOutcome call, whichever task it
// is for: map iteration order is random.
type firstCreateFails struct {
	outcome.StoreIface
	calls int
}

func (f *firstCreateFails) CreateOutcome(
	ctx context.Context, p outcome.CreateOutcomeParams,
) (outcome.Outcome, error) {
	f.calls++
	if f.calls == 1 {
		return outcome.Outcome{}, errors.New("disk full")
	}
	return f.StoreIface.CreateOutcome(ctx, p)
}

func mergedTestStore(t *testing.T) *wbtsqlite.OutcomeStore {
	t.Helper()
	d, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return wbtsqlite.NewOutcomeStore(d)
}

func rowsFor(t *testing.T, s outcome.StoreIface, id uuid.UUID) []outcome.Outcome {
	t.Helper()
	all, err := s.ListRecentOutcomes(context.Background(), nil, "task", 50)
	if err != nil {
		t.Fatalf("ListRecentOutcomes: %v", err)
	}
	var out []outcome.Outcome
	for _, o := range all {
		if o.EntityID == id {
			out = append(out, o)
		}
	}
	return out
}

// [F1224-148]
func TestRecordMergedTasks(t *testing.T) {
	t.Parallel()
	t.Run("success rows carry the workspace; false entries are skipped", mergedWritesTrueEntries)
	t.Run("one failed write does not stop the rest", mergedContinuesAfterFailure)
	t.Run("an existing failure is superseded, not rewritten", mergedSupersedesFailure)
	t.Run("nil store is a no-op", func(_ *testing.T) {
		ws := uuid.New()
		outcome.RecordMergedTasks(context.Background(), nil, &ws, map[uuid.UUID]bool{uuid.New(): true})
	})
}

// [F1224-148]
func mergedWritesTrueEntries(t *testing.T) {
	ws := uuid.New()
	s := mergedTestStore(t)
	done, skipped := uuid.New(), uuid.New()
	outcome.RecordMergedTasks(context.Background(), s, &ws, map[uuid.UUID]bool{done: true, skipped: false})

	rows := rowsFor(t, s, done)
	if len(rows) != 1 || rows[0].Result != mergedSuccess {
		t.Fatalf("rows = %+v, want one success", rows)
	}
	if rows[0].WorkspaceID == nil || *rows[0].WorkspaceID != ws {
		t.Errorf("workspace_id = %v, want %s", rows[0].WorkspaceID, ws)
	}
	if got := rowsFor(t, s, skipped); len(got) != 0 {
		t.Errorf("false entry got %d rows, want 0", len(got))
	}
}

// [F1224-148]
func mergedContinuesAfterFailure(t *testing.T) {
	ws := uuid.New()
	s := mergedTestStore(t)
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	applied := map[uuid.UUID]bool{ids[0]: true, ids[1]: true, ids[2]: true}
	outcome.RecordMergedTasks(context.Background(), &firstCreateFails{StoreIface: s}, &ws, applied)

	written := 0
	for _, id := range ids {
		for _, o := range rowsFor(t, s, id) {
			if o.Result == mergedSuccess {
				written++
			}
		}
	}
	if written != 2 {
		t.Errorf("success rows = %d, want 2", written)
	}
}

// [F1224-148]
func mergedSupersedesFailure(t *testing.T) {
	ctx := context.Background()
	ws := uuid.New()
	s := mergedTestStore(t)
	id := uuid.New()
	old, err := s.CreateOutcome(ctx, outcome.CreateOutcomeParams{
		WorkspaceID: &ws, EntityType: "task", EntityID: id, Result: "failure", Notes: "broke prod",
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	outcome.RecordMergedTasks(ctx, s, &ws, map[uuid.UUID]bool{id: true})

	rows := rowsFor(t, s, id)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
	}
	for _, o := range rows {
		if o.ID == old.ID {
			if o.Result != "failure" || o.Notes != "broke prod" {
				t.Errorf("old row was rewritten: %+v", o)
			}
			continue
		}
		if o.Result != mergedSuccess || o.SupersedesID == nil || *o.SupersedesID != old.ID {
			t.Errorf("new row = %+v, want success superseding %s", o, old.ID)
		}
	}
}
