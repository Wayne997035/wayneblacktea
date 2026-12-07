package llm

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func retryHeader(v string) http.Header {
	h := http.Header{}
	if v != "" {
		h.Set("Retry-After", v)
	}
	return h
}

// TestParseRetryAfter_F1207_31_Seconds: plain decimal seconds are accepted,
// everything else is "no hint".
func TestParseRetryAfter_F1207_31_Seconds(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	valid := []struct {
		in   string
		want time.Duration
	}{
		{"120", 120 * time.Second},
		{"1.5", 1500 * time.Millisecond},
		{" 7 ", 7 * time.Second},
		{"0.0004", 400 * time.Microsecond},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.in, func(t *testing.T) {
			got, ok := parseRetryAfter(retryHeader(tc.in), now)
			if !ok || got != tc.want {
				t.Errorf("parseRetryAfter(%q) = %v,%v want %v,true", tc.in, got, ok, tc.want)
			}
		})
	}
	for _, in := range []string{"", "0", "0.0", "0.0000000001", "-5", "+5", "NaN", "Inf", "1e3", "5m", "abc"} {
		t.Run("invalid/"+in, func(t *testing.T) {
			if got, ok := parseRetryAfter(retryHeader(in), now); ok || got != 0 {
				t.Errorf("parseRetryAfter(%q) = %v,%v want 0,false", in, got, ok)
			}
		})
	}
}

// TestParseRetryAfter_F1207_31_CapAndOverflow: huge values cap at 30 minutes,
// never overflow, never go negative.
func TestParseRetryAfter_F1207_31_CapAndOverflow(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, in := range []string{"99999999999999", "1801", "1800", strings.Repeat("9", 400)} {
		t.Run(in[:min(len(in), 20)], func(t *testing.T) {
			got, ok := parseRetryAfter(retryHeader(in), now)
			if !ok || got != 30*time.Minute {
				t.Errorf("parseRetryAfter(len %d) = %v,%v want 30m,true", len(in), got, ok)
			}
		})
	}
	if got, ok := parseRetryAfter(retryHeader("1799"), now); !ok || got != 1799*time.Second {
		t.Errorf("1799 = %v,%v want 1799s,true (below the cap stays exact)", got, ok)
	}
}

// TestParseRetryAfter_F1207_31_HTTPDate: HTTP-date form, whole-second now.
func TestParseRetryAfter_F1207_31_HTTPDate(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	date := func(d time.Duration) string { return now.Add(d).UTC().Format(http.TimeFormat) }
	tests := []struct {
		name   string
		in     string
		want   time.Duration
		wantOK bool
	}{
		{"future 90s", date(90 * time.Second), 90 * time.Second, true},
		{"past 90s", date(-90 * time.Second), 0, false},
		{"future 3h capped", date(3 * time.Hour), 30 * time.Minute, true},
		{"now exactly", date(0), 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfter(retryHeader(tc.in), now)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("parseRetryAfter(%q) = %v,%v want %v,%v", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
