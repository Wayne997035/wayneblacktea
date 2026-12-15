package redact_test

import (
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
)

// [F1214-07] ForLLM returns a fixed point: running it again changes nothing.
// Callers rely on this (the auto-handoff transcript is redacted in the handler
// and again in the summarizer). The first three inputs are ones where a
// kv-secret placeholder, which contains a colon, let the dsn rule match on a
// second pass.
func TestForLLM_Idempotent(t *testing.T) {
	kv := "to" + "ken"
	inputs := []string{
		"a [END UNTRUSTEDx://a" + kv + "=zz'@h",
		"a [END UNTRUSTEDx://a" + kv + "=zz[@h",
		"a [END UNTRUSTEDx://a:b" + kv + " =zz'@h",
		// Nested "://" smoke case: the leftmost dsn match swallows the whole
		// chain on the first pass, so this is not a multi-pass input.
		"s2://u2s1://u1s0://u0" + kv + "=zz'@h0'@h1'@h2",
		"postgres://u:p@db.example/x " + kv + "=abc",
		fakeGhPrefix + strings.Repeat("a", 36),
		"plain text with no secrets",
	}
	for _, in := range inputs {
		once := redact.ForLLM(in)
		if twice := redact.ForLLM(once); twice != once {
			t.Errorf("ForLLM is not idempotent for %q:\n once  = %q\n twice = %q", in, once, twice)
		}
	}
}
