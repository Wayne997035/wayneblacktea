package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// decisionProposerWindow is the look-back window for "did the user already
// log a decision recently?" If a log_decision/confirm_plan event was
// recorded in the same session within this window, the proposer skips —
// avoiding spammy proposals when the user is actively recording decisions.
const decisionProposerWindow = 15 * time.Minute

// decisionProposerTimeout caps the entire background goroutine (LLM draft
// + proposal insert). The middleware itself returns to the caller before
// the goroutine even starts, so this only bounds resource use.
const decisionProposerTimeout = 30 * time.Second

// disableAutoDecisionsEnvVar is the opt-OUT switch for the auto-decision
// proposer. Default behaviour is ON — wayneblacktea's product purpose is
// to auto-track decisions; spam is mitigated by routing through the
// pending_proposals queue (user confirms each one).
//
// Set WBT_DISABLE_AUTO_DECISIONS=1 (or "true"/"yes"/"on") to disable.
// Useful if the LLM budget is tight or proposals are noisy for a particular
// workflow.
const disableAutoDecisionsEnvVar = "WBT_DISABLE_AUTO_DECISIONS"

// mcpDecisionProposerSem caps concurrent decision-proposer goroutines. Distinct
// from mcpClassifySem so the two background paths share no budget — a runaway
// classifier shouldn't starve the proposer or vice versa.
var mcpDecisionProposerSem = make(chan struct{}, 20)

// mcpDecisionProposerMaxPerWindow caps Haiku draft calls per rolling window
// to defend against API budget drain from a looping agent or prompt-injected
// client (LLM04 model-DoS mitigation). Mirrors the classifier budget but is
// kept separate so the two paths fail independently.
const (
	mcpDecisionProposerMaxPerWindow = 60
	mcpDecisionProposerWindow       = time.Minute
)

// mcpDecisionProposerMaxPerDay caps draft attempts per UTC calendar day.
// [F1207-21] Without a daily cap, background drafting drained the shared
// daily LLM token quota. 100 is a starting value; whether it stays under half
// of the provider's daily quota is unverified.
const mcpDecisionProposerMaxPerDay = 100

// mcpDecisionProposerBudget is a simple token-bucket rate limiter that
// refills the full quota at the start of each window, plus a per-UTC-day
// counter. Concurrency-safe.
var mcpDecisionProposerBudget = struct {
	mu       sync.Mutex
	tokens   int
	resetAt  time.Time
	day      string // [F1207-21] UTC date (2006-01-02) that dayCount belongs to
	dayCount int    // [F1207-21] attempts admitted on `day`
}{tokens: mcpDecisionProposerMaxPerWindow}

// tryAcquireDecisionProposerToken returns true when budget remains in the
// current window AND the UTC-day cap is not reached; refills the bucket on
// rollover. Concurrency-safe.
func tryAcquireDecisionProposerToken(now time.Time) bool {
	mcpDecisionProposerBudget.mu.Lock()
	defer mcpDecisionProposerBudget.mu.Unlock()
	// [F1207-21] Daily cap is checked first so a capped call never touches the
	// per-minute bucket; the day counter only increments once a minute token
	// was actually taken.
	if today := now.UTC().Format("2006-01-02"); today != mcpDecisionProposerBudget.day {
		mcpDecisionProposerBudget.day = today
		mcpDecisionProposerBudget.dayCount = 0
	}
	if mcpDecisionProposerBudget.dayCount >= mcpDecisionProposerMaxPerDay {
		return false
	}
	if now.After(mcpDecisionProposerBudget.resetAt) {
		mcpDecisionProposerBudget.tokens = mcpDecisionProposerMaxPerWindow
		mcpDecisionProposerBudget.resetAt = now.Add(mcpDecisionProposerWindow)
	}
	if mcpDecisionProposerBudget.tokens <= 0 {
		return false
	}
	mcpDecisionProposerBudget.tokens--
	mcpDecisionProposerBudget.dayCount++
	return true
}

// decisionProposerFailureCooldown is how long drafting pauses after a provider
// failure. [F1207-23]
const decisionProposerFailureCooldown = 10 * time.Minute

// decisionProposerPause holds the failure-cooldown deadline. [F1207-23]
var decisionProposerPause struct {
	mu    sync.Mutex
	until time.Time
}

// pauseDecisionProposer starts the failure cooldown at now. [F1207-23]
func pauseDecisionProposer(now time.Time) {
	decisionProposerPause.mu.Lock()
	defer decisionProposerPause.mu.Unlock()
	decisionProposerPause.until = now.Add(decisionProposerFailureCooldown)
}

// decisionProposerPaused reports whether the failure cooldown is active at now.
// [F1207-23]
func decisionProposerPaused(now time.Time) bool {
	decisionProposerPause.mu.Lock()
	defer decisionProposerPause.mu.Unlock()
	return now.Before(decisionProposerPause.until)
}

// isRoutineDecisionTrigger reports whether a tool call is routine activity the
// drafter would decline anyway (empty title), so drafting is skipped without
// spending budget. [F1207-22]
func isRoutineDecisionTrigger(tool string, args map[string]any) bool {
	switch tool {
	case "complete_task", "begin_task", "task_checklist_toggle",
		"task_checklist_complete", "log_activity":
		return true
	case "update_task", "set_task_status":
		for k := range args {
			if k != "task_id" && k != "status" {
				return false
			}
		}
		raw, ok := args["status"]
		if !ok {
			return true
		}
		status, isStr := raw.(string)
		if !isStr {
			return false
		}
		return status == "pending" || status == "in_progress" || status == "completed"
	default:
		return false
	}
}

// decisionProposerEnabled returns true unless the operator has explicitly
// opted out via WBT_DISABLE_AUTO_DECISIONS set to a TRUTHY value. Default is
// ENABLED — empty string + any unrecognised value leave the proposer ON.
//
// Disabling values (case-insensitive): "1", "true", "yes", "on".
//
// History: an earlier inverted-default version disabled the proposer for any
// non-empty value not in {0,false,no,off}. That made unrelated env values
// like "auto" or "default" silently turn the feature off, which surprised
// operators. Current semantics are explicit opt-OUT only.
func decisionProposerEnabled() bool {
	// The accepted opt-out set lives in truthyEnvOptOut (env_truthy.go),
	// shared with progressiveDisclosureEnabled — see that function's comment
	// for why it is shared rather than spelled out twice with a nolint.
	return !truthyEnvOptOut(os.Getenv(disableAutoDecisionsEnvVar))
}

// logDecisionProposerStartupOnce is the sync.Once that gates the one-time
// startup log line announcing whether the proposer is enabled or disabled.
// We log on FIRST middleware invocation rather than at New() time because the
// middleware-construction site has no logger context.
var logDecisionProposerStartupOnce sync.Once

// logDecisionProposerStartup emits one slog.Info line documenting the
// observed env value + the resulting enabled state. Useful for operators
// debugging "is the auto-decision feature on right now?" without a code
// reference. Idempotent across the process lifetime.
func logDecisionProposerStartup() {
	logDecisionProposerStartupOnce.Do(func() {
		raw := strings.TrimSpace(os.Getenv(disableAutoDecisionsEnvVar))
		slog.Info(
			"decisionProposer: startup state observed",
			"enabled", decisionProposerEnabled(),
			disableAutoDecisionsEnvVar, raw,
		)
	})
}

// shouldRunDecisionProposer returns true when the middleware MUST proceed
// past the early-exit guards (successful mutating tool, opt-out unset, deps
// wired). Extracted to keep decisionProposerMiddleware below the gocyclo
// threshold of 15.
func (s *Server) shouldRunDecisionProposer(res *mcpmsg.CallToolResult, err error, tool string) bool {
	if err != nil || res == nil || res.IsError {
		return false
	}
	// [F1207-06] Only tools that can carry a real decision trigger the drafter
	// (an LLM call per hit). significantTools is the single shared set also
	// used by the classifier (middleware_classify.go) — do not copy it. Before
	// this, every discipline.MutatingTools hit (add_task, update_task, ...)
	// paid a drafter call for a proposal almost nobody confirmed.
	if !significantTools[tool] {
		return false
	}
	// Skip the very tools we're trying to nudge — emitting a decision
	// proposal in response to a log_decision is silly recursion. This
	// includes confirm_proposals (plural, bulk accept/reject) alongside its
	// singular counterpart: both are in discipline.MutatingTools, and both
	// would otherwise trigger a redundant auto-decision draft in response
	// to a proposal confirmation.
	//
	// detect_completion_candidates, reconcile_dashboard and
	// closeout_session_check are also in discipline.MutatingTools, but only
	// so their writes count toward drift_count_24h visibility — that
	// classification is not a signal that a user decision happened, so they
	// must not trigger an auto-decision draft either.
	if tool == "log_decision" || tool == "confirm_plan" || tool == "confirm_proposal" || tool == "confirm_proposals" ||
		tool == "detect_completion_candidates" || tool == "reconcile_dashboard" || tool == "closeout_session_check" { // [SEC-196-01]
		return false
	}
	if !decisionProposerEnabled() {
		return false
	}
	return s.discipline != nil && s.proposal != nil && s.drafter != nil
}

// decisionProposerPayload is a package-local alias for the shared payload
// shape. The canonical type lives in internal/proposal/payload.go so the
// confirm_proposal materialise switch can decode it without a circular
// import (mcp -> proposal is allowed; proposal -> mcp would not be). The
// alias is kept so existing callers don't need to learn the new path.
type decisionProposerPayload = proposal.DecisionProposerPayload

// runDecisionProposer is the background-goroutine body extracted from
// decisionProposerMiddleware. It runs under context.Background() with a
// fresh timeout — never inheriting the request ctx — so the proposal
// survives request cancellation.
func (s *Server) runDecisionProposer(tool, argSummary, resultSummary, sessionID string, workspaceID *uuid.UUID) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn(
				"decisionProposerMiddleware: panic in background goroutine",
				"tool", tool,
				"panic", fmt.Sprintf("%v", r),
			)
		}
	}()
	bgCtx, cancel := context.WithTimeout(context.Background(), decisionProposerTimeout)
	defer cancel()

	// 1. Skip if user already logged a decision in the window.
	since := time.Now().Add(-decisionProposerWindow)
	times, dErr := s.discipline.RecentDecisionTimes(bgCtx, sessionID, since)
	if dErr != nil {
		slog.Warn("decisionProposerMiddleware: RecentDecisionTimes failed",
			"err", dErr, "session", sessionID, "tool", tool)
		return
	}
	if len(times) > 0 {
		return
	}

	// 2. Draft the proposal.
	draft, draftErr := s.drafter.Draft(bgCtx, ai.DecisionDraftInput{
		TriggerTool:   tool,
		ArgsSummary:   argSummary,
		ResultSummary: resultSummary,
	})
	if draftErr != nil {
		// Prompt-injection markers in the draft are a distinct security
		// signal — log at Warn with a stable key so the operator can
		// audit how often the model is being asked to echo injection
		// payloads. The Create is unconditionally skipped.
		if errors.Is(draftErr, ai.ErrInjectionDetected) {
			slog.Warn("decisionProposerMiddleware: dropping injection-tainted draft",
				"tool", tool, "session", sessionID)
			return
		}
		slog.Warn("decisionProposerMiddleware: drafter failed",
			"err", draftErr, "tool", tool)
		// [F1207-23] Provider failure (chain exhausted / timeout): stop calling
		// the provider for the cooldown period.
		pauseDecisionProposer(time.Now())
		return
	}
	if draft == nil || strings.TrimSpace(draft.Title) == "" {
		// Drafter intentionally declined (routine activity).
		return
	}

	// 3. Persist as a pending_proposals row.
	payload := decisionProposerPayload{
		Title:        draft.Title,
		Decision:     draft.Decision,
		Rationale:    draft.Rationale,
		Alternatives: draft.Alternatives,
		SessionID:    sessionID,
		TriggerTool:  tool,
	}
	body, mErr := json.Marshal(payload)
	if mErr != nil {
		slog.Warn("decisionProposerMiddleware: marshal payload failed",
			"err", mErr, "tool", tool)
		return
	}
	if _, cErr := s.proposal.Create(bgCtx, proposal.CreateParams{
		WorkspaceID: workspaceID,
		Type:        proposal.TypeDecision,
		Payload:     body,
		ProposedBy:  "wayneblacktea-auto-decision",
	}); cErr != nil {
		slog.Warn("decisionProposerMiddleware: insert pending_proposal failed",
			"err", cErr, "tool", tool, "session", sessionID)
		return
	}
	slog.Info(
		"decisionProposerMiddleware: proposal inserted",
		"tool", tool,
		"session", sessionID,
		"title_len", len(draft.Title),
	)
}

// decisionProposerMiddleware fires AFTER any mutating MCP tool call when no
// log_decision / confirm_plan happened in the last 15 minutes. It kicks off
// a background goroutine that drafts a decision via the LLM chain (Haiku)
// and writes a pending_proposals row (type='decision'). The user confirms
// or rejects via the existing /api/proposals flow.
//
// SAFETY:
//   - context.Background() with a 30 s timeout so the request ctx ending
//     does not abort the draft / insert.
//   - Errors are slog.Warn only — never fail the user-facing tool call.
//   - When discipline / drafter / proposal store is nil, the middleware is
//     a no-op (preserves SQLite mode + missing-LLM environments).
//   - Default ON; opt-out via WBT_DISABLE_AUTO_DECISIONS=1.
func (s *Server) decisionProposerMiddleware() server.ToolHandlerMiddleware {
	return func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcpmsg.CallToolRequest) (*mcpmsg.CallToolResult, error) {
			logDecisionProposerStartup()
			res, err := next(ctx, req)
			tool := req.Params.Name
			if !s.shouldRunDecisionProposer(res, err, tool) {
				return res, err
			}

			// [F1207-22] Routine operations never draft and never spend budget.
			args := req.GetArguments()
			if isRoutineDecisionTrigger(tool, args) {
				return res, err
			}
			// [F1207-23] Provider-failure cooldown.
			if decisionProposerPaused(time.Now()) {
				slog.Debug("decisionProposerMiddleware: failure cooldown active, skipping",
					"tool", tool)
				return res, err
			}

			// Rate-limit BEFORE the concurrency semaphore. Defends against
			// API budget drain from a looping agent (LLM04). Silent on the
			// response path; debug-level log so noisy callers leave a trail
			// but operators don't see warnings for ordinary throttling.
			if !tryAcquireDecisionProposerToken(time.Now()) {
				slog.Debug("decisionProposerMiddleware: rate limit reached, skipping",
					"tool", tool)
				return res, err
			}

			// Snapshot tool args + result here on the request goroutine
			// before the request context can be cancelled. Apply the redact
			// pass HERE (sync) so credential strings never reach the
			// background goroutine even if it races the LLM provider.
			//
			// Use json.Marshal (deterministic key ordering for map[string]any)
			// instead of fmt.Sprintf("%v", args) — %v on a map produces
			// non-deterministic key order, which makes the resulting prompt
			// (and any test fixtures) flaky. Truncate AFTER marshal so the
			// rune cap applies to the canonical JSON form.
			argSummary := redact.ForLLM(truncateRunes(marshalArgsDeterministic(args), mcpArgSummaryMaxRunes))
			resultSummary := redact.ForLLM(extractResultText(res, mcpResultSummaryMaxRunes))
			sessionID := s.sessionID
			workspaceID := s.workspaceID

			// Acquire a goroutine slot. Drop the proposal silently if all
			// slots are in flight — better than unbounded growth. The
			// goroutine MUST outlive the request ctx so the proposal
			// survives request-context cancellation; runDecisionProposer
			// builds its own context.Background-rooted ctx with a
			// dedicated timeout (see decisionProposerTimeout).
			select {
			case mcpDecisionProposerSem <- struct{}{}:
				go func() {
					defer func() { <-mcpDecisionProposerSem }()
					s.runDecisionProposer(tool, argSummary, resultSummary, sessionID, workspaceID)
				}()
			default:
				slog.Debug("decisionProposerMiddleware: goroutine cap reached, skipping",
					"tool", tool)
			}

			return res, err
		}
	}
}

// marshalArgsDeterministic serialises an MCP tool argument map for inclusion
// in the auto-log / auto-decision LLM prompt.
//
// Why not fmt.Sprintf("%v", args)? Go's default map printing is in
// non-deterministic key order, which makes test fixtures flaky and the
// downstream LLM prompt non-reproducible across calls with identical inputs.
// encoding/json sorts map[string]any keys, so the output is stable and the
// prompt is cache-key-stable for any future memoisation.
//
// On marshal failure (which should be impossible for the structured args we
// see from mcp-go, but is possible if a caller passes a non-marshalable type
// like a channel or func) we fall back to the legacy Sprintf path so we
// always produce SOMETHING for the auto-decision pipeline.
func marshalArgsDeterministic(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Sprintf("%v", args)
	}
	return string(b)
}
