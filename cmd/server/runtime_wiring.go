package main

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// wireRuntime assembles the conversation Runner: router over cands, the
// RouterModelCaller, a context assembler over the 11 stores, and the runtime
// run/turn store of the backend in use. It returns nil, never an error and never a
// panic, when it cannot build one: no candidate means no key is configured,
// and the server still starts. main.go hands the Runner to the /presence
// routes (registerPresence). cands comes in as a parameter so tests can inject
// fakes. gateway is the one wireCapabilities built, shared with the approval
// routes; nil runs the conversation without capabilities. [F1209-27] [F1224-313]
func wireRuntime(
	stores storage.ServerStores, cands []llm.GenerateClient, gateway *capability.Gateway,
) *wbtruntime.Runner {
	runner, _ := buildRuntime(stores, cands, gateway)
	return runner
}

// buildRuntime is wireRuntime that also hands back the SQLite cost recorder
// (nil unless one was wired), so a test can wait for its writes. [F1224-236]
func buildRuntime(
	stores storage.ServerStores, cands []llm.GenerateClient, gateway *capability.Gateway,
) (*wbtruntime.Runner, *wbtsqlite.AICostRecorder) {
	if len(cands) == 0 {
		slog.Warn("runtime: chat has neither Claude nor Groq to use, conversation runtime disabled")
		return nil, nil
	}
	router, err := llm.NewRouter(llm.RouterConfig{
		Candidates: cands,
		// Health feedback is not wired for Generate; RouterModelCaller's
		// per-call fallback absorbs a failing provider instead.
		Healthy: func(string) bool { return true },
	})
	if err != nil {
		slog.Warn("runtime: router not built, conversation runtime disabled", "error", err)
		return nil, nil
	}
	warnUnpriced(cands) // after NewRouter, which refuses a nil candidate
	assembler, err := newContextAssembler(stores)
	if err != nil {
		slog.Warn("runtime: context assembler not built, conversation runtime disabled", "error", err)
		return nil, nil
	}

	store := newRunStore(stores)
	if store == nil {
		slog.Warn("runtime: no database, runs will not be persisted")
	}

	recorder, sqliteRecorder := wireCostRecorder(stores) // [F1224-236]
	caller := wbtruntime.NewRouterModelCaller(router, wbtruntime.RouterCallerOptions{
		CostRecorder: recorder,
		WorkspaceID:  stores.WorkspaceID(),
	})
	return wbtruntime.NewRunner(caller, wbtruntime.LoopOptions{
		ContextAssembler: assembler,
		WorkSessionStore: stores.WorkSession(),
		Capabilities:     capabilityInvoker(gateway), // [F1224-232]
	}, store).WithPersonaStore(stores.Persona()), sqliteRecorder // [F1224-377]
}

// warnUnpriced names the candidates the conversation will not use. Every run has
// a cost cap, so the router leaves out a model the price table does not know:
// the same test as rateKnown in internal/llm/router.go, where "a|b" is a list
// of models and each part needs a price. [F1224-662]
func warnUnpriced(cands []llm.GenerateClient) {
	for _, c := range cands {
		model := ""
		if m, ok := c.(interface{ Model() string }); ok {
			model = m.Model()
		}
		unpriced := func(part string) bool { return !aicost.RateKnown(part) }
		if model == "" || slices.ContainsFunc(strings.Split(model, "|"), unpriced) {
			slog.Warn("runtime: model has no price, the conversation will not use it",
				"provider", c.Name(), "model", model)
		}
	}
}

// newContextAssembler is the context pack compiler over stores.
func newContextAssembler(stores storage.ServerStores) (*contextpack.Assembler, error) {
	assembler, err := contextpack.NewAssembler(
		stores.GTD(), stores.Decision(), conversationKnowledge(stores.Knowledge()), stores.Atom(),
		stores.Procedural(), stores.Skill(), stores.Outcome(), stores.Reflection(),
		stores.BehaviorRule(), stores.Session(), stores.WorkSession(),
	)
	if err != nil {
		return nil, fmt.Errorf("context assembler: %w", err)
	}
	return assembler, nil
}

// conversationKnowledge is the knowledge source of a conversation's context.
// The query there is what the user typed, and it must not reach the embedding
// provider, so the Postgres store is used without one. Chat and re-answering
// share this; every other knowledge search is unchanged. [F1224-659]
func conversationKnowledge(k knowledge.StoreIface) contextpack.KnowledgeReadPort {
	if pg, ok := k.(*knowledge.Store); ok {
		return pg.WithoutEmbedding()
	}
	return k
}

// newRunStore is where runs are persisted: the backend in use, or a true nil
// interface without a database. [F1224-569]
func newRunStore(stores storage.ServerStores) wbtruntime.StoreIface {
	if pool := stores.PgxPool(); pool != nil {
		return wbtruntime.NewStore(pool)
	}
	if d := stores.SqliteDB(); d != nil {
		return wbtsqlite.NewRuntimeStore(d)
	}
	return nil
}

// capabilityInvoker is gateway as the loop takes it. A nil *Gateway inside the
// interface would not read as "no capabilities".
func capabilityInvoker(gateway *capability.Gateway) wbtruntime.CapabilityInvoker {
	if gateway == nil {
		return nil
	}
	return gateway
}

// reanswerConfig is everything that makes the re-answer Runner differ from the
// chat one.
type reanswerConfig struct {
	claude llm.ClaudeConfig
	caller wbtruntime.RouterCallerOptions
	loop   wbtruntime.LoopOptions
}

// newReanswerConfig is the production setting of the stronger model: one press
// is one request (no SDK resend, no second attempt), room to think, and longer
// time limits than the chat model. [F1224-354] [F1224-357]
func newReanswerConfig(apiKey string) reanswerConfig {
	return reanswerConfig{
		claude: llm.ClaudeConfig{
			APIKey:         apiKey,
			Model:          llm.StrongClaudeModel,
			Timeout:        60 * time.Second,
			DisableRetries: true,
		},
		caller: wbtruntime.RouterCallerOptions{
			MaxTokens:          8192,
			ToolAttemptTimeout: 45 * time.Second,
			SingleAttempt:      true,
			LedgerCaller:       "runtime.reanswer", // [F1224-356]
		},
		loop: wbtruntime.LoopOptions{ProviderCallDeadline: 60 * time.Second},
	}
}

// newReanswerStarter builds the starter of answer.retry: a second Runner whose
// only provider is the strong Claude model, sharing the gateway, so a proposal
// it makes waits in the same ledger. It uses CLAUDE_API_KEY only, whatever
// AI_FALLBACK_PROVIDERS says, and does not depend on the chat Runner. Without
// a key, or when it cannot be built, it returns an untyped nil and nothing is
// offered for re-answering. [F1224-357] [F1224-651]
func newReanswerStarter(stores storage.ServerStores, gateway *capability.Gateway) presence.RunStarter {
	cfg := newReanswerConfig(os.Getenv("CLAUDE_API_KEY"))
	client, err := llm.NewClaudeClient(cfg.claude)
	if err != nil || client == nil {
		slog.Info("runtime: no Claude key, re-answering with the stronger model is disabled", "error", err)
		return nil
	}
	router, err := llm.NewRouter(llm.RouterConfig{
		Candidates: []llm.GenerateClient{client},
		Healthy:    func(string) bool { return true },
	})
	if err != nil {
		slog.Warn("runtime: router not built, re-answering disabled", "error", err)
		return nil
	}
	assembler, err := newContextAssembler(stores)
	if err != nil {
		slog.Warn("runtime: context assembler not built, re-answering disabled", "error", err)
		return nil
	}
	caller, loop := cfg.caller, cfg.loop
	caller.CostRecorder, _ = wireCostRecorder(stores)
	caller.WorkspaceID = stores.WorkspaceID()
	loop.ContextAssembler = assembler
	loop.WorkSessionStore = stores.WorkSession()
	loop.Capabilities = capabilityInvoker(gateway)
	runner := wbtruntime.NewRunner(wbtruntime.NewRouterModelCaller(router, caller), loop, newRunStore(stores)).
		WithPersonaStore(stores.Persona()) // [F1224-403]
	// [F1224-558] Full context: the user asks again because the first answer
	// fell short, and what the compact one leaves out may be why.
	return runnerStarter{run: runner, maxDuration: reanswerRunTimeout, profile: contextpack.ProfileFull}
}

// wireCapabilities builds the Capability Gateway with list_recent_decisions,
// get_progress and create_task, auditing into the backend in use. It needs no
// LLM key: the approval routes decide through it too. progress is the Service
// GET /api/today reads, so chat and page agree. Without a database, or when the
// gateway cannot be built, it returns nil: the conversation runs without
// capabilities and the approval routes answer unavailable. [F1224-232]
// [F1224-313]
func wireCapabilities(stores storage.ServerStores, progress *today.Service) *capability.Gateway {
	var actions capability.ActionStore
	if pool := stores.PgxPool(); pool != nil {
		actions = capability.NewPGActionStore(pool)
	} else if d := stores.SqliteDB(); d != nil {
		actions = wbtsqlite.NewRuntimeActionStore(d)
	} else {
		slog.Warn("runtime: no database for the capability audit, capabilities disabled")
		return nil
	}
	registry, err := capability.NewRegistry(
		capability.NewListRecentDecisions(stores.Decision()),
		capability.NewGetProgress(progress), // [F1224-277]
		capability.NewCreateTask(time.Now),  // [F1224-315]
	)
	if err != nil {
		slog.Warn("runtime: capability registry not built, capabilities disabled", "error", err)
		return nil
	}
	gateway, err := capability.NewGateway(registry, actions)
	if err != nil {
		slog.Warn("runtime: capability gateway not built, capabilities disabled", "error", err)
		return nil
	}
	if ledger := newApprovalLedger(stores); ledger != nil {
		gateway.WithApprovals(ledger, capability.ApprovalTTL, time.Now)
	} else {
		slog.Warn("runtime: no approval ledger, proposed writes are refused")
	}
	decls := gateway.Declarations()
	names := make([]string, 0, len(decls))
	for _, d := range decls {
		names = append(names, d.Name)
	}
	slog.Info("runtime: capabilities registered", "names", names)
	return gateway
}

// wireConversation builds what run() shares between the chat and the approval
// routes: the gateway first, once, with or without a provider key, then the
// Runner over it (nil without a key). [F1224-313]
func wireConversation(
	stores storage.ServerStores, cands []llm.GenerateClient, progress *today.Service,
) (*capability.Gateway, *wbtruntime.Runner) {
	gateway := wireCapabilities(stores, progress)
	return gateway, wireRuntime(stores, cands, gateway)
}

// newApprovalLedger returns the proposal ledger of the backend in use, or a true
// nil interface without a database. [F1224-314]
func newApprovalLedger(stores storage.ServerStores) capability.ApprovalLedger {
	if pool := stores.PgxPool(); pool != nil {
		return capability.NewPGApprovalLedger(pool, stores.PgGTD(), stores.WorkspaceID(), time.Now)
	}
	d := stores.SqliteDB()
	if d == nil {
		return nil
	}
	tasks, ok := stores.GTD().(*wbtsqlite.GTDStore)
	if !ok {
		return nil
	}
	return wbtsqlite.NewApprovalLedger(d, tasks, time.Now)
}

// newApprovalHandler serves the approval routes over gateway, adding result
// sentences through hub. [F1224-312] [F1224-313]
func newApprovalHandler(gateway *capability.Gateway, hub *presence.Hub) *handler.ApprovalHandler {
	if gateway == nil {
		return handler.NewApprovalHandler(nil, hub)
	}
	return handler.NewApprovalHandler(gateway, hub)
}

// wireCostRecorder picks the cost ledger writer of the backend in use. The
// second value is the same recorder in SQLite mode; both are nil when there is
// no database. [F1224-236]
func wireCostRecorder(stores storage.ServerStores) (aicost.Recorder, *wbtsqlite.AICostRecorder) {
	if pool := stores.PgxPool(); pool != nil {
		return aicost.NewPgRecorder(pool), nil
	}
	if d := stores.SqliteDB(); d != nil {
		r := wbtsqlite.NewAICostRecorder(d)
		return r, r
	}
	return nil, nil
}

// describeRuntimeCandidates lists candidates as provider(model) for the startup
// log. It reads only Name() and Model(); an API key is never reachable here.
func describeRuntimeCandidates(cands []llm.GenerateClient) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		model := ""
		if m, ok := c.(interface{ Model() string }); ok {
			model = m.Model()
		}
		out = append(out, strings.TrimSpace(c.Name()+"("+model+")"))
	}
	return out
}
