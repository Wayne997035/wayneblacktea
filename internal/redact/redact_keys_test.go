package redact_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
)

type fakeKey struct{ name, text, label string }

// fakeKeys holds one key per rule that names its credential type. The keys are
// put together at run time so no file holds a whole one.
func fakeKeys() []fakeKey {
	q := func(n int) string { return strings.Repeat("Qz7", n)[:n] }
	return []fakeKey{
		{"stripe", fakeStripePrefix + q(24), "[REDACTED:stripe-key]"},
		{"github classic", fakeGhPrefix + q(36), "[REDACTED:github-token]"},
		{"github fine-grained", fakeGhFineGrained + q(70), "[REDACTED:github-token]"},
		{"slack bot", fakeSlackBotPref + "1234567890-" + q(20), "[REDACTED:slack-token]"},
		{"slack user", "xo" + "xp-" + "1234567890-" + q(20), "[REDACTED:slack-token]"},
		{"aws", fakeAwsPrefix + strings.Repeat("Q7", 8), "[REDACTED:aws-access-key]"},
		{"google", "AI" + "za" + q(35), "[REDACTED:google-api-key]"},
		{"notion", "secret" + "_" + q(43), "[REDACTED:notion-secret]"},
		{"discord", "M" + "T" + q(50), "[REDACTED:discord-token]"},
		{"openai", "s" + "k-" + q(30), "[REDACTED:openai-key]"},
		{"jwt", "ey" + "J" + q(24) + "." + q(30) + "." + q(40), "[REDACTED:jwt]"},
	}
}

// check asserts ForLLM(in) is want and that a second pass changes nothing.
func check(t *testing.T, in, want string) {
	t.Helper()
	got := redact.ForLLM(in)
	if got != want {
		t.Errorf("ForLLM(%q) = %q, want %q", in, got, want)
	}
	if again := redact.ForLLM(got); again != got {
		t.Errorf("not a fixed point: %q -> %q", got, again)
	}
}

// [F1223-80] A key whose body looks like another key is replaced as a whole.
func TestForLLM_KeyContainingOtherKeyShapes(t *testing.T) {
	for _, k := range fakeKeys() {
		if k.name != "jwt" {
			in := "x ey" + "J" + strings.Repeat("h", 24) + ".abcde" + k.text + "fghij." + strings.Repeat("s", 40) + " y"
			check(t, in, "x [REDACTED:jwt] y")
		}
		if k.name == "discord" {
			check(t, "x s"+"k-abcde"+k.text+" y", "x [REDACTED:openai-key] y")
		}
	}
}

// [F1223-80] A false start of the same kind before a fixed-length key does not
// keep the real key from being replaced whole.
func TestForLLM_KeyAfterItsOwnPrefix(t *testing.T) {
	for _, k := range fakeKeys() {
		if k.name != "aws" && k.name != "google" && k.name != "notion" {
			continue
		}
		out := redact.ForLLM(k.text[:7] + "ABCDE" + k.text + " y")
		if !strings.HasSuffix(out, k.label+" y") {
			t.Errorf("%s left %q", k.name, out)
		}
	}
}

var onlyLabels = regexp.MustCompile(`^(\[REDACTED:[a-z-]+\])+$`)

// [F1223-81] Two keys with nothing between them leave no fragment.
func TestForLLM_AdjacentKeysLeaveNothing(t *testing.T) {
	for _, a := range fakeKeys() {
		for _, b := range fakeKeys() {
			if got := redact.ForLLM(a.text + b.text); !onlyLabels.MatchString(got) {
				t.Errorf("%s + %s left %q", a.name, b.name, got)
			}
		}
	}
}

// [F1223-81] The punctuation after a key stays.
func TestForLLM_KeepsPunctuationAfterKey(t *testing.T) {
	for _, k := range fakeKeys() {
		for _, p := range []string{". Next", ", next", ") next"} {
			// A dot is part of the discord token alphabet.
			if k.name == "discord" && p == ". Next" {
				continue
			}
			check(t, k.text+p, k.label+p)
		}
	}
}

// [F1223-84] A secret that directly follows another one is redacted too.
func TestForLLM_SecretRightAfterAnotherSecret(t *testing.T) {
	const secret = "hunter2hunter2"
	forms := []string{
		"pass" + "word=" + secret,
		"to" + "ken: " + secret,
		"signing" + "_key: " + secret,
		"private" + "_key : " + secret,
		"Bea" + "rer " + secret,
		"postgres" + "://u:" + secret + "@h/db",
	}
	firsts := map[string]string{
		"kv":     "api" + "_key=abc123",
		"bearer": "Bea" + "rer abc123",
		"dsn":    "postgres" + "://u:aa@h1",
		// Longer than any fixed-length key: the search resumes near the end.
		"long kv":     "to" + "ken=" + strings.Repeat("Qz7", 30),
		"long bearer": "Bea" + "rer " + strings.Repeat("Qz7", 25),
		"long dsn":    "postgres" + "://u:aa@" + strings.Repeat("h1.", 25),
	}
	for _, k := range fakeKeys() {
		firsts[k.name] = k.text
	}
	for name, first := range firsts {
		for _, sep := range []string{"_", "-", ".", ",", ";"} {
			for _, f := range forms {
				if got := redact.ForLLM(first + sep + f); strings.Contains(got, secret) {
					t.Errorf("%s%s%s left %q", name, sep, f, got)
				}
			}
		}
	}
}

// [F1223-89] The time grows with the length, not with its square: a repeated
// start of a match must not be searched again from every byte.
func TestForLLM_LongRepeatedInputIsFast(t *testing.T) {
	const size, limit = 64 << 10, 5 * time.Second
	for _, unit := range []string{"s" + "k-", "M" + "T", "Bea" + "rer", "to" + "ken=", "xo" + "xb-", "ey" + "J", "a://b:"} {
		in := strings.Repeat(unit, size/len(unit))
		start := time.Now()
		redact.ForLLM(in)
		if d := time.Since(start); d > limit {
			t.Errorf("%d bytes of %q took %s, limit %s", size, unit, d, limit)
		}
	}
}

// [F1223-84] A connection string next to another one keeps no password, with or
// without a lower-case or present scheme name.
func TestForLLM_DSNLeavesNoNeighbourPassword(t *testing.T) {
	const v = "hunter2hunter2"
	inputs := []string{
		"REDIS" + "://u:aa@h1,redis" + "://u:" + v + "@h2",
		"HTTP" + "://a:b@postgres" + "://u:" + v + "@h/db",
		"1" + "://a:b@postgres" + "://u:" + v + "@h/db",
		`["redis` + "://u:aa@h1:6379\",\"redis" + "://u:" + v + `@h2:6379"]`,
		"REDIS" + "://u:" + v + "@h",
		":" + "//u:" + v + "@h",
		"redis" + "://:" + v + "@h:6379/0", // [F1223-91]
		"postgres" + "://u:" + v + "@/db",  // [F1224-01]
		"pass" + "word=\\" + v,
	}
	for _, sep := range []string{"", ",", ".", "_", "-"} {
		inputs = append(inputs, "postgres"+"://u:aa@h1"+sep+"postgres"+"://u:"+v+"@h2")
	}
	for _, in := range inputs {
		if got := redact.ForLLM(in); strings.Contains(got, v) {
			t.Errorf("ForLLM(%q) = %q", in, got)
		}
	}
}

// [F1223-87] A field name in quotes, plain or escaped JSON, is redacted.
func TestForLLM_QuotedFieldNames(t *testing.T) {
	const v = "hunter2hunter2"
	for _, name := range []string{"password", "api_key", "token"} {
		check(t, `{"`+name+`":"`+v+`","n":1}`, `{"[REDACTED:kv-secret]","n":1}`)
		check(t, `{"`+name+`": "`+v+`"}`, `{"[REDACTED:kv-secret]"}`)
		check(t, `{\"`+name+`\":\"`+v+`\"}`, `{\"[REDACTED:kv-secret]"}`)
		check(t, `{"`+name+`" : " `+v+`"}`, `{"[REDACTED:kv-secret]"}`) // [F1224-03]
	}
	check(t, `{"max_tokens":5,"title":"token budget"}`, `{"max_tokens":5,"title":"token budget"}`)
	check(t, `{"token":"","n":1} {"token":" ","n":1}`, `{"token":"","n":1} {"token":" ","n":1}`)
}
