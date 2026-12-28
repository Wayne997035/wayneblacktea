package handler_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// countingRuns is a history store that counts its calls, keeps the time each
// call was given and can fail one of them.
type countingRuns struct {
	runs   []runtime.RunRow
	failAt string
	calls  int
	left   []time.Duration
}

func (s *countingRuns) call(ctx context.Context, name string) error {
	s.calls++
	var left time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	s.left = append(s.left, left)
	if s.failAt == name {
		return errors.New("dial secret-dsn: refused")
	}
	return nil
}

func (s *countingRuns) ListRuns(ctx context.Context, _ runtime.RunQuery) ([]runtime.RunRow, error) {
	return s.runs, s.call(ctx, "runs")
}

func (s *countingRuns) ListSpans(ctx context.Context, _ []uuid.UUID) ([]runtime.SpanRow, error) {
	return nil, s.call(ctx, "spans")
}

func (s *countingRuns) ListActions(ctx context.Context, _ []uuid.UUID) ([]runtime.ActionRow, error) {
	return nil, s.call(ctx, "actions")
}

func getRuns(t *testing.T, store runtime.RunHistoryStore, query url.Values) (int, string) {
	t.Helper()
	e := echo.New()
	e.GET("/api/runtime/runs", handler.NewRunHandler(runtime.NewRunHistory(store, nil)).List)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet,
		"/api/runtime/runs?"+query.Encode(), nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

// [F1224-568] A filter or cursor that is not understood is refused without
// reading anything.
func TestRunHandler_RejectsBadQuery(t *testing.T) {
	const id = "7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11"
	for name, query := range map[string]url.Values{
		"unknown filter":     {"filter": {"other"}},
		"filter in capitals": {"filter": {"FAILED"}},
		"not a cursor":       {"cursor": {"abc"}},
		"millis only":        {"cursor": {"1798246923456"}},
		"no id":              {"cursor": {"1798246923456."}},
		"no millis":          {"cursor": {"." + id}},
		"millis zero":        {"cursor": {"0." + id}},
		"millis negative":    {"cursor": {"-1." + id}},
		"millis past 9999":   {"cursor": {"253402300800000." + id}},
		"id not a uuid":      {"cursor": {"1798246923456.not-a-uuid"}},
	} {
		store := &countingRuns{}
		status, body := getRuns(t, store, query)
		if status != http.StatusBadRequest || body != `{"error":"invalid_request"}` || store.calls != 0 {
			t.Errorf("%s = %d %s, %d store calls", name, status, body, store.calls)
		}
	}
	for name, query := range map[string]url.Values{
		"no filter":      {},
		"empty":          {"filter": {""}, "cursor": {""}},
		"failed":         {"filter": {"failed"}},
		"awaiting":       {"filter": {"awaiting"}},
		"denied":         {"filter": {"denied"}},
		"cursor":         {"cursor": {"1798246923456." + id}},
		"largest cursor": {"cursor": {"253402300799999." + id}},
	} {
		store := &countingRuns{}
		if status, body := getRuns(t, store, query); status != http.StatusOK || store.calls != 1 {
			t.Errorf("control %s = %d %s, %d store calls", name, status, body, store.calls)
		}
	}
}

// [F1224-568] Nothing is an empty array, never null.
func TestRunHandler_EmptyIsArray(t *testing.T) {
	if status, body := getRuns(t, &countingRuns{}, nil); status != http.StatusOK || body != `{"runs":[]}` {
		t.Errorf("no runs = %d %s", status, body)
	}
	bare := &countingRuns{runs: []runtime.RunRow{{ID: uuid.New(), StartedAt: time.Now()}}}
	status, body := getRuns(t, bare, nil)
	for _, want := range []string{`"models":[]`, `"actions":[]`, `"steps":[]`} {
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("bare run = %d %s, want %s", status, body, want)
		}
	}
}

// [F1224-568] A failing read answers a fixed code, and every read has at most
// five seconds.
func TestRunHandler_ErrorsAreConstant(t *testing.T) {
	for _, failAt := range []string{"runs", "spans", "actions"} {
		store := &countingRuns{runs: []runtime.RunRow{{ID: uuid.New(), StartedAt: time.Now()}}, failAt: failAt}
		status, body := getRuns(t, store, nil)
		if status != http.StatusInternalServerError || body != `{"error":"runs_unavailable"}` {
			t.Errorf("%s failing = %d %s", failAt, status, body)
		}
		for i, left := range store.left {
			if left <= 0 || left > 5*time.Second {
				t.Errorf("%s failing: call %d had %v left, want within 5s", failAt, i, left)
			}
		}
	}
}
