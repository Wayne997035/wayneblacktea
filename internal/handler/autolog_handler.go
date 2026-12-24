package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// errProposalPayloadOversize is the sentinel returned by enqueueTaskProposal
// when the marshalled payload exceeds proposal.MaxTaskPayloadBytes. Callers
// MUST treat it as a "skipped, no-op" and never bubble it up to a user-facing
// error response — the cap is a defensive limit, not a real failure.
var errProposalPayloadOversize = errors.New("auto-create task: payload exceeds size cap")

const autoHandoffPrefix = "Auto-handoff:"

const autologBodyLimit = 64 * 1024 // 64 KB

const (
	maxActorLen                 = 200
	maxActionLen                = 200
	maxNotesLen                 = 2000
	maxAutoHandoffMessageBytes  = 8 * 1024
	untrustedTranscriptBeginFmt = "[BEGIN UNTRUSTED message %d]\n"
	untrustedTranscriptEnd      = "\n[END UNTRUSTED]"
)

// classifySem caps concurrent classifier goroutines to prevent goroutine accumulation
// when /api/activity receives bursts of requests.
var classifySem = make(chan struct{}, 20)

// classifyMaxPerDay caps the classifier calls /api/activity starts per UTC
// calendar day, so a client that keeps sending activity cannot drain the
// provider's daily quota. [F1224-220] The count lives in memory and a restart
// clears it.
const classifyMaxPerDay = 50

var classifyDaily struct {
	mu    sync.Mutex
	day   string // UTC date (2006-01-02) that count belongs to
	count int    // calls admitted on day
}

// tryAcquireDailyClassify takes one of the calls left for now's UTC day and
// reports whether there was one. Concurrency-safe.
func tryAcquireDailyClassify(now time.Time) bool {
	classifyDaily.mu.Lock()
	defer classifyDaily.mu.Unlock()
	if today := now.UTC().Format(time.DateOnly); classifyDaily.day != today {
		classifyDaily.day = today
		classifyDaily.count = 0
	}
	if classifyDaily.count >= classifyMaxPerDay {
		return false
	}
	classifyDaily.count++
	return true
}

// maxTranscriptMessages caps the number of messages accepted from callers.
const maxTranscriptMessages = 100

// transcriptSummarizer is the narrow interface AutologHandler needs from the AI package.
// *ai.Summarizer satisfies this interface.
type transcriptSummarizer interface {
	Summarize(ctx context.Context, transcript []ai.Message) ai.SummaryResult
}

// AutologHandler handles the /api/activity and /api/auto-handoff endpoints.
type AutologHandler struct {
	gtd        autologGTDStore
	sess       autologSessionStore
	decision   autologDecisionStore
	summarizer transcriptSummarizer
	classifier activityClassifier
	// proposalStore is the optional gate that converts IsTask=true classifier
	// verdicts into TypeTask proposals (user-reviewed) instead of direct task
	// rows. nil = legacy direct-create path (kept for the few call sites that
	// do not yet wire the proposal store, e.g. unit tests that don't exercise
	// auto-capture). When non-nil the autoCreateTask routes via Create.
	proposalStore autologProposalStore
}

// NewAutologHandler creates an AutologHandler.
// sum may be nil — when nil, AI enrichment is disabled and the handler falls back
// to the mechanical "Auto-handoff: in_progress=[...]" summary.
// classifier is wired when CLAUDE_API_KEY is set; nil disables auto-classification of follow-up tasks.
func NewAutologHandler(
	g autologGTDStore,
	s autologSessionStore,
	d autologDecisionStore,
	sum *ai.Summarizer,
) *AutologHandler {
	var ts transcriptSummarizer
	if sum != nil {
		ts = sum
	}
	return &AutologHandler{gtd: g, sess: s, decision: d, summarizer: ts}
}

// NewAutologHandlerWithClassifier creates an AutologHandler with both summarizer and classifier.
// Used by main.go when CLAUDE_API_KEY is configured; clf may be nil to disable auto-capture.
func NewAutologHandlerWithClassifier(
	g autologGTDStore,
	s autologSessionStore,
	d autologDecisionStore,
	sum *ai.Summarizer,
	clf *ai.ActivityClassifier,
) *AutologHandler {
	h := NewAutologHandler(g, s, d, sum)
	if clf != nil {
		h.classifier = clf
	}
	return h
}

// NewAutologHandlerWithClassifierAndProposal extends NewAutologHandlerWithClassifier
// by also wiring the proposal store. When proposalStore is non-nil, IsTask=true
// classifier verdicts go through the TypeTask proposal queue for user review
// (TASK 2 of feature/gtd-enforce-server-side); when nil the legacy direct-task
// path is preserved so existing callers / tests are unaffected.
func NewAutologHandlerWithClassifierAndProposal(
	g autologGTDStore,
	s autologSessionStore,
	d autologDecisionStore,
	sum *ai.Summarizer,
	clf *ai.ActivityClassifier,
	proposalStore autologProposalStore,
) *AutologHandler {
	h := NewAutologHandlerWithClassifier(g, s, d, sum, clf)
	if proposalStore != nil {
		h.proposalStore = proposalStore
	}
	return h
}

type logActivityRequest struct {
	Actor     string     `json:"actor"`
	Action    string     `json:"action"`
	Notes     string     `json:"notes"`
	ProjectID *uuid.UUID `json:"project_id"`
}

// LogActivity handles POST /api/activity.
func (h *AutologHandler) LogActivity(c echo.Context) error {
	body := io.LimitReader(c.Request().Body, autologBodyLimit)

	var req logActivityRequest
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if runes := []rune(req.Actor); len(runes) > maxActorLen {
		req.Actor = string(runes[:maxActorLen])
	}
	if runes := []rune(req.Action); len(runes) > maxActionLen {
		req.Action = string(runes[:maxActionLen])
	}
	if runes := []rune(req.Notes); len(runes) > maxNotesLen {
		req.Notes = string(runes[:maxNotesLen])
	}
	req.Actor = sanitize.Notes(req.Actor)
	req.Action = sanitize.Notes(req.Action)
	req.Notes = sanitize.Notes(req.Notes)
	if req.Actor == "" || req.Action == "" {
		return c.JSON(http.StatusBadRequest, errResp("actor and action are required"))
	}

	if err := h.gtd.LogActivity(c.Request().Context(), req.Actor, req.Action, req.ProjectID, req.Notes); err != nil {
		if errors.Is(err, gtd.ErrReservedAction) {
			return c.JSON(http.StatusBadRequest, errResp(err.Error()))
		}
		c.Logger().Errorf("LogActivity: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}

	if h.classifier != nil {
		h.maybeClassifyAsync(req.Actor, req.Action, req.Notes)
	}

	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// maybeClassifyAsync tries to acquire classifySem and, if successful, spawns a goroutine
// that classifies the activity and proposes or creates any follow-up task.
// When the semaphore is full or the day's cap is used up it logs a warning and
// returns immediately without blocking.
func (h *AutologHandler) maybeClassifyAsync(actor, action, notes string) {
	select {
	case classifySem <- struct{}{}:
		// [F1224-220] Counted after the slot is taken, so a call refused for
		// lack of a slot does not use up the day.
		if !tryAcquireDailyClassify(time.Now()) {
			<-classifySem
			slog.Warn("auto-classify: daily limit reached, skipping", "actor_len", len(actor))
			return
		}
		go func() {
			defer func() { <-classifySem }()
			// Redact credential-shape patterns from `notes` BEFORE the classifier
			// call — symmetry with the MCP twin (internal/mcp/middleware_classify.go)
			// which redacts upstream too. redact.ForLLM is idempotent so the
			// downstream auto-accept / proposal path re-redact (lines ~451 below)
			// is a safe no-op (defence-in-depth).
			redactedNotes := redact.ForLLM(notes)
			result := h.classifier.Classify(context.Background(), actor, action, redactedNotes)
			// [F1208-62] result.IsDecision is deliberately ignored: automation never
			// writes decisions directly and this HTTP path has no drafter
			// (decision 6a0c8d60).
			if result.IsTask && result.TaskTitle != "" {
				bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := h.autoCreateTaskFromClassifier(
					bgCtx, result.TaskTitle, actor, action, redactedNotes,
					result.Rationale, result.Confidence,
				); err != nil {
					slog.Warn("auto-task classify: enqueue/create failed", "err", err)
				}
			}
		}()
	default:
		// [F1213-67] length only: actor is HTTP free text.
		slog.Warn("auto-classify: goroutine cap reached, skipping", "actor_len", len(actor))
	}
}

// autoHandoffRequest is the optional request body for POST /api/auto-handoff.
type autoHandoffRequest struct {
	Transcript []ai.Message `json:"transcript,omitempty"`
}

// AutoHandoff handles POST /api/auto-handoff.
// It reads in-progress tasks and recent decisions, then creates a session handoff row.
// When a transcript is provided and a summarizer is configured, the handoff includes
// an AI-generated summary; summarizer tasks are created, decisions are not persisted.
func (h *AutologHandler) AutoHandoff(c echo.Context) error {
	ctx := c.Request().Context()

	// Decode optional body. Failures are silently ignored — empty body = mechanical fallback.
	var req autoHandoffRequest
	_ = json.NewDecoder(io.LimitReader(c.Request().Body, autologBodyLimit)).Decode(&req)
	if len(req.Transcript) > maxTranscriptMessages {
		req.Transcript = req.Transcript[len(req.Transcript)-maxTranscriptMessages:]
	}
	if err := prepareAutoHandoffTranscript(req.Transcript); err != nil {
		return c.JSON(http.StatusBadRequest, errResp(err.Error()))
	}

	mechanicalIntent, err := h.buildMechanicalIntent(ctx)
	if err != nil {
		c.Logger().Errorf("AutoHandoff: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}

	contextSummary := h.enrichSummary(ctx, c, mechanicalIntent, req.Transcript)

	// Resolve any existing auto-generated unresolved handoff so there is at
	// most one at a time (Stop hook can fire multiple times per session).
	if existing, latestErr := h.sess.LatestHandoff(ctx); latestErr == nil &&
		existing != nil && strings.HasPrefix(existing.Intent, autoHandoffPrefix) {
		_ = h.sess.Resolve(ctx, existing.ID)
	}

	handoff, err := h.sess.SetHandoff(ctx, session.HandoffParams{
		Intent:         mechanicalIntent,
		ContextSummary: contextSummary,
	})
	if err != nil {
		if errors.Is(err, sanitize.ErrTagNoise) {
			// [F1213-44] the error's near "..." excerpt is a slice of the model
			// output. SetHandoff validates Intent (which carries task titles)
			// before ContextSummary, so the fragment may sit in either; log a
			// fixed sentence naming both instead.
			c.Logger().Error("AutoHandoff SetHandoff: rejected tool-call fragment in intent or summary")
		} else {
			c.Logger().Errorf("AutoHandoff SetHandoff: %v", err)
		}
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, map[string]string{
		"status":     "ok",
		"handoff_id": handoff.ID.String(),
	})
}

func prepareAutoHandoffTranscript(transcript []ai.Message) error {
	for i := range transcript {
		msg := &transcript[i]
		switch msg.Role {
		case "user", "assistant":
		default:
			return fmt.Errorf("invalid transcript role")
		}
		if len([]byte(msg.Content)) > maxAutoHandoffMessageBytes {
			return fmt.Errorf("transcript message too large")
		}
		// [F1213-65] The size check above looks at the raw content; neutralising
		// forged UNTRUSTED markers comes after it and before the real fence is
		// added.
		// [F1214-02] Redact first, then neutralise: redaction can complete a
		// marker ("[END UNTRUSTED" + token becomes "[END UNTRUSTED[REDACTED:...]",
		// and "[" is a word boundary), so the text that is neutralised must
		// already be the text that is sent. buildPromptText redacts again
		// downstream; [F1214-07] redact.ForLLM returns a fixed point, so that
		// second pass changes nothing (TestForLLM_Idempotent), and
		// TestRedactThenNeutralizeLeavesNoFence checks no marker survives it.
		msg.Content = fmt.Sprintf(untrustedTranscriptBeginFmt, i+1) +
			safetext.NeutralizePromptFence(redact.ForLLM(msg.Content), safetext.FenceUntrusted) +
			untrustedTranscriptEnd
	}
	return nil
}

// buildMechanicalIntent collects in-progress tasks and recent decisions, then
// assembles the "Auto-handoff: in_progress=[...] recent_decisions=[...]" string.
func (h *AutologHandler) buildMechanicalIntent(ctx context.Context) (string, error) {
	tasks, err := h.gtd.Tasks(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("tasks: %w", err)
	}
	var inProgress []string
	for _, t := range tasks {
		if t.Status == "in_progress" {
			inProgress = append(inProgress, t.Title)
		}
	}

	decisions, err := h.decision.All(ctx, 5)
	if err != nil {
		return "", fmt.Errorf("decisions: %w", err)
	}
	var decTitles []string
	for _, d := range decisions {
		decTitles = append(decTitles, d.Title)
	}

	return fmt.Sprintf(
		"%s in_progress=[%s] recent_decisions=[%s]",
		autoHandoffPrefix,
		strings.Join(inProgress, ", "),
		strings.Join(decTitles, ", "),
	), nil
}

// enrichSummary attempts AI enrichment when a summarizer and transcript are available.
// Falls back to mechanical intent on any error or empty result.
func (h *AutologHandler) enrichSummary(ctx context.Context, c echo.Context, mechanical string, transcript []ai.Message) string {
	if h.summarizer == nil || len(transcript) == 0 {
		return mechanical
	}
	result := h.summarizer.Summarize(ctx, transcript)
	// [F1208-63] result.Decisions is deliberately not persisted (decision 6a0c8d60).
	for _, t := range result.Tasks {
		if createErr := h.autoCreateTask(ctx, t); createErr != nil {
			// [F1213-05] t is model-given: log only its byte length. The error
			// text is kept for the failure reason; the store error carries
			// title_len only (F1213-41), so no title is in it.
			c.Logger().Warnf("AutoHandoff: failed to auto-create task (title_len=%d): %v", len(t), createErr)
		}
	}
	if result.Summary != "" {
		return result.Summary
	}
	return mechanical
}

// autoCreateTask creates a GTD task for the given title if no active task with
// the same title exists. Dedup is scoped to pending/in_progress tasks only;
// completed tasks with the same title may be re-created.
//
// This path is the legacy direct-create flow still used by the transcript
// summarizer in AutoHandoff (where the summary is itself user-attested).
// The IsTask=true classifier verdict path (maybeClassifyAsync) routes through
// autoCreateTaskFromClassifier instead so it goes via the proposal queue when
// proposalStore is wired.
func (h *AutologHandler) autoCreateTask(ctx context.Context, title string) error {
	// [F1224-123] Cut to the same cap, in the same unit, as the accept side.
	title = truncateAndTrimTitle(title, proposal.TaskTitleMaxLen)
	if title == "" {
		return nil
	}

	// Dedup: skip if an active (pending/in_progress) task with the same title exists.
	tasks, err := h.gtd.Tasks(ctx, nil)
	if err != nil {
		return fmt.Errorf("auto-create task: list tasks: %w", err)
	}
	for _, t := range tasks {
		if (t.Status == "pending" || t.Status == "in_progress") && strings.EqualFold(t.Title, title) {
			return nil
		}
	}

	_, err = h.gtd.CreateTask(ctx, gtd.CreateTaskParams{
		Title:       title,
		Description: "auto-captured from activity log",
	})
	if err != nil {
		// [F1213-42] The store error carries title_len only (F1213-41), so no
		// title scrubbing is needed here and the cause stays wrapped.
		return fmt.Errorf("auto-create task: %w", err)
	}
	return nil
}

// autoCreateTaskFromClassifier is the IsTask=true classifier branch of the
// /api/activity auto-capture. Two paths gated by `confidence`:
//
//  1. **Auto-accept (1-call quick-capture)**: when `confidence` ≥
//     ai.ClassifierAutoAcceptThreshold AND the synthesised description passes
//     validator.CheckVagueness with zero warnings, the task is materialised
//     directly via h.gtd.CreateTask (skipping the proposal review queue).
//     Restores the pre-PR-#120 1-call UX for unambiguous classifications.
//
//  2. **Proposal queue (review-required)**: when confidence is below threshold
//     OR the synthesised description is vague, OR proposalStore is nil
//     (legacy callers), enqueue a TypeTask proposal so the user reviews and
//     validator.CheckVagueness runs at confirm time.
//
// Legacy fallback: when proposalStore is nil the verdict still goes through
// the direct-create path (h.autoCreateTask) — unit tests rely on this when
// they don't wire a proposalStore. Production wiring always sets it.
//
// argSummary/resultSummary equivalents here are the actor/action/notes triple
// already control-char sanitised by LogActivity via sanitize.Notes. Because
// the persisted payload (tasks.description for auto-accept,
// pending_proposals.payload for the proposal path) is long-lived, we
// additionally run redact.ForLLM on the notes + rationale to scrub
// credential-shape patterns (token=ghp_…, password=…, AKIA…,
// postgres://user:pass@…) before write — defence-in-depth per security
// review M-1 (PR #120).
func (h *AutologHandler) autoCreateTaskFromClassifier(
	ctx context.Context,
	title, actor, action, notes, classifierRationale string,
	confidence float64,
) error {
	if h.proposalStore == nil {
		// Legacy direct path — unit tests rely on this when they don't
		// inject a proposalStore. Production wiring always sets it.
		return h.autoCreateTask(ctx, title)
	}

	title = truncateAndTrimTitle(title, proposal.TaskTitleMaxLen) // [F1224-123]
	// Redact credential-shape patterns from `title` before any persistence.
	// The classifier may echo a prompt-injected token from `notes` into
	// `task_title`; without redaction, the auto-accept path persists the raw
	// token into tasks.title plaintext. redact.ForLLM is idempotent
	// (security review M-1).
	title = redact.ForLLM(title)
	if title == "" {
		return nil
	}

	dup, err := pendingTaskTitleExists(ctx, h.proposalStore.ListPending, title)
	if err != nil {
		return fmt.Errorf("auto-create task: %w", err)
	}
	if dup {
		return nil
	}

	redactedNotes := redact.ForLLM(notes)
	redactedRationale := redact.ForLLM(classifierRationale)
	description := synthesiseClassifierDescription(redactedNotes, redactedRationale)

	// Auto-accept gate: high confidence AND zero vagueness warnings → direct
	// materialise via gtd.CreateTask, skipping the proposal queue.
	if shouldAutoAccept(confidence, description) {
		task, terr := h.gtd.CreateTask(ctx, gtd.CreateTaskParams{
			Title:       title,
			Description: description,
			Kind:        validator.KindGeneral,
		})
		if terr != nil {
			return fmt.Errorf("auto-create task: direct create: %w", terr)
		}
		slog.Info(
			"autoCreateTaskFromClassifier: auto-accepted task (high confidence)",
			"task_id", task.ID.String(),
			"actor_len", len(actor), // [F1213-67]
			"confidence", confidence,
		)
		return nil
	}

	payload := proposal.TaskPayload{
		Title:               title,
		SourceTool:          "activity:" + actor + ":" + action,
		ArgSummary:          redactedNotes,
		ClassifierRationale: redactedRationale,
		SuggestedKind:       validator.KindGeneral,
	}
	row, err := enqueueTaskProposal(ctx, h.proposalStore.Create, payload, actor)
	if errors.Is(err, errProposalPayloadOversize) {
		// Payload exceeded the cap — already logged inside the helper.
		return nil
	}
	if err != nil {
		return fmt.Errorf("auto-create task: %w", err)
	}
	slog.Info(
		"autoCreateTaskFromClassifier: enqueued task proposal",
		"proposal_id", row.ID.String(),
		"actor_len", len(actor), // [F1213-67]
		"confidence", confidence,
	)
	return nil
}

// shouldAutoAccept is the single source of truth for the auto-accept gate
// shared by the HTTP path (this file) and the MCP twin (we re-implement the
// same predicate there because the mcp package can't import handler). The
// vagueness check uses field "description" + KindGeneral to match the
// confirm-proposal task gate (taskPayloadGate in internal/handler/proposal_handler.go).
func shouldAutoAccept(confidence float64, description string) bool {
	if confidence < ai.ClassifierAutoAcceptThreshold {
		return false
	}
	return len(validator.CheckVagueness("description", description, validator.KindGeneral)) == 0
}

// truncateAndTrimTitle caps `title` at `maxRunes` rune-safely and trims
// whitespace. Pulled out so both the HTTP and MCP paths share the exact same
// normalisation (an MCP test verifies the rune-len cap; the HTTP path
// previously inlined the same logic — extracting prevents drift).
func truncateAndTrimTitle(title string, maxRunes int) string {
	if len(title) > maxRunes {
		runes := []rune(title)
		if len(runes) > maxRunes {
			title = string(runes[:maxRunes])
		}
	}
	return strings.TrimSpace(title)
}

// pendingTaskTitleExists returns true when ListPending contains a TypeTask
// proposal whose title matches `title` case-insensitively. listFn is injected
// so this helper is package-private but reusable across handler and mcp
// paths via a thin shim.
func pendingTaskTitleExists(
	ctx context.Context,
	listFn func(context.Context) ([]db.PendingProposal, error),
	title string,
) (bool, error) {
	pending, err := listFn(ctx)
	if err != nil {
		return false, fmt.Errorf("list pending proposals: %w", err)
	}
	for _, p := range pending {
		if p.Type != string(proposal.TypeTask) {
			continue
		}
		var existing proposal.TaskPayload
		if uerr := json.Unmarshal(p.Payload, &existing); uerr != nil {
			continue
		}
		if strings.EqualFold(existing.Title, title) {
			return true, nil
		}
	}
	return false, nil
}

// enqueueTaskProposal marshals payload, enforces the size cap, and calls
// createFn. Returns errProposalPayloadOversize (and only logs at warn level)
// when the marshalled bytes exceed MaxTaskPayloadBytes — caller MUST treat
// the sentinel as a no-op, not a real error. actor is included in the warn
// log so a noisy caller is traceable.
func enqueueTaskProposal(
	ctx context.Context,
	createFn func(context.Context, proposal.CreateParams) (*db.PendingProposal, error),
	payload proposal.TaskPayload,
	actor string,
) (*db.PendingProposal, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	if len(encoded) > proposal.MaxTaskPayloadBytes {
		slog.Warn("enqueueTaskProposal: payload exceeds cap, skipping",
			"actor_len", len(actor), "bytes", len(encoded), "cap", proposal.MaxTaskPayloadBytes) // [F1213-67]
		return nil, errProposalPayloadOversize
	}
	row, err := createFn(ctx, proposal.CreateParams{
		Type:       proposal.TypeTask,
		Payload:    encoded,
		ProposedBy: "claude-code",
	})
	if err != nil {
		return nil, fmt.Errorf("create proposal: %w", err)
	}
	return row, nil
}

// synthesiseClassifierDescription composes the task description that the
// auto-accept path persists into tasks.description AND that the vagueness
// gate is evaluated against. MUST stay in sync with the MCP twin
// (internal/mcp/middleware_classify.go) so identical (argSummary, rationale)
// inputs produce identical descriptions — otherwise HTTP and MCP could
// disagree on whether the synthesised text passes CheckVagueness.
func synthesiseClassifierDescription(argSummary, classifierRationale string) string {
	arg := strings.TrimSpace(argSummary)
	rat := strings.TrimSpace(classifierRationale)
	switch {
	case arg == "" && rat == "":
		return ""
	case arg == "":
		return rat
	case rat == "":
		return arg
	default:
		return arg + " | " + rat
	}
}
