package llm

import (
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// retryAfterSeconds matches a Retry-After value that is a plain non-negative
// decimal number of seconds. Signs, exponents and unit suffixes never match.
var retryAfterSeconds = regexp.MustCompile(`^\d+(\.\d+)?$`)

// groqTryAgain matches Groq's body hint "Please try again in 5m12.336s." The
// capture is one or more <number><unit> groups; the sentence's trailing '.' is
// outside it.
var groqTryAgain = regexp.MustCompile(`(?i)try again in\s+((?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+)`)

// parseRetryAfter reads the Retry-After header. [F1207-31]
// It returns (d, true) only for a usable, positive wait, capped at
// maxProviderCooldown; anything absent, zero, negative, past or malformed is
// (0, false) so the chain never cools down on a value it cannot trust.
func parseRetryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if retryAfterSeconds.MatchString(v) {
		// The regex leaves ErrRange (digit strings of ~309+ digits, f == +Inf)
		// as the only possible error. It is ignored on purpose: a huge value
		// means "wait long", the same as 99999999999999, so +Inf takes the cap.
		f, _ := strconv.ParseFloat(v, 64)
		// Decide the cap BEFORE converting to Duration so a huge value cannot
		// overflow or saturate platform-dependently.
		if f > maxProviderCooldown.Seconds() {
			return maxProviderCooldown, true
		}
		d := time.Duration(math.Round(f * 1e9))
		if d <= 0 {
			return 0, false
		}
		return d, true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return 0, false
		}
		if d > maxProviderCooldown {
			return maxProviderCooldown, true
		}
		return d, true
	}
	return 0, false
}

// groqBodyRetryAfter extracts the wait from Groq's 429 body. [F1207-32] It is
// only consulted when the header gave nothing usable, and only for Groq.
// raw is the FULL body (not the 256-byte log snippet).
func groqBodyRetryAfter(raw []byte) time.Duration {
	m := groqTryAgain.FindSubmatch(raw)
	if m == nil {
		return 0
	}
	d, err := time.ParseDuration(string(m[1]))
	if err != nil || d <= 0 {
		return 0
	}
	if d > maxProviderCooldown {
		return maxProviderCooldown
	}
	return d
}
