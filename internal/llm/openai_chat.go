package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// [F1209-19] Shared OpenAI-compatible chat completions implementation behind
// OpenRouterClient.Generate and GroqClient.Generate. It never talks HTTP
// itself: the caller injects the transport (post), which already turns
// transport failures into *Retryable. The API key lives only in that
// transport's Authorization header; nothing here sees it, and error text built
// from a response body always goes through redactedSnippet.

// defaultGenerateMaxTokens is the answer budget when GenerateRequest.MaxTokens
// is <= 0. Same value as claude.go [F1123-53].
const defaultGenerateMaxTokens = 1024

// openAIPostFunc sends one request body and returns status, headers and the
// capped response body. Transport failures come back as *Retryable.
type openAIPostFunc func(ctx context.Context, body []byte) (status int, header http.Header, raw []byte, err error)

// openAIChatTarget bundles the per-provider differences.
type openAIChatTarget struct {
	name    string
	model   func() string // fallback Model when the response carries none
	timeout time.Duration
	post    openAIPostFunc
	// maxTokens maps the answer budget to the wire max_tokens (nil = as is).
	maxTokens func(answer int) int
	// finishPayload adds the model selection (and, for OpenRouter, the
	// reasoning key) to the payload. It reports whether a reasoning key was
	// added; nil means the provider sends neither.
	finishPayload func(payload map[string]any) (reasoningSent bool)
	// onReasoningMandatory is called when the provider rejected the
	// reasoning-off key; nil for providers that never send one.
	onReasoningMandatory func()
	// bodyRetryAfter is the fallback wait parser for a 429 whose
	// Retry-After header gave nothing (Groq only); nil = header only.
	bodyRetryAfter func(raw []byte) time.Duration
}

// buildBody assembles the request body. reasoningSent reports whether the
// provider added a reasoning key (false once the gate is sticky).
func (t openAIChatTarget) buildBody(req GenerateRequest, answer int) (body []byte, reasoningSent bool, err error) {
	maxTokens := answer
	if t.maxTokens != nil {
		maxTokens = t.maxTokens(answer)
	}
	messages := make([]map[string]string, 0, 2)
	if req.System != "" {
		messages = append(messages, map[string]string{"role": "system", "content": req.System})
	}
	messages = append(messages, map[string]string{"role": "user", "content": req.User})
	payload := map[string]any{"messages": messages, "max_tokens": maxTokens}
	if req.Temperature > 0 {
		payload["temperature"] = req.Temperature
	}
	if t.finishPayload != nil {
		reasoningSent = t.finishPayload(payload)
	}
	body, err = json.Marshal(payload)
	if err != nil {
		return nil, false, fmt.Errorf("marshal chat request: %w", err)
	}
	return body, reasoningSent, nil
}

// statusError maps a non-200 status to a *Retryable (nil for 200).
func (t openAIChatTarget) statusError(status int, header http.Header, raw []byte) error {
	switch {
	case status == http.StatusTooManyRequests:
		retryAfter, _ := parseRetryAfter(header, time.Now())
		if retryAfter == 0 && t.bodyRetryAfter != nil {
			retryAfter = t.bodyRetryAfter(raw)
		}
		return &Retryable{
			Provider: t.name, Reason: reasonHTTP429, RetryAfter: retryAfter,
			Err: fmt.Errorf("status 429: %s", redactedSnippet(raw, 256)),
		}
	case status >= 500:
		return &Retryable{
			Provider: t.name, Reason: reasonHTTP5xx,
			Err: fmt.Errorf("status %d: %s", status, redactedSnippet(raw, 256)),
		}
	case status != http.StatusOK:
		return &Retryable{
			Provider: t.name, Reason: fmt.Sprintf("http_%d", status),
			Err: fmt.Errorf("status %d: %s", status, redactedSnippet(raw, 256)),
		}
	}
	return nil
}

// parseResponse fills res from a 200 body. Usage is filled before the content
// check because the tokens were spent even when the content is empty.
func (t openAIChatTarget) parseResponse(raw []byte, res *GenerateResult) error {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
		Model string          `json:"model"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return &Retryable{Provider: t.name, Reason: reasonInvalidJSON, Err: err}
	}
	res.Usage = parseOpenAIUsage(parsed.Usage)
	if m := strings.TrimSpace(parsed.Model); m != "" {
		res.Model = m
	}
	if len(parsed.Choices) == 0 {
		return &Retryable{Provider: t.name, Reason: reasonEmptyContent, Err: errors.New("no choices returned")}
	}
	text := strings.TrimSpace(parsed.Choices[0].Message.Content)
	res.StopReason = parsed.Choices[0].FinishReason
	if text == "" {
		return &Retryable{
			Provider: t.name, Reason: reasonEmptyContent,
			Err: fmt.Errorf("empty message content (finish_reason=%q)",
				redactedSnippet([]byte(parsed.Choices[0].FinishReason), 32)),
		}
	}
	res.Text = text
	return nil
}

// exchange posts the request and, when the provider rejected the reasoning-off
// key, marks the shared gate and resends ONCE within the same ctx (the second
// answer is never resent).
func (t openAIChatTarget) exchange(ctx context.Context, req GenerateRequest, answer int) (int, http.Header, []byte, error) {
	body, sent, err := t.buildBody(req, answer)
	if err != nil {
		return 0, nil, nil, &Retryable{Provider: t.name, Reason: "marshal", Err: err}
	}
	status, header, raw, err := t.post(ctx, body)
	if err != nil {
		return 0, nil, nil, err
	}
	if sent && t.onReasoningMandatory != nil && IsReasoningMandatory(status, raw) {
		t.onReasoningMandatory()
		body, _, err = t.buildBody(req, answer)
		if err != nil {
			return 0, nil, nil, &Retryable{Provider: t.name, Reason: "marshal", Err: err}
		}
		return t.post(ctx, body)
	}
	return status, header, raw, nil
}

// openAIChatGenerate runs one Generate call. It never sends tools.
func openAIChatGenerate(ctx context.Context, t openAIChatTarget, req GenerateRequest) (GenerateResult, error) {
	res := GenerateResult{Provider: t.name, Model: t.model()}

	if len(req.Tools) > 0 {
		// Caller error: not *Retryable, and no request is sent.
		res.ErrorClass = reasonInvalidRequest
		return res, errors.New("llm: openai-compatible Generate does not support tools")
	}

	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	answer := req.MaxTokens
	if answer <= 0 {
		answer = defaultGenerateMaxTokens
	}

	start := time.Now()
	err := t.run(ctx, req, answer, &res)
	res.Latency = time.Since(start)
	if err != nil {
		var retry *Retryable
		if errors.As(err, &retry) {
			res.ErrorClass = retry.Reason
		}
		return res, err
	}
	return res, nil
}

// run is the exchange + status + parse pipeline; every failure is returned as
// an error and openAIChatGenerate mirrors its Reason into res.ErrorClass.
func (t openAIChatTarget) run(ctx context.Context, req GenerateRequest, answer int, res *GenerateResult) error {
	status, header, raw, err := t.exchange(ctx, req, answer)
	if err != nil {
		return err
	}
	if err := t.statusError(status, header, raw); err != nil {
		return err
	}
	return t.parseResponse(raw, res)
}
