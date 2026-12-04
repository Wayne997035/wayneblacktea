package llm

import (
	"context"
	"errors"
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
