// Package llm provides a provider-neutral abstraction for JSON text-generation
// LLM tasks (e.g. activity classification, content analysis, concept review).
//
// The package intentionally returns raw model text — feature-specific packages
// own their own prompts and result validation. The provider layer only sends
// messages and returns the model's textual response, plus a typed retry hint
// so the chain layer can decide whether to fall through to the next provider.
//
// SECURITY: provider implementations MUST
//   - keep API keys in headers only (never in URL query strings),
//   - apply io.LimitReader (1 MiB) to every response body,
//   - apply context.WithTimeout per call (not just http.Client.Timeout),
//   - never log Authorization headers, prompt bodies, or response bodies.
package llm

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"time"
)

// JSONRequest is the provider-neutral input to a single JSON completion call.
// Task is a short string identifier ("classify", "analyze", "review") used
// only for log labelling — it is not sent to the model.
type JSONRequest struct {
	Task        string
	System      string
	User        string
	MaxTokens   int
	Temperature float64
	JSONMode    bool
}

// JSONClient is the contract every provider implements. CompleteJSON returns
// the model's raw text on success; the caller decodes/validates the JSON.
//
// Errors SHOULD be wrapped in a Retryable when the chain layer should fall
// through to the next provider (timeout, network, 429, 5xx, empty content,
// invalid JSON). Permanent errors (e.g. 401 unauthorised on a misconfigured
// key) MAY be returned plain — the chain still falls through but the failure
// is logged at WARN per provider, ERROR only when the whole chain fails.
type JSONClient interface {
	// Name returns a stable provider identifier ("openrouter", "claude",
	// "groq") for log labelling. It MUST NOT include keys or secrets.
	Name() string
	CompleteJSON(ctx context.Context, req JSONRequest) (string, error)
}

// UsageReporter is the optional interface a JSONClient implements to hand its
// response's token usage (the Usage type in generate.go) to the chain, which
// records it to the cost ledger — [F1207-08]. Zero values mean "the provider
// did not report it", never "free".
// Providers that do not implement it are recorded with zero tokens.
// CompleteJSONUsage MUST behave exactly like CompleteJSON apart from the extra
// return value. On error Usage is zero unless the provider had already
// parsed a usage block (e.g. a response with empty content still cost tokens).
type UsageReporter interface {
	CompleteJSONUsage(ctx context.Context, req JSONRequest) (string, Usage, error)
}

// maxReportedTokens caps a per-direction, per-call token count before it is
// recorded. [F1207-49] It is an order of magnitude above any single-call
// context a configured chain model plausibly reports, and low enough that two
// rows at the cap cannot overflow anything downstream.
const maxReportedTokens = 10_000_000

// parseOpenAIUsage decodes the usage block shared by every OpenAI-compatible
// chat completion response (Groq, OpenRouter, openai-compatible).
// [F1207-49] It is decoded separately from the answer so a usage block of the
// wrong type or range can never turn a correct answer into invalid_json. Any
// decode error yields the zero Usage for BOTH fields (all-or-nothing: Go fills
// the good fields before returning the error, and they are deliberately not
// kept). An absent or null block is the zero Usage.
func parseOpenAIUsage(raw json.RawMessage) Usage {
	if len(raw) == 0 {
		return Usage{}
	}
	var u struct {
		PromptTokens     float64 `json:"prompt_tokens"`
		CompletionTokens float64 `json:"completion_tokens"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		slog.Debug("llm: usage unparseable")
		return Usage{}
	}
	return Usage{InputTokens: clampTokens(u.PromptTokens), OutputTokens: clampTokens(u.CompletionTokens)}
}

// clampTokens converts a provider-reported token count to a safe int.
// [F1207-49] NaN, values below 1 -> 0; values above maxReportedTokens are
// capped; fractions truncate. The explicit NaN branch is required because
// int(NaN) is implementation-defined (Go spec, Conversions).
func clampTokens(f float64) int {
	if math.IsNaN(f) || f < 1 {
		return 0
	}
	if f > maxReportedTokens {
		return maxReportedTokens
	}
	return int(f)
}

// clampInt bounds an already-integer token count to 0..maxReportedTokens.
// [F1207-49] Used by Chain.recordCost, the single choke point for every
// provider (including Claude, whose usage is not parsed here).
func clampInt(n int) int {
	if n < 0 {
		return 0
	}
	if n > maxReportedTokens {
		return maxReportedTokens
	}
	return n
}

// Reason labels used by Retryable.Reason. Centralised so the chain log
// vocabulary is stable and grep-able.
const (
	reasonTimeout      = "timeout"
	reasonCancelled    = "cancelled"
	reasonNetwork      = "network"
	reasonHTTP429      = "http_429"
	reasonHTTP5xx      = "http_5xx"
	reasonInvalidJSON  = "invalid_json"
	reasonEmptyContent = "empty_content"
	reasonProviderErr  = "provider_error"
)

// Retryable wraps an error that the chain layer SHOULD treat as a signal to
// fall through to the next provider. It is intentionally minimal — chain.go
// uses errors.As to detect it, never unwraps further than needed.
type Retryable struct {
	// Provider is the provider that produced this error (e.g. "openrouter").
	Provider string
	// Reason is a short, sanitised human-readable label used in logs.
	// Examples: "timeout", "network", "http_429", "http_5xx", "empty_content",
	// "invalid_json".
	Reason string
	// Err is the underlying transport / decode error. Sanitised by the
	// provider layer — must not contain Authorization headers, full URLs
	// with query secrets, or full response bodies.
	Err error
	// RetryAfter is the provider's own "do not call me again before" hint,
	// set on a 429 only. [F1207-32] 0 = no hint (Chain never cools down on it).
	RetryAfter time.Duration
}

// Error returns a sanitised description suitable for slog warn/error.
// Format: "<provider>: <reason>: <wrapped error>".
func (r *Retryable) Error() string {
	if r.Err == nil {
		return r.Provider + ": " + r.Reason
	}
	return r.Provider + ": " + r.Reason + ": " + r.Err.Error()
}

// Unwrap exposes the underlying error for errors.Is / errors.As callers.
func (r *Retryable) Unwrap() error { return r.Err }
