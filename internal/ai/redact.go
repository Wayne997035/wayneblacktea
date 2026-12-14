package ai

import "github.com/Wayne997035/wayneblacktea/v2/internal/redact"

// RedactCredentials replaces common credential patterns with [REDACTED].
// Applied to LLM-emitted atom content before DB persistence (backend-security §3.1).
// Delegates to redact.ForLLM which maintains the full 15-pattern set including
// xox*, github_pat_, JWTs, Google API keys, and KV catch-alls.
func RedactCredentials(s string) string {
	return redact.ForLLM(s)
}

// RedactCredentialSlice returns a new slice with RedactCredentials applied to
// every element. nil in gives nil out; an empty non-nil slice gives an empty
// non-nil slice; the input is never mutated. [F1213-03]
func RedactCredentialSlice(ss []string) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = RedactCredentials(s)
	}
	return out
}
