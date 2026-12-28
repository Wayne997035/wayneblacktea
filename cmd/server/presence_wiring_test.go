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
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
)

func TestNewRunnerStarter_NilRunnerReturnsNilInterface(t *testing.T) { // [F1209-32]
	starter := newRunnerStarter(nil)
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
			if p.Principal != (wbtruntime.Principal{Kind: "human", ID: "web"}) {
				t.Errorf("Principal = %+v", p.Principal)
			}
			if p.Budget.MaxTurns != 4 || p.Budget.MaxDuration != 60*time.Second || p.Budget.MaxCostMicroUSD != 200000 { // [F1224-661]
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

// The policy refuses a principal it does not know, reads included, so the
// conversation must run as the human. [F1224-290]
func TestRunnerStarter_PrincipalIsHuman(t *testing.T) {
	cr := &captureRunner{}
	if _, err := (runnerStarter{run: cr}).Run(context.Background(), uuid.New(), "hi", nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := (wbtruntime.Principal{Kind: policy.KindHuman, ID: "web"}); cr.got.Principal != want {
		t.Errorf("Principal = %+v, want %+v", cr.got.Principal, want)
	}
}

type fakeStarter struct{}

func (fakeStarter) Run(context.Context, uuid.UUID, string, []wbtruntime.ChatMessage) (wbtruntime.Run, error) {
	return wbtruntime.Run{Status: wbtruntime.StatusCompleted}, nil
}

func TestRegisterPresence_RoutesInheritGroupMiddleware(t *testing.T) { // [F1209-32]
	const key = "wiring-key"
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key, nil, "", nil))
	registerPresence(api, fakeStarter{}, "http://a", key, nil, presenceTiming{})

	do := func(method, path string, withKey bool) int {
		req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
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
		{
			"control without credentials", http.MethodGet,
			"/api/presence/sessions/" + uuid.NewString() + "/control", false, http.StatusUnauthorized,
		},
		{"POST with api key", http.MethodPost, "/api/presence/sessions", true, http.StatusCreated},
		{
			"control unknown session with api key", http.MethodGet,
			"/api/presence/sessions/" + uuid.NewString() + "/control", true, http.StatusNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.method, tc.path, tc.withKey); got != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// [SE229-02] [F1224-258] The wiring credential follows the request: a key
// request is always valid, a cookie request is valid exactly while its row is
// live, and a request with neither is refused.
func TestSessionCredential(t *testing.T) {
	const key = "wiring-key"
	store := wiringSessions(t)
	now := time.Now()
	token, sess := seedWiringSession(t, store, key, now)
	source := sessionCredential(key, store, func() time.Time { return now })

	valid := func(r *http.Request) bool {
		t.Helper()
		cred, err := source(r)
		if err != nil {
			t.Fatalf("source: %v", err)
		}
		ok, err := cred.Verify(context.Background())
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		return ok
	}
	r := httptest.NewRequestWithContext(auth.WithSessionID(context.Background(), sess), http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: token})
	if !valid(r) {
		t.Fatal("live cookie session refused")
	}
	now = now.Add(websession.TTL + time.Second)
	if valid(r) {
		t.Fatal("expired cookie session accepted")
	}
	r.Header.Set("X-API-Key", key)
	if !valid(r) {
		t.Fatal("X-API-Key request refused")
	}
	if valid(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)) {
		t.Fatal("request without a session accepted")
	}
}

// [SE229-02] [F1224-258] [F1224-265] End to end through the real wiring: a
// cookie opens the control socket, the socket is closed with 1008 once the
// session expires, and the expired cookie cannot open another.
func TestRegisterPresence_SocketClosesWithSessionCookie(t *testing.T) {
	const key = "wiring-key"
	a := newWiringApp(t, key, wiringSessions(t))
	token, _ := seedWiringSession(t, a.sessions, key, a.clock())

	conn, status := a.dial(t, token)
	if conn == nil {
		t.Fatalf("dial with a valid cookie: %d", status)
	}
	a.advance(websession.TTL + time.Second)
	if ce := readUntilClose(t, conn); ce.Code != websocket.ClosePolicyViolation {
		t.Fatalf("close = %d %q, want 1008", ce.Code, ce.Text)
	}
	if conn, status := a.dial(t, token); conn != nil || status != http.StatusUnauthorized {
		t.Fatalf("expired cookie: conn=%v status=%d, want 401", conn != nil, status)
	}
}

// [F1224-660] The routes wired as run() does have the message budget: of 12
// messages sent in a row, the 6 saved up are answered, plus one for every 5s
// the sending took.
func TestWiring_MessageLimitIsOn(t *testing.T) {
	a := newRealApp(t, wiringStores(t), []llm.GenerateClient{&toolCand{}})
	conn := dialReanswer(t, a, a.login(t))
	start := time.Now()
	answered := 0
	for i := range 12 {
		got := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"})
		switch {
		case got["status"] == string(wbtruntime.StatusCompleted):
			answered++
		case got["error_code"] != "rate_limited":
			t.Fatalf("message %d = %v", i+1, got)
		}
	}
	if most := 6 + int(time.Since(start)/(5*time.Second)) + 1; answered < 6 || answered > most {
		t.Fatalf("answered = %d, want 6 to %d", answered, most)
	}
}

// costCand is a priced model that asks for a read only tool on its first call
// and reports inputTokens for every call.
type costCand struct {
	toolCand
	inputTokens int
}

func (c *costCand) Model() string { return "claude-sonnet-5-6" } // US$2 per million input tokens

func (c *costCand) Generate(ctx context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	res, err := c.toolCand.Generate(ctx, req)
	res.Model, res.Usage = c.Model(), llm.Usage{InputTokens: c.inputTokens}
	return res, err
}

// [F1224-661] A run that has cost exactly US$0.20 goes on; one that has cost
// more asks no model again.
func TestWiring_RunCostCap(t *testing.T) {
	for name, tc := range map[string]struct {
		inputTokens int
		calls       int
		status      wbtruntime.Status
		finish      wbtruntime.FinishReason
	}{
		"US$0.20 goes on": {100_000, 2, wbtruntime.StatusCompleted, "stop"},
		"more stops":      {100_001, 1, wbtruntime.StatusFailed, "max_cost_exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			stores := wiringStores(t)
			cand := &costCand{inputTokens: tc.inputTokens}
			starter := newRunnerStarter(wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores)))
			run, err := starter.Run(context.Background(), uuid.New(), "list decisions", nil)
			if stopped := errors.Is(err, wbtruntime.ErrBudgetExceeded); stopped != (tc.status == wbtruntime.StatusFailed) ||
				(err != nil && !stopped) {
				t.Fatalf("Run: %v", err)
			}
			if len(cand.prompts) != tc.calls || run.Status != tc.status || run.FinishReason != tc.finish {
				t.Fatalf("calls = %d, status = %s, finish_reason = %s, want %d %s %s",
					len(cand.prompts), run.Status, run.FinishReason, tc.calls, tc.status, tc.finish)
			}
		})
	}
}

// [F1224-661] A re-answer has the same cap as a chat message.
func TestWiring_ReanswerCostCap(t *testing.T) {
	stores := wiringStores(t)
	t.Setenv("CLAUDE_API_KEY", "test-key")
	starter, ok := newReanswerStarter(stores, wiringGateway(stores)).(runnerStarter)
	if !ok {
		t.Fatal("the re-answer starter is not a runnerStarter")
	}
	capture := &captureRunner{}
	starter.run = capture
	if _, err := starter.Run(context.Background(), uuid.New(), "hello", nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := capture.got.Budget.MaxCostMicroUSD; got != 200000 {
		t.Errorf("MaxCostMicroUSD = %d, want 200000", got)
	}
}
