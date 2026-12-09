package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

func TestNewRunnerStarter_NilRunnerReturnsNilInterface(t *testing.T) { // [F1209-32]
	var starter presence.RunStarter = newRunnerStarter(nil)
	if starter != nil {
		t.Fatalf("newRunnerStarter(nil) = %#v, want an untyped nil interface", starter)
	}
	if got := newRunnerStarter(wbtruntime.NewRunner(nil, wbtruntime.LoopOptions{}, nil)); got == nil {
		t.Fatal("newRunnerStarter(non-nil runner) returned nil")
	}
}

type captureRunner struct {
	got wbtruntime.RunParams
	ret wbtruntime.Run
	err error
}

func (c *captureRunner) Run(_ context.Context, p wbtruntime.RunParams) (wbtruntime.Run, error) {
	c.got = p
	return c.ret, c.err
}

func TestRunnerStarter_PassesParamsAndHistory(t *testing.T) { // [F1209-32]
	sid := uuid.New()
	hist := []wbtruntime.ChatMessage{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"}}
	wantRun := wbtruntime.Run{ID: uuid.New(), Status: wbtruntime.StatusCompleted, FinalOutput: "out"}
	tests := []struct {
		name    string
		history []wbtruntime.ChatMessage
		err     error
	}{
		{"with history", hist, nil},
		{"empty history", nil, nil},
		{"runner error is returned as is", hist, errors.New("runner failed")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cr := &captureRunner{ret: wantRun, err: tc.err}
			run, err := runnerStarter{run: cr}.Run(context.Background(), sid, "hello", tc.history)
			if !errors.Is(err, tc.err) || run.ID != wantRun.ID {
				t.Fatalf("run=%+v err=%v, want passthrough", run, err)
			}
			p := cr.got
			if p.Trigger != (wbtruntime.Trigger{Type: "user_intent"}) {
				t.Errorf("Trigger = %+v", p.Trigger)
			}
			if p.Principal != (wbtruntime.Principal{Kind: "user", ID: "web"}) {
				t.Errorf("Principal = %+v", p.Principal)
			}
			if p.Budget.MaxTurns != 4 || p.Budget.MaxDuration != 60*time.Second || p.Budget.MaxCostMicroUSD != 0 {
				t.Errorf("Budget = %+v", p.Budget)
			}
			if p.PresenceSessionID == nil || *p.PresenceSessionID != sid {
				t.Errorf("PresenceSessionID = %v, want %v", p.PresenceSessionID, sid)
			}
			if p.Objective != "hello" {
				t.Errorf("Objective = %q", p.Objective)
			}
			if !reflect.DeepEqual(p.History, tc.history) {
				t.Errorf("History = %+v, want %+v", p.History, tc.history)
			}
		})
	}
}

type fakeStarter struct{}

func (fakeStarter) Run(context.Context, uuid.UUID, string, []wbtruntime.ChatMessage) (wbtruntime.Run, error) {
	return wbtruntime.Run{Status: wbtruntime.StatusCompleted}, nil
}

func TestRegisterPresence_RoutesInheritGroupMiddleware(t *testing.T) { // [F1209-32]
	const key = "wiring-key"
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key))
	registerPresence(api, fakeStarter{}, "http://a")

	do := func(method, path string, withKey bool) int {
		req := httptest.NewRequest(method, path, nil)
		if withKey {
			req.Header.Set("X-API-Key", key)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}

	tests := []struct {
		name    string
		method  string
		path    string
		withKey bool
		want    int
	}{
		{"POST without credentials", http.MethodPost, "/api/presence/sessions", false, http.StatusUnauthorized},
		{"control without credentials", http.MethodGet, "/api/presence/sessions/" + uuid.NewString() + "/control", false, http.StatusUnauthorized},
		{"POST with api key", http.MethodPost, "/api/presence/sessions", true, http.StatusCreated},
		{"control unknown session with api key", http.MethodGet, "/api/presence/sessions/" + uuid.NewString() + "/control", true, http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.method, tc.path, tc.withKey); got != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
			}
		})
	}
}
