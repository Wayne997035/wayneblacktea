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
	"slices"
	"strings"
)

// rule finds one credential shape.
type rule struct {
	re    *regexp.Regexp
	label string
	key   bool // the match names its own credential type
}

// kvWords are the field names of the kv-secret rule, matched in any case.
const kvWords = `password|passwd|pwd|api[_-]?key|secret|token|` +
	`auth_token|access_token|refresh_token|` +
	`private_key|client_secret|webhook_secret|signing_key|db_pass`

const jwtLabel = "[REDACTED:jwt]"

// longestTrigger is longer than any field name or key prefix. A match
// that starts inside a match longer than longestKey and ends after it starts
// within the last longestTrigger bytes of that match: its opening word is there
// and what follows the word (spaces, a quote, "=" or ":") is not part of it.
const longestTrigger = 24

// longestKey is longer than any match of a rule with a fixed length.
const longestKey = 64

// rules are all applied to the same text, so their order only decides which
// label a merged stretch gets when no key rule is in it.
var rules = []rule{
	// Stripe live secret keys
	{regexp.MustCompile(`sk_live_[A-Za-z0-9]+`), "[REDACTED:stripe-key]", true},
	// GitHub personal-access tokens
	{regexp.MustCompile(`ghp_[A-Za-z0-9]{30,}`), "[REDACTED:github-token]", true},
	// GitHub fine-grained PATs
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{60,}`), "[REDACTED:github-token]", true},
	// Slack bot tokens
	{regexp.MustCompile(`xoxb-[A-Za-z0-9-]+`), "[REDACTED:slack-token]", true},
	// Slack user/app tokens
	{regexp.MustCompile(`xox[apr]-[A-Za-z0-9-]+`), "[REDACTED:slack-token]", true},
	// AWS access key IDs
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "[REDACTED:aws-access-key]", true},
	// Google Cloud / Gemini API keys (AIza… 39 chars total)
	{regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35}`), "[REDACTED:google-api-key]", true},
	// Notion integration secrets (secret_… 50 chars total)
	{regexp.MustCompile(`secret_[A-Za-z0-9]{43}`), "[REDACTED:notion-secret]", true},
	// Discord bot tokens: base64url segments separated by dots, the first one
	// starting with MT (snowflake-encoded bot ID prefix)
	{regexp.MustCompile(`MT[A-Za-z0-9._\-]{40,}`), "[REDACTED:discord-token]", true},
	// OpenAI / Anthropic-style API keys (sk-...)
	{regexp.MustCompile(`sk-[A-Za-z0-9_\-]{20,}`), "[REDACTED:openai-key]", true},
	// JWTs (three base64url segments)
	{regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{20,}\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`), jwtLabel, true},
	// Generic Bearer tokens (RFC 6750). Matches "Bearer <token>" anywhere.
	{regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`), "[REDACTED:bearer]", false},
	// [F1223-84] URLs with embedded credentials, scheme://user:pass@host. The
	// scheme is optional and in any case: a neighbouring secret may have run
	// into it. [F1223-91] The user may be empty: redis://:pass@host is a common
	// form. [F1224-01] So may the host: postgres://user:pass@/db connects over a
	// local socket. [F1223-90] The empty user also makes a row of "://" one
	// match, the rest of the row being part of the password: taken one at a
	// time, each "://" would need its own pass in ForLLM.
	{regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+\-.]*)?://[^:\s/@]*:[^@\s]+@[^/\s]*`), "[REDACTED:dsn]", false},
	// Catch-all for "password=…", "api_key: …" and the like. [F1223-87] One
	// quote, plain or escaped, may follow the field name and precede the value,
	// which covers JSON; [F1224-03] spaces may follow either quote. A value
	// cannot start with "[", so a placeholder such as
	// "token=[REDACTED:github-token]" is not matched again.
	{
		regexp.MustCompile(`(?i)(?:` + kvWords + `)(?:\\?['"])?\s*[=:]\s*(?:\\?['"])?\s*\\*[^\[\s'"\\][^\[\s'"]*`),
		"[REDACTED:kv-secret]", false,
	},
}

// span is one stretch of text to replace.
type span struct {
	start, end int
	label      string
	key        bool
}

// find returns the matches of r in s, also those that start inside another one
// and end after it. [F1223-80] [F1223-81] [F1223-84]
//
// After a match no longer than longestKey the search resumes one byte later: a
// fixed-length key may start inside a false start of its own kind. A longer
// match comes from a rule without a length limit, where an earlier start would
// stop at the same end, so the search resumes longestTrigger bytes before the
// end, which keeps the time linear. [F1223-89] A JWT resumes after its first dot: the
// next token's header may lie whole inside this one's signature.
func (r rule) find(s string) []span {
	var out []span
	for pos := 0; pos < len(s); {
		loc := r.re.FindStringIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		out = append(out, span{start, end, r.label, r.key})
		pos = start + 1
		if end-start > longestKey {
			pos = end - longestTrigger
		}
		if r.label == jwtLabel {
			pos = start + strings.IndexByte(s[start:], '.') + 1
		}
	}
	return out
}

// redactOnce replaces every stretch of s that any rule matches. All rules see
// the text as written, so no replacement hides what another rule needs.
// [F1223-80] [F1223-81] [F1223-84] Overlapping matches become one stretch,
// labelled by the first key rule in it, else by the earliest match. Matches
// that only touch stay apart.
func redactOnce(s string) string {
	var spans []span
	for _, r := range rules {
		spans = append(spans, r.find(s)...)
	}
	if len(spans) == 0 {
		return s
	}
	slices.SortStableFunc(spans, func(a, b span) int { return a.start - b.start })
	merged := spans[:1]
	for _, n := range spans[1:] {
		last := &merged[len(merged)-1]
		if n.start >= last.end {
			merged = append(merged, n)
			continue
		}
		last.end = max(last.end, n.end)
		if n.key && !last.key {
			last.label, last.key = n.label, true
		}
	}
	var out strings.Builder
	pos := 0
	for _, m := range merged {
		out.WriteString(s[pos:m.start])
		out.WriteString(m.label)
		pos = m.end
	}
	out.WriteString(s[pos:])
	return out.String()
}

// ForLLM scrubs known credential patterns from s, replacing each match with a
// labelled placeholder. Empty input returns empty string. The same input always
// produces the same redacted output (useful for snapshot tests + log-based
// audit).
//
// The function MUST stay cheap (called per-tool-invocation in the MCP
// middleware path); regexes are compiled once at package init.
//
// [F1214-07] The result is a fixed point: ForLLM(ForLLM(s)) == ForLLM(s).
// Callers redact the same text twice (the auto-handoff handler, then the
// summarizer) and rely on the second pass changing nothing. So redactOnce is
// reapplied until the output stops changing. A placeholder starts with "[" and
// ends with "]", and a kv value cannot start with "[", so the key, bearer and
// kv rules gain no match from a placeholder. Only the dsn rule can, and each
// dsn match consumes a "://" that no placeholder puts back. So after the first
// pass, every pass that still changes the text removes at least one "://":
// strings.Count(s, "://") + 2 passes always reach the fixed point. That is only
// the safety limit: the dsn rule takes a whole row of "://" at once, so the
// number of passes does not grow with the text. [F1223-90] Text with
// nothing to redact costs one pass; text with something to redact costs at
// least two (the last one confirms no change).
func ForLLM(s string) string {
	if s == "" {
		return s
	}
	for range strings.Count(s, "://") + 2 {
		next := redactOnce(s)
		if next == s {
			break
		}
		s = next
	}
	return s
}
