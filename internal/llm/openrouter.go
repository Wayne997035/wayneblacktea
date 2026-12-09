package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/httpguard"
)

const (
	// openRouterEndpoint is the public chat completions endpoint.
	openRouterEndpoint = "https://openrouter.ai/api/v1/chat/completions"

	// openRouterTimeout is the per-call timeout. We set this with
	// context.WithTimeout in addition to http.Client.Timeout so a slow remote
	// cannot block the calling request handler past the spec'd window.
	openRouterTimeout = 30 * time.Second

	// openRouterMaxBody is the response body cap (1 MiB) — a protection
	// against runaway provider responses that could exhaust process memory.
	openRouterMaxBody = 1 << 20

	// openRouterReasoningHeadroom is added to every request's max_tokens.
	// [F1209-01] On OpenRouter, a reasoning model's thinking counts against
	// max_tokens; when thinking uses it all, the reply is 200 with
	// finish_reason "length" and empty content, and retrying does not help
	// (https://openrouter.ai/docs/api_reference/errors-and-debugging).
	// The production free models (nemotron, flint) spent the whole 384/1024
	// budgets of classify/decision_draft on thinking; with 2048 of room they
	// answered after 598-693 thinking tokens on the classify prompt (874 and
	// 1795 on the drafter prompt). reasoning.effort "low" did not
	// shorten it.
	// [F1209-07] Reasoning is now sent OFF by default (reasoning.go); the
	// headroom stays because a model that insists on reasoning (flint answers
	// 400 "Reasoning is mandatory") is resent without the parameter [F1209-08]
	// and then thinks again, so it still needs the room.
	openRouterReasoningHeadroom = 2048

	// openRouterReferer / openRouterTitle are non-secret attribution headers
	// the OpenRouter docs recommend for tracing. They are not authentication.
	openRouterReferer = "https://github.com/Wayne997035/wayneblacktea"
	openRouterTitle   = "wayneblacktea"
)

// OpenRouterClient is a JSONClient that sends chat completions to OpenRouter.
//
// Construction:
//   - When Models has more than one entry, the request body uses OpenRouter's
//     `models` array form (model fallback).
//   - When Models has a single entry (or is empty and Model is set), the
//     body uses the plain `model` field.
//
// SECURITY:
//   - Bearer token is injected only via Authorization header.
//   - Response is read through io.LimitReader.
//   - Sanitised errors never include the bearer token.
type OpenRouterClient struct {
	apiKey   string
	model    string
	models   []string
	http     *http.Client
	endpoint string
	// reasoning is the sticky reasoning-off gate. [F1209-07] Value type so a
	// struct literal works; the zero value means "send reasoning off".
	reasoning ReasoningGate
}

// OpenRouterConfig holds construction inputs read from env. Empty Models is
// fine; the client falls back to Model. Empty Model AND Models falls back to
// defaultOpenRouterModel in NewOpenRouterClient (the upstream API requires
// one of them). [F1207-56]
type OpenRouterConfig struct {
	APIKey string
	Model  string
	Models []string
}

// defaultOpenRouterModel is used when neither OPENROUTER_MODEL nor
// OPENROUTER_MODELS is set. [F1207-56] It is OpenRouter's zero-cost router.
const defaultOpenRouterModel = "openrouter/free"

// NewOpenRouterClient builds an OpenRouterClient from config. Returns
// (nil, nil) when APIKey is empty so the caller can `if c == nil { skip }`
// without a nil-pointer panic — this is the chain's "skip missing-key"
// contract (NOT a retry attempt).
func NewOpenRouterClient(cfg OpenRouterConfig) (*OpenRouterClient, error) {
	if cfg.APIKey == "" {
		return nil, nil //nolint:nilnil // documented "missing key, skip" sentinel
	}
	// [F1207-56] A key with no model used to skip the provider silently, and
	// production lost its fallback that way. The zero-cost router is the safe
	// default; Models (even with a blank Model) and an explicit Model win.
	if strings.TrimSpace(cfg.Model) == "" && len(cfg.Models) == 0 {
		cfg.Model = defaultOpenRouterModel
		slog.Info("llm: openrouter model not set, using default",
			"provider", "openrouter", "model", defaultOpenRouterModel)
	}
	safeClient := httpguard.NewSafeHTTPClient()
	httpguard.SetClientBudget(safeClient, openRouterTimeout)

	return &OpenRouterClient{
		apiKey:   cfg.APIKey,
		model:    cfg.Model,
		models:   cfg.Models,
		http:     safeClient,
		endpoint: openRouterEndpoint,
	}, nil
}

// setEndpoint swaps the request URL — used only by tests with a
// httptest.Server. Package-private.
func (c *OpenRouterClient) setEndpoint(u string) {
	if u != "" {
		c.endpoint = u
		c.http = &http.Client{Timeout: openRouterTimeout}
	}
}

// Name implements JSONClient.
func (c *OpenRouterClient) Name() string { return "openrouter" }

// Model implements modelNamer (health.go). OpenRouter is the one provider
// that can hold a fallback LIST, so report the whole list when it is set —
// reporting only the primary would hide the very thing that makes this
// provider resilient. [GTD ab472814]
func (c *OpenRouterClient) Model() string {
	if len(c.models) > 0 {
		return strings.Join(c.models, "|")
	}
	return c.model
}

// CompleteJSON sends a single chat completion to OpenRouter and returns the
// model's text output (choices[0].message.content). On retryable failure it
// returns *Retryable so the chain layer falls through.
func (c *OpenRouterClient) CompleteJSON(ctx context.Context, req JSONRequest) (string, error) {
	out, _, err := c.CompleteJSONUsage(ctx, req)
	return out, err
}

// CompleteJSONUsage implements UsageReporter — [F1207-08]. Same call as
// CompleteJSON plus the response's usage block; a response without one
// reports zero tokens.
func (c *OpenRouterClient) CompleteJSONUsage(ctx context.Context, req JSONRequest) (string, Usage, error) {
	var usage Usage
	out, err := c.completeJSON(ctx, req, &usage)
	// usage is returned even on error: a response that parsed but had empty
	// content still cost tokens. It stays zero when the failure came first.
	return out, usage, err
}

func (c *OpenRouterClient) completeJSON(ctx context.Context, req JSONRequest, usage *Usage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, openRouterTimeout)
	defer cancel()

	body, sent, err := c.buildBody(req)
	if err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: "marshal", Err: err}
	}
	status, header, raw, err := c.post(ctx, body)
	if err != nil {
		return "", err
	}
	// [F1209-08] A model that rejects reasoning.enabled=false answers 400
	// "Reasoning is mandatory". Mark the gate (sticky) and resend ONCE within
	// the same ctx without the parameter; the second answer is handled like any
	// other and is never resent again, so a call makes at most 2 POSTs.
	if sent && IsReasoningMandatory(status, raw) {
		c.reasoning.MarkMandatory(c.Name())
		body, _, err = c.buildBody(req)
		if err != nil {
			return "", &Retryable{Provider: c.Name(), Reason: "marshal", Err: err}
		}
		status, header, raw, err = c.post(ctx, body)
		if err != nil {
			return "", err
		}
	}
	if status == http.StatusTooManyRequests {
		// [F1207-32] header only. [F1207-39] body sinks use redactedSnippet.
		retryAfter, _ := parseRetryAfter(header, time.Now())
		return "", &Retryable{
			Provider: c.Name(), Reason: reasonHTTP429, RetryAfter: retryAfter,
			Err: fmt.Errorf("status 429: %s", redactedSnippet(raw, 256)),
		}
	}
	if status >= 500 {
		return "", &Retryable{
			Provider: c.Name(), Reason: reasonHTTP5xx,
			Err: fmt.Errorf("status %d: %s", status, redactedSnippet(raw, 256)),
		}
	}
	if status != http.StatusOK {
		return "", &Retryable{
			Provider: c.Name(),
			Reason:   fmt.Sprintf("http_%d", status),
			Err:      fmt.Errorf("status %d: %s", status, redactedSnippet(raw, 256)),
		}
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		// [F1207-49] raw: usage is parsed apart from the answer.
		Usage json.RawMessage `json:"usage"`
		Model string          `json:"model"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: reasonInvalidJSON, Err: err}
	}
	// Tokens were spent even if the content below turns out empty.
	*usage = parseOpenAIUsage(parsed.Usage)
	if len(parsed.Choices) == 0 {
		return "", &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("no choices returned")}
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		// [F1209-02] finish_reason tells a reasoning model that used up
		// max_tokens ("length") apart from a cold-start empty reply.
		// [F1209-05] It is third-party text, so it is redacted and cut to 32
		// bytes like every other response field that reaches Err.
		return "", &Retryable{
			Provider: c.Name(), Reason: reasonEmptyContent,
			Err: fmt.Errorf("empty message content (finish_reason=%q)",
				redactedSnippet([]byte(parsed.Choices[0].FinishReason), 32)),
		}
	}
	return content, nil
}

// post sends one request body and returns the status, headers and the capped
// response body. Transport and body-read failures come back as *Retryable.
// The response body is read through io.LimitReader (openRouterMaxBody).
func (c *OpenRouterClient) post(ctx context.Context, body []byte) (int, http.Header, []byte, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: "build_request", Err: err}
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("HTTP-Referer", openRouterReferer)
	httpReq.Header.Set("X-OpenRouter-Title", openRouterTitle)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: classifyTransport(err), Err: sanitiseTransportErr(err)}
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, openRouterMaxBody))
	if readErr != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: "read_body", Err: readErr}
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// openRouterMaxTokens returns the max_tokens sent to OpenRouter: the
// caller's answer budget plus room for reasoning [F1209-01]. A non-positive
// budget is passed through unchanged so "unset" keeps its meaning.
func openRouterMaxTokens(answer int) int {
	if answer <= 0 {
		return answer
	}
	return answer + openRouterReasoningHeadroom
}

// buildBody assembles the JSON request body. When more than one model is
// configured we use OpenRouter's `models` array form (model fallback); a
// single configured model uses the plain `model` field. reasoningSent reports
// whether the reasoning-off key was added (false once the gate is sticky).
func (c *OpenRouterClient) buildBody(req JSONRequest) (body []byte, reasoningSent bool, err error) {
	payload := map[string]any{
		"messages": []map[string]string{
			{"role": "system", "content": req.System},
			{"role": "user", "content": req.User},
		},
		"max_tokens":  openRouterMaxTokens(req.MaxTokens),
		"temperature": req.Temperature,
	}
	if req.JSONMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}
	switch {
	case len(c.models) > 1:
		payload["models"] = c.models
	case len(c.models) == 1:
		payload["model"] = c.models[0]
	default:
		payload["model"] = c.model
	}
	// [F1209-07] reasoning is off unless the gate says the model insists on it.
	reasoningSent = c.reasoning.Apply(payload)
	body, err = json.Marshal(payload)
	if err != nil {
		return nil, false, fmt.Errorf("marshal openrouter request: %w", err)
	}
	return body, reasoningSent, nil
}

// classifyTransport maps a net/http transport error to a short reason label.
// We intentionally check for net.Error.Timeout() via the common interface.
func classifyTransport(err error) string {
	type timeoutErr interface{ Timeout() bool }
	var te timeoutErr
	if errors.As(err, &te) && te.Timeout() {
		return reasonTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return reasonTimeout
	}
	if errors.Is(err, context.Canceled) {
		return reasonCancelled
	}
	return reasonNetwork
}

// sanitiseTransportErr strips credential patterns from a transport error
// message. [F1207-47] It ALWAYS runs redactSecrets (no substring gate). Text
// that did not change returns the ORIGINAL err (same pointer); text that did
// change returns a *redactedErr, which keeps errors.Is identity (timeouts stay
// timeouts) but offers no Unwrap, so errors.As cannot recover the raw text.
func sanitiseTransportErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// [F1207-51] bounded: a hostile endpoint controls the text length.
	red := redactBounded(msg, redactErrMax)
	if red == msg {
		return err
	}
	return &redactedErr{msg: red, inner: err}
}

// Compile-time assertion that OpenRouterClient satisfies UsageReporter. [F1207-08]
var _ UsageReporter = (*OpenRouterClient)(nil)
