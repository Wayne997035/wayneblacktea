package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/google/uuid"
)

const (
	defaultReviewerModel    = llm.DefaultClaudeModel // [F1210-02]
	reviewerMaxConceptBatch = 50
	// reviewerMaxTokens leaves room for one row per concept of a full batch; a cut
	// off array cannot be parsed. Unused room costs nothing. [F1224-708]
	reviewerMaxTokens = 4096

	reviewerSystemPrompt = "You are evaluating spaced-repetition flashcards. " +
		"For each concept, decide if the learner has mastered it (status: mastered) " +
		"or if it is not helpful/too vague (status: not_helpful). " +
		"Leave as active if unclear. " +
		`Respond with ONLY a JSON array: [{"id":"...","status":"mastered|not_helpful|active"}]`
)

// validConceptStatuses is the allowlist for status values returned by Claude.
// Any value not in this set is rejected before being written to the DB.
var validConceptStatuses = map[string]struct{}{
	"active":      {},
	"mastered":    {},
	"not_helpful": {},
}

// ReviewInput is one concept sent to Claude for evaluation.
type ReviewInput struct {
	ID          uuid.UUID `json:"id"`
	Title       string    `json:"title"`
	Content     string    `json:"content"`
	ReviewCount int       `json:"review_count"`
	Stability   float64   `json:"stability"`
}

// ReviewResult is one concept's AI-generated status recommendation.
type ReviewResult struct {
	ID        uuid.UUID
	NewStatus string
}

// ConceptReviewerIface is the contract for AI-driven concept status evaluation.
type ConceptReviewerIface interface {
	ReviewConcepts(ctx context.Context, concepts []ReviewInput) []ReviewResult
}

// ConceptReviewer calls an LLM provider to evaluate spaced-repetition flashcards.
//
// Two construction paths are supported (mirroring ActivityClassifier):
//   - NewConceptReviewer(apiKey)           — backward-compat, single Claude provider
//   - NewConceptReviewerFromLLM(jsonClient) — provider-neutral via internal/llm
type ConceptReviewer struct {
	// Exactly one of {client, llm} is set; constructors enforce this.
	client *anthropic.Client
	model  string

	llm         llm.JSONClient
	recorder    aicost.Recorder
	workspaceID *uuid.UUID
}

// WithCostRecorder sets the cost recorder and workspace ID on the ConceptReviewer.
func (r *ConceptReviewer) WithCostRecorder(rec aicost.Recorder, workspaceID *uuid.UUID) *ConceptReviewer {
	r.recorder = rec
	r.workspaceID = workspaceID
	return r
}

// costRecorder returns the configured recorder or a NopRecorder when unset.
func (r *ConceptReviewer) costRecorder() aicost.Recorder {
	if r.recorder != nil {
		return r.recorder
	}
	return aicost.NopRecorder{}
}

// NewConceptReviewer creates a ConceptReviewer with the given API key.
// The model defaults to llm.DefaultClaudeModel for cost efficiency.
func NewConceptReviewer(apiKey string) *ConceptReviewer {
	// [F1124-74] 1 MiB response cap.
	client := anthropic.NewClient(option.WithAPIKey(apiKey), llm.AnthropicResponseCap(), llm.AnthropicNoRedirect())
	return newConceptReviewerWithClient(&client, defaultReviewerModel)
}

// newConceptReviewerWithClient creates a ConceptReviewer with a pre-configured
// client and explicit model name. Intended for testing via option.WithBaseURL.
func newConceptReviewerWithClient(client *anthropic.Client, model string) *ConceptReviewer {
	return &ConceptReviewer{client: client, model: model}
}

// NewConceptReviewerFromLLM wraps any JSONClient (single provider OR a
// llm.Chain). When client is nil ReviewConcepts returns nil — matching the
// existing graceful-degrade contract.
func NewConceptReviewerFromLLM(client llm.JSONClient) *ConceptReviewer {
	return &ConceptReviewer{llm: client}
}

// ReviewConcepts sends a batch of concepts to the configured provider and
// returns status recommendations. Batches are capped at reviewerMaxConceptBatch
// (50) to stay within token limits.
//
// A nil result means no review happened: every provider failed or the reply was
// unusable (logged as a warn, except when there are no providers), and also
// when concepts is empty. A non-nil empty slice means the review happened and
// there is nothing to change.
func (r *ConceptReviewer) ReviewConcepts(ctx context.Context, concepts []ReviewInput) []ReviewResult {
	if len(concepts) == 0 {
		return nil
	}
	// Cap batch at 50 to avoid token overflow.
	if len(concepts) > reviewerMaxConceptBatch {
		concepts = concepts[:reviewerMaxConceptBatch]
	}
	// [F1213-57] Redact Title and Content field by field into a NEW slice. Not
	// the caller's slice (it is theirs and is later matched by ID), and not the
	// marshalled JSON (a pattern would eat the closing quote and break it).
	// Both provider paths share this payload.
	redacted := make([]ReviewInput, len(concepts))
	for i, c := range concepts {
		c.Title = RedactCredentials(c.Title)
		c.Content = RedactCredentials(c.Content)
		redacted[i] = c
	}
	payload, err := json.Marshal(redacted)
	if err != nil {
		slog.Warn("concept reviewer: failed to marshal concepts", "error", err)
		return nil
	}
	var results []ReviewResult
	if r.llm != nil {
		results = r.reviewViaLLM(ctx, payload)
	} else {
		results = r.reviewViaSDK(ctx, payload)
	}
	return keepSentConceptIDs(results, concepts)
}

// keepSentConceptIDs drops rows whose id is not in the batch that was actually
// sent (concepts is already trimmed to the 50-cap). The model must not be able
// to change the status of a concept it was not shown. nil stays nil (parse
// failure path). The WARN carries a count only, never an id or status.
// ids are compared as uuid.UUID values, so letter case in the reply is moot. [F1213-04]
func keepSentConceptIDs(results []ReviewResult, sent []ReviewInput) []ReviewResult {
	if results == nil {
		return nil
	}
	sentIDs := make(map[uuid.UUID]struct{}, len(sent))
	for _, c := range sent {
		sentIDs[c.ID] = struct{}{}
	}
	kept := make([]ReviewResult, 0, len(results))
	for _, res := range results {
		if _, ok := sentIDs[res.ID]; ok {
			kept = append(kept, res)
		}
	}
	if dropped := len(results) - len(kept); dropped > 0 {
		slog.Warn("concept reviewer: dropping ids not in request batch", "dropped", dropped)
	}
	return kept
}

// reviewViaLLM uses the provider-neutral abstraction.
//
// NOTE: in production wiring (cmd/server/main.go wireAI) the client here is
// an llm.Chain with a cost recorder, so every provider call on this path is
// already recorded in ai_cost_ledger by the chain (caller = JSONRequest.Task).
// NEVER record it again here — that double-counts. A non-Chain JSONClient
// (tests, other wiring) records nothing.
func (r *ConceptReviewer) reviewViaLLM(ctx context.Context, payload []byte) []ReviewResult {
	out, err := r.llm.CompleteJSON(ctx, llm.JSONRequest{
		Task:        "review",
		System:      reviewerSystemPrompt,
		User:        string(payload),
		MaxTokens:   reviewerMaxTokens,
		Temperature: 0.2,
		// Reviewer expects a JSON array, not an object — JSONMode requests
		// json_object on providers that support it, which most accept as
		// "valid JSON" including arrays. Leave true for OpenAI-style
		// providers; downstream parser tolerates both.
		JSONMode: true,
	})
	if err != nil {
		if errors.Is(err, llm.ErrNoProviders) {
			return nil
		}
		slog.Warn("concept reviewer: provider chain failed", "error", err)
		return nil
	}
	return parseReviewerOutput(out)
}

// reviewViaSDK preserves the legacy direct-Claude path.
func (r *ConceptReviewer) reviewViaSDK(ctx context.Context, payload []byte) []ReviewResult {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(r.model),
		MaxTokens: reviewerMaxTokens,
		System: []anthropic.TextBlockParam{
			{Text: reviewerSystemPrompt},
		},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(string(payload))),
		},
	}
	llm.ApplyThinkingOff(&params, r.model) // [F1211-07]
	resp, err := r.client.Messages.New(ctx, params)
	if err != nil {
		// [F1127-72] raw *anthropic.Error carries URL userinfo + response body; sanitise.
		slog.Warn("concept reviewer: API call failed", "error", llm.SanitiseProviderErr(err))
		return nil
	}
	r.costRecorder().Record(ctx, r.workspaceID, aicost.RecordParams{
		Caller:           "reviewer.ReviewConcepts",
		Model:            r.model,
		InputTokens:      resp.Usage.InputTokens,
		OutputTokens:     resp.Usage.OutputTokens,
		CacheReadTokens:  resp.Usage.CacheReadInputTokens,
		CacheWriteTokens: resp.Usage.CacheCreationInputTokens,
	})
	llm.NoteTruncation("reviewer.ReviewConcepts", r.model, resp, params.MaxTokens) // [F1211-09]
	text := llm.ResponseText(resp)                                                 // [F1211-01]
	if text == "" {
		slog.Warn("concept reviewer: empty response from API")
		return nil
	}
	return parseReviewerOutput(text)
}

// parseReviewerOutput decodes the LLM JSON-array response and validates each
// row. Unknown statuses and invalid UUIDs are dropped (logged at WARN). This
// is the data-hygiene gate that prevents bogus model output from reaching
// the DB.
func parseReviewerOutput(raw string) []ReviewResult {
	type rawResult struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	var rows []rawResult
	// [F1211-12] shared by the SDK and chain paths; row validation below is unchanged.
	if err := llm.UnmarshalModelJSON(raw, &rows); err != nil {
		slog.Warn("concept reviewer: failed to parse API response as JSON", "error", err)
		return nil
	}
	results := make([]ReviewResult, 0, len(rows))
	for _, item := range rows {
		if _, ok := validConceptStatuses[item.Status]; !ok {
			// [F1211-23] both fields are model output: log lengths, never the text.
			slog.Warn("concept reviewer: ignoring unknown status from API",
				"id_len", len(item.ID),
				"status_len", len(item.Status),
			)
			continue
		}
		id, err := uuid.Parse(item.ID)
		if err != nil {
			// [F1211-23] uuid errors quote the start of the input, so err is left out too.
			slog.Warn("concept reviewer: ignoring invalid UUID from API", "id_len", len(item.ID))
			continue
		}
		results = append(results, ReviewResult{ID: id, NewStatus: item.Status})
	}
	return results
}
