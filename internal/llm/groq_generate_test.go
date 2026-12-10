package llm

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestGroqGenerate_PlainModel_ParsesUsage(t *testing.T) {
	// [F1209-21]
	t.Run("429_body_retry_after_fallback", checkGroq429BodyFallback)
	srv := newGenRecorder(t, 200,
		`{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`, nil)
	c := newTestGroqClient(t, srv.URL, "g-model")

	res, err := c.Generate(context.Background(), GenerateRequest{System: "sys", User: "hello", Temperature: 0.5, MaxTokens: 300})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Text != "hi" || res.StopReason != "stop" || res.Usage != (Usage{InputTokens: 10, OutputTokens: 5}) ||
		res.Provider != provGroq || res.Model != "g-model" || res.Latency <= 0 {
		t.Errorf("result = %+v", res)
	}
	bodies, headers := srv.snapshot()
	checkGroqRequestBody(t, bodies[0])
	checkGroqHeaders(t, headers[0])

	// Defaults: MaxTokens 0 -> 1024, no system, no temperature.
	if _, err := c.Generate(context.Background(), GenerateRequest{User: "hello"}); err != nil {
		t.Fatalf("Generate (defaults): %v", err)
	}
	bodies, _ = srv.snapshot()
	checkGroqDefaultBody(t, bodies[1])
}

func checkGroqHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if h.Get("Authorization") != "Bearer "+"test-key" || h.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", h)
	}
	if h.Get("HTTP-Referer") != "" || h.Get("X-OpenRouter-Title") != "" {
		t.Errorf("OpenRouter-only headers leaked to Groq: %v", h)
	}
}

func checkGroqDefaultBody(t *testing.T, b map[string]any) {
	t.Helper()
	if got := b["max_tokens"]; got != float64(1024) {
		t.Errorf("default max_tokens = %v, want 1024", got)
	}
	if _, has := b["temperature"]; has {
		t.Errorf("temperature present for Temperature 0: %#v", b)
	}
	if msgs := messagesOf(t, b); len(msgs) != 1 {
		t.Errorf("messages = %#v, want a single user message", msgs)
	}
}

func checkGroqRequestBody(t *testing.T, b map[string]any) {
	t.Helper()
	if b["model"] != "g-model" {
		t.Errorf("model = %#v, want g-model", b["model"])
	}
	for _, k := range []string{"models", "reasoning"} {
		if _, has := b[k]; has {
			t.Errorf("body has %q key, want none: %#v", k, b)
		}
	}
	if got := b["max_tokens"]; got != float64(300) {
		t.Errorf("max_tokens = %v, want 300 (no headroom)", got)
	}
	if got := b["temperature"]; got != 0.5 {
		t.Errorf("temperature = %v, want 0.5", got)
	}
	if msgs := messagesOf(t, b); len(msgs) != 2 || msgs[0]["role"] != roleSystem || msgs[1]["role"] != roleUser {
		t.Errorf("messages = %#v, want system then user", msgs)
	}
}

// checkGroq429BodyFallback: no Retry-After header -> fall back to the body's
// "try again in". [F1209-21]
func checkGroq429BodyFallback(t *testing.T) {
	srv := newGenRecorder(t, 429, `{"error":{"message":"Please try again in 5s."}}`, nil)
	c := newTestGroqClient(t, srv.URL, "g-model")
	_, err := c.Generate(context.Background(), GenerateRequest{User: "u"})
	var retry *Retryable
	if !errors.As(err, &retry) || retry.Reason != reasonHTTP429 {
		t.Fatalf("err = %v, want Retryable http_429", err)
	}
	if retry.RetryAfter != 5*time.Second {
		t.Errorf("RetryAfter = %v, want 5s from the body", retry.RetryAfter)
	}
}
