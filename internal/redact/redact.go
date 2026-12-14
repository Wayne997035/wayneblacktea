// Package redact provides credential-pattern scrubbing for strings shipped
// to upstream LLM providers, log sinks, or persisted fields. The function
// set is intentionally regex-based (vs. structured parsing) so it MUST be
// applied as a defence-in-depth layer alongside structured payload design,
// not as the only credential filter.
//
// Pattern set covers common credential shapes across languages (API keys,
// bearer tokens, DB connection strings, cloud access keys). Even imperfect
// regex is better than nothing — coverage > precision.
package redact

import (
	"regexp"
	"strings"
)

// pattern bundles a compiled regex with the placeholder used for matches.
type pattern struct {
	re    *regexp.Regexp
	label string
}

// orderedPatterns lists credential regexes in priority order. More-specific
// patterns (sk_live, ghp_, AKIA…) MUST run before catch-alls (kv-secret,
// dsn) so the resulting placeholder names the actual credential type.
var orderedPatterns = []pattern{
	// Stripe live secret keys
	{regexp.MustCompile(`sk_live_[A-Za-z0-9]+`), "[REDACTED:stripe-key]"},
	// GitHub personal-access tokens
	{regexp.MustCompile(`ghp_[A-Za-z0-9]{30,}`), "[REDACTED:github-token]"},
	// GitHub fine-grained PATs
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{60,}`), "[REDACTED:github-token]"},
	// Slack bot tokens
	{regexp.MustCompile(`xoxb-[A-Za-z0-9-]+`), "[REDACTED:slack-token]"},
	// Slack user/app tokens
	{regexp.MustCompile(`xox[apr]-[A-Za-z0-9-]+`), "[REDACTED:slack-token]"},
	// AWS access key IDs
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "[REDACTED:aws-access-key]"},
	// Google Cloud / Gemini API keys (AIza… 39 chars total)
	{regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35}`), "[REDACTED:google-api-key]"},
	// Notion integration secrets (secret_… 50 chars total)
	{regexp.MustCompile(`secret_[A-Za-z0-9]{43}`), "[REDACTED:notion-secret]"},
	// Discord bot tokens — three base64url segments separated by dots,
	// first segment starts with MT (snowflake-encoded bot ID prefix)
	{regexp.MustCompile(`MT[A-Za-z0-9._\-]{40,}`), "[REDACTED:discord-token]"},
	// OpenAI / Anthropic-style API keys (sk-...)
	{regexp.MustCompile(`sk-[A-Za-z0-9_\-]{20,}`), "[REDACTED:openai-key]"},
	// JWTs (three base64url segments). MUST come after openai-key so an
	// sk-prefixed token isn't accidentally matched by a JWT-shaped tail;
	// however the eyJ prefix anchors this pattern unambiguously.
	{regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{20,}\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`), "[REDACTED:jwt]"},
	// Generic Bearer tokens (RFC 6750). Matches "Bearer <token>" anywhere.
	{regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`), "[REDACTED:bearer]"},
	// DSN-style URLs with embedded credentials (postgres://, mongodb://, redis://, mysql://, https://user:pass@…)
	// Match scheme://user:pass@host — the credentials live between :// and @.
	{regexp.MustCompile(`[a-z][a-z0-9+\-.]*://[^:\s/@]+:[^@\s]+@[^/\s]+`), "[REDACTED:dsn]"},
	// Catch-all for KV-style "password=…", "api_key=…", "secret=…", "token=…", etc.
	// MUST be last because it would otherwise eat narrower matches. The negative
	// lookahead-style guard "[^\[\s'\"]" on the value's first char prevents this
	// pattern from re-redacting already-replaced segments such as
	// "token=[REDACTED:github-token]" — whose value begins with "[".
	//
	// Word set covers: legacy "password" + short forms (passwd, pwd), OAuth
	// flows (auth_token, access_token, refresh_token), structured creds
	// (private_key, client_secret, webhook_secret, signing_key), DB password
	// (db_pass). Each new word MUST be lowercase here; (?i) makes the
	// match case-insensitive.
	{regexp.MustCompile(`(?i)(` +
		`password|passwd|pwd|api[_-]?key|secret|token|` +
		`auth_token|access_token|refresh_token|` +
		`private_key|client_secret|webhook_secret|signing_key|db_pass` +
		`)\s*[=:]\s*['"]?[^\[\s'"]+`), "[REDACTED:kv-secret]"},
}

// ForLLM scrubs known credential patterns from s, replacing each match with a
// labelled placeholder. Empty input returns empty string. Order of patterns
// is fixed and deterministic so the same input always produces the same
// redacted output (useful for snapshot tests + log-based audit).
//
// The function MUST stay cheap (called per-tool-invocation in the MCP
// middleware path); regexes are compiled once at package init.
//
// [F1214-07] The result is a fixed point: ForLLM(ForLLM(s)) == ForLLM(s).
// Callers redact the same text twice (the auto-handoff handler, then the
// summarizer) and rely on the second pass changing nothing. One pass is not
// enough: a later rule's placeholder can complete an earlier rule's match
// ("x://a" + "[REDACTED:kv-secret]" + "'@h" is user:pass@host to the dsn
// rule). So the whole list is reapplied until the output stops changing.
// Only the dsn rule can match text that an earlier pass produced (no other
// rule's trigger word is followed by "=", ":" or a space inside a
// placeholder), and each dsn match consumes a "://" that no placeholder puts
// back. So after the first pass, every pass that still changes the text
// removes at least one "://": strings.Count(s, "://") + 2 passes always reach
// the fixed point. Text with nothing to redact costs one pass; text with
// something to redact costs at least two (the last one confirms no change).
func ForLLM(s string) string {
	if s == "" {
		return s
	}
	out := s
	for range strings.Count(s, "://") + 2 {
		prev := out
		for _, p := range orderedPatterns {
			out = p.re.ReplaceAllString(out, p.label)
		}
		if out == prev {
			break
		}
	}
	return out
}
