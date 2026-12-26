package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// reanswerBackends are the two backends of the re-answer wiring tests.
func reanswerBackends() map[string]func(*testing.T) storage.ServerStores {
	return map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	}
}

// claudeStub stands in for the Anthropic API: it keeps the request bodies and
// answers each with the given status and body.
type claudeStub struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (s *claudeStub) requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.bodies)
}

// useClaudeStub points the SDK at a stub with a fake key, under a fallback list
// that does not name claude. [F1224-651]
func useClaudeStub(t *testing.T, status int, respBody string) *claudeStub {
	t.Helper()
	stub := &claudeStub{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		stub.mu.Lock()
		stub.bodies = append(stub.bodies, body)
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After-Ms", "1")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("CLAUDE_API_KEY", "test-key")
	t.Setenv("AI_FALLBACK_PROVIDERS", "groq")
	return stub
}

// ledgerRows reads the caller and model of every cost ledger row, waiting for
// the first: the write is asynchronous.
func ledgerRows(t *testing.T, stores storage.ServerStores) (rows []string) {
	t.Helper()
	const query = `SELECT caller || ' ' || model FROM ai_cost_ledger`
	read := func() []string {
		var out []string
		scan := func(next func() bool, row func(...any) error) {
			for next() {
				var s string
				if err := row(&s); err != nil {
					t.Fatalf("scan: %v", err)
				}
				out = append(out, s)
			}
		}
		if pool := stores.PgxPool(); pool != nil {
			r, err := pool.Query(context.Background(), query)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			defer r.Close()
			scan(r.Next, r.Scan)
			return out
		}
		r, err := stores.SqliteDB().SqlConn().QueryContext(context.Background(), query)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer func() { _ = r.Close() }()
		scan(r.Next, r.Scan)
		return out
	}
	deadline := time.Now().Add(5 * time.Second)
	for rows = read(); len(rows) == 0 && time.Now().Before(deadline); rows = read() {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // a second row would be on its way
	return read()
}

// The starter run() hands over sends one request to the strong model, with its
// own limits, whatever the fallback list says, and books it as a re-answer.
// [F1224-357] [F1224-354] [F1224-356]
func TestWiring_RetryProductionRequest(t *testing.T) {
	for name, open := range reanswerBackends() {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			stub := useClaudeStub(t, 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
			starter := newReanswerStarter(stores, wiringGateway(stores))
			if starter == nil {
				t.Fatal("no re-answer starter with a Claude key")
			}
			run, _ := starter.Run(context.Background(), uuid.New(), "hello", nil)
			if run.ErrorCode != "model_error" {
				t.Errorf("run = %+v, want model_error", run)
			}
			requests := stub.requests()
			if len(requests) != 1 {
				t.Fatalf("requests = %d, want exactly 1", len(requests))
			}
			body := requests[0]
			if body["model"] != "claude-sonnet-5-6" || body["max_tokens"] != float64(8192) {
				t.Errorf("model=%v max_tokens=%v", body["model"], body["max_tokens"])
			}
			if tools, _ := body["tools"].([]any); len(tools) == 0 {
				t.Errorf("request offers no tools: %v", body["tools"])
			}
			if v, ok := body["thinking"]; ok {
				t.Errorf("request has thinking = %v", v)
			}
			if rows := ledgerRows(t, stores); !slices.Equal(rows, []string{"runtime.reanswer claude-sonnet-5-6"}) {
				t.Errorf("ledger = %v", rows)
			}
		})
	}
}

// The limits the production wiring really uses: 45s for a call with tools, 60s
// for the client and for a loop call, 90s for the run. [F1224-357]
func TestWiring_RetryTimeLimits(t *testing.T) {
	cfg := newReanswerConfig("test-key")
	if cfg.caller.ToolAttemptTimeout != 45*time.Second {
		t.Errorf("tool attempt = %v", cfg.caller.ToolAttemptTimeout)
	}
	if cfg.claude.Timeout != 60*time.Second {
		t.Errorf("client = %v", cfg.claude.Timeout)
	}
	if cfg.loop.ProviderCallDeadline != 60*time.Second {
		t.Errorf("loop call = %v", cfg.loop.ProviderCallDeadline)
	}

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
	if capture.got.Budget.MaxDuration != 90*time.Second || capture.got.Budget.MaxTurns != 4 {
		t.Errorf("budget = %+v, want 4 turns in 90s", capture.got.Budget)
	}
}

// reanswerApp is the login and presence routes wired as run() does, with a
// fake chat model and the real re-answer starter.
func reanswerApp(t *testing.T, stores storage.ServerStores, cands []llm.GenerateClient) *realApp {
	t.Helper()
	gateway, runner := wireConversation(stores, cands, wiringProgress(stores))
	app := mountApprovalApp(t, stores.WebSession(), newRunnerStarter(runner),
		func(hub *presence.Hub) *handler.ApprovalHandler {
			hub.SetRetryStarter(newReanswerStarter(stores, gateway))
			return newApprovalHandler(gateway, hub)
		})
	return &realApp{approvalApp: &approvalApp{wiringApp: app}, stores: stores, gateway: gateway}
}

// frameResultOf sends one client frame and returns the runtime.result it gets.
func frameResultOf(t *testing.T, conn *websocket.Conn, typ string, payload map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "payload": payload})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write: %v", err)
	}
	var result map[string]any
	for {
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatalf("deadline: %v", err)
		}
		var f struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if err := conn.ReadJSON(&f); err != nil {
			t.Fatalf("read: %v", err)
		}
		if f.Type == "runtime.result" {
			result = f.Payload
			if result["status"] == "rejected" {
				return result
			}
		}
		if result != nil && f.Type == "presence.state" && f.Payload["state"] == presence.StateReady {
			return result
		}
	}
}

func dialReanswer(t *testing.T, a *realApp, cookie string) *websocket.Conn {
	t.Helper()
	conn, status := a.dial(t, cookie)
	if conn == nil {
		t.Fatalf("dial: %d", status)
	}
	return conn
}

// Only a Claude key offers re-answering: a Groq key alone does not. [F1224-357]
func TestWiring_RetryRunnerRequiresClaudeKey(t *testing.T) {
	for name, tc := range map[string]struct {
		claudeKey string
		want      bool
	}{"claude key": {"test-key", true}, "groq key only": {"", false}} {
		t.Run(name, func(t *testing.T) {
			stores := wiringStores(t)
			t.Setenv("CLAUDE_API_KEY", tc.claudeKey)
			t.Setenv("GROQ_API_KEY", "test-groq-key")
			if got := newReanswerStarter(stores, wiringGateway(stores)); (got != nil) != tc.want {
				t.Fatalf("starter = %v, want present=%v", got, tc.want)
			}
			a := reanswerApp(t, stores, []llm.GenerateClient{&proposeCand{}})
			conn := dialReanswer(t, a, a.login(t))
			first := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"})
			if first["can_reanswer"] != tc.want {
				t.Fatalf("can_reanswer = %v, want %v (%v)", first["can_reanswer"], tc.want, first)
			}
			if tc.want {
				return
			}
			got := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
			if got["status"] != "rejected" || got["error_code"] != "reanswer_unavailable" {
				t.Fatalf("retry = %v", got)
			}
		})
	}
}

// A re-answer that proposes a task goes through the same gateway: one card
// waiting, no task yet, on both backends. [F1224-357]
func TestWiring_RetryProposesThroughSameLedger(t *testing.T) {
	const toolUse = `{"id":"m","type":"message","role":"assistant","model":"claude-sonnet-5-6",` +
		`"content":[{"type":"tool_use","id":"t1","name":"create_task","input":{"title":"renew passport"}}],` +
		`"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":10}}`
	for name, open := range reanswerBackends() {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			stub := useClaudeStub(t, http.StatusOK, toolUse)
			a := reanswerApp(t, stores, []llm.GenerateClient{&proposeCand{}})
			cookie := a.login(t)
			conn := dialReanswer(t, a, cookie)
			first := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"})
			got := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
			if got["status"] != "completed" || got["finish_reason"] != "approval_required" || got["version"] != float64(2) {
				t.Fatalf("retry = %v", got)
			}
			cards := a.listed(t, cookie)
			if len(cards) != 1 || cards[0].State != string(capability.StateAwaiting) {
				t.Fatalf("cards = %+v", cards)
			}
			if n := countTasks(t, stores); n != 0 {
				t.Fatalf("tasks = %d, want 0 before approval", n)
			}
			if n := len(stub.requests()); n != 1 {
				t.Errorf("requests = %d, want 1", n)
			}
		})
	}
}

// The stronger model reads the stored persona too, and its prompt still ends with
// the fixed rules. [F1224-403]
func TestWiring_RetryUsesStoredPersona(t *testing.T) {
	const text = `{"id":"m","type":"message","role":"assistant","model":"claude-sonnet-5-6",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":10,"output_tokens":10}}`
	stores := wiringStores(t)
	persona := wbtruntime.DefaultPersonaSettings()
	persona.Profile.Humor = 0.99
	if err := stores.Persona().UpsertPersona(context.Background(), persona); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	stub := useClaudeStub(t, http.StatusOK, text)
	a := reanswerApp(t, stores, []llm.GenerateClient{&proposeCand{}})
	conn := dialReanswer(t, a, a.login(t))
	first := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"})
	got := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
	reqs := stub.requests()
	if got["status"] != "completed" || len(reqs) != 1 {
		t.Fatalf("retry = %v, requests = %d", got, len(reqs))
	}
	blocks, _ := reqs[0]["system"].([]any)
	if len(blocks) == 0 {
		t.Fatalf("system = %v, want text blocks", reqs[0]["system"])
	}
	last, _ := blocks[len(blocks)-1].(map[string]any)
	system, _ := last["text"].(string)
	rules := strings.Index(system, "\nFixed rules.")
	if values := strings.Index(system, "humor 0.99"); values < 0 || rules < values {
		t.Fatalf("system = %q, want the stored humor and then the fixed rules", system)
	}
}

// checkReanswerWiring reports what is wrong with how func run of src builds and
// hands over the re-answer starter: the statement must be there once, after the
// presence routes are registered and before the server starts.
func checkReanswerWiring(src string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", src, 0)
	if err != nil {
		return nil, err
	}
	var top []string
	if fn := findFuncDecl(file, "run"); fn != nil {
		for _, stmt := range fn.Body.List {
			var b strings.Builder
			if err := printer.Fprint(&b, fset, ast.Node(stmt)); err != nil {
				return nil, err
			}
			top = append(top, b.String())
		}
	}
	index := func(prefix string) int {
		return slices.IndexFunc(top, func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	hand := index("hub.SetRetryStarter(newReanswerStarter(stores, gateway))")
	routes := index("hub := registerPresence(")
	start := index("if err := e.Start(")
	switch {
	case hand < 0:
		return []string{"run does not hand over the re-answer starter"}, nil
	case routes < 0 || start < 0:
		return []string{"run does not register presence or start the server"}, nil
	case hand < routes || hand > start:
		return []string{"the starter must be handed over between registerPresence and e.Start"}, nil
	}
	return nil, nil
}

// run() builds the re-answer starter and hands it to the routes before the
// server starts. [F1224-357]
func TestWiring_RetryRunWiresStarter(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	problems, err := checkReanswerWiring(src)
	if err != nil || len(problems) != 0 {
		t.Fatalf("problems = %v err = %v", problems, err)
	}

	const hand = "hub.SetRetryStarter(newReanswerStarter(stores, gateway))"
	const start = "if err := e.Start("
	const routes = "hub := registerPresence("
	const end = "return fmt.Errorf(\"server: %w\", err)\n\t}\n"
	without := strings.Replace(src, hand, "", 1)
	broken := map[string]string{
		"not handed over":       strings.Replace(src, hand, "_ = hub", 1),
		"handed over typed nil": strings.Replace(src, hand, "hub.SetRetryStarter(nil)", 1),
		"before the routes":     strings.Replace(without, routes, hand+"\n\t"+routes, 1),
		"after e.Start":         strings.Replace(without, end, end+"\t"+hand+"\n", 1),
		"no server start":       strings.Replace(src, start, "if err := other(", 1),
	}
	for name, bad := range broken {
		if !strings.Contains(bad, "hub.SetRetryStarter(") && name != "not handed over" {
			t.Fatalf("%s: the statement was not moved -- test is stale", name)
		}
		if bad == src {
			t.Fatalf("%s: replacement did not apply -- test is stale", name)
		}
		got, err := checkReanswerWiring(bad)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) == 0 {
			t.Errorf("%s: not reported", name)
		} else {
			t.Logf("%s: reported %v", name, got)
		}
	}
}
