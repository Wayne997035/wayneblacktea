package main

import (
	"log/slog"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// wireRuntime assembles the conversation Runner: router over cands, the
// RouterModelCaller, a context assembler over the 11 stores, and (Postgres
// only) the runtime run/turn store. It returns nil, never an error and never a
// panic, when it cannot build one: no candidate means no key is configured,
// and the server still starts. main.go hands the Runner to the /presence
// routes (registerPresence). cands comes in as a parameter so tests can inject
// fakes. progress is the Service GET /api/today reads, so chat and page agree.
// [F1209-27]
func wireRuntime(
	stores storage.ServerStores, cands []llm.GenerateClient, progress *today.Service,
) *wbtruntime.Runner {
	runner, _ := buildRuntime(stores, cands, progress)
	return runner
}

// buildRuntime is wireRuntime that also hands back the SQLite cost recorder
// (nil unless one was wired), so a test can wait for its writes. [F1224-236]
func buildRuntime(
	stores storage.ServerStores, cands []llm.GenerateClient, progress *today.Service,
) (*wbtruntime.Runner, *wbtsqlite.AICostRecorder) {
	if len(cands) == 0 {
		slog.Warn("runtime: no LLM provider key configured, conversation runtime disabled")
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
	assembler, err := contextpack.NewAssembler(
		stores.GTD(), stores.Decision(), stores.Knowledge(), stores.Atom(),
		stores.Procedural(), stores.Skill(), stores.Outcome(), stores.Reflection(),
		stores.BehaviorRule(), stores.Session(), stores.WorkSession(),
	)
	if err != nil {
		slog.Warn("runtime: context assembler not built, conversation runtime disabled", "error", err)
		return nil, nil
	}

	var store wbtruntime.StoreIface // stays a true nil interface when there is no pool
	if pool := stores.PgxPool(); pool != nil {
		store = wbtruntime.NewStore(pool)
	} else {
		slog.Warn("runtime: no Postgres pool, runs will not be persisted (SQLite mode)")
	}

	recorder, sqliteRecorder := wireCostRecorder(stores) // [F1224-236]
	caller := wbtruntime.NewRouterModelCaller(router, wbtruntime.RouterCallerOptions{
		CostRecorder: recorder,
		WorkspaceID:  stores.WorkspaceID(),
	})
	return wbtruntime.NewRunner(caller, wbtruntime.LoopOptions{
		ContextAssembler: assembler,
		WorkSessionStore: stores.WorkSession(),
		Capabilities:     wireCapabilities(stores, progress), // [F1224-232]
	}, store), sqliteRecorder
}

// wireCapabilities builds the Capability Gateway with list_recent_decisions and
// get_progress, auditing into the backend in use. Without an audit store, or when the gateway
// cannot be built, it returns a true nil interface and the conversation runs
// without capabilities. [F1224-232]
func wireCapabilities(stores storage.ServerStores, progress *today.Service) wbtruntime.CapabilityInvoker {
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
	decls := gateway.Declarations()
	names := make([]string, 0, len(decls))
	for _, d := range decls {
		names = append(names, d.Name)
	}
	slog.Info("runtime: capabilities registered", "names", names)
	return gateway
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
