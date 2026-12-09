package llm

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
)

// ReasoningGate holds the sticky "this client's models need reasoning" flag.
// [F1209-07] Zero value is ready to use (reasoning off by default). Safe for
// concurrent use: both flags are atomics, no lock is ever held.
//
// Caller protocol:
//  1. sent := gate.Apply(payload) while building the request body.
//  2. On the response, if sent && IsReasoningMandatory(status, raw), call
//     gate.MarkMandatory(provider), rebuild the body (Apply now adds nothing)
//     and POST once more within the same ctx. The second response is handled
//     normally, with no further resend. [F1209-08]
type ReasoningGate struct {
	mandatory atomic.Bool
	warned    atomic.Bool
}

// Apply sets payload["reasoning"] = {"enabled": false} unless the gate is
// mandatory. It reports whether it added the key, and never overwrites an
// existing "reasoning" key (returns false). [F1209-07]
func (g *ReasoningGate) Apply(payload map[string]any) bool {
	if g.mandatory.Load() {
		return false
	}
	if _, exists := payload["reasoning"]; exists {
		return false
	}
	payload["reasoning"] = map[string]any{"enabled": false}
	return true
}

// Mandatory reports whether the sticky flag is set.
func (g *ReasoningGate) Mandatory() bool { return g.mandatory.Load() }

// MarkMandatory sets the sticky flag. [F1209-08] It logs exactly one slog.Warn
// per gate lifetime, however many goroutines race to set it.
func (g *ReasoningGate) MarkMandatory(provider string) {
	g.mandatory.Store(true)
	if g.warned.CompareAndSwap(false, true) {
		slog.Warn("llm: reasoning mandatory for this endpoint, resending without the reasoning parameter",
			"provider", provider)
	}
}

// IsReasoningMandatory reports whether an HTTP response is OpenRouter's
// "reasoning is mandatory" rejection: status 400 AND a JSON body whose
// error.message contains both "reasoning" and "mandatory" (case-insensitive).
// [F1209-09] The body is third-party text: only the parsed message substring
// is consulted, the text itself is never returned or logged here.
func IsReasoningMandatory(status int, body []byte) bool {
	if status != http.StatusBadRequest || len(body) == 0 {
		return false
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false
	}
	msg := strings.ToLower(parsed.Error.Message)
	return strings.Contains(msg, "reasoning") && strings.Contains(msg, "mandatory")
}
