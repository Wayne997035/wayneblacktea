package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	echolog "github.com/labstack/echo/v4/middleware"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

const (
	approvalKey          = "approval-wiring-key"
	approvalHashBody     = `{"target_hash":"sha256:ab"}`
	approvalRejectedLine = "The user rejected the proposal; nothing was created."
)

// fakeApprovals is a gateway holding proposals in memory, with the decision
// rules the API relies on: one decision wins and only that call reports changed.
type fakeApprovals struct {
	mu    sync.Mutex
	views map[uuid.UUID]*capability.ApprovalView
	err   error // when set, every method returns it
}

// add stores one awaiting proposal.
func (f *fakeApprovals) add(args string, session *uuid.UUID) uuid.UUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.views == nil {
		f.views = map[uuid.UUID]*capability.ApprovalView{}
	}
	id := uuid.New()
	f.views[id] = &capability.ApprovalView{
		ID: id, Args: json.RawMessage(args), PresenceSessionID: session,
		State: string(capability.StateAwaiting),
	}
	return id
}

func (f *fakeApprovals) state(id uuid.UUID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.views[id].State
}

func (f *fakeApprovals) Pending(context.Context) ([]capability.ApprovalView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []capability.ApprovalView
	for _, v := range f.views {
		out = append(out, *v)
	}
	return out, nil
}

func (f *fakeApprovals) decide(id uuid.UUID, to capability.ApprovalState) (capability.ApprovalView, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return capability.ApprovalView{}, false, f.err
	}
	v, ok := f.views[id]
	switch {
	case !ok:
		return capability.ApprovalView{}, false, capability.ErrApprovalNotFound
	case v.State == string(to):
		return *v, false, nil
	case v.State != string(capability.StateAwaiting):
		return capability.ApprovalView{}, false, capability.ErrAlreadyDecided
	}
	v.State = string(to)
	return *v, true, nil
}

func (f *fakeApprovals) Approve(
	_ context.Context, id uuid.UUID, _ policy.Principal, _ string,
) (capability.ApprovalView, bool, error) {
	return f.decide(id, capability.StateExecuted)
}

func (f *fakeApprovals) Reject(
	_ context.Context, id uuid.UUID, _ policy.Principal,
) (capability.ApprovalView, bool, error) {
	return f.decide(id, capability.StateRejected)
}

// lineHistory records what would be added to conversations.
type lineHistory struct {
	mu    sync.Mutex
	lines []string
}

func (h *lineHistory) AppendHistory(_ uuid.UUID, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, text)
}

func (h *lineHistory) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.lines)
}

// historyStarter answers every message and keeps the history it was given.
type historyStarter struct {
	mu       sync.Mutex
	sessions []uuid.UUID
	hists    [][]wbtruntime.ChatMessage
}

func (s *historyStarter) Run(
	_ context.Context, id uuid.UUID, _ string, hist []wbtruntime.ChatMessage,
) (wbtruntime.Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = append(s.sessions, id)
	s.hists = append(s.hists, hist)
	return wbtruntime.Run{Status: wbtruntime.StatusCompleted, FinalOutput: "ok", FinishReason: "stop"}, nil
}

// approvalApp is the login, presence and approval routes mounted by the
// functions run() calls, behind the real middleware and the real limiter.
type approvalApp struct {
	*wiringApp
	starter *historyStarter
}

// newApprovalApp mounts the three endpoints over gw. A nil history takes the
// Hub the presence routes return, as run() does.
func newApprovalApp(t *testing.T, gw *fakeApprovals, history *lineHistory) *approvalApp {
	t.Helper()
	sessions := wiringSessions(t)
	a := &approvalApp{
		wiringApp: &wiringApp{sessions: sessions, key: approvalKey, start: time.Now().UTC()},
		starter:   &historyStarter{},
	}
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	noLimit := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), noLimit)
	hub := registerPresence(api, a.starter, wiringOrigin, approvalKey, sessions, presenceTiming{})
	h := handler.NewApprovalHandler(gw, hub)
	if history != nil {
		h = handler.NewApprovalHandler(gw, history)
	}
	registerApprovalRoutes(api, h, echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30)))
	a.srv = httptest.NewServer(e)
	t.Cleanup(a.srv.Close)
	return a
}

func (a *approvalApp) login(t *testing.T) string {
	t.Helper()
	token, _ := seedWiringSession(t, a.sessions, approvalKey, time.Now())
	return token
}

// caller is the credentials one request carries.
type caller struct{ key, cookie, origin string }

func browser(cookie string) caller { return caller{cookie: cookie, origin: wiringOrigin} }

func (a *approvalApp) send(t *testing.T, who caller, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, a.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if who.key != "" {
		req.Header.Set("X-API-Key", who.key)
	}
	if who.cookie != "" {
		req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: who.cookie})
	}
	if who.origin != "" {
		req.Header.Set("Origin", who.origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(raw))
}

func approvePath(id uuid.UUID) string { return "/api/runtime/actions/" + id.String() + "/approve" }
func rejectPath(id uuid.UUID) string  { return "/api/runtime/actions/" + id.String() + "/reject" }

const actionsPath = "/api/runtime/actions"

// [F1224-310] No credential, an API key alone and a cross-origin write are all
// refused and change nothing; the same proposal then answers 200.
func TestApprovalAPI_AuthMatrix(t *testing.T) {
	gw := &fakeApprovals{}
	a := newApprovalApp(t, gw, &lineHistory{})
	id := gw.add(`{"title":"A"}`, nil)
	cookie := a.login(t)

	endpoints := []struct{ method, path, body string }{
		{http.MethodGet, actionsPath, ""},
		{http.MethodPost, approvePath(id), approvalHashBody},
		{http.MethodPost, rejectPath(id), "{}"},
	}
	refusals := []struct {
		name   string
		who    caller
		status int
		body   string
		onGet  bool
	}{
		{"no credential", caller{origin: wiringOrigin}, 401, `{"error":"unauthorized"}`, true},
		{"api key only", caller{key: approvalKey, origin: wiringOrigin}, 403, `{"error":"session_required"}`, true},
		{
			"api key and cookie",
			caller{key: approvalKey, cookie: cookie, origin: wiringOrigin},
			403, `{"error":"session_required"}`, true,
		},
		{"foreign origin", caller{cookie: cookie, origin: "http://evil"}, 403, `{"error":"bad_origin"}`, false},
		{"no origin", caller{cookie: cookie}, 403, `{"error":"bad_origin"}`, false},
	}
	for _, r := range refusals {
		for _, ep := range endpoints {
			if ep.method == http.MethodGet && !r.onGet {
				continue // a read is not checked for Origin
			}
			status, body := a.send(t, r.who, ep.method, ep.path, ep.body)
			if status != r.status || body != r.body {
				t.Errorf("%s: %s %s = %d %s, want %d %s", r.name, ep.method, ep.path, status, body, r.status, r.body)
			}
		}
	}
	if got := gw.state(id); got != string(capability.StateAwaiting) {
		t.Fatalf("state after refusals = %s, want awaiting", got)
	}

	if status, body := a.send(t, browser(cookie), http.MethodGet, actionsPath, ""); status != 200 ||
		!strings.Contains(body, id.String()) {
		t.Fatalf("list = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(id), approvalHashBody); status != 200 {
		t.Fatalf("approve with cookie and origin = %d %s", status, body)
	}
	if got := gw.state(id); got != string(capability.StateExecuted) {
		t.Fatalf("state = %s, want executed", got)
	}
}

// [F1224-310] Logging out ends the right to approve.
func TestApprovalAPI_RevokedSession(t *testing.T) {
	gw := &fakeApprovals{}
	a := newApprovalApp(t, gw, &lineHistory{})
	id := gw.add(`{"title":"A"}`, nil)
	cookie := a.login(t)

	if status, body := a.send(t, browser(cookie), http.MethodGet, actionsPath, ""); status != 200 ||
		!strings.Contains(body, id.String()) {
		t.Fatalf("list before logout = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodDelete, "/api/session", ""); status != 204 {
		t.Fatalf("logout = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(id), approvalHashBody); status != 401 {
		t.Fatalf("approve after logout = %d %s, want 401", status, body)
	}
	if got := gw.state(id); got != string(capability.StateAwaiting) {
		t.Fatalf("state = %s, want awaiting", got)
	}
	// Positive control: a new login decides the same proposal.
	if status, body := a.send(t, browser(a.login(t)), http.MethodPost, approvePath(id), approvalHashBody); status != 200 {
		t.Fatalf("approve after a new login = %d %s", status, body)
	}
}

// [F1224-310] Both writes go through the limiter run() passes in.
func TestApprovalAPI_RateLimited(t *testing.T) {
	for name, path := range map[string]func(uuid.UUID) string{"approve": approvePath, "reject": rejectPath} {
		t.Run(name, func(t *testing.T) {
			gw := &fakeApprovals{}
			a := newApprovalApp(t, gw, &lineHistory{})
			id := gw.add(`{"title":"A"}`, nil)
			who := browser(a.login(t))
			for i := 0; i < 90; i++ {
				status, _ := a.send(t, who, http.MethodPost, path(id), approvalHashBody)
				if status == http.StatusTooManyRequests {
					return
				}
				if status != http.StatusOK {
					t.Fatalf("request %d = %d", i, status)
				}
			}
			t.Fatal("90 writes from one address were never limited")
		})
	}
}

// [F1224-311] Every failure is a fixed code; no internal text leaves the server.
func TestApprovalAPI_StatusMapping(t *testing.T) {
	const marker = "pq-detail-7f3a"
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"not found", capability.ErrApprovalNotFound, 404, "not_found"},
		{"already decided", capability.ErrAlreadyDecided, 409, "already_decided"},
		{"target changed", capability.ErrTargetChanged, 409, "target_changed"},
		{"expired", capability.ErrApprovalExpired, 410, "approval_expired"},
		{"unavailable", capability.ErrApprovalUnavailable, 503, "approval_unavailable"},
		{"wrapped", fmt.Errorf("%s: %w", marker, capability.ErrApprovalExpired), 410, "approval_expired"},
		{"anything else", errors.New(marker), 503, "approval_unavailable"},
	}
	gw := &fakeApprovals{}
	a := newApprovalApp(t, gw, &lineHistory{})
	who := browser(a.login(t))
	id := uuid.New()

	if status, body := a.send(t, who, http.MethodGet, actionsPath, ""); status != 200 || body != `{"actions":[]}` {
		t.Fatalf("empty list = %d %s", status, body)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gw.mu.Lock()
			gw.err = c.err
			gw.mu.Unlock()
			want := `{"error":"` + c.code + `"}`
			for _, path := range []string{approvePath(id), rejectPath(id)} {
				status, body := a.send(t, who, http.MethodPost, path, approvalHashBody)
				if status != c.status || body != want {
					t.Errorf("POST %s = %d %s, want %d %s", path, status, body, c.status, want)
				}
			}
			// The list has one failure answer whatever went wrong.
			status, body := a.send(t, who, http.MethodGet, actionsPath, "")
			if status != 503 || body != `{"error":"approval_unavailable"}` {
				t.Errorf("list = %d %s", status, body)
			}
		})
	}
}

// [F1224-312] One decision adds one sentence, however often it is sent.
func TestApprovalAPI_AppendsHistoryOnce(t *testing.T) {
	cases := []struct {
		name, args, want string
		path             func(uuid.UUID) string
	}{
		{"approve", `{"title":"報稅 <A>"}`, `The user approved; the task "報稅 <A>" was created.`, approvePath},
		{
			"approve with a due date", `{"title":"tax","due_date":"2026-12-25"}`,
			`The user approved; the task "tax" (due 2026-12-25) was created.`, approvePath,
		},
		{"reject", `{"title":"tax"}`, approvalRejectedLine, rejectPath},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gw, hist := &fakeApprovals{}, &lineHistory{}
			a := newApprovalApp(t, gw, hist)
			session := uuid.New()
			id := gw.add(c.args, &session)
			who := browser(a.login(t))

			var wg sync.WaitGroup
			statuses := make(chan int, 10)
			for range 10 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
						a.srv.URL+c.path(id), strings.NewReader(approvalHashBody))
					if err != nil {
						statuses <- 0
						return
					}
					req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: who.cookie})
					req.Header.Set("Origin", who.origin)
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						statuses <- 0
						return
					}
					_ = resp.Body.Close()
					statuses <- resp.StatusCode
				}()
			}
			wg.Wait()
			close(statuses)
			for status := range statuses {
				if status != 200 {
					t.Errorf("status = %d, want 200", status)
				}
			}
			if status, body := a.send(t, who, http.MethodPost, c.path(id), approvalHashBody); status != 200 {
				t.Fatalf("resend = %d %s", status, body)
			}
			if got := hist.all(); !slices.Equal(got, []string{c.want}) {
				t.Fatalf("history = %q, want exactly %q", got, c.want)
			}
		})
	}
}

// say sends one message and waits for its result.
func say(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	msg := map[string]any{"type": "user.text", "payload": map[string]string{"text": text}}
	if err := conn.WriteJSON(msg); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	sawResult := false
	for {
		var f struct {
			Type    string
			Payload struct{ State string }
		}
		if err := conn.ReadJSON(&f); err != nil {
			t.Fatalf("read: %v", err)
		}
		sawResult = sawResult || f.Type == "runtime.result"
		if sawResult && f.Payload.State == "READY" {
			return
		}
	}
}

// [F1224-312] Through the real Hub: a live conversation gets the sentence, a
// closed or unknown one is skipped and the decision still succeeds.
func TestApprovalAPI_HistorySessionGone(t *testing.T) {
	gw := &fakeApprovals{}
	a := newApprovalApp(t, gw, nil)
	cookie := a.login(t)
	conn, status := a.dial(t, cookie)
	if conn == nil {
		t.Fatalf("dial: %d", status)
	}
	say(t, conn, "first")
	a.starter.mu.Lock()
	session := a.starter.sessions[0]
	a.starter.mu.Unlock()

	live := gw.add(`{"title":"A"}`, &session)
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(live), approvalHashBody); status != 200 {
		t.Fatalf("approve = %d %s", status, body)
	}
	say(t, conn, "second")
	a.starter.mu.Lock()
	got := a.starter.hists[1]
	a.starter.mu.Unlock()
	want := wbtruntime.ChatMessage{Role: "assistant", Content: `The user approved; the task "A" was created.`}
	if len(got) != 3 || got[2] != want {
		t.Fatalf("history of the next turn = %+v, want the sentence once at the end", got)
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	unknown := uuid.New()
	for name, sid := range map[string]*uuid.UUID{"closed": &session, "unknown": &unknown} {
		id := gw.add(`{"title":"B"}`, sid)
		if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(id), approvalHashBody); status != 200 {
			t.Errorf("approve with a %s conversation = %d %s", name, status, body)
		}
	}
}
