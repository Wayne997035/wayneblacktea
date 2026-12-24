package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // embed IANA timezone DB so Asia/Taipei works on any base image

	"github.com/joho/godotenv"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/completioncandidate"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decay"
	"github.com/Wayne997035/wayneblacktea/v2/internal/discord"
	"github.com/Wayne997035/wayneblacktea/v2/internal/discordbot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	mcpsrv "github.com/Wayne997035/wayneblacktea/v2/internal/mcp"
	"github.com/Wayne997035/wayneblacktea/v2/internal/mergedprs"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/notion"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/timeline"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	echolog "github.com/labstack/echo/v4/middleware"
	mcphttp "github.com/mark3labs/mcp-go/server"
	"golang.org/x/time/rate"
)

//go:embed web/dist
var staticFiles embed.FS

func main() {
	envFile := flag.String("env", ".env", "env file to load")
	flag.Parse()
	// Non-fatal: Railway injects env vars directly; .env is for local dev only.
	if err := godotenv.Load(*envFile); err != nil && !os.IsNotExist(err) {
		log.Fatalf("loading %s: %v", *envFile, err)
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run is the composition root: it resolves config/env, builds the store
// bundle, wires each subsystem (AI collaborators, HTTP handlers, the
// scheduler) exactly once, then starts serving. Each subsystem's wiring
// detail lives in its own wire*/build* function below — run() itself should
// read as the seam between subsystems, not the wiring of any one of them.
func run() error {
	backend, err := storage.ResolveFromEnv()
	if err != nil {
		return fmt.Errorf("resolving storage backend: %w", err)
	}
	log.Printf("storage backend: %s", backend)
	apiKey := os.Getenv("API_KEY")
	if err := validateAPIKey(apiKey); err != nil {
		return err
	}
	if env := os.Getenv("RAILWAY_ENVIRONMENT"); env != "" && os.Getenv("APP_ENV") == "" {
		// Secure-by-default: Railway's RAILWAY_ENVIRONMENT is authoritative on
		// Railway-hosted deploys. Inheriting APP_ENV avoids cookie Secure flag
		// being off in production when operator forgets to set APP_ENV
		// explicitly. Set APP_ENV manually to override (e.g. staging-on-Railway).
		if err := os.Setenv("APP_ENV", env); err != nil {
			log.Printf("WARNING: failed to inherit APP_ENV from RAILWAY_ENVIRONMENT=%q: %v", env, err)
		} else {
			log.Printf("INFO: APP_ENV inherited from RAILWAY_ENVIRONMENT=%q (set APP_ENV explicitly to override)", env)
		}
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8420"
	}
	allowedOrigins, err := resolveAllowedOrigins(port)
	if err != nil {
		return err
	}

	// Auto-migrate is the server's responsibility, not the MCP stdio client's.
	// MCP stdio (`wbt mcp`) intentionally skips migration: short-lived stdio
	// processes that die mid-`pg_advisory_lock` leak the migration lock and
	// stall every subsequent boot. Migration runs here so the long-lived
	// server owns lock acquisition + release. Set WBT_AUTO_MIGRATE=false to
	// disable (e.g. CI). SQLite skips migrations (schema.sql handles it).
	//
	// 2-minute ceiling on lock acquisition: if Aiven is unreachable or another
	// process holds the migration lock, fail-closed at startup instead of
	// hanging indefinitely. golang-migrate's pgx/v5 driver honours context
	// cancellation on the advisory_lock query.
	if backend == storage.BackendPostgres {
		migrateCtx, migrateCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := storage.RunMigrations(migrateCtx, os.Getenv("DATABASE_URL"))
		migrateCancel()
		if err != nil {
			return fmt.Errorf("auto-migrate: %w", err)
		}
	}

	// --- Stores ---------------------------------------------------------
	stores, err := buildStores(backend)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := stores.Close(); cerr != nil {
			log.Printf("closing stores: %v", cerr)
		}
	}()

	// Build snapshot deps early so both the context handler and scheduler
	// can share the same store. mcpsrv.Resolve* is the single source of
	// truth for backend-selection logic — also used by run() below to wire
	// the same instances into the MCP server via WireOptionalCapabilities.
	snapStore, snapGen := mcpsrv.ResolveSnapshotStore(stores)

	// Derived stores (completion candidates / merged PRs / activity) are
	// cheap to construct — each call returns an independent value backed by
	// the same shared connection pool — but building once here and passing
	// the value into every wiring function that needs it keeps that
	// convention visible at a single call site instead of re-derived at each
	// use.
	candidateStore := mcpsrv.ResolveCandidateStore(stores)
	mergedPRsStore := mcpsrv.ResolveMergedPRsStore(stores)
	activityStore := buildActivityStore(stores)

	// --- AI collaborators -------------------------------------------------
	aiw := wireAI(stores)
	// [GTD ab472814] One shared reporter instead of a copy per entry point.
	// The two copies this replaced both printed bare provider names, and
	// neither said anything about a chain of length 1 — which is how
	// production ran a no-fallback chain pointed at a decommissioned model
	// for three days without a single line of warning.
	aiw.chain.LogStartup()
	// [F1209-27] Build the conversation Runner; nil when no provider key is
	// set. [F1209-37] The presence routes below hand it to /presence.
	runtimeCands := llm.BuildGenerateClientsFromEnv()
	// The one query behind GET /api/today and the get_progress capability.
	progress := today.New(stores.GTD(), stores.Proposal())
	runner := wireRuntime(stores, runtimeCands, progress)
	slog.Info("runtime: conversation runner",
		"ready", runner != nil, "candidates", describeRuntimeCandidates(runtimeCands))

	// --- HTTP handlers ------------------------------------------------
	handlers := wireHandlers(stores, aiw, apiKey, snapStore, candidateStore, mergedPRsStore, activityStore)
	defer handlers.postToolUse.Stop()
	// Set once, before e.Start: the Discord health handler exists only now.
	progress.SetSetupSource(todaySetup(len(runtimeCands), aiw.chain.Health, handlers.discordHealth.Load))

	e := echo.New()
	e.HideBanner = true
	ipExtractor, err := resolveIPExtractor(os.Getenv("TRUSTED_PROXY_CIDR"))
	if err != nil {
		return err
	}
	e.IPExtractor = ipExtractor
	e.Use(echolog.RequestLoggerWithConfig(echolog.RequestLoggerConfig{
		LogMethod: true, LogURI: true, LogStatus: true,
		LogLatency: true, LogHost: true, LogError: true,
		LogValuesFunc: func(c echo.Context, v echolog.RequestLoggerValues) error {
			if v.URI == "/health" {
				return nil
			}
			fmt.Fprintf(os.Stdout, "INFO REQUEST method=%s uri=%s status=%d latency=%s host=%s\n",
				v.Method, v.URI, v.Status, v.Latency, v.Host)
			return nil
		},
	}))
	e.Use(echolog.Recover())
	e.Use(echolog.BodyLimit("1M"))
	e.Use(apimw.CORSMiddleware(allowedOrigins))
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Response().Header().Set("Content-Security-Policy",
				"default-src 'self'; "+
					"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
					"font-src 'self' https://fonts.gstatic.com; "+
					"script-src 'self'; "+
					"connect-src 'self'; "+
					"img-src 'self' data:; "+
					"frame-ancestors 'none'")
			c.Response().Header().Set("X-Frame-Options", "DENY")
			c.Response().Header().Set("X-Content-Type-Options", "nosniff")
			c.Response().Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			if os.Getenv("APP_ENV") == "production" {
				c.Response().Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			return next(c)
		}
	})

	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})
	api := e.Group("/api", apimw.APIKeyMiddleware(apiKey, stores.WebSession(), allowedOrigins, nil))
	// [F1209-37] Web text chat: POST /api/presence/sessions + the WebSocket
	// control channel, behind the api group's auth. A nil runner makes each
	// message answer runtime_unavailable instead of failing to start.
	registerPresence(api, newRunnerStarter(runner), allowedOrigins, apiKey, stores.WebSession(), presenceTiming{})
	// Unauthenticated, minimal LLM status for an external uptime monitor.
	// MUST be registered on the root `e`, never on `api` (GTD decision 39604c84).
	registerLLMStatusRoute(e, handlers.llmHealth)
	mutationRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30))
	registerSessionRoutes(e, api, handlers.authSession, mutationRL)

	api.GET("/context/today", handlers.ctx.GetTodayContext)
	registerTodayRoutes(e, api, handler.NewTodayHandler(progress))

	api.GET("/goals", handlers.gtd.ListGoals)
	api.POST("/goals", handlers.gtd.CreateGoal, mutationRL)
	api.PATCH("/goals/:id", handlers.gtd.UpdateGoal, mutationRL)

	api.GET("/projects", handlers.gtd.ListProjects)
	api.POST("/projects", handlers.gtd.CreateProject, mutationRL)
	api.GET("/projects/:id", handlers.gtd.GetProject)
	api.PATCH("/projects/:id", handlers.gtd.UpdateProject, mutationRL)
	api.GET("/projects/:id/tasks", handlers.gtd.ListProjectTasks)

	api.GET("/tasks", handlers.gtd.ListTasks)
	api.POST("/tasks", handlers.gtd.CreateTask, mutationRL)
	api.PATCH("/tasks/:id", handlers.gtd.UpdateTask, mutationRL)
	api.PATCH("/tasks/:id/complete", handlers.gtd.CompleteTask, mutationRL)

	// reconcile handler wiring (sprint feature/gtd-enforce-server-side GTD-fix 9/12)
	// Closes the "PR merged but task still pending" gap: Claude posts a list of
	// recently-merged PRs and the server auto-applies the matching tasks.
	// Rate limit shared with other mutation endpoints (30 req/min) — reconcile
	// is bursty (post-merge sweep) but capped by 200-entry payload limit anyway.
	api.POST("/tasks/reconcile-merged-prs", handlers.reconcile.Reconcile, mutationRL)

	api.GET("/decisions", handlers.decision.ListDecisions)
	api.POST("/decisions", handlers.decision.LogDecision, mutationRL)

	api.GET("/workspace/repos", handlers.workspace.ListRepos)
	api.POST("/workspace/repos", handlers.workspace.UpsertRepo, mutationRL)
	api.GET("/workspace/repos/:id/overview", handlers.workspaceOv.GetRepoOverview)
	// GET /workspace/settings is intentionally un-rate-limited: reads are cheap
	// and rate-limiting only mutations (mutationRL) is the convention for all
	// other GET endpoints in this file.
	api.GET("/workspace/settings", handlers.workspace.GetSettings)
	api.PATCH("/workspace/settings", handlers.workspace.PatchSettings, mutationRL)

	// handoffRL caps POST /auto-handoff at 5 req/min — each request may
	// spawn a Gemini embedding call; keep well below Gemini free-tier quota.
	handoffRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(5))

	api.GET("/vision", handlers.vision.ListVision)
	api.POST("/vision", handlers.vision.AddVision, mutationRL)
	api.PATCH("/vision/:id", handlers.vision.UpdateVision, mutationRL)

	// /knowledge/search has a side-effect (bumps recall_count + last_recalled_at
	// on every hit) so a high-rate caller can permanently subvert the Ebbinghaus
	// decay prune by inflating recall_count past the threshold. Cap at 20 RPS
	// per IP — same tier as /search (security audit M-1).
	knowledgeRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(20))
	api.GET("/knowledge", handlers.knowledge.ListKnowledge)
	api.POST("/knowledge", handlers.knowledge.AddKnowledge, knowledgeRL)
	api.PATCH("/knowledge/:id", handlers.knowledge.UpdateLearningValue, knowledgeRL)
	api.GET("/knowledge/search", handlers.knowledge.SearchKnowledge, knowledgeRL)

	proposalRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(10))
	// GET /api/proposals supports ?status=pending|accepted|rejected|all (UX-5).
	api.GET("/proposals", handlers.proposal.ListProposals, proposalRL)
	// Legacy endpoint kept for backward compat; clients can migrate to /proposals?status=pending.
	api.GET("/proposals/pending", handlers.proposal.ListPendingProposals, proposalRL)
	// confirm-batch registered before /:id/confirm so Echo's router matches the
	// literal segment before the :id wildcard.
	api.POST("/proposals/confirm-batch", handlers.proposal.ConfirmBatch, proposalRL)
	api.POST("/proposals/:id/confirm", handlers.proposal.ConfirmProposal, proposalRL)

	api.GET("/search", handlers.search.Search, echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(20)))

	dashboardRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30))
	api.GET("/dashboard/stats", handlers.dashboard.GetStats, dashboardRL)
	api.GET("/dashboard/recent-decisions", handlers.dashboard.GetRecentDecisions, dashboardRL)
	api.GET("/dashboard/next-task", handlers.dashboard.GetNextTask, dashboardRL)
	api.GET("/dashboard/upcoming-tasks", handlers.dashboard.GetUpcomingTasks, dashboardRL)
	api.GET("/dashboard/upcoming", handlers.dashboard.GetUpcoming, dashboardRL)
	api.GET("/dashboard/automation-health", handlers.dashboard.GetAutomationHealth, dashboardRL)
	api.GET("/dashboard/automation-feed", handlers.dashboard.GetAutomationFeed, dashboardRL)
	// ai-cost ledger (1.5-C): per-model token + cost aggregation, last 30d.
	api.GET("/dashboard/ai-cost", handlers.dashboard.GetAICost, dashboardRL)
	// [GTD ab472814] LLM chain liveness. Behind the API-key group on purpose:
	// it names providers and models, and the unauthenticated /health stays a
	// pure liveness probe so Railway's healthcheck never restarts the
	// container over a degraded LLM provider it cannot fix by restarting.
	api.GET("/health/llm", handlers.llmHealth.GetLLMHealth, dashboardRL)
	// [F185-06] Discord bot startup health — same "behind the API-key group,
	// never on bare /health" reasoning as /health/llm above: this names
	// bot startup detail, and /health must stay a pure liveness probe so
	// Railway's healthcheck never restarts the container over a Discord
	// outage the process cannot fix by restarting (see D2 in the
	// discord-nonfatal dispatch).
	api.GET("/health/discord", handlers.discordHealth.GetDiscordHealth, dashboardRL)

	timelineRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(10))
	api.GET("/timeline", handlers.timeline.GetTimeline, timelineRL)

	api.GET("/learning/reviews", handlers.learning.GetDueReviews)
	api.POST("/learning/reviews/:id/submit", handlers.learning.SubmitReview, mutationRL)
	api.POST("/learning/concepts", handlers.learning.CreateConcept, mutationRL)
	api.GET("/learning/suggestions", handlers.learning.GetSuggestions)
	api.POST("/learning/from-knowledge", handlers.learning.CreateConceptFromKnowledge, mutationRL)
	// UX-6: learning history and stats.
	api.GET("/learning/history", handlers.learning.GetHistory)
	api.GET("/learning/stats", handlers.learning.GetStats)

	activityRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(30))
	// postToolUseRL is deliberately more permissive (120 req/min) because
	// wbt-hook fires on every Claude Code tool call, including fast loops.
	postToolUseRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(120))
	api.POST("/activity", handlers.autolog.LogActivity, activityRL)
	api.POST("/activity/posttooluse", handlers.postToolUse.PostToolUse, postToolUseRL)
	api.POST("/auto-handoff", handlers.autolog.AutoHandoff, handoffRL)

	// HTTP MCP transport: mount the MCP server at /mcp so Claude Code can connect via:
	//   claude mcp add --transport http wayneblacktea http://localhost:8420/mcp
	// The same stores used by HTTP handlers are reused — no separate DB connections needed.
	mcpServer, err := mcpsrv.New(stores)
	if err != nil {
		return fmt.Errorf("initializing MCP server: %w", err)
	}
	// Single shared assembly function for both MCP transports — see
	// internal/mcp/capabilities.go. stdio (internal/mcprunner.Run) calls the
	// same function so the two transports cannot silently drift apart again.
	capReport := mcpServer.WireOptionalCapabilities(mcpsrv.CapabilityInputs{
		Chain:          aiw.chain,
		SnapshotStore:  snapStore,
		SnapshotGen:    snapGen,
		CandidateStore: candidateStore,
		MergedPRsStore: mergedPRsStore,
	})
	log.Printf("mcp: http transport capabilities = %+v", capReport)
	handlers.knowledge.WithAtomizer(mcpServer.LaunchAtomize)
	httpMCPHandler := mcphttp.NewStreamableHTTPServer(mcpServer.MCPServer())
	// mcpRL runs BEFORE the API key check (order matters: Echo middleware
	// passed to a route runs in the order listed) — U19's threat surface is
	// an unauthenticated flood, so the rate limit must bound cost for
	// wrong-key requests too, not only ones that already cleared auth. Every
	// other rate limiter in this file sits after its group's auth middleware
	// (api := e.Group("/api", apimw.APIKeyMiddleware(...)) runs first,
	// mutationRL/etc. second) because none of their dispatch threat models
	// call out an unauthenticated-flood scenario the way U19's does.
	e.Any("/mcp", echo.WrapHandler(httpMCPHandler), newMCPRateLimiter(),
		apimw.APIKeyMiddleware(apiKey, stores.WebSession(), allowedOrigins, nil))

	distFS, err := fs.Sub(staticFiles, "web/dist")
	if err != nil {
		return fmt.Errorf("embedding static files: %w", err)
	}
	e.GET("/*", echo.WrapHandler(buildSPAHandler(distFS)))

	// --- Scheduler ------------------------------------------------------
	discordClient := discord.NewClient()
	// [F1203-52] Discord push for LLM health events, wired once the client
	// exists. A nil client (no DISCORD_WEBHOOK_URL) leaves the chain without a
	// notifier rather than with one that panics on a nil receiver.
	aiw.chain.SetNotifier(wireLLMNotifier(discordClient))
	// [F1203-53] Startup model-list probe, off the startup path: a slow or
	// hanging /models call must never delay e.Start or the Railway healthcheck.
	go func() {
		probeCtx, probeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer probeCancel()
		aiw.chain.ProbeGroqModels(probeCtx)
	}()
	notionClient := notion.NewClient()
	briefingStores := notion.NewBriefingStores(stores)
	pruner := buildPruner(stores)

	sched, err := wireScheduler(
		stores, aiw, discordClient, notionClient, briefingStores, snapStore, snapGen, pruner, candidateStore, mergedPRsStore,
	)
	if err != nil {
		return err
	}
	sched.Start()
	defer sched.Stop()

	stopBot, err := wireDiscordBot(port, apiKey, aiw.chain, handlers.discordHealth)
	if err != nil {
		return err
	}
	defer stopBot()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-quit
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutCancel()
		if err := e.Shutdown(shutCtx); err != nil {
			log.Printf("server shutdown error: %v", err)
		}
	}()

	if err := e.Start(":" + port); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server: %w", err)
	}
	return nil
}

// mcpRateLimit is the /mcp requests-per-second budget: every single MCP
// tool call from every transport-HTTP client goes through this one route,
// with Burst defaulting
// to the rounded-down rate (echo's NewRateLimiterMemoryStore doc comment) —
// the same convention every other rate limiter in this file already uses
// (mutationRL=30, activityRL=30, postToolUseRL=120). Set to parity with
// postToolUseRL rather than inventing a new number: that limiter's own
// comment already justifies 120 as the budget for "fires on every Claude
// Code tool call, including fast loops" — /mcp is exactly that class of
// endpoint (arguably busier, since it IS the live tool-call path, not a
// post-hoc log write), and this is a single-tenant personal deployment
// where legitimate traffic never approaches even a fraction of 120/s.
const mcpRateLimit = 120

// newMCPRateLimiter returns the rate-limiting middleware for the /mcp route.
// Extracted to its own function (mirrors resolveIPExtractor above) so its
// configuration can be exercised directly in a unit test without wiring the
// full server.
func newMCPRateLimiter() echo.MiddlewareFunc {
	return echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(mcpRateLimit))
}

func validateAPIKey(apiKey string) error {
	if apiKey == "" {
		return fmt.Errorf("API_KEY not set")
	}
	if len(apiKey) < 32 {
		return fmt.Errorf("API_KEY must be at least 32 characters")
	}
	return nil
}

func resolveIPExtractor(rawTrustedCIDRs string) (echo.IPExtractor, error) {
	rawTrustedCIDRs = strings.TrimSpace(rawTrustedCIDRs)
	if rawTrustedCIDRs == "" {
		return echo.ExtractIPDirect(), nil
	}

	parts := strings.FieldsFunc(rawTrustedCIDRs, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	options := make([]echo.TrustOption, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(part)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXY_CIDR invalid CIDR %q: %w", part, err)
		}
		options = append(options, echo.TrustIPRange(ipNet))
	}
	if len(options) == 0 {
		return echo.ExtractIPDirect(), nil
	}
	return echo.ExtractIPFromXFFHeader(options...), nil
}

// resolveAllowedOrigins determines the CORS allowed origins at startup.
//
// Rules:
//   - ALLOWED_ORIGINS="*" is always rejected (wildcard is unsafe with AllowCredentials=true).
//   - ALLOWED_ORIGINS non-empty → returned as-is.
//   - ALLOWED_ORIGINS empty + APP_ENV="production" → error (production must be explicit).
//   - ALLOWED_ORIGINS empty + any other APP_ENV → default to localhost on the given port.
func resolveAllowedOrigins(port string) (string, error) {
	raw := strings.TrimSpace(os.Getenv("ALLOWED_ORIGINS"))
	appEnv := strings.TrimSpace(os.Getenv("APP_ENV"))

	if raw == "*" {
		return "", fmt.Errorf("ALLOWED_ORIGINS must not be '*' when AllowCredentials=true; set explicit origins")
	}
	if raw != "" {
		return raw, nil
	}
	if appEnv == "production" {
		return "", fmt.Errorf("ALLOWED_ORIGINS must be set in production (APP_ENV=production); got empty value")
	}
	// local / dev default — safe because AllowCredentials only grants access to
	// origins that the browser has already confirmed are same-scheme/host.
	// Warn unconditionally so that operators catch missing ALLOWED_ORIGINS in
	// production environments that do not set APP_ENV=production.
	log.Printf("WARN: ALLOWED_ORIGINS not set — defaulting to localhost:%s; set ALLOWED_ORIGINS explicitly in production", port)
	return fmt.Sprintf("http://localhost:%s,http://127.0.0.1:%s", port, port), nil
}

func buildSPAHandler(distFS fs.FS) http.Handler {
	spaFS := http.FS(distFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := spaFS.Open(r.URL.Path)
		if err != nil {
			r.URL.Path = "/"
		} else {
			_ = f.Close()
		}
		http.FileServer(spaFS).ServeHTTP(w, r)
	})
}

// discordStarter is the subset of *discordbot.Bot that startBotAndHealth
// needs. Defined here (not depended on as *discordbot.Bot directly) so tests
// can substitute a fake whose Start() fails, panics, or blocks forever
// without opening a real WebSocket connection to Discord's gateway.
// [F185-05]
type discordStarter interface {
	Start() error
	Stop()
}

var _ discordStarter = (*discordbot.Bot)(nil) // compile-time seam check

// discordStartTimeout caps how long ONE bot.Start() attempt may run before the
// health state is degraded on its own account, independent of whether Start()
// ever returns. [F1208-109]
//
// This is a deliberately accepted trade-off, not a proven-safe bound: 45s is
// gorilla/websocket's DefaultDialer.HandshakeTimeout (go.mod-pinned
// v1.4.2), but discordgo.Session.Open() also makes a REST call to resolve
// the gateway URL and can retry across 429 responses, sleeping for
// Retry-After — which can legitimately exceed 60s during the exact
// rate-limit condition this whole task exists to survive. The trade-off is
// accepted because a false "degraded" only costs an early status flip: the
// attempt keeps running and its eventual result (success or failure) is still
// honoured, and the shutdown path is safe regardless of how long Start()
// actually takes (D5). The only unrecoverable case is a Start() that never
// returns at all; health then stays degraded with a "timed out" detail.
const discordStartTimeout = 60 * time.Second

// discordRetryPolicy bounds how startBotAndHealth retries a failed
// bot.Start(). MaxAttempts counts the first attempt too; a value < 1 is
// treated as 1 so a zero-value policy still runs Start() once. [F1208-102]
type discordRetryPolicy struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

// discordStartRetry is the production policy: 10 attempts with waits of
// 30s, 1m, 2m, 4m, 8m, then 10m x4 = 3330s (~55 min) in total. A Cloudflare
// 429 ban can outlast that window; the bot then stays degraded with a
// "start failed after N attempts" detail until the next restart. Each retry
// costs one gateway GET at >=30s spacing, so retries cannot amplify a
// rate-limit. [F1208-102]
var discordStartRetry = discordRetryPolicy{MaxAttempts: 10, BaseDelay: 30 * time.Second, MaxDelay: 10 * time.Minute}

// discordRetryDelay returns the wait after the k-th failed attempt (k starts
// at 1): min(BaseDelay*2^(k-1), MaxDelay). It never overflows into a negative
// duration however large k is. [F1208-102]
func discordRetryDelay(p discordRetryPolicy, k int) time.Duration {
	d := p.BaseDelay
	if d >= p.MaxDelay {
		return p.MaxDelay
	}
	for i := 1; i < k; i++ {
		if d <= 0 {
			return 0
		}
		if d > p.MaxDelay/2 {
			return p.MaxDelay
		}
		d *= 2
	}
	return d
}

// discordStartResult is the outcome of one bot.Start() call.
type discordStartResult struct {
	err      error
	panicVal any
	panicked bool
}

// discordStartLoop owns the lifecycle of the background Start() attempts.
// mu guards stopped / inFlight / attempt, and every health.Set happens while
// holding it so a stale timeout write can never overwrite a later success.
// bot.Stop() is NEVER called while holding mu: the real session.Close() can
// be slow and would stall stop() and the timeout watchers. [F1208-105]
type discordStartLoop struct {
	bot         discordStarter
	health      *handler.DiscordHealthHandler
	timeout     time.Duration
	retry       discordRetryPolicy
	maxAttempts int

	mu       sync.Mutex
	stopped  bool
	inFlight bool
	attempt  int

	stopCh   chan struct{}
	stopOnce sync.Once
}

// startBotAndHealth runs bot.Start() in its own goroutine so a Start()
// failure, panic, or indefinite block can never delay or prevent the
// HTTP/MCP server from booting. It returns immediately; the outcome is
// written to health asynchronously via Set(). A failed Start() is retried in
// the background per retry (capped exponential backoff); a transient Discord
// or Cloudflare fault therefore no longer leaves the bot down until the next
// restart. [F185-05] [F1208-109]
//
// The returned stop func is safe to call from a shutdown defer at any time
// and returns promptly. It keys off whether a Start() attempt is actually
// in flight, NEVER off health's status — after the timeout elapses health can
// already read "degraded" while bot.Start() is still blocked inside discordgo
// holding its session lock (Session.Open() holds s.Lock() across an
// un-deadlined ReadMessage()). Calling bot.Stop() in that window would block
// on the same lock inside CloseWithCode and deadlock server shutdown. When
// stop() skips Stop() for that reason, the retry loop closes the session
// itself if the in-flight attempt later succeeds, and starts no further
// attempt.
func startBotAndHealth(bot discordStarter, health *handler.DiscordHealthHandler, timeout time.Duration, retry discordRetryPolicy) func() {
	health.Set(handler.DiscordHealthState{Status: handler.DiscordStatusStarting})

	maxAttempts := retry.MaxAttempts
	if maxAttempts < 1 { // [F1208-101] zero-value policy must not leave health at "starting" forever
		maxAttempts = 1
	}
	l := &discordStartLoop{
		bot:         bot,
		health:      health,
		timeout:     timeout,
		retry:       retry,
		maxAttempts: maxAttempts,
		stopCh:      make(chan struct{}),
	}
	go l.run()
	return l.stop
}

// run executes attempts until one succeeds, the budget is spent, a panic
// occurs, or stop() is called.
func (l *discordStartLoop) run() {
	for n := 1; ; n++ {
		l.mu.Lock()
		if l.stopped {
			l.mu.Unlock()
			return
		}
		l.inFlight = true
		l.attempt = n
		l.mu.Unlock()

		if !l.runAttempt(n) {
			return
		}
	}
}

// runAttempt performs attempt n and reports whether another attempt should
// follow.
func (l *discordStartLoop) runAttempt(n int) bool {
	res := l.callStart(n)
	switch {
	case res.panicked:
		// [F1208-108] A panic is terminal: it signals a code bug, not a
		// transient external fault, so retrying would only repeat it.
		l.mu.Lock()
		l.inFlight = false
		l.health.Set(handler.DiscordHealthState{
			Status: handler.DiscordStatusDegraded,
			Detail: fmt.Sprintf("start panicked: %v", res.panicVal),
		})
		l.mu.Unlock()
		// A panic inside Start() can only originate after session.Open() has
		// already returned (Open() itself returns errors, it does not panic),
		// so the session lock is free here — safe to close proactively
		// rather than leaving a live half-registered connection to Discord's
		// gateway sitting open.
		l.bot.Stop()
		return false
	case res.err == nil:
		return l.onSuccess()
	default:
		return l.onFailure(n, res.err)
	}
}

// callStart invokes bot.Start() once under its own recover and timeout
// watcher.
func (l *discordStartLoop) callStart(n int) (res discordStartResult) {
	attemptDone := make(chan struct{})
	go l.watch(n, attemptDone)
	defer close(attemptDone)
	defer func() {
		if r := recover(); r != nil {
			// Known-risk #3 (dispatch): recover() swallows the stack
			// trace unless captured explicitly.
			slog.Error("discord bot: Start panicked, degrading (server continues)",
				"recover", r, "stack", string(debug.Stack()))
			res = discordStartResult{panicked: true, panicVal: r}
		}
	}()
	res.err = l.bot.Start()
	return res
}

// watch flips health to degraded when attempt n has been in flight longer
// than the timeout. It never touches the bot — see startBotAndHealth. The
// attempt itself is left running and its result is honoured when it comes
// back; a Start() that never returns leaks this goroutine and the attempt for
// the process lifetime (accepted risk, at most one set per process).
// [F1208-107]
func (l *discordStartLoop) watch(n int, attemptDone <-chan struct{}) {
	t := time.NewTimer(l.timeout)
	defer t.Stop()
	select {
	case <-attemptDone:
		return
	case <-t.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight && l.attempt == n {
		l.health.Set(handler.DiscordHealthState{
			Status: handler.DiscordStatusDegraded,
			Detail: fmt.Sprintf("start attempt %d/%d timed out after %s, still waiting for it to return", n, l.maxAttempts, l.timeout),
		})
	}
}

// onSuccess records a successful Start() — health back to ok with an empty
// detail, whichever attempt it was. [F1208-100] When stop() already ran while this
// attempt was in flight it skipped Stop() (D5), so the session is closed
// here, now that discordgo's session lock has been released. [F1208-105]
func (l *discordStartLoop) onSuccess() bool {
	log.Println("discord bot started")
	l.mu.Lock()
	l.inFlight = false
	wasStopped := l.stopped
	if !wasStopped {
		l.health.Set(handler.DiscordHealthState{Status: handler.DiscordStatusOK})
	}
	l.mu.Unlock()
	if wasStopped {
		l.bot.Stop()
	}
	return false
}

// onFailure handles a failed attempt n and reports whether to try again.
func (l *discordStartLoop) onFailure(n int, err error) bool {
	log.Printf("discord bot: Start failed (attempt %d/%d, server continues): %v", n, l.maxAttempts, err)

	l.mu.Lock()
	l.inFlight = false
	l.mu.Unlock()

	if errors.Is(err, discordbot.ErrSessionStateUnavailable) {
		// [F1208-106] Open() succeeded before this sentinel fired (bot.go's
		// nil guard runs after Open() returns) — there is a live half-open
		// session to close before any retry, regardless of whether stop()
		// already ran (it skipped Stop() while this attempt was in flight).
		// Stop() happens before the stopped re-check and the backoff so the
		// next Start() begins from a closed session.
		l.bot.Stop()
	}

	// SECURITY: the Detail strings below embed err.Error() verbatim — surfaced
	// to any caller with a valid API key. Verified this never embeds the raw
	// bot token: discordgo's Session.Open() has 11 error-return points
	// (bwmarrin/discordgo@v0.29.0's wsapi.go:62/69/85/106/110/114/121/133/
	// 151/173/177), none of which format the token; the only place discordgo ever prints request headers
	// (restapi.go:229-233) is gated behind Session.Debug, which this
	// package never sets. A real fake-token run against Discord's
	// gateway produced "websocket: close 4004: Authentication failed."
	// with the token absent, matching that analysis. The added fields are
	// only attempt counts and durations.
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return false
	}
	if n >= l.maxAttempts {
		l.health.Set(handler.DiscordHealthState{
			Status: handler.DiscordStatusDegraded,
			Detail: fmt.Sprintf("start failed after %d attempts: %v", l.maxAttempts, err),
		})
		l.mu.Unlock()
		return false
	}
	delay := discordRetryDelay(l.retry, n)
	// [F1208-103] degraded + a "retrying in" detail naming attempt n/max.
	l.health.Set(handler.DiscordHealthState{
		Status: handler.DiscordStatusDegraded,
		Detail: fmt.Sprintf("start attempt %d/%d failed, retrying in %s: %v", n, l.maxAttempts, delay, err),
	})
	l.mu.Unlock()

	// [F1208-104] Backoff wait that stop() can cut short immediately.
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-l.stopCh:
		return false
	}
}

// stop is the shutdown hook returned by startBotAndHealth. It always returns
// promptly: it never waits on an in-flight Start(). [F1208-104] [F1208-105]
func (l *discordStartLoop) stop() {
	l.stopOnce.Do(func() { close(l.stopCh) })
	l.mu.Lock()
	l.stopped = true
	inFlight := l.inFlight
	l.mu.Unlock()
	if inFlight {
		slog.Warn("discord bot: stop called while a Start() attempt is in flight — skipping Stop() to avoid blocking shutdown; " +
			"the attempt closes the session itself if it later succeeds")
		return
	}
	l.bot.Stop()
}

// wireDiscordBot wraps startDiscordBotIfConfigured's result the way run()
// consumes it: propagate a construction failure as a fatal error, otherwise
// hand back the stop func. Extracted from run() (F185-05) so this
// propagation — not just startDiscordBotIfConfigured's own return value,
// already covered by TestStartDiscordBotIfConfigured_* — is independently
// testable; run() itself can't be unit-tested directly (it blocks on
// e.Start() and needs a live storage backend).
func wireDiscordBot(port, apiKey string, llmClient llm.JSONClient, health *handler.DiscordHealthHandler) (func(), error) {
	stopBot, err := startDiscordBotIfConfigured(port, apiKey, llmClient, health)
	if err != nil { // [F0929-63]
		return nil, err
	}
	return stopBot, nil
}

// startDiscordBotIfConfigured starts the Discord bot if configured, and
// wires its health into health. It only returns a non-nil error for
// discordbot.New() construction failures — a fixable env mistake (fail-closed
// authz misconfiguration or discordgo construction failure) that should stay
// fatal. A bot.Start() failure is an external-service fault (bad token,
// rate-limit, network) that this process cannot fix by restarting, so it is
// never fatal — see startBotAndHealth. [F185-05]
func startDiscordBotIfConfigured(port, apiKey string, llmClient llm.JSONClient, health *handler.DiscordHealthHandler) (func(), error) {
	if strings.EqualFold(os.Getenv("DISCORD_ENV"), "local") {
		log.Println("discord bot: DISCORD_ENV=local — skipping bot startup (local dev mode)")
		health.Set(handler.DiscordHealthState{Status: handler.DiscordStatusUnconfigured, Detail: "DISCORD_ENV=local"})
		return func() {}, nil
	}
	botToken := os.Getenv("DISCORD_BOT_TOKEN")
	if botToken == "" {
		health.Set(handler.DiscordHealthState{Status: handler.DiscordStatusUnconfigured, Detail: "DISCORD_BOT_TOKEN not set"})
		return func() {}, nil
	}
	// D1 (locked, NEVER reopen): New() failure stays fatal — pure struct
	// construction that never touches the network, so it is the one branch
	// the operator can actually fix by correcting env and restarting.
	bot, err := discordbot.New(
		botToken,
		"http://localhost:"+port,
		apiKey,
		os.Getenv("DISCORD_GUILD_ID"),
		os.Getenv("DISCORD_ALLOWED_USER_IDS"),
		llmClient,
	)
	if err != nil {
		return nil, fmt.Errorf("creating discord bot: %w", err)
	}
	stop := startBotAndHealth(bot, health, discordStartTimeout, discordStartRetry)
	return stop, nil
}

func buildStores(backend storage.Backend) (storage.ServerStores, error) {
	stores, err := storage.BuildServerStores(context.Background(), backend)
	if err != nil {
		return nil, fmt.Errorf("building stores for backend %s: %w", backend, err)
	}
	return stores, nil
}

// aiWiring bundles the LLM provider chain and the optional AI-backed
// collaborators wireAI constructs. summarizer / conceptReviewer / classifier /
// reflector are nil when their precondition isn't met (empty provider chain
// for classifier/conceptReviewer, missing CLAUDE_API_KEY for
// summarizer/reflector) — callers must nil-check before use, exactly as
// before this refactor.
type aiWiring struct {
	chain           *llm.Chain
	costRecorder    aicost.Recorder
	summarizer      *ai.Summarizer
	conceptReviewer ai.ConceptReviewerIface
	classifier      *ai.ActivityClassifier
	reflector       ai.ReflectorIface
}

// buildChainFromEnv and newCostRecorder are seams so tests can drive wireAI
// without real providers or a Postgres pool — [F1207-08].
var (
	buildChainFromEnv = llm.BuildChainFromEnv
	newCostRecorder   = defaultCostRecorder
)

// defaultCostRecorder is PG-only (ai_cost_ledger table lives in Postgres).
// When SQLite is the backend the NopRecorder is used so AI calls are never
// blocked by a missing table.
func defaultCostRecorder(stores storage.ServerStores) aicost.Recorder {
	if pool := stores.PgxPool(); pool != nil {
		return aicost.NewPgRecorder(pool)
	}
	return aicost.NopRecorder{}
}

// wireAI builds the LLM provider chain (Phase 1-4 of docs/openrouter-fallback.md):
// classifier + concept reviewer go through the provider abstraction so they
// pick up OpenRouter / Groq fallback automatically. Reflector and Summarizer
// remain Claude-only this phase (deferred to Phase 5).
func wireAI(stores storage.ServerStores) aiWiring {
	chain := buildChainFromEnv()

	costRecorder := newCostRecorder(stores)
	// [F1207-08] Every chain provider call lands in ai_cost_ledger,
	// attributed to the same workspace as the WithCostRecorder wiring below.
	chain.SetCostRecorder(costRecorder, stores.WorkspaceID())

	var sum *ai.Summarizer
	var conceptReviewer ai.ConceptReviewerIface
	var clf *ai.ActivityClassifier
	var reflector ai.ReflectorIface
	if chain.Len() > 0 {
		clf = ai.NewActivityClassifierFromLLM(chain).
			WithCostRecorder(costRecorder, stores.WorkspaceID())
		conceptReviewer = ai.NewConceptReviewerFromLLM(chain).
			WithCostRecorder(costRecorder, stores.WorkspaceID())
	}
	if claudeKey := os.Getenv("CLAUDE_API_KEY"); claudeKey != "" {
		// Summarizer and reflector still bind to Claude directly until
		// Phase 5 of the spec. They are independent of the provider chain.
		// Per-workspace model preference: the summarizer consults the workspace
		// DB setting first, falling back to CLAUDE_SUMMARY_MODEL env / default.
		sum = ai.NewWithPreference(claudeKey, stores.Workspace()).
			WithCostRecorder(costRecorder, stores.WorkspaceID())
		reflector = ai.NewReflector(claudeKey).
			WithCostRecorder(costRecorder, stores.WorkspaceID())
	}
	return aiWiring{
		chain:           chain,
		costRecorder:    costRecorder,
		summarizer:      sum,
		conceptReviewer: conceptReviewer,
		classifier:      clf,
		reflector:       reflector,
	}
}

// serverHandlers bundles the HTTP handler instances wireHandlers constructs.
// run() uses the fields to register echo routes and to wire the MCP atomizer
// callback — a plain data holder for wiring output, not a DI container.
type serverHandlers struct {
	ctx         *handler.ContextHandler
	gtd         *handler.GTDHandler
	workspace   *handler.WorkspaceHandler
	workspaceOv *handler.WorkspaceOverviewHandler
	decision    *handler.DecisionHandler
	knowledge   *handler.KnowledgeHandler
	proposal    *handler.ProposalHandler
	search      *handler.SearchHandler
	learning    *handler.LearningHandler
	dashboard   *handler.DashboardHandler
	vision      *handler.VisionHandler
	authSession *handler.AuthSessionHandler
	timeline    *handler.TimelineHandler
	autolog     *handler.AutologHandler
	postToolUse *handler.PostToolUseHandler
	reconcile   *handler.ReconcileHandler
	llmHealth   *handler.LLMHealthHandler
	// discordHealth [F185-06] is constructed here (before startDiscordBotIfConfigured
	// runs) so routes can bind to it immediately; its state is populated later,
	// asynchronously, by startBotAndHealth via Set().
	discordHealth *handler.DiscordHealthHandler
}

// buildGoalProjectAcceptAdapter returns the factory handler.ProposalHandler
// uses (via WithGoalProjectAccept) to construct a fresh proposal.AcceptAdapter
// per TypeGoal/TypeProject accept call, routing HTTP accepts through the same
// atomic proposal.AcceptOrchestration flow the MCP path already uses for
// these two types. Backend selection (pg vs sqlite adapter) happens here —
// the one place in wireHandlers that already knows whether stores is
// Postgres- or SQLite-backed (mirrors the `if pool := stores.PgxPool(); pool
// != nil` branch used a few lines below for the AI-cost store) — so
// ProposalHandler itself stays backend-agnostic and never imports pgx or
// database/sql types (ADR-0003).
func buildGoalProjectAcceptAdapter(stores storage.ServerStores) func(uuid.UUID) proposal.AcceptAdapter {
	if pool := stores.PgxPool(); pool != nil {
		deps := proposal.PgAcceptDeps{
			Pool:      pool,
			Proposal:  stores.PgProposal(),
			GTD:       stores.PgGTD(),
			Learning:  stores.PgLearning(),
			Decision:  stores.PgDecision(),
			Knowledge: stores.PgKnowledge(),
		}
		return func(id uuid.UUID) proposal.AcceptAdapter {
			return proposal.NewPgAcceptAdapter(id, deps)
		}
	}
	deps := wbtsqlite.AcceptDeps{
		Proposal:  stores.SqliteProposal(),
		GTD:       stores.SqliteGTD(),
		Learning:  stores.SqliteLearning(),
		Decision:  stores.SqliteDecision(),
		Knowledge: stores.SqliteKnowledge(),
	}
	return func(id uuid.UUID) proposal.AcceptAdapter {
		return wbtsqlite.NewAcceptAdapter(id, deps)
	}
}

// wireHandlers constructs the HTTP handlers run() registers as echo routes.
// candidateStore / mergedPRsStore / activityStore are built once in run()
// and passed in rather than rebuilt here (see the buildCandidateStore /
// buildMergedPRsStore doc comments on why repeated construction is safe but
// unnecessary).
func wireHandlers(
	stores storage.ServerStores,
	aiw aiWiring,
	apiKey string,
	snapStore snapshot.StoreIface,
	candidateStore completioncandidate.Store,
	mergedPRsStore mergedprs.Store,
	activityStore handler.DashboardActivityStoreIface,
) *serverHandlers {
	ctxH := handler.NewContextHandler(stores.GTD(), stores.Session())
	if snapStore != nil {
		ctxH.WithSnapshotStore(snapStore)
	}
	gtdH := handler.NewGTDHandler(stores.GTD())
	wsH := handler.NewWorkspaceHandler(stores.Workspace())
	wsOverviewH := handler.NewWorkspaceOverviewHandler(stores.Workspace(), stores.GTD(), stores.Decision(), stores.Session())
	decH := handler.NewDecisionHandler(stores.Decision())
	knowledgeH := handler.NewKnowledgeHandler(stores.Knowledge(), stores.Proposal())
	proposalH := handler.NewProposalHandler(stores.Proposal()).
		WithGoalProjectAccept(buildGoalProjectAcceptAdapter(stores))
	searchH := handler.NewSearchHandler(stores.Knowledge(), stores.Decision(), stores.GTD())
	learningH := handler.NewLearningHandler(
		stores.Learning(),
		handler.WithKnowledgeStore(stores.Knowledge()),
		handler.WithDecisionStore(stores.Decision()),
	)
	dashH := handler.NewDashboardHandler(stores.GTD(), stores.Decision(), stores.Proposal())
	if candidateStore != nil {
		dashH.SetCandidateStore(candidateStore)
	}
	dashH.SetHandoffStore(stores.Session())
	if activityStore != nil {
		dashH.SetActivityStore(activityStore)
	}
	if pool := stores.PgxPool(); pool != nil {
		dashH.SetAICostStore(aicost.NewPgStore(pool, stores.WorkspaceID()))
	}
	visionH := handler.NewVisionHandler(stores.Vision())
	authSessH := handler.NewAuthSessionHandler(apiKey, stores.WebSession(), nil)
	timelineAgg := &timeline.Aggregator{
		Tasks:     stores.GTD(),
		Projects:  stores.GTD(), // [F1203-64]
		Decisions: stores.Decision(),
		Activity:  stores.GTD(),
		Knowledge: stores.Knowledge(),
		Concepts:  stores.Learning(),
		Reviews:   stores.Learning(),
		Handoffs:  stores.Session(),
		Visions:   stores.Vision(),
	}
	timelineH := handler.NewTimelineHandler(timelineAgg)
	// auto-capture proposal wiring (sprint feature/gtd-enforce-server-side TASK 2)
	// Routes IsTask=true classifier verdicts through the TypeTask proposal queue
	// instead of direct task creation, so the user reviews and validator runs at
	// confirm time (SA decision 42e0b783). nil-safe: if stores.Proposal() is nil
	// (no SQLite / no PG), AutologHandler falls back to legacy direct create.
	autologH := handler.NewAutologHandlerWithClassifierAndProposal(
		stores.GTD(), stores.Session(), stores.Decision(), aiw.summarizer, aiw.classifier, stores.Proposal(),
	)
	postToolUseH := handler.NewPostToolUseHandler(stores.GTD())
	// reconcile handler wiring (sprint feature/gtd-enforce-server-side GTD-fix 9/12):
	// candidate/merged-PRs stores may be nil under unusual configs; the handler
	// tolerates nil.
	reconcileH := handler.NewReconcileHandler(stores.GTD(), candidateStore).
		WithMergedPRsStore(mergedPRsStore).
		WithWorkspaceStore(stores.Workspace())
	// [GTD ab472814] Reports the chain wireAI already built — deliberately the
	// same instance the application calls, not a second one built from env.
	// A health surface constructed independently would report the config
	// rather than the thing actually serving traffic, and those two drifting
	// apart is the class of bug this endpoint exists to catch.
	llmHealthH := handler.NewLLMHealthHandler(aiw.chain)
	// [F185-06] Constructed here, before startDiscordBotIfConfigured (which
	// runs later in run()) exists to populate it — see the struct field
	// comment on serverHandlers.discordHealth.
	discordHealthH := handler.NewDiscordHealthHandler()

	return &serverHandlers{
		ctx:           ctxH,
		gtd:           gtdH,
		workspace:     wsH,
		workspaceOv:   wsOverviewH,
		decision:      decH,
		knowledge:     knowledgeH,
		proposal:      proposalH,
		search:        searchH,
		learning:      learningH,
		dashboard:     dashH,
		vision:        visionH,
		authSession:   authSessH,
		timeline:      timelineH,
		autolog:       autologH,
		postToolUse:   postToolUseH,
		reconcile:     reconcileH,
		llmHealth:     llmHealthH,
		discordHealth: discordHealthH,
	}
}

// wireScheduler constructs the scheduler and registers every job (pruners,
// behavior governance, atom consolidation/bridge, cognitive jobs). Daily
// TTL-prune jobs share one registry loop (scheduler.WithPruner); adding a new
// observability table's retention job is a single PrunerSpec value, not a new
// interface/method/exec block. Retention and hour/minute values below are
// unchanged from the pre-refactor per-table With*Pruner constants. The
// returned scheduler is not started — the caller runs Start()/defer Stop().
func wireScheduler(
	stores storage.ServerStores,
	aiw aiWiring,
	discordClient *discord.Client,
	notionClient *notion.Client,
	briefingStores notion.BriefingStores,
	snapStore snapshot.StoreIface,
	snapGen snapshot.GeneratorIface,
	pruner *decay.Pruner,
	candidateStore completioncandidate.Store,
	mergedPRsStore mergedprs.Store,
) (*scheduler.Scheduler, error) {
	sched, err := scheduler.New(
		stores.Learning(), wireDiscordSender(discordClient), notionClient, briefingStores, aiw.conceptReviewer,
		stores.GTD(), stores.Decision(), stores.Proposal(), aiw.reflector,
		snapStore, snapGen, stores.WorkspaceID(), pruner, stores.Playbook(),
		stores.PgxPool(),   // nil under SQLite → daily-discipline-prune skipped gracefully
		stores.Knowledge(), // nil-safe: knowledge consolidation skipped when reflector absent
	)
	if err != nil {
		return nil, fmt.Errorf("creating scheduler: %w", err)
	}
	if candidateStore != nil {
		// 30-day TTL, 23:00 Asia/Taipei.
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "candidate",
			Store:     scheduler.NewCandidatePrunerAdapter(candidateStore),
			Retention: 30 * 24 * time.Hour,
			Hour:      23,
			Minute:    0,
		}); err != nil {
			return nil, fmt.Errorf("wiring candidate pruner: %w", err)
		}
	}
	if mergedPRsStore != nil {
		// 30-day TTL, 03:00 Asia/Taipei — keeps it inside the existing 03:00
		// pending_proposals cluster instead of growing the 23:00 cluster,
		// avoiding multiple concurrent DELETEs against large tables.
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "merged_prs_observed",
			Store:     scheduler.NewMergedPRsPrunerAdapter(mergedPRsStore),
			Retention: 30 * 24 * time.Hour,
			Hour:      3,
			Minute:    0,
		}); err != nil {
			return nil, fmt.Errorf("wiring merged_prs_observed pruner: %w", err)
		}
	}
	// Wire outcome pruner — Postgres only (outcomes table requires pgx pool;
	// SQLite local dev has no growth concern requiring scheduled TTL).
	// 90-day TTL, 03:30 — avoids overlap with the 03:00 pending_proposals +
	// merged_prs cluster.
	if stores.PgxPool() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "outcome",
			Store:     stores.Outcome(),
			Retention: 90 * 24 * time.Hour,
			Hour:      3,
			Minute:    30,
		}); err != nil {
			return nil, fmt.Errorf("wiring outcome pruner: %w", err)
		}
	}
	// Wire reflection pruner (both backends; reflections accumulate on weekly
	// Saturday cron + per-cycle generate_reflection; 180-day TTL per §1.3).
	// 03:45 avoids overlap with the 03:00/03:30 pending_proposals/outcome cluster.
	if stores.Reflection() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "reflection",
			Store:     stores.Reflection(),
			Retention: 180 * 24 * time.Hour,
			Hour:      3,
			Minute:    45,
		}); err != nil {
			return nil, fmt.Errorf("wiring reflection pruner: %w", err)
		}
	}
	// Wire behavior rule pruner (both backends; 365-day TTL for rejected/deprecated
	// rows; active/proposed rows never auto-pruned).
	// 04:00 is distinct from the 03:00/03:30/03:45 cluster to avoid gocron
	// singleton-mode reschedule interference under slow DB conditions.
	if stores.BehaviorRule() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "behavior_rule",
			Store:     stores.BehaviorRule(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    0,
		}); err != nil {
			return nil, fmt.Errorf("wiring behavior rule pruner: %w", err)
		}
	}
	// Wire work_session_evidence pruner (both backends; 90-day TTL,
	// wbt-2.0 P2.4). 04:20 avoids overlap
	// with the 03:00-04:15 prune cluster (outcome 03:30, reflection 03:45,
	// discipline-event-m8 03:50, behavior-rule 04:00, ai-cost-ledger 04:15)
	// and the 04:15/04:30 weekly/daily atom jobs.
	if stores.WorkSession() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "work_session_evidence",
			Store:     stores.WorkSession(),
			Retention: 90 * 24 * time.Hour,
			Hour:      4,
			Minute:    20,
		}); err != nil {
			return nil, fmt.Errorf("wiring work_session_evidence pruner: %w", err)
		}
	}
	// Wire activity_log pruner (both backends; 365-day TTL). 04:35 avoids
	// the 03:00-04:30 prune
	// cluster (pending-proposals/merged-prs 03:00, outcome 03:30, reflection
	// 03:45, discipline-event-m8 03:50, behavior-rule 04:00, ai-cost-ledger
	// 04:15, work-session-evidence 04:20, atom-consolidation 04:30).
	if stores.GTD() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "activity_log",
			Store:     stores.GTD(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    35,
		}); err != nil {
			return nil, fmt.Errorf("wiring activity_log pruner: %w", err)
		}
	}
	// Wire project_status_snapshots pruner (Postgres only — snapStore is nil
	// under SQLite or when CLAUDE_API_KEY is unset; see buildSnapshotDeps).
	// 180-day TTL.
	if snapStore != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "project_status_snapshot",
			Store:     snapStore,
			Retention: 180 * 24 * time.Hour,
			Hour:      4,
			Minute:    40,
		}); err != nil {
			return nil, fmt.Errorf("wiring project_status_snapshots pruner: %w", err)
		}
	}
	// Wire session_handoffs pruner (both backends; 365-day TTL for resolved
	// handoffs; open handoffs never pruned).
	if stores.Session() != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "session_handoff",
			Store:     stores.Session(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    45,
		}); err != nil {
			return nil, fmt.Errorf("wiring session_handoffs pruner: %w", err)
		}
	}
	// [F191-08] Wire deletion_tombstones pruner (both backends; 30-day TTL,
	// decision 17a1086b). 04:50 avoids the 03:00-04:45 prune cluster
	// documented on the pruners above.
	if gtdStore := stores.GTD(); gtdStore != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "deletion_tombstones",
			Store:     scheduler.NewDeletionTombstonePrunerAdapter(gtdStore),
			Retention: gtd.DeletionTombstoneRetention,
			Hour:      4,
			Minute:    50,
		}); err != nil {
			return nil, fmt.Errorf("wiring deletion_tombstones pruner: %w", err)
		}
	}
	// Wire behavior governance weekly job (Wednesday 04:15 Asia/Taipei). Applies
	// outcome→rule confidence updates and auto-deprecates stale low-confidence rules.
	// Startup-fatal if it errors (registering a gocron job should not fail in practice).
	if err := sched.WithBehaviorGovernance(stores.Outcome(), stores.BehaviorRule(), stores.WorkspaceID()); err != nil {
		return nil, fmt.Errorf("wiring behavior governance: %w", err)
	}
	// Wire Memory-9 atom consolidation (daily 04:30 Asia/Taipei). Skipped when
	// CLAUDE_API_KEY is absent (atomizer nil) or atom store unavailable. Both
	// conditions are nil-safe inside WithAtomConsolidator.
	if atomizer := ai.NewAtomizer(); atomizer != nil {
		atomizer.WithCostRecorder(aiw.costRecorder, stores.WorkspaceID())
		if err := sched.WithAtomConsolidator(scheduler.NewAtomConsolidDeps(stores.Atom(), atomizer, stores.WorkspaceID())); err != nil {
			return nil, fmt.Errorf("wiring atom consolidator: %w", err)
		}
	}
	// Wire atom-bridge weekly job (Saturday 04:15 Asia/Taipei). Promotes
	// consolidated atoms into pending knowledge proposals. Skipped when atom
	// or proposal store is unavailable; nil-safe inside WithAtomBridge.
	if stores.Atom() != nil && stores.Proposal() != nil {
		if err := sched.WithAtomBridge(scheduler.NewAtomBridgeDeps(stores.Atom(), stores.Proposal(), stores.WorkspaceID())); err != nil {
			return nil, fmt.Errorf("wiring atom bridge: %w", err)
		}
	}
	// Wire Memory-7 cognitive jobs. All 6 jobs are nil-safe: if the stores are
	// absent (missing CLAUDE_API_KEY, etc.) each job logs an info-level skip
	// and returns without error. Jobs 2/3/4/5 (stuck_task_detection,
	// decision_outcome_review, knowledge_to_skill_candidate,
	// proposal_cleanup) have SQLite parity via a narrow adapter (GTD decision
	// G4, 6ea0b014) — cognitiveSQLite stays a true nil interface (not a
	// typed-nil pointer boxed into a non-nil interface) when the backend is
	// Postgres, so the jobs' `deps.sqlite != nil` checks behave correctly.
	var cognitiveSQLite scheduler.CognitiveSQLiteStore
	if sqliteDB := stores.SqliteDB(); sqliteDB != nil {
		cognitiveSQLite = wbtsqlite.NewCognitiveJobsStore(sqliteDB)
	}
	if err := sched.WithCognitiveDeps(scheduler.NewCognitiveDeps(
		stores.Reflection(),
		stores.GTD(),
		stores.Proposal(),
		stores.WorkspaceID(),
		cognitiveSQLite,
	)); err != nil {
		return nil, fmt.Errorf("wiring cognitive deps: %w", err)
	}
	// Wire the SQLite-only counterpart to daily-pending-proposals-prune (GTD
	// 80cf80b6 — PR #152 2nd-army finding). Extracted to its own function
	// (rather than inlined here) purely to keep wireScheduler's cyclomatic
	// complexity from growing further — wireScheduler was already over the
	// gocyclo threshold before this PR; this extraction keeps this PR's own
	// contribution net-zero on that metric rather than adding to a
	// pre-existing, out-of-scope debt. Mirrors the buildKnowledgeConsolidDeps
	// extraction precedent in internal/scheduler/scheduler.go.
	if err := wirePendingProposalsPruneSQLite(sched, stores); err != nil {
		return nil, err
	}
	// Wire discipline_events_m8 pruner — both backends, 90-day TTL per §1.3.
	// 03:50 avoids overlap with the 03:00 pending_proposals cluster and the
	// 03:30 outcome pruner slot.
	if des := stores.DisciplineEventStore(); des != nil {
		if err := sched.WithPruner(scheduler.PrunerSpec{
			Name:      "discipline_event_m8",
			Store:     des,
			Retention: 90 * 24 * time.Hour,
			Hour:      3,
			Minute:    50,
		}); err != nil {
			return nil, fmt.Errorf("wiring discipline event m8 pruner: %w", err)
		}
	}
	if err := registerWebSessionPruner(sched, stores.WebSession()); err != nil {
		return nil, err
	}
	if pool := stores.PgxPool(); pool != nil {
		// [F1203-03] register every Postgres-only pruner from the list so the
		// wiring is testable without a database.
		for _, spec := range pgPrunerSpecs(pool) {
			if err := sched.WithPruner(spec); err != nil {
				return nil, fmt.Errorf("wiring %s pruner: %w", spec.Name, err)
			}
		}
	}
	return sched, nil
}

// registerWebSessionPruner deletes login sessions 24 hours after they expired,
// on both backends. [F1224-260]
func registerWebSessionPruner(sched *scheduler.Scheduler, sessions websession.Store) error {
	if err := sched.WithPruner(scheduler.PrunerSpec{
		Name:      "web_session",
		Store:     sessions,
		Retention: 24 * time.Hour,
		Hour:      5,
		Minute:    10,
	}); err != nil {
		return fmt.Errorf("wiring web_session pruner: %w", err)
	}
	return nil
}

// registerSessionRoutes mounts the four login-session endpoints. POST stays on
// the root: the login page presents the key in a header and holds no session
// yet. The other three sit behind the api group's auth. [F1224-257]
func registerSessionRoutes(e *echo.Echo, api *echo.Group, h *handler.AuthSessionHandler, mutationRL echo.MiddlewareFunc) {
	// Rate-limited to 10 req/min per IP to mitigate brute-force on the key.
	loginRL := echolog.RateLimiter(echolog.NewRateLimiterMemoryStoreWithConfig(echolog.RateLimiterMemoryStoreConfig{
		Rate:      rate.Limit(10.0 / 60.0),
		Burst:     3,
		ExpiresIn: 5 * time.Minute,
	}))
	e.POST("/api/session", h.IssueSession, loginRL)
	api.DELETE("/session", h.Logout, mutationRL)
	api.GET("/sessions", h.ListSessions)
	api.DELETE("/sessions/:id", h.RevokeSession, mutationRL)
}

// pgPrunerSpecs lists the Postgres-only pruners wireScheduler registers, in
// registration order. Building the specs only wraps pool; it is not
// dereferenced until a scheduled run fires.
func pgPrunerSpecs(pool *pgxpool.Pool) []scheduler.PrunerSpec {
	return []scheduler.PrunerSpec{
		// Wire ai_cost_ledger pruner — PG-only, 30-day TTL per §1.3. 04:15 avoids
		// overlap with the 03:00-04:00 prune cluster.
		{
			Name:      "ai_cost_ledger",
			Store:     scheduler.NewAICostLedgerPrunerAdapter(pool),
			Retention: 30 * 24 * time.Hour,
			Hour:      4,
			Minute:    15,
		},
		// [F1127-36] runtime_runs + runtime_turns + trace_spans, PG-only, 30-day
		// TTL (one row per run / model call / span: high-volume telemetry, §1.3).
		// 04:55 is the first free slot after the 04:50 job. The conversation
		// Runner (wireRuntime) writes these tables on Postgres for every
		// /presence message once a provider key is set.
		{
			Name:      "runtime_run",
			Store:     wbtruntime.NewStore(pool),
			Retention: 30 * 24 * time.Hour,
			Hour:      4,
			Minute:    55,
		},
		// [F1224-49] action_approvals, PG-only, 30 days past expires_at.
		{
			Name:      "action_approval",
			Store:     policy.NewPGApprovalStore(pool, nil),
			Retention: 30 * 24 * time.Hour,
			Hour:      5,
			Minute:    5,
		},
	}
}

// wireDiscordSender converts a possibly-nil *discord.Client into the
// scheduler.DiscordSender interface without boxing a typed nil. Passing
// discordClient directly to an interface-typed parameter makes a nil
// *discord.Client a NON-nil DiscordSender (Go's typed-nil-interface
// footgun) — sendDailyReviewReminder's `s.discord == nil` guard
// (scheduler.go:842) then never fires and .Send() panics on the nil
// receiver. Confirmed root cause of the SIGSEGV in server.log
// (discord.(*Client).post called with a nil receiver from
// sendDailyReviewReminder). Same pattern as wirePendingProposalsPruneSQLite
// above for the same bug class on a different field.
func wireDiscordSender(discordClient *discord.Client) scheduler.DiscordSender {
	if discordClient == nil {
		return nil
	}
	return discordClient
}

// wireLLMNotifier converts a possibly-nil *discord.Client into an
// llm.Notifier without boxing a typed nil (same footgun as wireDiscordSender:
// a nil *discord.Client wrapped by NewSenderNotifier would be a non-nil
// Notifier that panics on Send).
func wireLLMNotifier(discordClient *discord.Client) llm.Notifier {
	if discordClient == nil {
		return nil
	}
	return llm.NewSenderNotifier(discordClient)
}

// routeRegistrar is the part of *echo.Echo / *echo.Group that
// registerLLMStatusRoute needs. Both have identical GET and HEAD signatures.
type routeRegistrar interface {
	GET(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) *echo.Route
	HEAD(path string, h echo.HandlerFunc, m ...echo.MiddlewareFunc) *echo.Route
}

// registerLLMStatusRoute mounts GET and HEAD /health/llm-status, sharing one
// rate limiter (1 request per second per IP) so the unauthenticated route
// cannot be used to hammer the process. r MUST be the root echo, not the
// /api group: the group's API-key middleware would defeat the endpoint's
// purpose (an external monitor that holds no key).
func registerLLMStatusRoute(r routeRegistrar, h *handler.LLMHealthHandler) {
	// [F1203-54]
	rl := echolog.RateLimiter(echolog.NewRateLimiterMemoryStore(1))
	r.GET("/health/llm-status", h.GetLLMStatus, rl)
	r.HEAD("/health/llm-status", h.GetLLMStatus, rl)
}

// wirePendingProposalsPruneSQLite wires the SQLite-only counterpart to
// daily-pending-proposals-prune (GTD 80cf80b6 — PR #152 2nd-army finding:
// SQLite had no prune/delete path for pending_proposals at all). Extracted
// out of wireScheduler solely to bound wireScheduler's own cyclomatic
// complexity (see its call site's comment).
//
// scheduler.WithPendingProposalsPruneSQLite itself is a no-op when
// disciplinePool is already set — registerDailyJobs owns that job's
// Postgres registration. pendingProposalsPruneSQLite stays a true nil
// interface (not a typed-nil pointer boxed into a non-nil interface) when
// the backend is Postgres, matching the cognitiveSQLite pattern in
// wireScheduler.
func wirePendingProposalsPruneSQLite(sched *scheduler.Scheduler, stores storage.ServerStores) error {
	var pendingProposalsPruneSQLite scheduler.PendingProposalsPruneStore
	if sqliteDB := stores.SqliteDB(); sqliteDB != nil {
		pendingProposalsPruneSQLite = wbtsqlite.NewProposalStore(sqliteDB)
	}
	if err := sched.WithPendingProposalsPruneSQLite(pendingProposalsPruneSQLite); err != nil {
		return fmt.Errorf("wiring pending proposals prune (SQLite): %w", err)
	}
	return nil
}

// buildActivityStore returns a handler.dashboardActivityStore for the active
// backend by type-asserting the GTD store. Both *gtd.Store and
// *sqlite.GTDStore implement the three new activity methods; if neither
// assertion succeeds the function returns nil (dashboard falls back to
// omitting last_updated_at / automation-feed).
func buildActivityStore(stores storage.ServerStores) handler.DashboardActivityStoreIface {
	if s := stores.PgGTD(); s != nil {
		return s
	}
	if s := stores.SqliteGTD(); s != nil {
		return s
	}
	return nil
}

// buildPruner constructs a decay.Pruner for the given backend. The
// knowledge/learning decay.PrunerStore assertions live on the ServerStores
// bundle itself (KnowledgePruner / LearningPruner in
// internal/storage/server_stores.go) — buildPruner just reads the two
// accessors, it never type-asserts a backend-specific store.
// When neither is available (unexpected backend), pruner is nil and the
// daily prune job is skipped gracefully.
func buildPruner(stores storage.ServerStores) *decay.Pruner {
	kp := stores.KnowledgePruner()
	cp := stores.LearningPruner()
	// atoms is always available from either backend.
	ap := stores.Atom()
	if kp == nil && cp == nil && ap == nil {
		return nil
	}
	return decay.NewPruner(kp, cp, ap)
}
