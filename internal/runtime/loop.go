package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/worksession"
)

var (
	// ErrInvalidBudget means the budget given to RunLoop has a non-positive
	// MaxTurns or MaxDuration. RunLoop fails closed instead of running with no
	// limit. [F1124-32]
	ErrInvalidBudget = errors.New("runtime: invalid budget")
	// ErrBudgetExceeded means a run stopped because a budget dimension was
	// exceeded (distinct from ErrInvalidBudget).
	ErrBudgetExceeded = errors.New("runtime: budget exceeded")
	// ErrDuplicateCallGuard means a run stopped because the model returned the
	// same Output DuplicateCallThreshold times in a row. It is not a budget
	// error: it does not wrap ErrBudgetExceeded. [F1127-11]
	ErrDuplicateCallGuard = errors.New("runtime: duplicate call guard tripped")
	// ErrContextAssemblerRequired means RunLoop was called without
	// LoopOptions.ContextAssembler. The run fails before any model call: a
	// model must never answer without the context pack. [F1127-53]
	ErrContextAssemblerRequired = errors.New("runtime: context assembler is required")
)

// StatusCancelled means the caller's context was cancelled mid-run.
const StatusCancelled Status = "cancelled"

const (
	// FinishReasonCancelled means the caller's context was cancelled.
	FinishReasonCancelled FinishReason = "cancelled"
	// FinishReasonProviderDeadlineExceeded means a single model call outlived
	// LoopOptions.ProviderCallDeadline while the run itself was still in budget.
	FinishReasonProviderDeadlineExceeded FinishReason = "provider_deadline_exceeded"
	// FinishReasonDuplicateCallGuard means the model returned identical Output
	// DuplicateCallThreshold turns in a row.
	FinishReasonDuplicateCallGuard FinishReason = "duplicate_call_guard"
	// FinishReasonContextCompilerUnavailable means the run could not compile
	// its context pack (no assembler given), so no model call was made.
	FinishReasonContextCompilerUnavailable FinishReason = "context_compiler_unavailable"
	// FinishReasonToolUse marks a turn that asked for a tool call. It never ends
	// a run. [F1224-25]
	FinishReasonToolUse FinishReason = "tool_use"
	// FinishReasonApprovalRequired means a proposed write waits for the user,
	// so the model was not asked again. [F1224-302]
	FinishReasonApprovalRequired FinishReason = "approval_required"
)

const (
	// DefaultProviderCallDeadline is used when LoopOptions.ProviderCallDeadline is zero.
	DefaultProviderCallDeadline = 30 * time.Second
	// DefaultDuplicateCallThreshold is used when LoopOptions.DuplicateCallThreshold is zero.
	DefaultDuplicateCallThreshold = 3
)

// ErrorCode values stored in Run.ErrorCode.
const (
	errorCodeModel   = "model_error"
	errorCodeRefused = "model_refused" // [F1224-355]
)

// modelErrorCode is the Run.ErrorCode of a failed model call: a refusal has its
// own, everything else is a model error. [F1224-355]
func modelErrorCode(err error) string {
	var provErr *llm.Retryable
	if errors.As(err, &provErr) && provErr.Reason == llm.ReasonRefusal {
		return errorCodeRefused
	}
	return errorCodeModel
}

// LoopOptions carries optional loop behaviour.
type LoopOptions struct {
	// ProviderCallDeadline bounds one Generate call. Zero or negative means
	// DefaultProviderCallDeadline.
	ProviderCallDeadline time.Duration
	// DuplicateCallThreshold is how many consecutive byte-identical Output
	// values stop the run. Zero or negative means DefaultDuplicateCallThreshold.
	DuplicateCallThreshold int
	// WorkSessionStore is used once per run, at finalization, to look up the
	// active work session of the run's workspace and repo (slice 3f). nil skips
	// the whole attach step. [F1127-45]
	WorkSessionStore worksession.StoreIface
	// ContextAssembler compiles the context pack of every run. Required: nil
	// fails the run with ErrContextAssemblerRequired before any Generate call.
	// [F1127-53]
	ContextAssembler *contextpack.Assembler
	// Capabilities, when set, offers its capabilities to the model as tools and
	// runs the calls it asks for. nil offers no tools. [F1224-25]
	Capabilities CapabilityInvoker
}

// CapabilityInvoker is the Capability Gateway as the loop sees it;
// *capability.Gateway satisfies it. [F1224-25]
type CapabilityInvoker interface {
	Declarations() []capability.Declaration
	Invoke(ctx context.Context, inv capability.Invocation) capability.Outcome
}

// resolve returns the effective per-call deadline and duplicate threshold,
// replacing zero (or negative) values with the defaults.
func (o LoopOptions) resolve() (callDeadline time.Duration, dupThreshold int) {
	callDeadline, dupThreshold = o.ProviderCallDeadline, o.DuplicateCallThreshold
	if callDeadline <= 0 {
		callDeadline = DefaultProviderCallDeadline
	}
	if dupThreshold <= 0 {
		dupThreshold = DefaultDuplicateCallThreshold
	}
	return callDeadline, dupThreshold
}

// GenerateRequest is what the loop sends to a ModelCaller.
type GenerateRequest struct {
	ContextDigest string
	// ContextPack is the pack compiled once at run start and neutralised by
	// contextpack.NeutralizeForModel before the digest is taken, Objective
	// included (compileContext); sent on every turn. [F1127-52] [F1204-02]
	// [PR217 SEC217-03]
	ContextPack *contextpack.Pack
	PriorTurns  []Turn
	// History is the conversation so far, normalised by RunLoop
	// (normalizeHistory) and passed unchanged to every call. [F1209-16]
	History []ChatMessage
	// RemainingCostMicroUSD is the cost budget left for this call:
	// MaxCostMicroUSD minus what earlier turns spent, clamped to at least 1
	// because 0 means "no cost limit" to the router. 0 when the run has no cost
	// cap. [F1209-16] [F1209-24]
	RemainingCostMicroUSD int64
	// Tools are the tools the model may call on this turn. [F1224-25]
	Tools []llm.ToolDef
	// Observations are the results of earlier tool calls, oldest first.
	Observations []Observation
	// Persona is how the reply should be written. nil means the defaults.
	// [F1224-370]
	Persona *PersonaSettings
	// Image is RunParams.Image, on every turn. [F1224-538]
	Image *llm.Image
}

// ChatMessage is one prior conversation message. [F1209-16]
type ChatMessage struct {
	Role    string
	Content string
}

// History limits, a design value from spec sprint-talk-b (SA), enforced by
// RunLoop through normalizeHistory before the first call. [F1209-16]
const (
	MaxHistoryMessages     = 10
	MaxHistoryMessageRunes = 2000
	MaxHistoryTotalRunes   = 8000
)

// ChatMessage.Role values accepted by normalizeHistory. [F1209-23]
const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// ErrInvalidHistory is returned when RunParams.History fails normalisation.
// [F1209-16]
var ErrInvalidHistory = errors.New("runtime: invalid history")

// GenerateResponse is what a ModelCaller returns. An empty FinishReason means
// the model has not signalled stop yet.
type GenerateResponse struct {
	Output             string
	FinishReason       FinishReason
	HadCapabilityWrite bool
	// RawReasoning is raw internal reasoning text a provider may return. Single
	// producer, zero consumers by design: RunLoop never reads it, so it can never
	// reach a persisted or logged surface. Do not "clean up" this seemingly
	// unused field or start forwarding it. [F1127-13]
	RawReasoning string
	// Usage and cost, filled by a real ModelCaller; zero from the fixed
	// placeholder. [F1209-16]
	CostMicroUSD int64
	Provider     string
	Model        string
	InputTokens  int
	OutputTokens int
	// Intents are the tool calls the model asked for. [F1224-25]
	Intents []Intent
	// Perception is the fields of a reply about a picture, nil without one. In
	// memory only. [F1224-582]
	Perception *perception.Report
}

// ModelCaller produces one model turn.
type ModelCaller interface {
	Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error)
}

// fixedResponseModelCaller always returns the same canned response. It is the
// test seam; production uses RouterModelCaller.
type fixedResponseModelCaller struct {
	Response GenerateResponse
	Err      error
}

func (f fixedResponseModelCaller) Generate(_ context.Context, _ GenerateRequest) (GenerateResponse, error) {
	return f.Response, f.Err
}

func sha256Digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(h[:])
}

// compileContext assembles the run's context pack through the real Assembler
// and returns it with its digest (see digestItems). assembler MUST be non-nil:
// RunLoop checks that before calling. Assemble itself never fails (a failing
// port becomes a Pack warning), so the only real error left is a JSON failure
// of the items. [F1127-52]
func compileContext(
	ctx context.Context, assembler *contextpack.Assembler, p RunParams,
) (*contextpack.Pack, string, error) {
	// [F1224-557] A deep analysis run is full whatever the caller asked for.
	profile := p.ContextProfile
	if p.Trigger.Type == triggerDeepAnalysis {
		profile = contextpack.ProfileFull
	}
	pack, err := assembler.Assemble(ctx, contextpack.Request{
		Profile:      profile,
		Objective:    p.Objective,
		RepoName:     p.RepoName,
		ProjectID:    p.ProjectID,
		TaskID:       p.TaskID,
		BranchName:   p.BranchName,
		FilesTouched: p.FilesTouched,
	})
	if err != nil {
		return nil, "", fmt.Errorf("runtime: assemble context: %w", err)
	}
	// [F1204-02] Stored text must be neutralised before the model sees it, and
	// the digest is evidence of what the model saw, so neutralise first.
	pack = contextpack.NeutralizeForModel(pack)
	// [F1204-06] NeutralizeForModel leaves Objective alone because an MCP objective is the
	// caller's own goal from the same call. A runtime objective can come from an
	// event or a delegated analysis instead, so it is neutralised here.
	pack.Objective = safetext.NeutralizeBoundaryMarkers(pack.Objective) // [PR217 SEC217-03]
	digest, err := digestItems(pack.Items)
	if err != nil {
		return nil, "", err
	}
	return pack, digest, nil
}

// digestItems returns "sha256:" + sha256 of the JSON of items. It is evidence
// of exactly what this run sent to the model, time-derived fields included
// (ProvenanceInfo.Stale, the "recent" provenance flag and the score it adds),
// so two runs over the same stored rows can get different digests.
// NEVER compare it across runs to decide whether content changed; add a
// separate content hash if that is ever needed. [F1127-52] [PR217 R1-M2]
func digestItems(items []contextpack.Item) (string, error) {
	raw, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("runtime: marshal context items: %w", err)
	}
	h := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(h[:]), nil
}

// normalizeHistory validates and bounds the conversation history before any
// model sees it. [F1209-23]
//  1. Any Role other than exactly "user" or "assistant" (case-sensitive, empty
//     included) rejects the whole run with ErrInvalidHistory (fail closed).
//  2. Messages whose Content is only whitespace are dropped.
//  3. Every Content is boundary-marker neutralised (like Objective), then cut
//     to MaxHistoryMessageRunes runes with a trailing "…".
//  4. More than MaxHistoryMessages messages: the oldest are dropped.
//  5. Total runes above MaxHistoryTotalRunes: whole messages are dropped from
//     the oldest; the newest message is always kept.
//
// ContextDigest covers only the pack items, not History, so run.ContextDigest
// is not evidence of everything the model saw. Accepted by spec sprint-talk-b
// (Risk flags).
func normalizeHistory(h []ChatMessage) ([]ChatMessage, error) {
	for i, m := range h {
		if m.Role != roleUser && m.Role != roleAssistant {
			return nil, fmt.Errorf("%w: message %d has an unsupported role", ErrInvalidHistory, i)
		}
	}
	out := make([]ChatMessage, 0, len(h))
	for _, m := range h {
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		c := safetext.NeutralizeBoundaryMarkers(m.Content)
		if r := []rune(c); len(r) > MaxHistoryMessageRunes {
			c = string(r[:MaxHistoryMessageRunes]) + "…"
		}
		out = append(out, ChatMessage{Role: m.Role, Content: c})
	}
	if len(out) > MaxHistoryMessages {
		out = out[len(out)-MaxHistoryMessages:]
	}
	total := 0
	for _, m := range out {
		total += utf8.RuneCountInString(m.Content)
	}
	for len(out) > 1 && total > MaxHistoryTotalRunes {
		total -= utf8.RuneCountInString(out[0].Content)
		out = out[1:]
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// classifyGenerateFailure turns a failed Generate call into the run's terminal
// status, finish reason and error. The order is fixed because the run deadline
// and the per-call deadline are both context.DeadlineExceeded and only the
// owning context tells them apart: (a) caller cancellation, (b) run
// MaxDuration, (c) this call's deadline only, (d) any other model error.
// modelErr is true only for (d), the one case that sets Run.ErrorCode.
// callErr is callCtx.Err() read before callCtx was cancelled.
func classifyGenerateFailure(
	origCtx, runCtx context.Context, callErr, genErr error, seq int, callDeadline time.Duration,
) (status Status, reason FinishReason, modelErr bool, err error) {
	switch {
	case origCtx.Err() != nil: // [F1127-15] (a) cancel wins over any timeout
		return StatusCancelled, FinishReasonCancelled, false,
			fmt.Errorf("runtime: generate turn %d cancelled: %w", seq, origCtx.Err())
	case errors.Is(runCtx.Err(), context.DeadlineExceeded): // (b) run MaxDuration
		return StatusFailed, FinishReasonMaxDuration, false,
			fmt.Errorf("%w: %s: %w", ErrBudgetExceeded, FinishReasonMaxDuration, runCtx.Err())
	case errors.Is(callErr, context.DeadlineExceeded): // [F1127-12] (c) this call only
		return StatusFailed, FinishReasonProviderDeadlineExceeded, false,
			fmt.Errorf("runtime: generate turn %d exceeded provider deadline %s: %w", seq, callDeadline, callErr)
	default: // (d) model error
		return StatusFailed, "", true, fmt.Errorf("runtime: generate turn %d: %w", seq, genErr)
	}
}

// shouldAttachWorkSession reports whether a run is tied to the active work
// session: only a run that had a capability write qualifies, and only when the
// lookup found an active session. A pure Q&A run is never attached, whatever
// the session state. Pure: no context, no I/O. [F1127-40]
func shouldAttachWorkSession(hadCapabilityWrite bool, active *worksession.ActiveSessionResult) bool {
	return hadCapabilityWrite && active != nil && active.Active
}

// attachLookupTimeout bounds the work-session lookup at finalization. The
// lookup runs after runTurns, outside MaxDuration, so without its own bound a
// hung store would keep RunLoop from returning. A var so tests can shorten it.
// [F1127-46]
var attachLookupTimeout = 5 * time.Second

// attachWorkSession sets run.WorkSessionID from the active work session of the
// run's workspace and repo. It is best-effort: any GetActive error (including
// worksession.ErrNotFound) means no attach and never touches Status,
// FinishReason or the caller's error. ctx is the caller's original context, not
// the run-deadline context, which may have just expired. Its values are kept
// but its cancellation is not: a caller-cancelled run that wrote still attaches
// ([F1127-43] whatever Status), so attachLookupTimeout is the only bound on the
// lookup. [F1127-41] [PR217 R1-M1]
func attachWorkSession(ctx context.Context, run *Run, p RunParams, opts LoopOptions) {
	// [F1127-45] No store or no repo: nothing to look up.
	if opts.WorkSessionStore == nil || p.RepoName == "" {
		return
	}
	workspaceID := uuid.Nil // [F1127-41] legacy runs without a workspace
	if p.WorkspaceID != nil {
		workspaceID = *p.WorkspaceID
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attachLookupTimeout) // [F1127-46]
	defer cancel()
	active, err := opts.WorkSessionStore.GetActive(lctx, workspaceID, p.RepoName)
	if err != nil { // [F1127-44] a failed side lookup never fails the run
		// [F1127-47] ErrNotFound just means no active session; anything else is
		// a store problem worth seeing, since the run silently stays unattached.
		if !errors.Is(err, worksession.ErrNotFound) {
			slog.Warn("runtime: work session lookup failed, run not attached",
				"run_id", run.ID, "repo", p.RepoName, "error", err)
		}
		return
	}
	// [F1127-42] Active with no Session row cannot be attached.
	if shouldAttachWorkSession(run.HadCapabilityWrite, active) && active.Session != nil {
		run.WorkSessionID = &active.Session.ID
	}
}

// RunLoop runs the minimal interactive loop: validate budget, compile context,
// then call the model once per turn until it signals stop, a safeguard trips,
// or the budget is exceeded.
//
// [F1124-32] A budget with MaxTurns <= 0 or MaxDuration <= 0 is rejected
// before compileContext and before any Generate call. MaxToolCalls <= 0 is not
// rejected (tool calls unevaluated). This is deliberately different from
// Budget.CheckExceeded, where <= 0 disables a dimension; do not unify the two.
//
// [F1209-24] MaxCostMicroUSD > 0 is enforced: runTurns adds each successful
// turn's CostMicroUSD (negative counts as 0) and judges the total before the
// next turn. MaxCostMicroUSD == 0 means no cost cap.
//
// Context handling: origCtx is the caller's context. The whole run is bounded
// by runCtx = WithTimeout(origCtx, MaxDuration), and each Generate call by
// callCtx = WithTimeout(runCtx, ProviderCallDeadline), so a blocked model call
// is interrupted [F1127-14]. When Generate fails the cause is classified in a
// fixed order, because the run and call deadlines are both
// context.DeadlineExceeded and only the owning context tells them apart:
// caller cancellation (StatusCancelled) > run MaxDuration
// (FinishReasonMaxDuration) > single-call deadline
// (FinishReasonProviderDeadlineExceeded) > any other model error. Only that
// last case sets Run.ErrorCode; every loop-decided termination leaves it empty
// and is told apart by FinishReason.
//
// [F1127-43] On the way out, a run that had a capability write gets
// Run.WorkSessionID set to the active work session of its workspace and repo
// (see attachWorkSession), whatever Status it ended in. The start-up rejection
// paths and the missing-assembler path do not attach: no turn ran, so there
// can be no capability write.
//
// [F1127-53] The two start-up rejections are checked first and return Run{}.
// Only after them is opts.ContextAssembler checked; nil returns a created,
// failed Run (FinishReasonContextCompilerUnavailable, ErrorCode empty) wrapping
// ErrContextAssemblerRequired, with no Generate call. The context pack is
// compiled with runCtx, so MaxDuration bounds it, and goes into every turn's
// GenerateRequest. [F1127-52]
//
// With opts.Capabilities set, every turn but the last one MaxTurns allows
// offers the declared tools, so the model always gets a turn to answer in text.
// A response with Intents on such a turn does not end the run and leaves
// FinalOutput alone: the first intent is invoked (with runCtx), the others are
// not run, and the outcome is fed to the next turn as an Observation.
// [F1224-25] [F1224-29] The duplicate guard keys such a turn on the capability
// name and canonical arguments instead of Output: a call repeated right after
// its own result is not invoked again, and the rest of the run offers no tools,
// so the model answers from the results it has. [F1224-26] [F1224-239]
func RunLoop(origCtx context.Context, caller ModelCaller, p RunParams, opts LoopOptions) (Run, error) {
	if p.Budget.MaxTurns <= 0 || p.Budget.MaxDuration <= 0 {
		return Run{}, fmt.Errorf("%w: MaxTurns=%d MaxDuration=%s must both be positive",
			ErrInvalidBudget, p.Budget.MaxTurns, p.Budget.MaxDuration)
	}
	// [F1127-53] After the two rejections above, before any work: no assembler,
	// no model call.
	if opts.ContextAssembler == nil {
		now := time.Now()
		return Run{
			ID:                uuid.New(),
			WorkspaceID:       p.WorkspaceID,
			Trigger:           p.Trigger,
			Principal:         p.Principal,
			PresenceSessionID: p.PresenceSessionID,
			Status:            StatusFailed,
			Budget:            p.Budget,
			FinishReason:      FinishReasonContextCompilerUnavailable,
			StartedAt:         now,
			FinishedAt:        &now,
		}, fmt.Errorf("runtime: run not started: %w", ErrContextAssemblerRequired)
	}

	// [F1209-23] After the start-up rejections, before any context work: a bad
	// history role fails the whole run with no model call.
	history, herr := normalizeHistory(p.History)
	if herr != nil {
		return Run{}, herr
	}

	callDeadline, dupThreshold := opts.resolve()

	// [F1127-14] runCtx makes MaxDuration interrupt a blocked Generate.
	runCtx, cancel := context.WithTimeout(origCtx, p.Budget.MaxDuration)
	defer cancel()

	start := time.Now()
	// [F1127-52] runCtx, not origCtx: MaxDuration bounds the context compile.
	pack, digest, cerr := compileContext(runCtx, opts.ContextAssembler, p)
	compiledAt := time.Now() // [F1223-45] set on both paths below
	if cerr != nil {
		now := time.Now()
		return Run{
			ID:                uuid.New(),
			WorkspaceID:       p.WorkspaceID,
			Trigger:           p.Trigger,
			Principal:         p.Principal,
			PresenceSessionID: p.PresenceSessionID,
			Status:            StatusFailed,
			Budget:            p.Budget,
			FinishReason:      FinishReasonContextCompilerUnavailable,
			StartedAt:         start,
			ContextCompiledAt: compiledAt,
			FinishedAt:        &now,
		}, cerr
	}
	run := Run{
		ID:                uuid.New(),
		WorkspaceID:       p.WorkspaceID,
		Trigger:           p.Trigger,
		Principal:         p.Principal,
		PresenceSessionID: p.PresenceSessionID,
		Status:            StatusRunning,
		Budget:            p.Budget,
		ContextDigest:     digest,
		StartedAt:         start,
		ContextCompiledAt: compiledAt,
	}
	// [F1224-559] How much context each run sends: sizes only, never content.
	slog.Info("runtime: context compiled", "run_id", run.ID,
		"budget_chars", pack.BudgetChars, "used_chars", pack.UsedChars, "items", len(pack.Items))

	// [F1224-539] A run with a picture offers no tools: words in the picture
	// must not be able to change anything.
	tools := toolDefs(opts.Capabilities) // [F1224-25] read once per run
	if p.Image != nil {
		tools = nil
	}

	// [F1127-43] The single finalization point: every created-Run termination
	// below comes back through runTurns, so attach runs exactly once and no
	// return point inside the loop can miss it. The two start-up rejections
	// above return before this point on purpose and never look up a session.
	run, err := runTurns(origCtx, runCtx, caller, run, loopTiming{
		start: start, callDeadline: callDeadline, dupThreshold: dupThreshold, pack: pack, history: history,
		caps: opts.Capabilities, tools: tools, image: p.Image,
	})
	attachWorkSession(origCtx, &run, p, opts)
	return run, err
}

// remainingCost is the cost budget left for the next call. 0 = no cap. A cap
// that is already spent still returns 1, never 0: the router reads 0 as "no
// cost limit". [F1209-24]
func remainingCost(maxCost, spent int64) int64 {
	if maxCost <= 0 {
		return 0
	}
	return max(maxCost-spent, 1)
}

// loopTiming groups the per-run clock values runTurns needs.
type loopTiming struct {
	start        time.Time
	callDeadline time.Duration
	dupThreshold int
	pack         *contextpack.Pack
	history      []ChatMessage // normalised by normalizeHistory [F1209-23]
	caps         CapabilityInvoker
	tools        []llm.ToolDef
	image        *llm.Image
}

// toolsFor returns the tools offered on turn seq: none on the last turn
// maxTurns allows. [F1224-29]
func (tm loopTiming) toolsFor(seq, maxTurns int) []llm.ToolDef {
	if seq >= maxTurns {
		return nil
	}
	return tm.tools
}

// runTurns is the turn loop of RunLoop: it runs turns until the model signals
// stop, a safeguard trips, the run is cancelled or the budget is exceeded, and
// returns the finished Run with the termination error. It never attaches a work
// session; RunLoop does that once on the way out. [F1127-43]
func runTurns(
	origCtx, runCtx context.Context, caller ModelCaller, run Run, tm loopTiming,
) (Run, error) {
	start, callDeadline, dupThreshold := tm.start, tm.callDeadline, tm.dupThreshold

	finish := func(status Status, reason FinishReason) {
		now := time.Now()
		run.Status = status
		run.FinishReason = reason
		run.FinishedAt = &now
	}

	var (
		guard        dupGuard
		observations []Observation
		spent        int64 // [F1209-24] micro-USD spent by the turns so far
	)

	for seq := 1; ; seq++ {
		// [F1127-10] Caller cancellation is checked before the budget so a
		// cancelled run is never reported as a budget failure.
		if cerr := origCtx.Err(); cerr != nil {
			finish(StatusCancelled, FinishReasonCancelled)
			return run, fmt.Errorf("runtime: run cancelled before turn %d: %w", seq, cerr)
		}
		// [F1124-31] Judge the budget before the turn starts, with the
		// sequence number of the turn about to run (first turn = 1).
		if exceeded, reason := run.Budget.CheckExceeded(
			Elapsed{Turns: seq, Duration: time.Since(start), CostMicroUSD: spent}); exceeded {
			finish(StatusFailed, reason)
			return run, fmt.Errorf("%w: %s", ErrBudgetExceeded, reason)
		}

		turnStart := time.Now()
		tools := tm.toolsFor(seq, run.Budget.MaxTurns)
		callCtx, ccancel := context.WithTimeout(runCtx, callDeadline)
		resp, err := caller.Generate(callCtx, GenerateRequest{
			ContextDigest: run.ContextDigest,
			ContextPack:   tm.pack,
			PriorTurns:    run.Turns,
			History:       tm.history,
			// [F1209-24]
			RemainingCostMicroUSD: remainingCost(run.Budget.MaxCostMicroUSD, spent),
			Tools:                 tools,
			Observations:          observations,
			Image:                 tm.image,
		})
		callErr := callCtx.Err() // read before ccancel, which sets Canceled
		ccancel()
		if err != nil {
			status, reason, modelErr, ferr := classifyGenerateFailure(origCtx, runCtx, callErr, err, seq, callDeadline)
			if modelErr {
				run.ErrorCode = modelErrorCode(err)
			}
			finish(status, reason)
			return run, ferr
		}

		turnEnd := time.Now()
		spent += max(resp.CostMicroUSD, 0) // [F1209-24] a negative cost never lowers the total
		// [F1224-25] Intents count only on a turn that offered tools.
		intentTurn := len(tools) > 0 && len(resp.Intents) > 0
		turnReason := resp.FinishReason
		if intentTurn {
			turnReason = FinishReasonToolUse
		}
		turnID := uuid.New()
		run.Turns = append(run.Turns, Turn{
			ID:            turnID,
			RunID:         run.ID,
			Sequence:      seq,
			ModelProvider: resp.Provider, // [F1209-24]
			ModelID:       resp.Model,
			InputDigest:   run.ContextDigest,
			OutputDigest:  sha256Digest(resp.Output),
			StartedAt:     turnStart,
			FinishedAt:    &turnEnd,
			FinishReason:  turnReason,
		})
		run.HadCapabilityWrite = run.HadCapabilityWrite || resp.HadCapabilityWrite

		// [F1127-13] resp.RawReasoning is deliberately never read here: it is
		// not copied into Turn, Run, an error or a log record.

		if intentTurn {
			// [F1224-26] [F1224-239] Judged before invoking, so the repeat never
			// runs. The result is already in observations: ask without tools.
			if guard.observe(intentKey(resp.Intents[0])) > 1 {
				tm.tools = nil
				continue
			}
			// [F1224-502] The caller may have stopped the run while the model was
			// answering: nothing is called for it any more.
			if cerr := origCtx.Err(); cerr != nil {
				finish(StatusCancelled, FinishReasonCancelled)
				return run, fmt.Errorf("runtime: run cancelled before the call of turn %d: %w", seq, cerr)
			}
			observations = invokeIntent(runCtx, tm.caps, &run, seq, turnID, resp.Intents, observations)
			// [F1224-302] A proposal ends the run: the model gets no turn in
			// which to claim the write happened or to propose more.
			if sentence, waiting := awaitingApproval(run); waiting {
				run.FinalOutput = sentence
				finish(StatusCompleted, FinishReasonApprovalRequired)
				return run, nil
			}
			continue
		}

		// [F1124-30] Carry the model output forward as the user-visible answer.
		run.FinalOutput = resp.Output
		run.Perception = resp.Perception // [F1224-582]

		if resp.FinishReason != "" {
			finish(StatusCompleted, resp.FinishReason)
			return run, nil
		}

		// [F1127-11] Duplicate-call guard: dupThreshold consecutive identical
		// outputs mean a stuck loop; stop before MaxTurns would.
		if dupRun := guard.observe(outputKeyPrefix + resp.Output); dupRun >= dupThreshold {
			finish(StatusFailed, FinishReasonDuplicateCallGuard)
			return run, fmt.Errorf("%w: %d consecutive identical outputs", ErrDuplicateCallGuard, dupRun)
		}
	}
}
