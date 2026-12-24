package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/arch"
	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/behaviorrule"
	"github.com/Wayne997035/wayneblacktea/v2/internal/buildinfo"
	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/discipline"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/mergedprs"
	"github.com/Wayne997035/wayneblacktea/v2/internal/notion"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/reflection"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/vision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/watchdog"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Server wires all domain stores to MCP tools.
//
// Domain stores are held as backend-agnostic StoreIface values so the same
// Server runs against either Postgres or SQLite. The pgxpool.Pool plus the
// concrete pg* fields are populated only on the Postgres bundle and used
// by the flows that need a pgx-typed transaction across multiple stores
// (accepting a proposal, materialising a plan). On SQLite they are nil and
// those flows use the concrete sqlite* fields instead.
type Server struct {
	pool         *pgxpool.Pool
	gtd          gtd.StoreIface
	workspace    workspace.StoreIface
	decision     decision.StoreIface
	session      session.StoreIface
	knowledge    knowledge.StoreIface
	learning     learning.StoreIface
	proposal     proposal.StoreIface
	arch         arch.StoreIface
	workSession  worksession.StoreIface
	vision       vision.StoreIface
	playbook     playbook.StoreIface
	procedural   procedural.StoreIface
	atom         atom.StoreIface
	outcome      outcome.StoreIface
	skill        skill.StoreIface
	reflection   reflection.StoreIface
	behaviorRule behaviorrule.StoreIface
	// contextAssembler backs the assemble_context tool (tools_contextpack.go).
	// Wired from the same store bundle as the fields above — see New().
	contextAssembler *contextpack.Assembler
	atomizer         *ai.Atomizer
	// atomizeSem limits concurrent background atomize goroutines to prevent
	// API budget exhaustion from rapid add_* bursts. (security M4)
	atomizeSem chan struct{}
	// autologSem caps concurrent background autoLog goroutines to 50 to
	// prevent goroutine accumulation under burst MCP traffic.
	autologSem chan struct{}
	// bgWrites tracks the background audit writes started by
	// disciplineMiddleware and both autoLogMiddleware launch paths, so tests
	// can wait for them before closing the store. [F1127-08] Production never
	// waits on it; the only difference there is one WaitGroup count.
	bgWrites sync.WaitGroup
	// atomizeFn is the function called inside the semaphore-guarded goroutine.
	// nil means use atomizeAndPersist (the production default). Tests replace
	// this with a lightweight fake to verify semaphore enforcement without
	// hitting real LLM/DB dependencies.
	atomizeFn func(
		ctx context.Context, atomizer *ai.Atomizer, store atom.StoreIface,
		wsID *uuid.UUID, parentTable string, parentID uuid.UUID, text string,
	)

	// pg* are concrete pg-backed Stores (or nil under SQLite) used by the
	// proposal accept paths to run inside one pgx.Tx. Add new tx-typed code
	// paths reluctantly — see ServerStores doc comment for the migration plan.
	pgGTD      *gtd.Store
	pgProposal *proposal.Store
	pgLearning *learning.Store
	pgDecision *decision.Store
	// [F1223-28] pgKnowledge / sqliteKnowledge are the concrete knowledge
	// stores (the same instance as knowledge) the accept adapters need.
	pgKnowledge *knowledge.Store

	// sqlite* are concrete SQLite-backed Stores (or nil under Postgres) used
	// by the proposal accept paths to run the materialise + resolve sequence
	// inside a single *sql.Tx for atomicity.
	sqliteGTD       *wbtsqlite.GTDStore
	sqliteProposal  *wbtsqlite.ProposalStore
	sqliteLearning  *wbtsqlite.LearningStore
	sqliteDecision  *wbtsqlite.DecisionStore
	sqliteKnowledge *wbtsqlite.KnowledgeStore

	// newAcceptAdapter overrides how the accept seam's adapter is built. nil
	// (production) builds it from the pg* / sqlite* fields; tests set it to
	// wrap or replace the real adapter.
	newAcceptAdapter func(id uuid.UUID, actorSessionID string) proposal.AcceptAdapter

	notion     *notion.Client
	watchdog   *watchdog.Watchdog
	classifier *ai.ActivityClassifier

	// disciplineEventStore persists watchdog meta-cognition findings
	// (Memory-8). nil when the store is not wired (e.g. in unit tests that
	// do not exercise watchdog tools).
	disciplineEventStore watchdog.DisciplineEventStoreIface

	// snapshotStore / snapshotGen are optional; nil = feature disabled.
	// Populated via WithSnapshot when CLAUDE_API_KEY is set.
	snapshotStore snapshot.StoreIface
	snapshotGen   snapshot.GeneratorIface

	// discipline records every MCP tool call into discipline_events for the
	// system_health drift-detection signal. Always non-nil under both
	// backends — wired in at New() time.
	discipline discipline.Store

	// sessionID is the per-process fallback identifier used by
	// auditSessionID (tools_gtd.go) whenever ctx carries no tracked MCP
	// client session — e.g. stdio transports that don't do session
	// tracking, or a direct handler call in a test. Real per-client
	// sessions (server.ClientSessionFromContext) are the primary source for
	// discipline_events.session_id and decisions.actor_session_id; this
	// field only fills the gap so those columns are never written empty
	// (U15). Derived from PID + start time, which is sufficient for the
	// 15-minute drift window and survives a restart cleanly (the new ID
	// won't conflate with the old session's mutating calls).
	sessionID string

	// workspaceID is populated from WORKSPACE_ID env at New time for use by
	// tools that need to scope snapshot writes without a pgxpool reference.
	workspaceID *uuid.UUID

	// drafter is the LLM-backed decision proposer used by the
	// decisionProposerMiddleware. nil = middleware is a no-op (no LLM
	// configured or operator opted out via WBT_DISABLE_AUTO_DECISIONS).
	drafter *ai.DecisionDrafter

	// completionCandidates is the optional completion-candidate store used by
	// dashboard automation MCP tools. nil = feature disabled.
	completionCandidates completionCandidateStore

	// mergedPRsStore persists observed merged PRs for the Phase 2 fuzzy
	// matcher (sprint feature/0519-gtd-reconcile-phase2, GTD-fix 10/12).
	// nil = persistence + fuzzy candidate emission disabled; the exact-match
	// path continues to work.
	mergedPRsStore mergedprs.Store

	// deleteTokens holds one-time confirmation tokens issued by the first
	// invocation of delete_task. Keys are uuid.UUID strings; values are
	// deletionToken records. Entries are pruned lazily on read; ungated
	// tokens expire after the TTL even if no second call arrives.
	deleteTokens sync.Map

	// reconcileTokens holds one-time confirmation tokens issued by the first
	// (preview) invocation of reconcile_merged_prs. Unlike delete_task, this
	// tool has no natural resource-id to key by, so the token ITSELF is the
	// sync.Map key. Values are reconcileConfirmation records holding the
	// EXACT match/ambiguous/no-match set computed during preview. The confirm
	// call never re-parses or re-trusts a resent payload argument — it can
	// only apply what was computed and stored here. This forecloses a
	// bait-and-switch attack: a token obtained from a small legitimate
	// preview cannot be replayed against a confirm call carrying a
	// different/larger fabricated payload. Same accepted risk model as
	// deleteTokens above (lost on process restart within the 60s window;
	// not a new risk class).
	reconcileTokens sync.Map

	// reconcileResolverOverride replaces the per-call reconcile repo resolver
	// ([F0925-31]); set only by tests whose subject is not repo verification.
	reconcileResolverOverride gtd.RepoResolver

	// nowFn is overridable in tests so deletion-token expiry can be tested
	// deterministically without time.Sleep. Defaults to time.Now.
	nowFn func() time.Time

	// expansions tracks, per MCP session, which tool groups that session has
	// revealed via expand_tools (tools_expand.go). Bounded + TTL'd. Accessed
	// through toolExpansions(), which lazily builds the default store so a
	// hand-constructed &Server{} in a test behaves like a New()'d one; a test
	// may pre-set this field to inject a clock or a smaller cap.
	expansions     *expansionStore
	expansionsOnce sync.Once

	// mcpServer holds the *server.MCPServer built by MCPServer(), so
	// unknownArgsMiddleware (middleware_unknown_args.go, [F0929-01]) can look
	// up a tool's live InputSchema.Properties at call time via
	// ms.GetTool(name) — the middleware closure is constructed before ms
	// exists (it is one of the ServerOptions passed to
	// server.NewMCPServer), so it cannot capture ms directly and instead
	// loads it from this field on every call. The field is written exactly
	// once (MCPServer(), right after construction) and then read
	// concurrently by every subsequent tool call the server handles;
	// atomic.Pointer gives that single-writer/many-concurrent-readers access
	// pattern a safe Store/Load without a separate mutex.
	mcpServer atomic.Pointer[server.MCPServer]
}

// deletionToken records a pending delete_task or delete_project confirmation. The token is
// generated server-side and returned to the caller in the first response;
// the caller MUST echo it back on the second call along with confirm=true.
type deletionToken struct {
	token     string
	expiresAt time.Time
	// issuedBySession is the MCP client session (currentSessionID) live at
	// step-1 issue time, or "" when that call carried no tracked session.
	// U9 fix: this used to be encoded INTO token itself as a
	// "<sessionID>:<random>" prefix, which meant any place that logs or
	// echoes a token also leaked which session issued it. Keeping it here
	// instead means the returned token stays a bare random UUID — see
	// issueDeletionToken/deletionTokenMatchesSession (tools_gtd.go) for how
	// this field is set and checked.
	//
	// ⚠ [F170-20] This value is CLIENT-SUPPLIED and UNAUTHENTICATED: the
	// transport validates a session id's format but never its existence, so
	// a caller can present any well-formed id. Matching it proves the caller
	// KNOWS the victim's random session id — it is NOT an authentication
	// boundary and MUST NEVER be the only thing guarding a side effect. The
	// deletion token is the other half and is what actually gates this.
	// reconcileTokenMatchesSession (tools_reconcile.go) carries the full
	// explanation; both fields share one property, so they share one write-up
	// rather than two that can drift.
	issuedBySession string
	// expectedTaskSet is delete_project's step-1 gtd.TaskSetDigest of the
	// project's task ids. Step 2 hands it to DeleteProjectExpecting, which
	// refuses the delete when the set it would remove has changed since the
	// preview. "" for delete_task, which has no set to check. [PR #200 SE-01]
	expectedTaskSet string
}

// deleteTokenTTL is the window during which an issued deletion token remains
// valid. 60 seconds is enough for an LLM to inspect the response and call
// back, short enough that a leaked token isn't useful long.
const deleteTokenTTL = 60 * time.Second

// reconcileConfirmation records a pending reconcile_merged_prs confirmation.
// Stored keyed by the token (not by a resource-id, since a reconcile call has
// no single natural resource-id) at preview time and consumed exactly once by
// the confirm call — see reconcileTokens field doc for the anti-tamper
// rationale.
type reconcileConfirmation struct {
	matches   []gtd.Match
	ambiguous []gtd.Ambiguous
	noMatch   int
	expiresAt time.Time
	// [F170-12] issuedBySession is the MCP client session
	// (currentSessionID) live at preview time, or "" when that call carried
	// no tracked session. Same field, same semantics and same reason as
	// deletionToken.issuedBySession above: the token handed back to the
	// caller stays a bare random UUID, so nothing that logs or echoes a
	// reconcile_token also leaks which session issued it — see
	// reconcileTokenMatchesSession (tools_reconcile.go) for how it is
	// checked.
	//
	// Without this field the token was the ONLY thing standing between a
	// second client and a batch task-completion: reconcileTokens is keyed by
	// the token itself, so any caller holding it could spend it. That is
	// LLM08 (excessive agency) with a real blast radius — confirm applies the
	// stored match-set, closing real GTD tasks.
	//
	// ⚠ [F170-20] Same caveat as deletionToken.issuedBySession above: this is
	// a CLIENT-SUPPLIED, UNAUTHENTICATED value. It raises the precondition
	// from "hold the token" to "hold the token AND know the victim's session
	// id"; it is NOT an authentication boundary and MUST NEVER be the only
	// thing guarding a side effect. Full explanation lives on
	// reconcileTokenMatchesSession (tools_reconcile.go).
	issuedBySession string
}

// reconcileTokenTTL is the window during which an issued reconcile token
// remains valid. Mirrors deleteTokenTTL.
const reconcileTokenTTL = 60 * time.Second

// maxPendingReconciles caps the number of valid (non-expired) reconcile
// tokens that can be outstanding at once. Mirrors maxPendingDeletions
// (tools_gtd.go) for consistency.
const maxPendingReconciles = 256

// errMsgInvalidTaskIDUUID is the canonical error message returned to the MCP
// caller when a task_id argument cannot be parsed as a UUID. Centralised here
// to satisfy the goconst linter and to keep the message consistent across all
// tool handlers that accept a task_id parameter.
const errMsgInvalidTaskIDUUID = "invalid task_id UUID"

// errMsgInvalidProjectIDUUID is the canonical error message returned to the MCP
// caller when a project_id argument cannot be parsed as a UUID.
const errMsgInvalidProjectIDUUID = "invalid project_id UUID"

// New creates a Server backed by the given pre-built ServerStores bundle.
// The bundle is responsible for the workspace-id scoping and the underlying
// connection lifecycle; the caller MUST defer stores.Close() after this call
// returns. [GTD 2fdba553] That caller is internal/mcprunner.Run (the `wbt mcp`
// stdio path) or cmd/server for the in-process MCP.
func New(stores storage.ServerStores) (*Server, error) {
	wsID := stores.WorkspaceID()

	// Wire cost recorder on the MCP atomizer (mirrors cmd/server/main.go:471-472).
	// NewAtomizer() returns nil when CLAUDE_API_KEY is absent; nil-guard before
	// calling WithCostRecorder to avoid a nil-deref (do NOT chain directly).
	atomizer := ai.NewAtomizer()
	var costRecorder aicost.Recorder = aicost.NopRecorder{}
	if pool := stores.PgxPool(); pool != nil {
		costRecorder = aicost.NewPgRecorder(pool)
	}
	if atomizer != nil {
		atomizer.WithCostRecorder(costRecorder, wsID)
	}

	contextAssembler, err := contextpack.NewAssembler(
		stores.GTD(), stores.Decision(), stores.Knowledge(), stores.Atom(),
		stores.Procedural(), stores.Skill(), stores.Outcome(), stores.Reflection(),
		stores.BehaviorRule(), stores.Session(), stores.WorkSession(),
	)
	if err != nil {
		return nil, fmt.Errorf("wiring context assembler: %w", err)
	}

	return &Server{
		pool:                 stores.PgxPool(),
		gtd:                  stores.GTD(),
		workspace:            stores.Workspace(),
		decision:             stores.Decision(),
		session:              stores.Session(),
		knowledge:            stores.Knowledge(),
		learning:             stores.Learning(),
		proposal:             stores.Proposal(),
		arch:                 stores.Arch(),
		workSession:          stores.WorkSession(),
		vision:               stores.Vision(),
		playbook:             stores.Playbook(),
		procedural:           stores.Procedural(),
		atom:                 stores.Atom(),
		outcome:              stores.Outcome(),
		skill:                stores.Skill(),
		reflection:           stores.Reflection(),
		behaviorRule:         stores.BehaviorRule(),
		contextAssembler:     contextAssembler,
		atomizer:             atomizer,
		atomizeSem:           make(chan struct{}, 5),
		autologSem:           make(chan struct{}, 50),
		pgGTD:                stores.PgGTD(),
		pgProposal:           stores.PgProposal(),
		pgLearning:           stores.PgLearning(),
		pgDecision:           stores.PgDecision(),
		pgKnowledge:          stores.PgKnowledge(), // [F1223-28]
		sqliteGTD:            stores.SqliteGTD(),
		sqliteProposal:       stores.SqliteProposal(),
		sqliteLearning:       stores.SqliteLearning(),
		sqliteDecision:       stores.SqliteDecision(),
		sqliteKnowledge:      stores.SqliteKnowledge(), // [F1223-28]
		notion:               notion.NewClient(),
		watchdog:             watchdog.New(200),
		discipline:           stores.Discipline(),
		disciplineEventStore: stores.DisciplineEventStore(),
		sessionID:            newSessionID(),
		workspaceID:          wsID,
		nowFn:                time.Now,
	}, nil
}

// now returns the current time using the server's nowFn (overridable in tests).
func (s *Server) now() time.Time {
	if s.nowFn == nil {
		return time.Now()
	}
	return s.nowFn()
}

// newSessionID returns a per-process identifier used as the fallback actor
// identity (s.sessionID, see its field doc) when a caller has no tracked
// per-client MCP session. The server DOES have a real per-client session
// concept (server.ClientSessionFromContext, surfaced via currentSessionID /
// auditSessionID in tools_gtd.go) — this ID only covers the untracked-caller
// gap. Derived from PID + start time (millis); format keeps it shorter than
// a UUID and human-readable in logs.
func newSessionID() string {
	return fmt.Sprintf("mcp-%d-%d", os.Getpid(), time.Now().UnixMilli())
}

// WithSnapshot wires a snapshot store and generator into the server so that
// the generate_project_status MCP tool is available. Passing nil store or gen
// is valid and disables the feature (e.g. when CLAUDE_API_KEY is not set).
func (s *Server) WithSnapshot(store snapshot.StoreIface, gen snapshot.GeneratorIface) *Server {
	s.snapshotStore = store
	s.snapshotGen = gen
	return s
}

// workspaceUUID returns the workspace UUID pointer for use in snapshot writes.
func (s *Server) workspaceUUID() *uuid.UUID {
	return s.workspaceID
}

// backendKind reports which storage backend this Server is running against,
// for the wayneblacktea://system/build-info resource (resources.go). Mirrors
// the nil-check the pg*/sqlite* store field pairs already use elsewhere in
// this struct (e.g. acceptProposal's pgGTD/sqliteGTD branch) rather than
// adding a new accessor to storage.ServerStores — s.pool is already the
// signal New() derives every other pg-vs-sqlite decision from.
func (s *Server) backendKind() string {
	if s.pool != nil {
		return string(storage.BackendPostgres)
	}
	return string(storage.BackendSQLite)
}

// WithClassifier wires an ActivityClassifier into the server so that
// significant MCP tool calls are automatically classified for follow-up
// tasks (decisions come only from the drafter). Passing nil is valid and disables
// auto-classification (e.g. when CLAUDE_API_KEY is not set).
func (s *Server) WithClassifier(clf *ai.ActivityClassifier) *Server {
	s.classifier = clf
	return s
}

// WithDecisionDrafter wires the LLM-backed decision drafter used by the
// decisionProposerMiddleware. nil drafter (or a drafter with a nil chain)
// disables the proposer — the middleware itself remains registered but
// returns early without calling the LLM.
func (s *Server) WithDecisionDrafter(d *ai.DecisionDrafter) *Server {
	s.drafter = d
	return s
}

// WithCompletionCandidates wires the completion candidate store into the server so
// that the detect_completion_candidates and reconcile_dashboard MCP tools are
// available. Passing nil disables the feature (store not configured or operator opted out).
func (s *Server) WithCompletionCandidates(store completionCandidateStore) *Server {
	s.completionCandidates = store
	return s
}

// WithMergedPRsStore wires the merged_prs_observed store into the server.
// Used by the reconcile_merged_prs MCP tool to (a) persist every observed PR
// for audit + replay and (b) enable the Phase 2 fuzzy matcher. nil disables
// both behaviours; the exact-match path remains available.
func (s *Server) WithMergedPRsStore(store mergedprs.Store) *Server {
	s.mergedPRsStore = store
	return s
}

// mcpInstructions is the protocol text injected into every `initialize`
// response (server.WithInstructions below). It is on the critical context
// path: every connecting client pays for it before doing any work, so it is
// budgeted to <= mcpInstructionsMaxRunes and carries only rules that change
// behaviour. The exhaustive routing table, full trigger vocabularies and
// per-tool guidance live in mcpProtocolAppendix (tools_onboarding.go) and are
// served on demand by initial_instructions, which returns that appendix only
// (this string is already injected at initialize). Every tool named here MUST
// be in coreToolNames and vice versa (toolgroups.go, semantic-closure
// invariant). [F1208-80][F1208-81]
const mcpInstructions = `WAYNEBLACKTEA PERSONAL OS — CORE PROTOCOL

tools/list = core set only; in Claude Code, a hidden tool needs expand_tools and its
schema (ToolSearch) before calling; retry next turn if the tool is not found. Call initial_instructions only when a tool
description says "See initial_instructions (Per-tool detail) for X".

## Session start
get_today_context (pulled_forward = real candidate work, not FYI) -> resolve_handoff if one is pending ->
get_project_arch; if last_commit_sha != HEAD, re-read changed files and
upsert_project_arch (summary_truncated -> re-fetch with include_full_summary first).

## Mandatory
- Architecture / past decisions -> list_decisions(repo_name) BEFORE answering;
  verify in code.
- Dispatch an agent OR start Lead-direct work -> MUST update_task(task_id,
  status="in_progress") for EVERY task worked, unprompted.
- Build passes / PR merged / commit pushed -> MUST complete_task(task_id,
  artifact="<PR URL or SHA>").
- NEVER ask "should I update the GTD?" — just call it.
- complete_task: pass result when you know the real outcome; omitted
  seeds a draft outcome (result="unknown"), upgrade via record_outcome
  (expand_tools group "outcome" for more).
- Read 3+ internal/ files of a repo -> MUST upsert_project_arch (slug=repo,
  summary, file_map=path->purpose).

## Routing
- Multi-phase plan confirmed ("好"/"go"/"開始" or any equivalent affirmative) ->
  confirm_plan (phases+decisions atomic; use instead of add_task +
  log_decision).
- One decision confirmed -> log_decision BEFORE implementation. Scope:
  architecture, API, deploy config, 3rd-party choice, scope pivot, course
  correction, rule-source (CLAUDE.md / mcpInstructions / .mcp.json).
- New follow-up -> add_task immediately (list_tasks first if it may exist).
- "未來想做"/"之後再說" or equivalent later-intent -> add_vision_item.
- "收工"/"下班" or equivalent sign-off -> set_session_handoff.
- Saved-knowledge question -> search_knowledge first.`

// MCPServer returns a configured MCP server with all tools registered.
//
// The watchdog middleware records every tool invocation in process memory so
// the system_health tool can surface "stuck" patterns (Claude updated a task
// to in_progress but never called complete_task, etc.).
// Progressive tool disclosure (tools_expand.go) is installed here as a
// tools/list filter. mcp-go applies filters only in handleListTools; tool
// CALLS bypass them entirely, so a filtered-out tool stays invocable by name —
// that asymmetry is the feature's safety net, and TestAllTools_CallableWhenHidden
// pins it. Both transports (HTTP at cmd/server/main.go and stdio via
// internal/mcprunner) go through this one constructor, so both get it —
// including buildinfo.EffectiveVersion() below (GTD 61838147, extended U6):
// neither transport threads a version value in separately, so there is
// exactly one place that can drift from the other. EffectiveVersion falls
// back to a synthetic build ID (buildinfo.BuildID) when Version is at its
// "dev" sentinel — every local build, and a Railway production deploy whose
// WBT_VERSION service variable was never set (docs/ops.md sets it at every
// PR merge). See buildinfo's package doc for the ldflags that populate it.
func (s *Server) MCPServer() *server.MCPServer {
	opts := []server.ServerOption{
		server.WithInstructions(mcpInstructions),
		// Title/Description are the human-readable display fields the MCP
		// spec (2025-11-25 Implementation) defines for "logging, display, and
		// debugging" — static, unlike Version below, since they describe what
		// the server IS rather than which build is running.
		server.WithTitle("wayneblacktea Personal OS"),
		server.WithDescription(
			"Personal OS / GTD MCP server — single-tenant workspace exposing GTD tasks/projects/goals, " +
				"session handoffs, decisions, and knowledge over MCP tools and resources.",
		),
		server.WithToolHandlerMiddleware(s.watchdog.Middleware()),
		server.WithToolHandlerMiddleware(s.autoLogMiddleware()),
		server.WithToolHandlerMiddleware(s.disciplineMiddleware()),
		// Auto-decision proposer: default ON, opt-out via
		// WBT_DISABLE_AUTO_DECISIONS=1. Drafts a pending_proposals row
		// after every mutating tool when no log_decision/confirm_plan
		// happened in the last 15 min. See middleware_decision_proposer.go.
		server.WithToolHandlerMiddleware(s.decisionProposerMiddleware()),
		// unknownArgsMiddleware [F0929-01]: innermost middleware, appended
		// last so it sits directly next to the tool's own handler (mcp-go
		// wraps middlewares in reverse-registration order — see its doc
		// comment in middleware_unknown_args.go). Every middleware registered
		// above still runs and still sees a rejection on the way back out —
		// disciplineMiddleware records it as a (mutating, not-ok) event, the
		// same as it would a real handler failure, which is part of why this
		// sits innermost rather than outermost. autoLogMiddleware and
		// decisionProposerMiddleware, also registered above, gate their own
		// post-next() work on res.IsError being false, so neither of those
		// two misrecords a rejected call as a successful one.
		server.WithToolHandlerMiddleware(s.unknownArgsMiddleware()),
		// [F1127-01] registered last = innermost, so unknown-argument is reported first.
		server.WithToolHandlerMiddleware(s.schemaValidationMiddleware()),
		// Declare resource and prompt capabilities (subscribe=false,
		// listChanged=false — static read-only resources/prompts only).
		server.WithResourceCapabilities(false, false),
		server.WithPromptCapabilities(false),
	}
	// Kill switch: WBT_DISABLE_PROGRESSIVE_DISCLOSURE=1 skips the filter
	// entirely, so tools/list returns every tool exactly as it did before the
	// feature. expand_tools stays registered either way.
	if progressiveDisclosureEnabled() {
		opts = append(opts, server.WithToolFilter(s.filterToolsForSession))
	}
	ms := server.NewMCPServer("wayneblacktea", buildinfo.EffectiveVersion(), opts...)
	// Store ms so unknownArgsMiddleware (registered above, evaluated lazily
	// per call) can look up live tool schemas via ms.GetTool. This only has
	// to happen before this function returns, not before the registrations
	// below: MCPServer() is synchronous, and no tool call can reach the
	// middleware until the ms it returns is handed to a transport by the
	// caller.
	s.mcpServer.Store(ms)
	s.registerOnboardingTools(ms)
	s.registerExpandTools(ms)
	s.registerContextTools(ms)
	s.registerGTDTools(ms)
	s.registerDecisionTools(ms)
	s.registerSessionTools(ms)
	s.registerKnowledgeTools(ms)
	s.registerKnowledgeNavTools(ms)
	s.registerLearningTools(ms)
	s.registerPlanTools(ms)
	s.registerProposalTools(ms)
	s.registerHealthTools(ms)
	s.registerArchTools(ms)
	s.registerStatusTools(ms)
	s.registerWorkSessionTools(ms)
	s.registerVisionTools(ms)
	s.registerPlaybookTools(ms)
	s.registerProceduralTools(ms)
	s.registerReflectionTools(ms)
	s.registerAtomTools(ms)
	s.registerOutcomeTools(ms)
	s.registerSkillTools(ms)
	s.registerBehaviorRuleTools(ms)
	s.registerContextPackTools(ms)
	s.registerDashboardTools(ms)
	s.registerReconcileTools(ms)
	s.registerCloseoutTools(ms)
	s.registerWatchdogTools(ms)
	s.registerResources(ms)
	s.registerPrompts(ms)
	// [F0930-02] Single post-registration pass: set readOnlyHint=true /
	// destructiveHint=false for every tool in discipline.ReadOnlyTools. See
	// applyReadOnlyAnnotations' doc comment (tools_readonly_annotations.go)
	// for why this runs once here instead of at each of the 99
	// mcp.NewTool() call sites above.
	applyReadOnlyAnnotations(ms)
	return ms
}

// stringArg extracts a string argument from MCP tool arguments.
func stringArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

// numberArg extracts a float64 argument and returns it as int32, silently
// truncating any fractional part (F9, U12: e.g. priority=2.5 becomes 2
// with no error). Kept as-is for its existing
// call sites — changing its signature to reject fractional input would
// require updating every caller in the same commit, which spans files this
// PR's lane split does not own (tools_atom.go, tools_behaviorrule.go,
// tools_contextpack.go, tools_decision.go, tools_health.go,
// tools_knowledge.go, tools_learning.go, tools_outcome.go,
// tools_procedural.go, tools_proposal.go, tools_reflection.go,
// tools_skill.go, tools_vision.go, tools_watchdog.go, tools_worksession.go —
// see this dispatch's final report for the tracked list). New call sites
// should use requireIntArg below instead, which shares isWholeNumber's guard
// with decodeIntField (toolspec.go) and rejects rather than truncates.
func numberArg(args map[string]any, key string) int32 {
	v, _ := args[key].(float64)
	return int32(v)
}

// isWholeNumber reports whether v has no fractional part — the one shared
// guard behind both decodeIntField (toolspec.go, seam-validated tools) and
// requireIntArg (below, new non-seam call sites). F9's root cause was this
// check not existing in EITHER path (int64(nv) and int32(v) both truncated
// silently); this is deliberately the single place that check now lives.
func isWholeNumber(v float64) bool {
	return v == math.Trunc(v)
}

// requireIntArg extracts a required integer argument, returning a
// ready-to-send MCP error result when the key is missing, non-numeric, or
// carries a fractional part (see numberArg's doc comment for why numberArg
// itself keeps its old truncating behaviour instead of being changed
// in-place). Prefer this over numberArg for any new or migrated call site.
func requireIntArg(args map[string]any, key string) (int32, *mcp.CallToolResult) {
	raw, present := args[key]
	if !present {
		return 0, mcp.NewToolResultError(key + " is required")
	}
	v, ok := raw.(float64)
	if !ok {
		return 0, mcp.NewToolResultError(key + " must be a number")
	}
	if !isWholeNumber(v) {
		return 0, mcp.NewToolResultError(fmt.Sprintf("%s must be a whole number, got %v", key, v))
	}
	return int32(v), nil
}

// boolArg extracts a boolean argument from MCP tool arguments. Missing or
// non-bool keys return false (so callers can rely on the default-deny default).
func boolArg(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

// floatArg extracts a float64 argument from MCP tool arguments.
func floatArg(args map[string]any, key string) float64 {
	v, _ := args[key].(float64)
	return v
}

// requireUUIDArg extracts args[key], validates it is present and a
// well-formed UUID, and returns a ready-to-send MCP error result on failure.
// The empty-value message is always "<key> is required"; invalidMsg is used
// verbatim when the value is non-empty but fails uuid.Parse. Callers that
// need the underlying parse error embedded in the message (a handful of
// handlers do) keep their own inline uuid.Parse instead of this helper.
//
// Usage:
//
//	id, errResult := requireUUIDArg(args, "task_id", errMsgInvalidTaskIDUUID)
//	if errResult != nil {
//	    return errResult, nil
//	}
func requireUUIDArg(args map[string]any, key, invalidMsg string) (uuid.UUID, *mcp.CallToolResult) {
	raw := stringArg(args, key)
	if raw == "" {
		return uuid.UUID{}, mcp.NewToolResultError(key + " is required")
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.UUID{}, mcp.NewToolResultError(invalidMsg)
	}
	return id, nil
}

// jsonText marshals v to compact JSON and returns a tool result text.
//
// Compact, no exceptions: the consumer of every MCP tool response is an LLM,
// not a human eyeballing a terminal, so two-space indentation is pure prompt
// overhead paid on every call. This used to be jsonText's own trade-off
// (pretty-print, "worth the bytes for tools a human reads on demand") with a
// separate compactJSONText carved out for the one payload that could not
// afford it (get_today_context). That split is gone: every byte any tool
// response costs is either session-start-adjacent or repeated often enough
// that the whitespace was never worth it. Compact JSON parses identically to
// indented JSON for every real client (all of them use json.Unmarshal or
// equivalent), so nothing is lost but formatting.
func jsonText(v any) (*mcp.CallToolResult, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return mcp.NewToolResultError("marshaling response"), nil
	}
	return mcp.NewToolResultText(string(out)), nil
}
