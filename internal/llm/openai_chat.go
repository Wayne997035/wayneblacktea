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
	// [F1224-34] toolsSupported marks a provider that takes tools; the zero
	// value rejects them before anything is sent.
	toolsSupported bool
	// tools is this call's wire tool list, filled by openAIChatGenerate (never
	// by a provider's literal). Empty means a text-only call.
	tools []map[string]any
}

// openAITools converts defs to the OpenAI wire format.
func openAITools(defs []ToolDef) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		// [F1224-34] Same schema rules as the Claude path; only the verdict is
		// used here.
		if _, err := toClaudeSchema(d.InputSchema); err != nil {
			return nil, fmt.Errorf("llm: invalid input schema for tool %q: %w", d.Name, err)
		}
		params := d.InputSchema
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		fn := map[string]any{"name": d.Name, "parameters": params}
		if d.Description != "" {
			fn["description"] = d.Description
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out, nil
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
	// [F1224-30] All three keys travel together so a text-only request is
	// unchanged; one call per turn is what the caller's loop executes.
	if len(t.tools) > 0 {
		payload["tools"] = t.tools
		payload["tool_choice"] = "auto"
		payload["parallel_tool_calls"] = false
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

// parseToolCalls reads choices[0].message.tool_calls. A missing or null key
// is no calls. Nothing is executed here and arguments never reach an error.
func parseToolCalls(raw json.RawMessage) ([]ToolCallResult, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var wire []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode tool_calls: %w", err)
	}
	var calls []ToolCallResult
	// [F1224-31] Keep every call in order, even though we asked for one.
	for _, c := range wire {
		// [F1224-32] Verbatim, broken JSON included: the upper layer rejects it
		// and the model can correct itself. Never re-marshal Input.
		args := c.Function.Arguments
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		calls = append(calls, ToolCallResult{ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(args)})
	}
	return calls, nil
}

// parseResponse fills res from a 200 body. Usage is filled before the content
// check because the tokens were spent even when the content is empty.
func (t openAIChatTarget) parseResponse(raw []byte, res *GenerateResult) error {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string          `json:"content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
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
	// [F1224-35] tool_calls is only looked at when tools were offered, so a
	// text-only call keeps its old verdicts whatever that key holds.
	var calls []ToolCallResult
	if len(t.tools) > 0 {
		var err error
		calls, err = parseToolCalls(parsed.Choices[0].Message.ToolCalls)
		if err != nil {
			return &Retryable{Provider: t.name, Reason: reasonInvalidJSON, Err: err}
		}
		// [F1224-33] Announced a tool call but sent none: any text beside it is
		// only a preamble, not the answer.
		if len(calls) == 0 && parsed.Choices[0].FinishReason == "tool_calls" {
			return &Retryable{
				Provider: t.name, Reason: reasonEmptyContent,
				Err: errors.New("finish_reason is tool_calls but no tool call returned"),
			}
		}
	}
	// [F1224-31] Tool calls make an empty content a normal answer.
	if text == "" && len(calls) == 0 {
		return &Retryable{
			Provider: t.name, Reason: reasonEmptyContent,
			Err: fmt.Errorf("empty message content (finish_reason=%q)",
				redactedSnippet([]byte(parsed.Choices[0].FinishReason), 32)),
		}
	}
	res.Text = text
	res.ToolCalls = calls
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

// openAIChatGenerate runs one Generate call. Tools are sent only for a target
// with toolsSupported.
func openAIChatGenerate(ctx context.Context, t openAIChatTarget, req GenerateRequest) (GenerateResult, error) {
	res := GenerateResult{Provider: t.name, Model: t.model()}

	// [F1224-537] No provider on this path reads pictures; sending the text
	// alone would answer about a picture the model never saw.
	if req.Image != nil {
		res.ErrorClass = reasonInvalidRequest
		return res, errors.New("llm: openai-compatible Generate does not support images")
	}

	if len(req.Tools) > 0 {
		// [F1224-34] Caller errors: not *Retryable, and no request is sent.
		if !t.toolsSupported {
			res.ErrorClass = reasonInvalidRequest
			return res, errors.New("llm: openai-compatible Generate does not support tools")
		}
		tools, err := openAITools(req.Tools)
		if err != nil {
			res.ErrorClass = reasonInvalidRequest
			return res, err
		}
		t.tools = tools // t is a copy; the caller's target is untouched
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
