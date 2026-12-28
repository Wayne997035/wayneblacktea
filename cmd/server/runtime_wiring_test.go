package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// fakeRuntimeCand is a llm.GenerateClient that answers every call.
type fakeRuntimeCand struct {
	name  string
	model string
	calls int
}

func (f *fakeRuntimeCand) Name() string                   { return f.name }
func (f *fakeRuntimeCand) Model() string                  { return f.model }
func (f *fakeRuntimeCand) Capabilities() llm.Capabilities { return llm.Capabilities{Text: true} }
func (f *fakeRuntimeCand) Generate(context.Context, llm.GenerateRequest) (llm.GenerateResult, error) {
	f.calls++
	return llm.GenerateResult{Text: "wired", StopReason: "stop", Provider: f.name, Model: f.model}, nil
}

// newRuntimeWiringStores opens a real SQLite ServerStores (the 11 accessors
// wireRuntime calls are live, unlike the nil-embedding wiringTestStores).
func newRuntimeWiringStores(t *testing.T) storage.ServerStores {
	t.Helper()
	t.Setenv("WORKSPACE_ID", uuid.NewString())
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: filepath.Join(t.TempDir(), "runtime-wiring.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	return stores
}

// wiringGateway is the gateway run() would build over stores.
func wiringGateway(stores storage.ServerStores) *capability.Gateway {
	return wireCapabilities(stores, wiringProgress(stores))
}

// [F1209-27] One candidate is enough for a Runner, and that Runner really runs
// a conversation through the candidate.
func TestWireRuntime_WithKey_ReturnsRunner(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	cand := &fakeRuntimeCand{name: "openrouter", model: "claude-haiku-4-5"}
	runner := wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores))
	if runner == nil {
		t.Fatal("wireRuntime returned nil with one candidate")
	}
	run, err := runner.Run(context.Background(), wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "user_intent", Ref: "wiring-test"},
		Principal: wbtruntime.Principal{Kind: "user", ID: "u"},
		Budget:    wbtruntime.NewInteractiveBudget(),
		Objective: "hello",
	})
	if err != nil {
		t.Fatalf("Run err = %v", err)
	}
	if run.FinalOutput != "wired" || run.Status != wbtruntime.StatusCompleted || cand.calls != 1 {
		t.Errorf("run = %+v calls=%d, want the candidate's answer from one call", run, cand.calls)
	}
}

// [F1209-27] No candidate (no provider key) means no Runner and no panic.
func TestWireRuntime_NoKeys_ReturnsNil(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	for name, cands := range map[string][]llm.GenerateClient{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			if got := wireRuntime(stores, cands, wiringGateway(stores)); got != nil {
				t.Errorf("wireRuntime = %v, want nil", got)
			}
		})
	}
	t.Run("nil candidate entry is refused by the router, not a panic", func(t *testing.T) {
		if got := wireRuntime(stores, []llm.GenerateClient{nil}, wiringGateway(stores)); got != nil {
			t.Errorf("wireRuntime = %v, want nil", got)
		}
	})
}

// [F1209-27] The startup log lists provider(model) only.
func TestDescribeRuntimeCandidates(t *testing.T) {
	got := describeRuntimeCandidates([]llm.GenerateClient{
		&fakeRuntimeCand{name: "openrouter", model: "a|b"},
		&fakeRuntimeCand{name: "groq", model: "g1"},
	})
	if want := "openrouter(a|b),groq(g1)"; strings.Join(got, ",") != want {
		t.Errorf("got %v, want %s", got, want)
	}
}

func wiringProgress(stores storage.ServerStores) *today.Service {
	return today.New(stores.GTD(), stores.Proposal())
}

// toolCand is a tool capable candidate: it asks for list_recent_decisions on
// its first call and answers in text afterwards.
type toolCand struct{ prompts []string }

func (c *toolCand) Name() string  { return "groq" }
func (c *toolCand) Model() string { return "claude-haiku-4-5" }
func (c *toolCand) Capabilities() llm.Capabilities {
	return llm.Capabilities{Text: true, ToolCalling: true}
}

func (c *toolCand) Generate(_ context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	c.prompts = append(c.prompts, req.User)
	res := llm.GenerateResult{Provider: c.Name(), Model: c.Model(), StopReason: "stop", Text: "answered"}
	if len(c.prompts) == 1 {
		res.Text, res.ToolCalls = "", []llm.ToolCallResult{
			{ID: "t1", Name: "list_recent_decisions", Input: json.RawMessage(`{}`)},
		}
	}
	return res, nil
}

func wiringRunParams() wbtruntime.RunParams {
	return wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "user_intent", Ref: "wiring-test"},
		Principal: wbtruntime.Principal{Kind: policy.KindHuman, ID: "u"},
		Budget:    wbtruntime.NewInteractiveBudget(),
		Objective: "list decisions",
	}
}

// [F1224-232] The production assembly really reaches the gateway.
func TestWireRuntime_CapabilityGatewayWired(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	const sentinel = "SENTINEL-DECISION-TITLE-77d"
	if _, err := stores.Decision().Log(context.Background(), decision.LogParams{
		Title: sentinel, Context: "c", Decision: "d", Rationale: "r",
		Source: decision.SourceManual,
	}); err != nil {
		t.Fatalf("Log: %v", err)
	}
	cand := &toolCand{}
	runner := wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores))
	run, err := runner.Run(context.Background(), wiringRunParams())
	if err != nil || run.FinalOutput != "answered" {
		t.Fatalf("output=%q err=%v", run.FinalOutput, err)
	}
	rows, err := wbtsqlite.NewRuntimeActionStore(stores.SqliteDB()).ListByRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("ListByRun: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != capability.StatusExecuted {
		t.Fatalf("rows = %+v, want one executed", rows)
	}
	if len(cand.prompts) != 2 || !strings.Contains(cand.prompts[1], "- [list_recent_decisions executed] ") ||
		!strings.Contains(cand.prompts[1], sentinel) {
		t.Errorf("prompts = %q, want the decision in the tool result", cand.prompts)
	}
}

// [F1224-236] The production assembly records each provider call.
func TestWireRuntime_CostLedgerWired(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	runner, recorder := buildRuntime(stores, []llm.GenerateClient{&toolCand{}}, wiringGateway(stores))
	if runner == nil || recorder == nil {
		t.Fatalf("runner=%v recorder=%v, want both", runner, recorder)
	}
	if _, err := runner.Run(context.Background(), wiringRunParams()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	recorder.Wait()
	var rows int
	if err := stores.SqliteDB().SqlConn().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM ai_cost_ledger WHERE caller = 'runtime.conversation' AND workspace_id = ?`,
		stores.WorkspaceID().String()).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 2 {
		t.Errorf("ledger rows = %d, want 2", rows)
	}
}

// backendStores answers only the three accessors the two wire helpers read.
type backendStores struct {
	storage.ServerStores
	pool *pgxpool.Pool
}

func (s backendStores) PgxPool() *pgxpool.Pool        { return s.pool }
func (s backendStores) SqliteDB() *wbtsqlite.DB       { return nil }
func (s backendStores) Decision() decision.StoreIface { return nil }
func (s backendStores) PgGTD() *gtd.Store             { return nil }
func (s backendStores) WorkspaceID() *uuid.UUID       { return nil }

// [F1224-232] No database: a true nil interface, not a nil pointer inside one.
func TestWireCapabilities_NoStore_TrueNil(t *testing.T) {
	if got := wireCapabilities(backendStores{}, nil); got != nil {
		t.Errorf("wireCapabilities = %#v, want nil", got)
	}
	// A nil *Gateway must reach the Runner as no capabilities at all, not as a
	// non-nil interface that panics on first use. [F1224-313]
	stores := newRuntimeWiringStores(t)
	runner := wireRuntime(stores, []llm.GenerateClient{&toolCand{}}, nil)
	if run, err := runner.Run(context.Background(), wiringRunParams()); err != nil {
		t.Errorf("Run without a gateway = %q, %v", run.ErrorCode, err)
	}
	recorder, sqliteRecorder := wireCostRecorder(backendStores{})
	if recorder != nil || sqliteRecorder != nil {
		t.Errorf("wireCostRecorder = %#v, %#v, want nils", recorder, sqliteRecorder)
	}
}

// [F1224-232] [F1224-236] The Postgres branch, which production takes. No query
// is sent: the address has no server.
func TestWireRuntime_PoolBranch_Wired(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	stores := backendStores{pool: pool}
	caps := wireCapabilities(stores, today.New(nil, nil))
	if caps == nil {
		t.Fatal("wireCapabilities = nil with a pool")
	}
	decls := caps.Declarations()
	if len(decls) != 3 || decls[0].Name != "create_task" || decls[1].Name != "get_progress" ||
		decls[2].Name != "list_recent_decisions" {
		t.Errorf("declarations = %+v", decls)
	}
	recorder, sqliteRecorder := wireCostRecorder(stores)
	if recorder == nil || sqliteRecorder != nil {
		t.Errorf("wireCostRecorder = %#v, %#v, want only the Postgres one", recorder, sqliteRecorder)
	}
}

// [F1224-650] The production environment offers chat Claude and Groq only, and
// with neither key the server behaves as it does with no model at all.
func TestWireRuntime_ProductionEnvOffersOnlyClaudeAndGroq(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	for k, v := range map[string]string{
		"AI_PROVIDER": "", "AI_FALLBACK_PROVIDERS": "openrouter,openai-compatible,groq,claude",
		"CLAUDE_API_KEY": "c", "GROQ_API_KEY": "g", "GROQ_MODEL": "",
		"OPENROUTER_API_KEY": "o", "OPENROUTER_MODEL": "", "OPENROUTER_MODELS": "",
		"OPENAI_COMPATIBLE_BASE_URL": "http://public-api.test:11434",
		"OPENAI_COMPATIBLE_MODEL":    "llama3.2", "OPENAI_COMPATIBLE_API_KEY": "",
	} {
		t.Setenv(k, v)
	}
	cands := llm.BuildGenerateClientsFromEnv()
	got := strings.Join(describeRuntimeCandidates(cands), ",")
	if want := "groq(openai/gpt-oss-120b),claude(claude-haiku-5-5)"; got != want {
		t.Fatalf("candidates = %s, want %s", got, want)
	}
	if _, runner := wireConversation(stores, cands, wiringProgress(stores)); runner == nil {
		t.Fatal("no Runner with a Claude and a Groq key")
	}

	t.Setenv("CLAUDE_API_KEY", "")
	t.Setenv("GROQ_API_KEY", "")
	cands = llm.BuildGenerateClientsFromEnv()
	if len(cands) != 0 {
		t.Fatalf("candidates = %v, want none with only an OpenRouter key", describeRuntimeCandidates(cands))
	}
	gateway, runner := wireConversation(stores, cands, wiringProgress(stores))
	if runner != nil {
		t.Fatal("a Runner was built without a Claude or Groq key")
	}
	if s := newRunnerStarter(runner); s != nil {
		t.Errorf("chat starter = %v, want a nil interface", s)
	}
	if s := newReanswerStarter(stores, gateway); s != nil {
		t.Errorf("re-answer starter = %v, want a nil interface", s)
	}
	setup := todaySetup(len(cands),
		func() []llm.ProviderHealth { return nil },
		func() handler.DiscordHealthState { return handler.DiscordHealthState{} },
	)(context.Background())
	if len(setup) != 1 || setup[0].ID != "conversation_unconfigured" {
		t.Fatalf("setup = %+v, want one conversation_unconfigured", setup)
	}
	for _, want := range []string{"Claude", "Groq", "AI_FALLBACK_PROVIDERS"} {
		if !strings.Contains(setup[0].Title, want) {
			t.Errorf("title %q does not name %s", setup[0].Title, want)
		}
	}
}

type idleEmbedder struct{}

func (idleEmbedder) Embed(context.Context, string) ([]float32, error) { return nil, nil }

// assemblerKnowledgeWrapped reports whether src builds exactly one context
// assembler and hands it conversationKnowledge(...) as the knowledge source.
func assemblerKnowledgeWrapped(t *testing.T, src string) bool {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), "runtime_wiring.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	calls, wrapped := 0, 0
	ast.Inspect(parsed, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "NewAssembler" || identName(sel.X) != "contextpack" {
			return true
		}
		calls++
		if len(call.Args) > 2 {
			if arg, ok := call.Args[2].(*ast.CallExpr); ok && identName(arg.Fun) == "conversationKnowledge" {
				wrapped++
			}
		}
		return true
	})
	return calls == 1 && wrapped == 1
}

// [F1224-659] Chat and re-answering search knowledge without embedding what the
// user typed; the store everyone else uses keeps embedding.
func TestConversationKnowledge_NeverEmbeds(t *testing.T) {
	orig := knowledge.NewStore(nil, idleEmbedder{}, nil)
	got, ok := conversationKnowledge(orig).(*knowledge.Store)
	if !ok || got.Embeds() {
		t.Errorf("conversation knowledge = %T, embeds, want a store without an embedder", got)
	}
	if !orig.Embeds() {
		t.Error("the original store lost its embedder")
	}

	raw, err := os.ReadFile("runtime_wiring.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !assemblerKnowledgeWrapped(t, src) {
		t.Error("contextpack.NewAssembler is not given conversationKnowledge(...)")
	}
	bare := strings.Replace(src, "conversationKnowledge(stores.Knowledge())", "stores.Knowledge()", 1)
	if bare == src {
		t.Fatal("replacement did not apply to runtime_wiring.go")
	}
	if assemblerKnowledgeWrapped(t, bare) {
		t.Error("the check does not notice an unwrapped knowledge store")
	}
}

// [F1224-662] A candidate the router leaves out of a capped run, because one of
// its models has no price, gets one warning at startup.
func TestWireRuntime_WarnsUnpricedModel(t *testing.T) {
	for name, tc := range map[string]struct {
		model string
		want  int
	}{
		"priced":                       {"claude-haiku-5-5", 0},
		"list, all priced":             {"claude-haiku-5-5|openai/gpt-oss-120b", 0},
		"unpriced":                     {"mystery-1", 1},
		"no model name":                {"", 1},
		"list, unpriced before a free": {"mystery-1|x:free", 1},
	} {
		t.Run(name, func(t *testing.T) {
			stores := newRuntimeWiringStores(t)
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			cand := &fakeRuntimeCand{name: "groq", model: tc.model}
			if wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores)) == nil {
				t.Fatal("wireRuntime returned nil")
			}
			out := buf.String()
			if n := strings.Count(out, "conversation will not use it"); n != tc.want {
				t.Fatalf("warnings = %d, want %d: %s", n, tc.want, out)
			}
			if tc.want == 1 && !strings.Contains(out, "provider=groq model=") {
				t.Errorf("warning lacks provider and model: %s", out)
			}
		})
	}
}
