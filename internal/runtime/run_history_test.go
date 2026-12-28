package runtime_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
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
}

// [F1224-565] With no runs there is nothing more to read.
func TestRunHistory_PagingEmpty(t *testing.T) {
	none := &historyFake{}
	page := historyPage(t, none, "")
	if page.Runs == nil || len(page.Runs) != 0 || none.spanCalls != 0 || none.actionCalls != 0 {
		t.Errorf("no rows: runs %#v, spans %d and actions %d calls", page.Runs, none.spanCalls, none.actionCalls)
	}
}

// historySpan is a span lasting ms milliseconds.
func historySpan(run uuid.UUID, typ trace.SpanType, ms int, m trace.Metadata) runtime.SpanRow {
	return runtime.SpanRow{
		RunID: run, Type: typ, Metadata: m,
		StartedAt: historyNow, FinishedAt: historyNow.Add(time.Duration(ms) * time.Millisecond),
	}
}

func modelSpan(run uuid.UUID, status, model string, in, out int, cost int64) runtime.SpanRow {
	return historySpan(run, trace.SpanModelCall, 5, trace.Metadata{
		Status: status, Model: model, InputTokens: in, OutputTokens: out, CostMicroUSD: cost,
	})
}

// [F1224-566] Steps, models and cost come from the model_call spans, and the
// cost is complete only when every call's cost is known.
func TestRunHistory_Summary(t *testing.T) {
	const haiku = "claude-haiku-5-5"
	runs := historyRuns(2)
	a, b := runs[0].ID, runs[1].ID
	first := historySpan(a, trace.SpanModelCall, 1204, trace.Metadata{
		Status: "ok", Turn: 1, Model: haiku, FinishReason: "tool_use", CostMicroUSD: 200,
		TriggerRef: "secret-ref", PrincipalKind: "human",
	})
	tool := historySpan(a, trace.SpanCapability, -3, trace.Metadata{
		Turn: 1, Status: "failed", Capability: "create_task", ErrorCode: "execution_failed",
	})
	page := historyPage(t, &historyFake{runs: runs, spans: []runtime.SpanRow{
		first, modelSpan(b, "ok", haiku, 1000, 200, 200), tool,
		modelSpan(b, "error", "openai/gpt-oss-120b", 0, 0, 0),
		modelSpan(a, "ok", haiku, 1000, 400, 300),
	}}, "")

	for i, want := range []struct {
		steps    int
		models   []string
		cost     int64
		complete bool
	}{
		{2, []string{haiku}, 500, true},
		{2, []string{haiku, "openai/gpt-oss-120b"}, 200, false},
	} {
		got := page.Runs[i]
		if got.StepCount != want.steps || !slices.Equal(got.Models, want.models) ||
			got.CostMicroUSD != want.cost || got.CostComplete != want.complete {
			t.Errorf("run %d = %d steps %v %d %v, want %+v",
				i, got.StepCount, got.Models, got.CostMicroUSD, got.CostComplete, want)
		}
	}
	wantSteps := []runtime.RunStep{
		{
			Type: trace.SpanModelCall, DurationMS: 1204, Turn: 1, Status: "ok", Model: haiku,
			FinishReason: "tool_use",
		},
		{
			Type: trace.SpanCapability, DurationMS: 0, Turn: 1, Status: "failed", Capability: "create_task",
			ErrorCode: "execution_failed",
		},
		{Type: trace.SpanModelCall, DurationMS: 5, Status: "ok", Model: haiku},
	}
	if got := page.Runs[0].Steps; !slices.Equal(got, wantSteps) {
		t.Errorf("steps = %+v, want %+v", got, wantSteps)
	}

	id := uuid.New()
	only := func(typ trace.SpanType, status string) runtime.SpanRow {
		return historySpan(id, typ, 0, trace.Metadata{Status: status})
	}
	for name, c := range map[string]struct {
		spans    []runtime.SpanRow
		steps    int
		cost     int64
		complete bool
	}{
		"free model":          {[]runtime.SpanRow{modelSpan(id, "ok", "openrouter/free", 10, 5, 0)}, 1, 0, true},
		"no price":            {[]runtime.SpanRow{modelSpan(id, "ok", "mystery-1", 10, 5, 0)}, 1, 0, false},
		"no tokens":           {[]runtime.SpanRow{modelSpan(id, "ok", haiku, 0, 0, 0)}, 1, 0, false},
		"priced yet zero":     {[]runtime.SpanRow{modelSpan(id, "ok", haiku, 1000, 0, 0)}, 1, 0, false},
		"failed with a price": {[]runtime.SpanRow{modelSpan(id, "error", haiku, 1000, 200, 200)}, 1, 200, false},
		"no trace":            {nil, 0, 0, false},
		"no model call": {[]runtime.SpanRow{
			only(trace.SpanTrigger, ""), only(trace.SpanContextCompile, "error"), only(trace.SpanResult, "failed"),
		}, 0, 0, true},
	} {
		run := runtime.RunRow{ID: id, StartedAt: historyNow}
		got := historyPage(t, &historyFake{runs: []runtime.RunRow{run}, spans: c.spans}, "").Runs[0]
		if got.StepCount != c.steps || got.CostMicroUSD != c.cost || got.CostComplete != c.complete {
			t.Errorf("%s = %d steps cost %d complete %v, want %d %d %v",
				name, got.StepCount, got.CostMicroUSD, got.CostComplete, c.steps, c.cost, c.complete)
		}
	}
}

// [F1224-567] A proposal is awaiting only before its expiry, and an action that
// needed no approval has no approval key.
func TestRunHistory_ApprovalState(t *testing.T) {
	runs := historyRuns(1)
	action := func(state string, expires time.Duration) runtime.ActionRow {
		a := runtime.ActionRow{RunID: runs[0].ID, Capability: "create_task", Status: "pending", ApprovalState: state}
		if state != "" {
			a.ExpiresAt = historyNow.Add(expires)
		}
		return a
	}
	f := &historyFake{runs: runs, actions: []runtime.ActionRow{
		action("awaiting", time.Millisecond),
		action("awaiting", 0),
		action("awaiting", -time.Millisecond),
		action("executed", -time.Hour),
		action("rejected", -time.Hour),
		action("", 0),
	}}
	got := historyPage(t, f, "").Runs[0].Actions
	var states []string
	for _, a := range got {
		states = append(states, a.Approval)
	}
	want := []string{"awaiting", "expired", "expired", "executed", "rejected", ""}
	if !slices.Equal(states, want) {
		t.Fatalf("approvals = %q, want %q", states, want)
	}
	plain, err := json.Marshal(got[5])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(plain) != `{"capability":"create_task","status":"pending"}` {
		t.Errorf("action without a proposal = %s", plain)
	}
}
