package llm

import (
	"bytes"
	"context"
	"io"
	"net/http"
)

// [F1209-21] Groq's GenerateClient: a thin wrapper over the shared
// openAIChatGenerate. A single `model`, no `models`, and NO reasoning key:
// Groq's reasoning parameter format differs and is unverified, so Apply is
// never called here.

var _ GenerateClient = (*GroqClient)(nil)

// groqMaxContext is the context window Capabilities reports.
// 未驗證:保守值,僅供 Router 做上限比較 (unverified: conservative value).
const groqMaxContext = 32_000

// Capabilities implements GenerateClient.
// [F1224-36] The Router picks a tool-requiring request's provider by this flag.
func (c *GroqClient) Capabilities() Capabilities {
	return Capabilities{Text: true, ToolCalling: true, ImageInput: false, MaxContext: groqMaxContext}
}

// Generate implements GenerateClient.
func (c *GroqClient) Generate(ctx context.Context, req GenerateRequest) (GenerateResult, error) {
	return openAIChatGenerate(ctx, openAIChatTarget{
		name:    c.Name(),
		model:   c.Model,
		timeout: groqTimeout,
		post:    c.post,
		finishPayload: func(payload map[string]any) bool {
			payload["model"] = c.model
			return false
		},
		bodyRetryAfter: groqBodyRetryAfter,
		toolsSupported: true, // [F1224-30]
	}, req)
}

// post sends one request body. Same shape as (*OpenRouterClient).post minus
// the OpenRouter-only headers; transport and body-read failures come back as
// *Retryable and the body is read through io.LimitReader (groqMaxBody).
func (c *GroqClient) post(ctx context.Context, body []byte) (int, http.Header, []byte, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: "build_request", Err: err}
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: classifyTransport(err), Err: sanitiseTransportErr(err)}
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, groqMaxBody))
	if readErr != nil {
		return 0, nil, nil, &Retryable{Provider: c.Name(), Reason: "read_body", Err: readErr}
	}
	return resp.StatusCode, resp.Header, raw, nil
}
