package llm

import "context"

// [F1209-20] OpenRouter's GenerateClient: a thin wrapper over the shared
// openAIChatGenerate. The models rule is copied from buildBody (which takes a
// JSONRequest, so it cannot be shared); the reasoning gate is the SAME
// c.reasoning CompleteJSON uses, so a mandatory-reasoning verdict learned on
// one path holds on the other.

var _ GenerateClient = (*OpenRouterClient)(nil)

// openRouterMaxContext is the context window Capabilities reports.
// 未驗證:保守值,僅供 Router 做上限比較 (unverified: conservative value, used
// only for an upper-bound comparison; OpenRouter's models[] differ per model).
const openRouterMaxContext = 32_000

// Capabilities implements GenerateClient.
func (c *OpenRouterClient) Capabilities() Capabilities {
	return Capabilities{Text: true, ToolCalling: false, ImageInput: false, MaxContext: openRouterMaxContext}
}

// Generate implements GenerateClient. See openAIChatGenerate for the request
// and error mapping; max_tokens gets the reasoning headroom on top.
func (c *OpenRouterClient) Generate(ctx context.Context, req GenerateRequest) (GenerateResult, error) {
	return openAIChatGenerate(ctx, openAIChatTarget{
		name:      c.Name(),
		model:     c.Model,
		timeout:   openRouterTimeout,
		post:      c.post,
		maxTokens: openRouterMaxTokens,
		finishPayload: func(payload map[string]any) bool {
			switch {
			case len(c.models) > 1:
				payload["models"] = c.models
			case len(c.models) == 1:
				payload["model"] = c.models[0]
			default:
				payload["model"] = c.model
			}
			return c.reasoning.Apply(payload)
		},
		onReasoningMandatory: func() { c.reasoning.MarkMandatory(c.Name()) },
	}, req)
}
