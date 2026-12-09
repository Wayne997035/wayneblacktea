package main

import (
	"log/slog"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// wireRuntime assembles the conversation Runner: router over cands, the
// RouterModelCaller, a context assembler over the 11 stores, and (Postgres
// only) the runtime run/turn store. It returns nil, never an error and never a
// panic, when it cannot build one: no candidate means no key is configured,
// and the server still starts. There is no HTTP/MCP entry point for the Runner
// yet (slice 8a), so the result is only reported in the startup log.
// cands comes in as a parameter so tests can inject fakes. [F1209-27]
func wireRuntime(stores storage.ServerStores, cands []llm.GenerateClient) *wbtruntime.Runner {
	if len(cands) == 0 {
		slog.Warn("runtime: no LLM provider key configured, conversation runtime disabled")
		return nil
	}
	router, err := llm.NewRouter(llm.RouterConfig{
		Candidates: cands,
		// Health feedback is not wired for Generate; RouterModelCaller's
		// per-call fallback absorbs a failing provider instead.
		Healthy: func(string) bool { return true },
	})
	if err != nil {
		slog.Warn("runtime: router not built, conversation runtime disabled", "error", err)
		return nil
	}
	assembler, err := contextpack.NewAssembler(
		stores.GTD(), stores.Decision(), stores.Knowledge(), stores.Atom(),
		stores.Procedural(), stores.Skill(), stores.Outcome(), stores.Reflection(),
		stores.BehaviorRule(), stores.Session(), stores.WorkSession(),
	)
	if err != nil {
		slog.Warn("runtime: context assembler not built, conversation runtime disabled", "error", err)
		return nil
	}

	var store wbtruntime.StoreIface // stays a true nil interface when there is no pool
	if pool := stores.PgxPool(); pool != nil {
		store = wbtruntime.NewStore(pool)
	} else {
		slog.Warn("runtime: no Postgres pool, runs will not be persisted (SQLite mode)")
	}

	caller := wbtruntime.NewRouterModelCaller(router, wbtruntime.RouterCallerOptions{})
	return wbtruntime.NewRunner(caller, wbtruntime.LoopOptions{
		ContextAssembler: assembler,
		WorkSessionStore: stores.WorkSession(),
	}, store)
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
