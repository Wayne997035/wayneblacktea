package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
