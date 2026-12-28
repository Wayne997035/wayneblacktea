package llm

import (
	"errors"
	"net/http"

	"github.com/anthropics/anthropic-sdk-go/option"
)

// AnthropicResponseCap returns the option that bounds every Anthropic SDK
// response body to 1 MiB (claudeMaxBody), the same cap ClaudeClient uses.
//
// Any code OUTSIDE internal/llm that builds an Anthropic SDK client directly
// (anthropic.NewClient) MUST pass this option, otherwise an oversized upstream
// response (or a hostile ANTHROPIC_BASE_URL proxy) is read fully into memory.
// [F1124-70]
func AnthropicResponseCap() option.RequestOption {
	return option.WithMiddleware(capResponseBody)
}

// AnthropicNoRedirect returns the option that makes an Anthropic SDK client
// refuse every redirect. net/http would take the X-Api-Key header along to
// another host, and with a 307 or 308 the conversation and its picture too.
// Except for that it is the client the SDK uses by default.
//
// Every anthropic.NewClient MUST pass it. [F1224-787]
func AnthropicNoRedirect() option.RequestOption {
	return option.WithHTTPClient(&http.Client{CheckRedirect: refuseRedirect})
}

var errRedirect = errors.New("llm: the provider answered with a redirect")

func refuseRedirect(*http.Request, []*http.Request) error { return errRedirect }
