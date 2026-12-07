package llm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// realSDKError obtains a genuine *anthropic.Error (carrying the request URL
// with userinfo and the JSON response body) by calling Messages.New against a
// 400 server. A struct literal would NOT embed the body in .Error().
func realSDKError(t *testing.T) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req_x")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"SECRETBODY"}}`))
	}))
	t.Cleanup(srv.Close)
	base := strings.Replace(srv.URL, "http://", "http://user:s3cret@", 1)
	client := anthropic.NewClient(option.WithAPIKey("k"), option.WithBaseURL(base), option.WithMaxRetries(0))
	_, err := client.Messages.New(context.Background(), anthropic.MessageNewParams{
		Model:     anthropic.Model("claude-haiku-4-5"),
		MaxTokens: 1,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))},
	})
	if err == nil {
		t.Fatal("Messages.New err = <nil>, want 400")
	}
	return err
}

// [F1127-70]
func TestSanitiseProviderErr_StripsURLUserinfoAndBody(t *testing.T) {
	raw := realSDKError(t)
	// Positive control: the raw error really carries both secrets, else the
	// assertions below would be vacuous.
	for _, s := range []string{"s3cret", "SECRETBODY"} {
		if !strings.Contains(raw.Error(), s) {
			t.Fatalf("raw SDK error lacks %q, test would be vacuous: %q", s, raw.Error())
		}
	}

	t.Run("sdk_error_reduced_to_status_and_request_id", func(t *testing.T) {
		got := SanitiseProviderErr(raw)
		if got == nil {
			t.Fatal("got nil")
		}
		const want = "anthropic API error: status=400 request_id=req_x"
		if got.Error() != want {
			t.Errorf("msg = %q, want %q", got.Error(), want)
		}
		var apiErr *anthropic.Error
		if errors.As(got, &apiErr) {
			t.Error("errors.As still recovers *anthropic.Error (raw error reachable)")
		}
	})
	t.Run("context_canceled_still_matches", func(t *testing.T) {
		got := SanitiseProviderErr(context.Canceled)
		if !errors.Is(got, context.Canceled) {
			t.Errorf("errors.Is(%v, context.Canceled) = false", got)
		}
	})
	t.Run("nil_stays_nil", func(t *testing.T) {
		if got := SanitiseProviderErr(nil); got != nil {
			t.Errorf("got %v, want nil", got)
		}
	})
}

// TestSanitiseTransportErr_F1207_47_IdentityAndRedaction pins the shared
// sanitiser: always redact, keep errors.Is identity, offer no Unwrap, return
// the same pointer when nothing changed.
func TestSanitiseTransportErr_F1207_47_IdentityAndRedaction(t *testing.T) {
	const k = "KKKKKKKKKK"
	t.Run("a lowercase bearer redacted", func(t *testing.T) {
		in := errors.New("Get x: bearer " + k + " refused")
		if !strings.Contains(in.Error(), k) {
			t.Fatal("positive control: input lacks the secret")
		}
		if got := sanitiseTransportErr(in).Error(); got != "Get x: bearer [REDACTED] refused" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("b identity kept and no Unwrap", func(t *testing.T) {
		in := fmt.Errorf("dial: Authorization: Bearer "+k+": %w", context.DeadlineExceeded)
		if !strings.Contains(in.Error(), k) {
			t.Fatal("positive control: input lacks the secret")
		}
		r := sanitiseTransportErr(in)
		if want := "dial: Authorization: Bearer [REDACTED]: context deadline exceeded"; r.Error() != want {
			t.Errorf("Error() = %q, want %q", r.Error(), want)
		}
		if !errors.Is(r, context.DeadlineExceeded) {
			t.Error("errors.Is(DeadlineExceeded) = false, identity lost")
		}
		if errors.Unwrap(r) != nil {
			t.Error("errors.Unwrap(result) != nil, raw error is reachable")
		}
		var wrapped interface{ Unwrap() error }
		if errors.As(r, &wrapped) {
			t.Error("errors.As recovered an Unwrap-capable error, raw text is reachable")
		}
	})
	t.Run("c sentinel with nothing to redact is returned as is", func(t *testing.T) {
		got := sanitiseTransportErr(context.DeadlineExceeded)
		//nolint:errorlint // pointer identity is the assertion
		if got != context.DeadlineExceeded {
			t.Errorf("got %v, want the same sentinel", got)
		}
	})
	t.Run("d clean error returns the same pointer", func(t *testing.T) {
		in := errors.New("connect: connection refused")
		if got := sanitiseTransportErr(in); got != in { //nolint:errorlint // pointer identity is the assertion
			t.Errorf("got a different error value %v", got)
		}
	})
	t.Run("nil stays nil", func(t *testing.T) {
		if got := sanitiseTransportErr(nil); got != nil {
			t.Errorf("got %v", got)
		}
	})
}

// TestSanitiseProviderErr_F1207_47_NonSDKRedacted pins the shared sinks that
// change behaviour without a source edit: SanitiseProviderErr and
// sanitiseClaudeErr now redact non-SDK errors, and the SDK path is unchanged.
func TestSanitiseProviderErr_F1207_47_NonSDKRedacted(t *testing.T) {
	const k = "KKKKKKKKKK"
	t.Run("a wrapped canceled keeps identity", func(t *testing.T) {
		in := fmt.Errorf("x: bearer "+k+": %w", context.Canceled)
		if !strings.Contains(in.Error(), k) {
			t.Fatal("positive control: input lacks the secret")
		}
		got := SanitiseProviderErr(in)
		if got.Error() != "x: bearer [REDACTED]: context canceled" {
			t.Errorf("Error() = %q", got.Error())
		}
		if !errors.Is(got, context.Canceled) {
			t.Error("errors.Is(context.Canceled) = false")
		}
	})
	t.Run("c x-api-key without a space", func(t *testing.T) {
		in := errors.New("x-api-key:" + k)
		if got := sanitiseClaudeErr(in).Error(); got != "x-api-key:[REDACTED]" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("d SDK error path unchanged", func(t *testing.T) {
		got := sanitiseClaudeErr(realSDKError(t))
		if want := "anthropic API error: status=400 request_id=req_x"; got.Error() != want {
			t.Errorf("got %q, want %q", got.Error(), want)
		}
	})
}

// hostileTransportText is the 4 MiB text net/http builds for a 1 MiB
// non-printable status line (literal backslash-x-0-1).
func hostileTransportText() string {
	return "malformed HTTP response \"" + strings.Repeat("\\x01", 1<<20) + "\""
}

// [F1207-51] TestSanitiseTransportErr_F1207_51_BoundedOn4MiB: AC 1.
func TestSanitiseTransportErr_F1207_51_BoundedOn4MiB(t *testing.T) {
	in := errors.New(hostileTransportText())
	if len(in.Error()) < 4<<20 {
		t.Fatalf("positive control: input is %d bytes, want >= 4 MiB", len(in.Error()))
	}
	start := time.Now()
	got := sanitiseTransportErr(in)
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s, bound 1s", d)
	}
	var re *redactedErr
	if !errors.As(got, &re) {
		t.Fatalf("result is %T, want *redactedErr", got)
	}
	msg := got.Error()
	if len(msg) > 1027 {
		t.Errorf("len = %d, want <= 1027", len(msg))
	}
	if !strings.HasSuffix(msg, "...") || !strings.HasPrefix(msg, "malformed HTTP response \"") {
		t.Errorf("shape wrong: %q...%q", msg[:30], msg[len(msg)-10:])
	}
}

// [F1207-51] TestSanitiseTransportErr_F1207_51_TruncationKeepsIdentity: AC 7.
func TestSanitiseTransportErr_F1207_51_TruncationKeepsIdentity(t *testing.T) {
	in := fmt.Errorf("%s: %w", strings.Repeat("x", 1500), context.DeadlineExceeded)
	r := sanitiseTransportErr(in)
	if want := strings.Repeat("x", 1024) + "..."; r.Error() != want {
		t.Errorf("Error() len %d, want %d", len(r.Error()), len(want))
	}
	if !errors.Is(r, context.DeadlineExceeded) {
		t.Error("errors.Is(DeadlineExceeded) = false")
	}
	if errors.Unwrap(r) != nil {
		t.Error("result has Unwrap, raw error reachable")
	}
}

// [F1207-51] TestSanitiseTransportErr_F1207_51_Boundary: AC 8.
func TestSanitiseTransportErr_F1207_51_Boundary(t *testing.T) {
	in1024 := errors.New(strings.Repeat("x", 1024))
	if got := sanitiseTransportErr(in1024); got != in1024 {
		t.Errorf("1024 bytes: got a different error %T", got)
	}
	in1025 := errors.New(strings.Repeat("x", 1025))
	got := sanitiseTransportErr(in1025)
	var re *redactedErr
	if !errors.As(got, &re) {
		t.Fatalf("1025 bytes: result is %T, want *redactedErr", got)
	}
	if want := strings.Repeat("x", 1024) + "..."; got.Error() != want {
		t.Errorf("1025 bytes: Error() len %d, want %d", len(got.Error()), len(want))
	}
}

// serveMalformedStatusLine starts a raw TCP server: it reads the request up
// to the blank line, writes 1 MiB of \x01 plus CRLF, and closes.
func serveMalformedStatusLine(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }() // throwaway test connection
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				br := bufio.NewReader(c)
				for {
					line, rerr := br.ReadString('\n')
					if rerr != nil || line == "\r\n" {
						break
					}
				}
				_, _ = c.Write([]byte(strings.Repeat("\x01", 1<<20) + "\r\n")) // client aborts early; write error expected
			}(conn)
		}
	}()
	return ln.Addr().String()
}

// [F1207-51] TestTransportErr_F1207_51_MalformedStatusLineEndToEnd: AC 3.
// setEndpoint's client has no header limit (F1207-59 deliberately does not
// cover it), so this is the user path where the unbounded text arrives.
func TestTransportErr_F1207_51_MalformedStatusLineEndToEnd(t *testing.T) {
	addr := serveMalformedStatusLine(t)

	// Positive control: a plain client really gets a > 1 MiB error text.
	plainReq, rerr := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr, http.NoBody)
	if rerr != nil {
		t.Fatal(rerr)
	}
	resp, cerr := (&http.Client{Timeout: 10 * time.Second}).Do(plainReq)
	if cerr == nil {
		_ = resp.Body.Close()
		t.Fatal("positive control: plain GET succeeded")
	}
	if len(cerr.Error()) <= 1<<20 {
		t.Fatalf("positive control: plain client error is %d bytes, want > 1 MiB: %.80q", len(cerr.Error()), cerr.Error())
	}

	buf := captureLogs(t)
	client, err := NewOpenRouterClient(OpenRouterConfig{APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	client.setEndpoint("http://" + addr)
	chain := NewChain(client)

	start := time.Now()
	_, err = chain.CompleteJSON(context.Background(), JSONRequest{Task: "t", System: "s", User: "u"})
	if d := time.Since(start); d > time.Second {
		t.Errorf("CompleteJSON took %s, bound 1s", d)
	}
	var all *ErrAllProvidersFailed
	if !errors.As(err, &all) || len(all.Attempts) != 1 {
		t.Fatalf("err = %v, want *ErrAllProvidersFailed with 1 attempt", err)
	}
	var retry *Retryable
	if !errors.As(all.Attempts[0].Err, &retry) {
		t.Fatalf("attempt err is %T, want *Retryable", all.Attempts[0].Err)
	}
	if retry.Reason != "network" {
		t.Errorf("Reason = %q, want network", retry.Reason)
	}
	if n := len(retry.Err.Error()); n > 1027 {
		t.Errorf("retry.Err.Error() = %d bytes, want <= 1027", n)
	}
	if buf.Len() >= 4096 {
		t.Errorf("log buffer is %d bytes, want < 4096", buf.Len())
	}
}

// [F1207-67] TestSanitiseClaudeErr_F1207_67_RequestIDBounded.
func TestSanitiseClaudeErr_F1207_67_RequestIDBounded(t *testing.T) {
	mk := func(status int, id string) error {
		return sanitiseClaudeErr(&anthropic.Error{StatusCode: status, RequestID: id})
	}
	pre := func(status int) string { return fmt.Sprintf("anthropic API error: status=%d request_id=", status) }
	cases := []struct {
		name   string
		status int
		id     string
		want   string
	}{
		{"normal", 429, "req_011CeME4MStM56TRJaC3dWRJ", pre(429) + "req_011CeME4MStM56TRJaC3dWRJ"},
		{"exactly64", 429, "req_" + strings.Repeat("a", 60), pre(429) + "req_" + strings.Repeat("a", 60)},
		{"65bytes", 429, "req_" + strings.Repeat("a", 61), pre(429) + "req_" + strings.Repeat("a", 60) + "..."},
		{"key_shaped", 429, "sk-ant-api03-AAAAAAAAAAAAAAAA", pre(429) + "[REDACTED]"},
		{"field_shaped", 429, "req_x api_key=SECRETVALUE0123", pre(429) + "req_x api_key=[REDACTED]"},
		{"straddle", 429, strings.Repeat("x", 50) + " Bearer KKKKKKKKKKKK", pre(429) + strings.Repeat("x", 50) + " Bearer [REDAC..."},
		// Added beyond the spec rows: the spec's "straddle" row survives a
		// cut-before-redact mutation because the Bearer rule has no minimum
		// length. A bare sk- key cut to fewer than 8 key characters does leak.
		{"straddle_bare_key", 429, strings.Repeat("x", 55) + " sk-KKKKKKKKKKKK", pre(429) + strings.Repeat("x", 55) + " [REDACTE..."},
		{"empty", 429, "", pre(429)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mk(tc.status, tc.id).Error()
			if got != tc.want {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
			var apiErr *anthropic.Error
			if errors.As(mk(tc.status, tc.id), &apiErr) {
				t.Error("raw *anthropic.Error reachable")
			}
		})
	}
	t.Run("4MiB", func(t *testing.T) {
		id := strings.Repeat("x", 1<<22)
		start := time.Now()
		got := mk(500, id).Error()
		if d := time.Since(start); d > time.Second {
			t.Errorf("took %s, bound 1s", d)
		}
		if want := pre(500) + strings.Repeat("x", 64) + "..."; got != want {
			t.Errorf("got len %d, want len %d", len(got), len(want))
		}
	})
}
