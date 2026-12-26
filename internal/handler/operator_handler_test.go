package handler_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
)

// fakeOperators records each call and its deadline and answers with err.
type fakeOperators struct {
	err    error
	calls  []string
	within []time.Duration // time left of each call; 0 without a deadline
}

func (f *fakeOperators) note(ctx context.Context, call string) {
	f.calls = append(f.calls, call)
	var left time.Duration
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	f.within = append(f.within, left)
}

func (f *fakeOperators) List(ctx context.Context) (operator.Overview, error) {
	f.note(ctx, "list")
	return operator.Overview{Operators: []operator.View{}, DailyLimitMicroUSD: 7}, f.err
}

func (f *fakeOperators) control(ctx context.Context, action, key string) (operator.View, error) {
	f.note(ctx, action+" "+key)
	return operator.View{Key: key}, f.err
}

func (f *fakeOperators) Pause(ctx context.Context, key string) (operator.View, error) {
	return f.control(ctx, "pause", key)
}

func (f *fakeOperators) Resume(ctx context.Context, key string) (operator.View, error) {
	return f.control(ctx, "resume", key)
}

func (f *fakeOperators) Disable(ctx context.Context, key string) (operator.View, error) {
	return f.control(ctx, "disable", key)
}

func (f *fakeOperators) Run(ctx context.Context, key string) (operator.View, error) {
	return f.control(ctx, "run", key)
}

func (f *fakeOperators) DryRun(ctx context.Context, key string) (operator.View, error) {
	return f.control(ctx, "dry-run", key)
}

func serveOperators(svc handler.OperatorService, method, path string) *httptest.ResponseRecorder {
	h := handler.NewOperatorHandler(svc)
	e := echo.New()
	e.GET("/api/operators", h.List)
	e.POST("/api/operators/:key/pause", h.Pause)
	e.POST("/api/operators/:key/resume", h.Resume)
	e.POST("/api/operators/:key/disable", h.Disable)
	e.POST("/api/operators/:key/run", h.Run)
	e.POST("/api/operators/:key/dry-run", h.DryRun)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), method, path, nil))
	return rec
}

// checkDeadlines holds every call of f to at most 5 seconds.
func checkDeadlines(t *testing.T, f *fakeOperators) {
	t.Helper()
	for i, left := range f.within {
		if left <= 0 || left > 5*time.Second {
			t.Errorf("%s: time left = %v, want (0, 5s]", f.calls[i], left)
		}
	}
}

// checkControlErrors holds each error of one control to its status and code.
func checkControlErrors(t *testing.T, path string) {
	t.Helper()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{operator.ErrUnknownOperator, http.StatusNotFound, "unknown_operator"},
		{operator.ErrNotConfigured, http.StatusConflict, "not_configured"},
		{operator.ErrDisabled, http.StatusConflict, "operator_disabled"},
		{operator.ErrAlreadyRunning, http.StatusConflict, "already_running"},
		{operator.ErrDailyBudget, http.StatusConflict, "daily_budget_exceeded"},
		{errors.New("secret-dsn"), http.StatusInternalServerError, "operators_unavailable"},
	} {
		f := &fakeOperators{err: fmt.Errorf("wrapped: %w", tc.err)}
		rec := serveOperators(f, http.MethodPost, path)
		want := `{"error":"` + tc.code + `"}` + "\n"
		if rec.Code != tc.status || rec.Body.String() != want {
			t.Errorf("%v = %d %q, want %d %q", tc.err, rec.Code, rec.Body, tc.status, want)
		}
		checkDeadlines(t, f)
	}
}

// [F1224-605] Each control answers its own status with the operator it was
// asked for, each error its own code, and no error text leaves the server.
func TestOperatorHandler_StatusAndErrors(t *testing.T) {
	for action, status := range map[string]int{
		"pause": http.StatusOK, "resume": http.StatusOK, "disable": http.StatusOK,
		"run": http.StatusAccepted, "dry-run": http.StatusAccepted,
	} {
		t.Run(action, func(t *testing.T) {
			f := &fakeOperators{}
			path := "/api/operators/some_key/" + action
			rec := serveOperators(f, http.MethodPost, path)
			if rec.Code != status || !strings.Contains(rec.Body.String(), `"key":"some_key"`) {
				t.Errorf("= %d %s, want %d with the operator", rec.Code, rec.Body, status)
			}
			if want := action + " some_key"; len(f.calls) != 1 || f.calls[0] != want {
				t.Errorf("calls = %v, want %q", f.calls, want)
			}
			checkDeadlines(t, f)
			checkControlErrors(t, path)
		})
	}

	t.Run("list", func(t *testing.T) {
		f := &fakeOperators{}
		rec := serveOperators(f, http.MethodGet, "/api/operators")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"daily_limit_micro_usd":7`) {
			t.Errorf("= %d %s", rec.Code, rec.Body)
		}
		checkDeadlines(t, f)
		f = &fakeOperators{err: errors.New("secret-dsn")}
		rec = serveOperators(f, http.MethodGet, "/api/operators")
		want := `{"error":"operators_unavailable"}` + "\n"
		if rec.Code != http.StatusInternalServerError || rec.Body.String() != want {
			t.Errorf("failing list = %d %q", rec.Code, rec.Body)
		}
	})
}
