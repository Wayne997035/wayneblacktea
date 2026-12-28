package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// chatProviders lists the two OpenAI-compatible GenerateClients that share
// openAIChatGenerate. [F1209-19]
func chatProviders(t *testing.T) []struct {
	name string
	make func(srvURL string) GenerateClient
} {
	t.Helper()
	return []struct {
		name string
		make func(srvURL string) GenerateClient
	}{
		{provOpenRouter, func(u string) GenerateClient { return newTestOpenRouterClient(t, u, "m1", nil) }},
		{provGroq, func(u string) GenerateClient { return newTestGroqClient(t, u, "m1") }},
	}
}

const chatOKBody = `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":10,"completion_tokens":5}}`

// TestOpenAIChatGenerate_ErrorClassification: every failure path is a
// *Retryable whose Reason is mirrored into res.ErrorClass, for both clients.
func TestOpenAIChatGenerate_ErrorClassification(t *testing.T) {
	// [F1209-19]
	cases := []struct {
		name       string
		status     int
		header     map[string]string
		body       string
		closed     bool
		wantReason string
		wantRetry  time.Duration
		wantUsage  Usage
	}{
		{
			name: "429_retry_after", status: 429, header: map[string]string{"Retry-After": "7"},
			body: `{"error":"slow"}`, wantReason: reasonHTTP429, wantRetry: 7 * time.Second,
		},
		{name: "503", status: 503, body: `unavailable`, wantReason: reasonHTTP5xx},
		{name: "400", status: 400, body: `{"error":"bad model"}`, wantReason: reasonHTTP400},
		{
			name: "empty_content_keeps_usage", status: 200,
			body:       `{"choices":[{"message":{"content":"  "},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
			wantReason: reasonEmptyContent, wantUsage: Usage{InputTokens: 10, OutputTokens: 5},
		},
		{name: "invalid_json", status: 200, body: `{not json`, wantReason: reasonInvalidJSON},
		{name: "transport_failure", closed: true, wantReason: reasonNetwork},
	}
	for _, p := range chatProviders(t) {
		for _, tc := range cases {
			t.Run(p.name+"/"+tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					for k, v := range tc.header {
						w.Header().Set(k, v)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				url := srv.URL
				if tc.closed {
					srv.Close()
				} else {
					defer srv.Close()
				}
				res, err := p.make(url).Generate(context.Background(), GenerateRequest{User: "u"})
				var retry *Retryable
				if !errors.As(err, &retry) {
					t.Fatalf("err = %v, want *Retryable", err)
				}
				if retry.Reason != tc.wantReason {
					t.Errorf("Reason = %q, want %q", retry.Reason, tc.wantReason)
				}
				if res.ErrorClass != retry.Reason {
					t.Errorf("res.ErrorClass = %q, want %q (== Reason)", res.ErrorClass, retry.Reason)
				}
				if retry.RetryAfter != tc.wantRetry {
					t.Errorf("RetryAfter = %v, want %v", retry.RetryAfter, tc.wantRetry)
				}
				if res.Usage != tc.wantUsage {
					t.Errorf("Usage = %+v, want %+v", res.Usage, tc.wantUsage)
				}
				if res.Provider != p.name {
					t.Errorf("Provider = %q, want %q", res.Provider, p.name)
				}
				if res.Text != "" {
					t.Errorf("Text = %q on a failure, want empty", res.Text)
				}
			})
		}
	}
}

// TestOpenAIChatGenerate_ToolsRejected_NoRequestSent: OpenRouter does not
// take tools: invalid_request, not Retryable, and nothing goes on the wire.
// [F1224-34]
func TestOpenAIChatGenerate_ToolsRejected_NoRequestSent(t *testing.T) {
	// [F1209-19]
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(chatOKBody))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "m1", nil)
	res, err := c.Generate(context.Background(), GenerateRequest{
		User:  "u",
		Tools: []ToolDef{{Name: "t"}},
	})
	if err == nil {
		t.Fatal("err = nil, want an error")
	}
	var retry *Retryable
	if errors.As(err, &retry) {
		t.Errorf("err is *Retryable, want a plain caller error: %v", err)
	}
	if res.ErrorClass != reasonInvalidRequest {
		t.Errorf("ErrorClass = %q, want %q", res.ErrorClass, reasonInvalidRequest)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("server saw %d requests, want 0", n)
	}
}

// TestOpenAIChatGenerate_KeyNeverInErrorOrLog: a 401 whose body echoes the
// key must not leak it through the error text or any slog line.
func TestOpenAIChatGenerate_KeyNeverInErrorOrLog(t *testing.T) {
	// [F1209-19]
	const key = "sk-test-SECRET123"
	logs := captureLogsSafe(t)
	for _, p := range chatProviders(t) {
		t.Run(p.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid key ` + key + `"}`))
			}))
			defer srv.Close()
			var c GenerateClient
			switch p.name {
			case provOpenRouter:
				oc, err := NewOpenRouterClient(OpenRouterConfig{APIKey: key, Model: "m1"})
				if err != nil {
					t.Fatal(err)
				}
				oc.setEndpoint(srv.URL)
				c = oc
			default:
				gc, err := NewGroqClient(GroqConfig{APIKey: key, Model: "m1"})
				if err != nil {
					t.Fatal(err)
				}
				gc.setEndpoint(srv.URL)
				c = gc
			}
			res, err := c.Generate(context.Background(), GenerateRequest{User: "u"})
			if err == nil {
				t.Fatal("err = nil, want 401 failure")
			}
			if strings.Contains(err.Error(), "SECRET123") {
				t.Errorf("error leaks the key: %v", err)
			}
			if strings.Contains(res.Text, "SECRET123") || strings.Contains(res.ErrorClass, "SECRET123") {
				t.Errorf("result leaks the key: %+v", res)
			}
		})
	}
	if strings.Contains(logs.String(), "SECRET123") {
		t.Errorf("slog output leaks the key: %s", logs.String())
	}
}

// TestOpenAICompatGenerate_Capabilities: both clients take text; only Groq
// takes tools. Defined once here; groq_generate_test.go /
// openrouter_generate_test.go must not redeclare it.
// [F1209-20][F1209-21][F1224-36]
func TestOpenAICompatGenerate_Capabilities(t *testing.T) {
	for _, p := range chatProviders(t) {
		t.Run(p.name, func(t *testing.T) {
			caps := p.make("http://127.0.0.1:1").Capabilities()
			if !caps.Text {
				t.Error("Text = false, want true")
			}
			if want := p.name == provGroq; caps.ToolCalling != want {
				t.Errorf("ToolCalling = %v, want %v", caps.ToolCalling, want)
			}
			if caps.ImageInput {
				t.Error("ImageInput = true, want false")
			}
			if caps.MaxContext <= 0 {
				t.Errorf("MaxContext = %d, want > 0", caps.MaxContext)
			}
		})
	}
}
