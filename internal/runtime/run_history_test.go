package runtime_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// historyFake answers with fixed rows and keeps what it was asked.
type historyFake struct {
	runs    []runtime.RunRow
	spans   []runtime.SpanRow
	actions []runtime.ActionRow

	queries                 []runtime.RunQuery
	spanCalls, actionCalls  int
	spanAsked, actionsAsked []uuid.UUID
}

func (f *historyFake) ListRuns(_ context.Context, q runtime.RunQuery) ([]runtime.RunRow, error) {
	f.queries = append(f.queries, q)
	return f.runs, nil
}

func (f *historyFake) ListSpans(_ context.Context, ids []uuid.UUID) ([]runtime.SpanRow, error) {
	f.spanCalls++
	f.spanAsked = ids
	return f.spans, nil
}

func (f *historyFake) ListActions(_ context.Context, ids []uuid.UUID) ([]runtime.ActionRow, error) {
	f.actionCalls++
	f.actionsAsked = ids
	return f.actions, nil
}

var historyNow = time.Date(2026, 12, 26, 1, 2, 3, 456_000_000, time.UTC)

func historyPage(t *testing.T, f *historyFake, cursor string) runtime.RunPage {
	t.Helper()
	h := runtime.NewRunHistory(f, func() time.Time { return historyNow })
	page, err := h.Page(context.Background(), "", cursor)
	if err != nil {
		t.Fatalf("Page: %v", err)
	}
	return page
}

func historyRuns(n int) []runtime.RunRow {
	out := make([]runtime.RunRow, n)
	for i := range out {
		out[i] = runtime.RunRow{
			ID: uuid.New(), TriggerType: "user_intent", Status: "completed",
			StartedAt: historyNow.Add(-time.Duration(i) * time.Second),
		}
	}
	return out
}

// [F1224-565] A page holds 20; the cursor is there only when a 21st row is, and
// it brings back exactly the 20th row's time and id.
func TestRunHistory_Paging(t *testing.T) {
	full := &historyFake{runs: historyRuns(20)}
	if page := historyPage(t, full, ""); len(page.Runs) != 20 || page.NextCursor != "" {
		t.Errorf("20 rows: %d runs cursor %q, want 20 and none", len(page.Runs), page.NextCursor)
	}
	if q := full.queries[0]; q.Limit != 21 || q.Before != nil || !q.Now.Equal(historyNow) {
		t.Errorf("first query = %+v, want limit 21, no cursor", q)
	}

	more := &historyFake{runs: historyRuns(21)}
	page := historyPage(t, more, "")
	if len(page.Runs) != 20 || page.NextCursor == "" {
		t.Fatalf("21 rows: %d runs cursor %q, want 20 and one", len(page.Runs), page.NextCursor)
	}
	if len(more.spanAsked) != 20 || len(more.actionsAsked) != 20 {
		t.Errorf("asked spans of %d and actions of %d runs, want 20", len(more.spanAsked), len(more.actionsAsked))
	}
	last := more.runs[19]
	historyPage(t, more, page.NextCursor)
	before := more.queries[1].Before
	if before == nil || !before.StartedAt.Equal(last.StartedAt) || before.ID != last.ID {
		t.Errorf("cursor %q came back as %+v, want %v %v", page.NextCursor, before, last.StartedAt, last.ID)
	}

	none := &historyFake{}
	page = historyPage(t, none, "")
	if page.Runs == nil || len(page.Runs) != 0 || none.spanCalls != 0 || none.actionCalls != 0 {
		t.Errorf("no rows: runs %#v, spans %d and actions %d calls", page.Runs, none.spanCalls, none.actionCalls)
	}
}
