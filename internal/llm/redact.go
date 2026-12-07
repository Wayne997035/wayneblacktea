package llm

import (
	"errors"
	"regexp"
	"strings"
)

// [F1207-37] redactSecrets removes credential-shaped text from provider error
// text before it reaches a log line or an error returned to a caller.
//
// Every rule is RE2 (linear time, no backreferences, no lookaround). Rules run
// in the fixed order S1, S2a x2 (secret-key arrays, [F1207-58]), S2, S2c,
// S3a x3, S3b x3, S3u, S3q, S4, S5, and every replacement is the literal
// "[REDACTED]". The array rules run BEFORE S2 and redact each element; S2 then
// still redacts the leading `[` and what follows it, so a header-style array
// (`X-Api-Key: ["K"]`) comes out as `X-Api-Key: [REDACTED]"[REDACTED]"]`:
// doubly redacted and ugly, but nothing leaks and it is a fixed point (pinned
// by R94a / R94b).
//
// Fixed point: redactSecrets(redactSecrets(x)) == redactSecrets(x). It holds
// because the token delimiter set (redactDelim) contains neither '[' nor ']',
// so "[REDACTED]" is always ONE token, S1 collapses whitespace to one space,
// and no rule re-emits a different scheme word.
const (
	// redactDelim is the character-class body of the token delimiters used by
	// S1 and S2. It must NOT contain '[' or ']' (fixed point).
	redactDelim = `\s"',;}\\&)>:`
	// redactTrimDelims is redactDelim expanded byte for byte (`\s` is
	// [\t\n\f\r ] in Go RE2): the characters redactBounded treats as a token
	// boundary when it drops a half token at the input cut. Both lists are pinned
	// together by TestRedactBounded_SE221_08_TrimDelimsMatchRedactDelim; change
	// one and the other must change with it.
	redactTrimDelims = " \t\n\f\r\"',;}\\&)>:"
	// redactKeyEnd is the terminal word of a secret-bearing key. `token` only
	// counts when preceded by '_' or '-', or when it is the tail of
	// access/auth/api/refresh/id (+ optional '_' or '-') so camelCase
	// accessToken / refreshToken / idToken match [F1207-52]; max_tokens /
	// prompt_tokens / token_count never match.
	redactKeyEnd = `(?:api[_-]?key|secret[_-]?key|private[_-]?key|access[_-]?key|secret|password|passwd|[_-]token|` +
		`(?:access|auth|api|refresh|id)[_-]?token)`
	redactKeyPre = `[A-Za-z0-9_-]*`
	redactMark   = `[REDACTED]`
	// redactSecretHdrNames is the header-name list shared by S2 and the
	// plain-key array rule. [F1207-58]
	redactSecretHdrNames = `authorization|proxy-authorization|x-api-key|api-key|x-goog-api-key|anthropic-organization-id|` +
		`openai-organization|x-auth-token|x-amz-security-token|ocp-apim-subscription-key`
)

// redactQuote describes one quoted-value opener for S3a / S3b: the opening
// delimiter, the body that runs to the first unescaped closer of its own kind,
// and the closer (end of input also closes, so an unterminated value is still
// redacted).
type redactQuote struct{ open, body, closer string }

var redactQuotes = []redactQuote{
	{`"`, `(?:[^"\\]|\\.|\\\z)*`, `(?:"|\z)`},
	{`'`, `(?:[^'\\]|\\.|\\\z)*`, `(?:'|\z)`},
	{`\\"`, `(?:[^\\]|\\[^"]|\\\z)*`, `(?:\\"|\z)`},
}

// redactRule is one compiled rule and its replacement template.
type redactRule struct {
	re   *regexp.Regexp
	repl string
	// fn, when set, replaces the template: sub[0] is the whole match and
	// sub[1..] its groups. [F1207-58]
	fn func(sub []string) string
}

// redactArrStrRe matches one quoted string (escaped-quote, double, single
// form) with its opener, body and closer captured; the closer group is empty
// when the string runs to the end of the text. [F1207-58]
var redactArrStrRe = regexp.MustCompile(
	`(\\")((?:[^\\]|\\[^"]|\\\z)*)(\\"|\z)|` +
		`(")((?:[^"\\]|\\.|\\\z)*)("|\z)|` +
		`(')((?:[^'\\]|\\.|\\\z)*)('|\z)`)

// redactRules is built once at init, in the normative order.
var redactRules = buildRedactRules()

// Known residuals [F1207-52]: a bare unquoted value on the line after the key
// (`api_key:<LF>K`); `api_key = ["K"]` is redacted twice
// (`[REDACTED]"[REDACTED]"]`), safe but ugly; camelCase keys outside
// access/auth/api/refresh/id (`sessionToken`, `bearerToken`, `csrfToken`) are
// not redacted (scope is the named shapes only). Known over-redaction:
// `secret:<LF>"quoted"` is redacted. [F1207-58] Arrays of objects
// (`{"api_key":[{"v":"K"}]}`), nested arrays (`{"api_key":[["K"]]}`; for
// `["a",["K"],"Z"]` the inner string is redacted but `"Z"` after the inner `]`
// is not) and Go `%v` header dumps (`map[X-Api-Key:[K Z]]`, the second value
// stays) are not fully redacted; an object after a first string has its keys
// and values redacted (`["a",{"v":"K"}]`).
func buildRedactRules() []redactRule {
	var rules []redactRule
	add := func(pattern, repl string) {
		rules = append(rules, redactRule{re: regexp.MustCompile(pattern), repl: repl})
	}
	addFn := func(pattern string, fn func(sub []string) string) {
		rules = append(rules, redactRule{re: regexp.MustCompile(pattern), fn: fn})
	}
	tok := `[^` + redactDelim + `]+`
	// S1: bearer <token>. Whitespace between scheme and token collapses to one
	// space; the token runs to the first delimiter.
	add(`(?i)\b(bearer)\s+`+tok, `${1} `+redactMark)
	// S2a: [F1207-58] a secret key followed by an array: every string element
	// becomes [REDACTED], numbers / true / false / null stay. Must run before S2.
	arrStr := `\\"(?:[^\\]|\\[^"]|\\\z)*(?:\\"|\z)|"(?:[^"\\]|\\.|\\\z)*(?:"|\z)|'(?:[^'\\]|\\.|\\\z)*(?:'|\z)`
	arr := `((?:[\s,0-9.eE+-]|null|true|false)*(?:` + arrStr + `)(?:` + arrStr + `|[^\]])*)(\]|\z)`
	arrFn := func(sub []string) string {
		body := redactArrStrRe.ReplaceAllStringFunc(sub[3], func(m string) string {
			g := redactArrStrRe.FindStringSubmatch(m)
			for _, i := range []int{1, 4, 7} {
				// A string is terminated only if its closer group captured a
				// real closing quote (never test HasSuffix: `"K\"` ends in a
				// quote that is an escape).
				if g[i] != "" {
					return g[i] + redactMark + g[i+2]
				}
			}
			return m
		})
		return sub[1] + sub[2] + body + sub[4]
	}
	addFn(`(?is)(^|[^A-Za-z0-9_-])(\\?["'](?:`+redactKeyPre+redactKeyEnd+`|authorization|token)\\?["']\s*:\s*\[)`+arr, arrFn)
	addFn(`(?is)(^|[^A-Za-z0-9_-])((?:`+redactKeyPre+redactKeyEnd+`|`+redactSecretHdrNames+`)\s*[=:]\s*\[)`+arr, arrFn)
	// S2: header-style "name: [scheme ]value". A scheme word is kept so that
	// "Authorization: Bearer [REDACTED]" re-emits unchanged.
	add(`(?i)\b(`+redactSecretHdrNames+`)`+
		`([ \t]*[:=][ \t]*)((?:(?:bearer|basic|token)[ \t]+)?)`+tok, `${1}${2}${3}`+redactMark)
	// S2c: cookie lines are replaced whole to end of line.
	add(`(?i)\b(set-cookie|cookie)([ \t]*:[ \t]*)[^\r\n]+`, `${1}${2}`+redactMark)
	// S3a: JSON-style quoted key, quoted value (bare "token" allowed here only).
	// (?s) lets an escaped newline sit inside a value, so it can only redact more.
	for _, q := range redactQuotes {
		add(`(?is)(^|[^A-Za-z0-9_-])(\\?["'](?:`+redactKeyPre+redactKeyEnd+`|authorization|token)\\?["']\s*:\s*)(`+
			q.open+`)`+q.body+`(`+q.closer+`)`, `${1}${2}${3}`+redactMark+`${4}`)
	}
	// S3b: plain key, quoted value.
	for _, q := range redactQuotes {
		add(`(?is)(^|[^A-Za-z0-9_-])(`+redactKeyPre+redactKeyEnd+`|authorization)(\s*[=:]\s*)(`+
			q.open+`)`+q.body+`(`+q.closer+`)`, `${1}${2}${3}${4}`+redactMark+`${5}`)
	}
	// S3u: plain key, bare value. `authorization` is NOT here: S2 owns header style.
	add(`(?i)(^|[^A-Za-z0-9_-])(`+redactKeyPre+redactKeyEnd+`)([ \t]*[=:][ \t]*)[^\s&,}"'\\]+`, `${1}${2}${3}`+redactMark)
	// S3q: secret-bearing URL query parameters.
	add(`(?i)([?&](?:key|token|auth|sig|signature)=)[^\s&"']+`, `${1}`+redactMark)
	// S4: well-known key shapes (sk-, gsk_, hf_, AIza, JWT).
	add(`\bsk-[A-Za-z0-9_-]{8,}|\bgsk_[A-Za-z0-9]{8,}|\bhf_[A-Za-z0-9]{8,}|\bAIza[0-9A-Za-z_-]{20,}`+
		`|\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`, redactMark)
	// S5: user:password@ in a URL.
	add(`://[^/\s:@]+:[^/\s@]+@`, `://`+redactMark+`@`)
	return rules
}

// redactSecrets applies every rule in order. It has NO size cap: it is
// unexported; call redactBounded unless the input is already bounded.
func redactSecrets(s string) string {
	for _, r := range redactRules {
		if r.fn != nil {
			s = r.re.ReplaceAllStringFunc(s, func(m string) string { return r.fn(r.re.FindStringSubmatch(m)) })
			continue
		}
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// redactSnippetWindowExtra is how many bytes beyond n redactedSnippet looks at,
// so a secret that straddles the truncation point is still seen whole. With
// n = 256 the window is 4096 bytes, which also bounds regex cost on a 1 MiB body.
const redactSnippetWindowExtra = 3840

// redactedSnippet is the body sink for provider error text. [F1207-38] It
// redacts FIRST and truncates SECOND, so a key that crosses the cut is
// replaced whole instead of leaking its first half. A cut that lands inside
// "[REDACTED]" is allowed. [SE221-02] The window is one byte wider than the
// bound redactBounded applies, so redactBounded sees that the body exceeds the
// window and does the cutting and half-token dropping itself; there is no
// second truncation logic here.
func redactedSnippet(raw []byte, n int) string {
	window := n + redactSnippetWindowExtra + 1
	if len(raw) < window {
		window = len(raw)
	}
	return redactBounded(string(raw[:window]), n)
}

// redactErrMax is the length cap for error text that leaves redaction through
// a non-snippet sink (transport errors, the chain log sink).
const redactErrMax = 1024

// redactBounded redacts s and cuts the result to n bytes ("..." appended when
// cut). [F1207-51] The input is first cut to n+redactSnippetWindowExtra bytes,
// so regex cost is bounded no matter how long a hostile endpoint's error text
// is, and a secret that straddles byte n is still seen whole before the cut.
// [SE221-02] When the input cut lands inside a token, the half token after the
// last delimiter past byte n is dropped: its tail was cut off, so no rule can
// recognise the leading half (S5 lacks its closing '@', S4 its length), and
// after earlier rules shrink the text that half could land inside the first n
// output bytes. The characters that count as a boundary are redactTrimDelims.
// The cut point stays >= n, so the first n input bytes are not discarded.
// [SE221-07] The cut can also land inside a userinfo password at a sub-delim
// (`; , & ' )` are legal there), so after the half token is dropped, a trailing
// `scheme://` authority that has no '/' or '@' after it is replaced whole.
func redactBounded(s string, n int) string {
	if lim := n + redactSnippetWindowExtra; len(s) > lim {
		s = s[:lim]
		if i := strings.LastIndexAny(s, redactTrimDelims); i >= n {
			s = s[:i+1]
		}
		if j := strings.LastIndex(s, "://"); j >= 0 && !strings.ContainsAny(s[j+3:], "/@ \t\r\n\f") {
			s = s[:j+3] + redactMark
		}
	}
	red := redactSecrets(s)
	if len(red) > n {
		return red[:n] + "..."
	}
	return red
}

// redactedErr is the error sanitiseTransportErr returns when it had to change
// the text. [F1207-47] It reports the redacted text, answers errors.Is for the
// original error's identity (timeouts and cancellations stay classifiable) and
// deliberately has NO Unwrap, so errors.As cannot hand back the raw error or
// its unredacted text.
type redactedErr struct {
	msg   string
	inner error
}

func (e *redactedErr) Error() string { return e.msg }

// Is reports whether target is in the original error's chain.
func (e *redactedErr) Is(target error) bool { return errors.Is(e.inner, target) }
