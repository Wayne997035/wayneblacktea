package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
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
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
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

// mountApprovalApp mounts the routes over sessions; build gets the Hub the
// presence routes return, as run() does.
func mountApprovalApp(
	t *testing.T, sessions websession.Store, starter presence.RunStarter,
	build func(*presence.Hub) *handler.ApprovalHandler,
) *wiringApp {
	t.Helper()
	a := &wiringApp{sessions: sessions, key: approvalKey, start: time.Now().UTC()}
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	noLimit := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), noLimit)
	hub := registerPresence(api, starter, wiringOrigin, approvalKey, sessions, presenceTiming{})
	registerApprovalRoutes(api, build(hub), echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30)))
	a.srv = httptest.NewServer(e)
	t.Cleanup(a.srv.Close)
	return a
}

// newApprovalApp mounts the three endpoints over the fake gw. A nil history
// takes the Hub.
func newApprovalApp(t *testing.T, gw *fakeApprovals, history *lineHistory) *approvalApp {
	t.Helper()
	starter := &historyStarter{}
	build := func(hub *presence.Hub) *handler.ApprovalHandler {
		if history != nil {
			return handler.NewApprovalHandler(gw, history)
		}
		return handler.NewApprovalHandler(gw, hub)
	}
	return &approvalApp{wiringApp: mountApprovalApp(t, wiringSessions(t), starter, build), starter: starter}
}

// realApp is mountApprovalApp over stores, with the gateway, ledger, Runner and
// handler built by the functions run() calls; only the model is a fake.
type realApp struct {
	*approvalApp
	stores  storage.ServerStores
	gateway *capability.Gateway
}

func newRealApp(t *testing.T, stores storage.ServerStores, cands []llm.GenerateClient) *realApp {
	t.Helper()
	gateway, runner := wireConversation(stores, cands, wiringProgress(stores))
	app := mountApprovalApp(t, stores.WebSession(), newRunnerStarter(runner),
		func(hub *presence.Hub) *handler.ApprovalHandler { return newApprovalHandler(gateway, hub) })
	return &realApp{approvalApp: &approvalApp{wiringApp: app}, stores: stores, gateway: gateway}
}

// propose puts one awaiting create_task proposal in the ledger through the
// gateway.
func (a *realApp) propose(t *testing.T, title string) capability.ApprovalView {
	t.Helper()
	if a.gateway == nil {
		t.Fatal("no gateway was built")
	}
	args, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out := a.gateway.Invoke(context.Background(), capability.Invocation{
		RunID: uuid.New(), Name: "create_task", Args: args,
		Principal: policy.Principal{Kind: policy.KindHuman, ID: "web"},
	})
	if out.Decision != policy.RequireConfirmation {
		t.Fatalf("propose = %+v", out)
	}
	return a.view(t, out.ActionID)
}

func (a *realApp) view(t *testing.T, id uuid.UUID) capability.ApprovalView {
	t.Helper()
	views, err := a.gateway.Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	i := slices.IndexFunc(views, func(v capability.ApprovalView) bool { return v.ID == id })
	if i < 0 {
		t.Fatalf("proposal %s not listed", id)
	}
	return views[i]
}

func hashBody(v capability.ApprovalView) string { return `{"target_hash":"` + v.TargetHash + `"}` }

// scanCount reads the one value of a COUNT statement.
func scanCount(t *testing.T, row interface{ Scan(...any) error }) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// countTasks is the number of tasks on the backend in use.
func countTasks(t *testing.T, stores storage.ServerStores) int {
	t.Helper()
	if pool := stores.PgxPool(); pool != nil {
		return scanCount(t, pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM tasks`))
	}
	return scanCount(t, stores.SqliteDB().SqlConn().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tasks`))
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
	a := newRealApp(t, wiringStores(t), nil)
	pending := a.propose(t, "A")
	id := pending.ID
	cookie := a.login(t)

	endpoints := []struct{ method, path, body string }{
		{http.MethodGet, actionsPath, ""},
		{http.MethodPost, approvePath(id), hashBody(pending)},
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
	if got := a.view(t, id).State; got != string(capability.StateAwaiting) || countTasks(t, a.stores) != 0 {
		t.Fatalf("after refusals: state %s, tasks %d", got, countTasks(t, a.stores))
	}

	if status, body := a.send(t, browser(cookie), http.MethodGet, actionsPath, ""); status != 200 ||
		!strings.Contains(body, id.String()) {
		t.Fatalf("list = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(id), hashBody(pending)); status != 200 {
		t.Fatalf("approve with cookie and origin = %d %s", status, body)
	}
	if got := a.view(t, id).State; got != string(capability.StateExecuted) || countTasks(t, a.stores) != 1 {
		t.Fatalf("state = %s, tasks %d", got, countTasks(t, a.stores))
	}
}

// [F1224-310] Logging out ends the right to approve.
func TestApprovalAPI_RevokedSession(t *testing.T) {
	a := newRealApp(t, wiringStores(t), nil)
	pending := a.propose(t, "A")
	id := pending.ID
	cookie := a.login(t)

	if status, body := a.send(t, browser(cookie), http.MethodGet, actionsPath, ""); status != 200 ||
		!strings.Contains(body, id.String()) {
		t.Fatalf("list before logout = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodDelete, "/api/session", ""); status != 204 {
		t.Fatalf("logout = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(id), hashBody(pending)); status != 401 {
		t.Fatalf("approve after logout = %d %s, want 401", status, body)
	}
	if got := a.view(t, id).State; got != string(capability.StateAwaiting) || countTasks(t, a.stores) != 0 {
		t.Fatalf("state = %s, tasks %d", got, countTasks(t, a.stores))
	}
	// Positive control: a new login decides the same proposal.
	if status, body := a.send(t, browser(a.login(t)), http.MethodPost, approvePath(id), hashBody(pending)); status != 200 {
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

// proposeCand is the model: it proposes a task when asked to and otherwise
// answers. It keeps every prompt, which is where the history reaches a model.
type proposeCand struct {
	title, due string

	mu      sync.Mutex
	prompts []string
}

func (c *proposeCand) Name() string  { return "groq" }
func (c *proposeCand) Model() string { return "claude-haiku-4-5" }
func (c *proposeCand) Capabilities() llm.Capabilities {
	return llm.Capabilities{Text: true, ToolCalling: true}
}

func (c *proposeCand) Generate(_ context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prompts = append(c.prompts, req.User)
	res := llm.GenerateResult{Provider: c.Name(), Model: c.Model(), StopReason: "stop", Text: "answered"}
	if strings.HasSuffix(req.User, "Current message: add the task") {
		args, err := json.Marshal(map[string]string{"title": c.title, "due_date": c.due})
		if err != nil {
			return res, fmt.Errorf("marshal: %w", err)
		}
		res.Text, res.ToolCalls = "", []llm.ToolCallResult{{ID: "t1", Name: "create_task", Input: args}}
	}
	return res, nil
}

func (c *proposeCand) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.prompts)
}

// listed is what GET /api/runtime/actions answers.
func (a *realApp) listed(t *testing.T, cookie string) []capability.ApprovalView {
	t.Helper()
	status, body := a.send(t, browser(cookie), http.MethodGet, actionsPath, "")
	var out struct{ Actions []capability.ApprovalView }
	if err := json.Unmarshal([]byte(body), &out); status != 200 || err != nil {
		t.Fatalf("list = %d %s", status, body)
	}
	return out.Actions
}

// [F1224-315] Propose in conversation, list, approve, task exists, the next turn
// knows; on both backends through the functions run() calls.
func TestWiring_ApprovalEndToEnd(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) { approvalEndToEnd(t, open(t)) })
	}
}

func approvalEndToEnd(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	const title = "整理報稅資料"
	due := time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)
	cand := &proposeCand{title: title, due: due}
	a := newRealApp(t, stores, []llm.GenerateClient{cand})
	cookie := a.login(t)
	conn, status := a.dial(t, cookie)
	if conn == nil {
		t.Fatalf("dial: %d", status)
	}

	say(t, conn, "add the task")
	if n := countTasks(t, stores); n != 0 {
		t.Fatalf("tasks before approval = %d", n)
	}
	cards := a.listed(t, cookie)
	if len(cards) != 1 || cards[0].State != string(capability.StateAwaiting) {
		t.Fatalf("cards = %+v", cards)
	}
	card := cards[0]
	if ttl := card.ExpiresAt.Sub(card.CreatedAt); ttl != 24*time.Hour {
		t.Fatalf("expires_at - created_at = %v, want 24h", ttl)
	}

	approveCard(t, a, cookie, card, title, due)

	say(t, conn, "thanks")
	prompts := cand.seen()
	line := `[assistant] The user approved; the task "` + title + `" (due ` + due + `) was created.`
	if len(prompts) != 2 || strings.Count(prompts[1], line) != 1 {
		t.Fatalf("prompts = %q, want %q once in the second", prompts, line)
	}

	if status, body := a.send(t, browser(cookie), http.MethodDelete, "/api/session", ""); status != 204 {
		t.Fatalf("logout = %d %s", status, body)
	}
	if status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(card.ID), hashBody(card)); status != 401 {
		t.Fatalf("approve after logout = %d %s, want 401", status, body)
	}
}

// approveCard approves card and checks the one task it created.
func approveCard(t *testing.T, a *realApp, cookie string, card capability.ApprovalView, title, due string) {
	t.Helper()
	status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(card.ID), hashBody(card))
	var done capability.ApprovalView
	if err := json.Unmarshal([]byte(body), &done); status != 200 || err != nil || done.TaskID == nil {
		t.Fatalf("approve = %d %s", status, body)
	}
	if n := countTasks(t, a.stores); n != 1 {
		t.Fatalf("tasks after approval = %d", n)
	}
	task, err := a.stores.GTD().GetTaskByID(context.Background(), *done.TaskID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Title != title || task.DueDate.Time.UTC().Format(time.RFC3339) != due+"T00:00:00Z" {
		t.Fatalf("task = %q due %v", task.Title, task.DueDate.Time)
	}
}

// [F1224-313] With no provider key there is no Runner, and a waiting card can
// still be listed and decided.
func TestWiring_ApprovalsWithoutLLMKey(t *testing.T) {
	stores := wiringStores(t)
	if _, runner := wireConversation(stores, nil, wiringProgress(stores)); runner != nil {
		t.Fatal("a Runner was built without a provider key")
	}
	a := newRealApp(t, stores, nil)
	pending := a.propose(t, "old card")
	cookie := a.login(t)

	if cards := a.listed(t, cookie); len(cards) != 1 || cards[0].ID != pending.ID {
		t.Fatalf("cards = %+v", cards)
	}
	status, body := a.send(t, browser(cookie), http.MethodPost, approvePath(pending.ID), hashBody(pending))
	if status != 200 || countTasks(t, stores) != 1 {
		t.Fatalf("approve = %d %s, tasks %d", status, body, countTasks(t, stores))
	}
}

// sourceFunc returns the top-level statements of one function of file, and how
// often each callee and assignment target appears anywhere in it.
func sourceFunc(t *testing.T, file, name string) (top []string, calls map[string]int) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	calls = map[string]int{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name {
			continue
		}
		for _, stmt := range fn.Body.List {
			var b strings.Builder
			if err := printer.Fprint(&b, fset, stmt); err != nil {
				t.Fatalf("print: %v", err)
			}
			top = append(top, b.String())
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				calls[types.ExprString(node.Fun)]++
			case *ast.AssignStmt:
				for _, lhs := range node.Lhs {
					calls["set "+types.ExprString(lhs)]++
				}
			}
			return true
		})
	}
	if len(top) == 0 {
		t.Fatalf("%s not found in %s", name, file)
	}
	return top, calls
}

// [F1224-315] run() mounts the approval routes, unconditionally, over the
// gateway and Hub it wired; the function mounts all three.
func TestWiring_ApprovalRunWiresRoutes(t *testing.T) {
	top, calls := sourceFunc(t, "main.go", "run")
	for _, want := range []string{
		"runtimeCands := llm.BuildGenerateClientsFromEnv()", // [F1224-668]
		"gateway, runner := wireConversation(stores, runtimeCands, progress)",
		"hub := registerPresence(api, newRunnerStarter(runner), allowedOrigins, apiKey, stores.WebSession(), presenceTiming{})",
		"mutationRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30))",
		"registerApprovalRoutes(api, newApprovalHandler(gateway, hub), mutationRL)",
	} {
		if !slices.Contains(top, want) {
			t.Errorf("run() has no top-level statement %q", want)
		}
	}
	for name, want := range map[string]int{
		"registerApprovalRoutes": 1, "wireConversation": 1, "wireCapabilities": 0, "wireRuntime": 0,
		"set gateway": 1, "set hub": 1, "set mutationRL": 1,
		"llm.BuildGenerateClientsFromEnv": 1, "set runtimeCands": 1,
	} {
		if calls[name] != want {
			t.Errorf("run(): %s appears %d times, want %d", name, calls[name], want)
		}
	}

	routes, _ := sourceFunc(t, "main.go", "registerApprovalRoutes")
	want := []string{
		`api.GET("/runtime/actions", h.List)`,
		`api.POST("/runtime/actions/:id/approve", h.Approve, mutationRL)`,
		`api.POST("/runtime/actions/:id/reject", h.Reject, mutationRL)`,
	}
	if !slices.Equal(routes, want) {
		t.Errorf("registerApprovalRoutes = %q, want %q", routes, want)
	}
}
