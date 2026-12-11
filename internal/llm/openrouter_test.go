package llm

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// wantFreeRouter is literal on purpose: the requirement (decision 98eebdbd) is
// this exact string. Comparing with defaultOpenRouterModel would move with the
// code and pin nothing.
const wantFreeRouter = "openrouter/free"

// makeOpenRouterResponse wraps content in the choices[0].message envelope.
func makeOpenRouterResponse(content string) string {
	resp := map[string]any{
		"choices": []map[string]any{
			{"message": map[string]string{"content": content}},
		},
		"model": "openrouter/test-model",
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// newTestOpenRouterClient builds an OpenRouterClient pointing at the given
// httptest.Server URL.
func newTestOpenRouterClient(t *testing.T, srvURL, model string, models []string) *OpenRouterClient {
	t.Helper()
	c, err := NewOpenRouterClient(OpenRouterConfig{APIKey: "test-key", Model: model, Models: models})
	if err != nil {
		t.Fatalf("NewOpenRouterClient: %v", err)
	}
	c.setEndpoint(srvURL)
	return c
}

// TestOpenRouter_BearerAuthHeader verifies the API key is sent only via
// Authorization header (never in URL query). Spec test #1.
func TestOpenRouter_BearerAuthHeader(t *testing.T) {
	var gotAuth, gotReferer, gotTitle string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotReferer = r.Header.Get("HTTP-Referer")
		gotTitle = r.Header.Get("X-OpenRouter-Title")
		// API key must NOT be in URL query string.
		if r.URL.RawQuery != "" {
			t.Errorf("URL has query string %q — API keys must be in headers only", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenRouterResponse(`{"ok":true}`)))
	}))
	defer srv.Close()

	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	_, err := c.CompleteJSON(context.Background(), JSONRequest{
		Task: "t", System: "sys", User: "user", MaxTokens: 100, Temperature: 0.2, JSONMode: true,
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer test-key")
	}
	if gotReferer == "" {
		t.Errorf("HTTP-Referer header missing")
	}
	if gotTitle == "" {
		t.Errorf("X-OpenRouter-Title header missing")
	}
}

// TestOpenRouter_JSONModeAndModelField verifies request body uses
// response_format and the single-model field when Models is empty.
func TestOpenRouter_JSONModeAndModelField(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		_ = json.Unmarshal(body, &captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenRouterResponse(`{"ok":true}`)))
	}))
	defer srv.Close()

	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{
		Task: "t", System: "sys", User: "user", MaxTokens: 100, JSONMode: true,
	}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}

	if got, _ := captured["model"].(string); got != wantFreeRouter {
		t.Errorf("model = %v, want openrouter/free", captured["model"])
	}
	if _, hasModels := captured["models"]; hasModels {
		t.Error("body has models[] when only single Model is configured")
	}
	rf, ok := captured["response_format"].(map[string]any)
	if !ok || rf["type"] != "json_object" {
		t.Errorf("response_format = %v, want {type: json_object}", captured["response_format"])
	}
}

// TestOpenRouter_ModelsArrayUsedWhenMultiple verifies that multiple Models
// trigger OpenRouter's `models` array form for model fallback.
func TestOpenRouter_ModelsArrayUsedWhenMultiple(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		_ = json.Unmarshal(body, &captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenRouterResponse(`{"ok":true}`)))
	}))
	defer srv.Close()

	c := newTestOpenRouterClient(t, srv.URL, "", []string{"a:free", "b:free", "openrouter/free"})
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	models, ok := captured["models"].([]any)
	if !ok || len(models) != 3 {
		t.Fatalf("models[] = %v, want length 3", captured["models"])
	}
	if models[0] != "a:free" || models[2] != "openrouter/free" {
		t.Errorf("models[] order = %v", models)
	}
	if _, hasModel := captured["model"]; hasModel {
		t.Error("body has plain `model` when Models[] is configured")
	}
}

// TestOpenRouter_ParsesContent verifies the message content is extracted
// from choices[0].message.content. Spec test #3.
func TestOpenRouter_ParsesContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenRouterResponse(`{"is_decision":true}`)))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if out != `{"is_decision":true}` {
		t.Errorf("out = %q", out)
	}
}

// TestOpenRouter_RetryableErrors covers spec test #4: 429 / 5xx → Retryable.
func TestOpenRouter_RetryableErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		status     int
		wantReason string
	}{
		{"429", http.StatusTooManyRequests, "http_429"},
		{"500", http.StatusInternalServerError, "http_5xx"},
		{"502", http.StatusBadGateway, "http_5xx"},
		{"503", http.StatusServiceUnavailable, "http_5xx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", tc.status)
			}))
			defer srv.Close()
			c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
			_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			if err == nil {
				t.Fatal("expected error")
			}
			var retry *Retryable
			if !errors.As(err, &retry) {
				t.Fatalf("err type = %T, want *Retryable", err)
			}
			if retry.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", retry.Reason, tc.wantReason)
			}
		})
	}
}

// TestOpenRouter_InvalidJSONRetryable verifies that garbage from upstream
// produces a Retryable("invalid_json") so the chain falls through.
func TestOpenRouter_InvalidJSONRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("not-json"))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T, want *Retryable", err)
	}
	if retry.Reason != "invalid_json" {
		t.Errorf("reason = %q, want invalid_json", retry.Reason)
	}
}

// TestOpenRouter_EmptyChoicesRetryable verifies empty content → Retryable.
func TestOpenRouter_EmptyChoicesRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T, want *Retryable", err)
	}
	if retry.Reason != "empty_content" {
		t.Errorf("reason = %q, want empty_content", retry.Reason)
	}
}

// [F1209-01] A reasoning model's thinking counts against max_tokens, so the
// body must carry the caller's answer budget plus the reasoning headroom.
// The expected numbers are literal: classify asked for 384 when this was
// measured and the production models needed about 650 thinking tokens before
// answering, so 384 alone returned empty content every time. The classifier
// budget is now 1024 [F1211-22]; the cases below stay as measured.
func TestF1209_01_MaxTokensAddsReasoningHeadroom(t *testing.T) {
	cases := []struct {
		name   string
		answer int
		want   float64
	}{
		{"classify budget", 384, 2432},
		{"drafter budget", 1024, 3072},
		{"unset stays unset", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
				_ = json.Unmarshal(body, &captured)
				_, _ = w.Write([]byte(makeOpenRouterResponse(`{"ok":true}`)))
			}))
			defer srv.Close()
			c := newTestOpenRouterClient(t, srv.URL, "", []string{"a:free", "b:free"})
			if _, err := c.CompleteJSON(context.Background(), JSONRequest{
				Task: "t", System: "sys", User: "user", MaxTokens: tc.answer, JSONMode: true,
			}); err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			if got, _ := captured["max_tokens"].(float64); got != tc.want {
				t.Errorf("max_tokens = %v, want %v", captured["max_tokens"], tc.want)
			}
		})
	}
}

// [F1209-02] The reply OpenRouter documents for "thinking used the whole
// budget" is 200 + finish_reason "length" + empty content. The error must say
// so, or the log reads the same as a cold-start empty reply.
func TestF1209_02_EmptyContentNamesFinishReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":""},"finish_reason":"length"}],` +
			`"usage":{"prompt_tokens":120,"completion_tokens":384}}`))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t", MaxTokens: 384})
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T, want *Retryable", err)
	}
	if retry.Reason != reasonEmptyContent {
		t.Errorf("reason = %q, want %q", retry.Reason, reasonEmptyContent)
	}
	if !strings.Contains(err.Error(), `finish_reason="length"`) {
		t.Errorf("error = %q, want it to name finish_reason=\"length\"", err.Error())
	}
}

// [F1209-05] finish_reason is third-party text. The provider layer owns the
// "sanitised and bounded" contract for Retryable.Err (client.go), so an
// oversized or secret-bearing finish_reason must not reach the error as is.
func TestF1209_05_FinishReasonIsBoundedAndRedacted(t *testing.T) {
	// Built at run time, same shape as redact_test.go's rK sentinel, so the
	// source carries no credential-looking literal. "Bearer " + 20 bytes fits
	// inside the 32-byte cut, so only redaction can keep it out of the error.
	sentinel := strings.Repeat("K", 20)
	cases := []struct {
		name         string
		finishReason string
	}{
		{"oversized", "length" + strings.Repeat("x", 5000)},
		{"carries a bearer token", "Bearer " + sentinel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr, _ := json.Marshal(tc.finishReason)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":""},"finish_reason":` + string(fr) + `}]}`))
			}))
			defer srv.Close()
			c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
			_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t", MaxTokens: 384})
			if err == nil {
				t.Fatal("CompleteJSON: want an empty_content error, got nil")
			}
			if n := len(err.Error()); n > 200 {
				t.Errorf("error is %d bytes, want <= 200: %.80q…", n, err.Error())
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("error carries the token: %q", err.Error())
			}
		})
	}
}

// TestOpenRouter_AuthRedactedFromTransportErrors verifies that any "Bearer "
// substring is redacted from the wrapped error string. Spec test #2.
func TestOpenRouter_AuthRedactedFromTransportErrors(t *testing.T) {
	// Build a *Retryable manually with a bearer-leaking inner error and
	// verify the sanitiser strips it.
	leaked := errors.New(`Get "https://x/?": auth Bearer sk-secret-token failed`)
	clean := sanitiseTransportErr(leaked)
	if strings.Contains(clean.Error(), "sk-secret-token") {
		t.Errorf("sanitised error still contains token: %q", clean.Error())
	}
	if !strings.Contains(clean.Error(), "Bearer [REDACTED]") {
		t.Errorf("sanitised error does not contain Bearer [REDACTED]: %q", clean.Error())
	}
}

// [F1207-56] TestNewOpenRouterClient_F1207_56_DefaultsToFreeRouter: a key with
// neither Model nor Models builds a client on openrouter/free and logs one INFO.
// It replaces TestNewOpenRouterClient_RejectsMissingModel.
func TestNewOpenRouterClient_F1207_56_DefaultsToFreeRouter(t *testing.T) {
	buf := captureLogs(t)
	// Built at run time: the sentinel must not look like a hardcoded credential.
	sentinelKey := strings.Join([]string{"sk-test", "KEYSENTINEL", "1234567890"}, "-")
	if !strings.Contains(sentinelKey, "KEYSENTINEL") {
		t.Fatal("positive control: sentinel key lacks KEYSENTINEL")
	}
	c, err := NewOpenRouterClient(OpenRouterConfig{APIKey: sentinelKey})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if c == nil {
		t.Fatal("client is nil")
	}
	if c.Model() != wantFreeRouter {
		t.Errorf("Model() = %q, want %s", c.Model(), wantFreeRouter)
	}
	// White-box: the default lives in model, not in a one-element models list.
	if c.model != wantFreeRouter || len(c.models) != 0 {
		t.Errorf("model = %q, models = %v, want %s and none", c.model, c.models, wantFreeRouter)
	}
	if n := countLines(buf.String(), "level=INFO", "llm: openrouter model not set, using default", "model="+wantFreeRouter); n != 1 {
		t.Errorf("%d matching INFO lines, want 1\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), "KEYSENTINEL") {
		t.Errorf("log leaks the API key: %s", buf.String())
	}

	t.Run("request body", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode: %v", err)
			}
			_, _ = w.Write([]byte(makeOpenRouterResponse(`{"ok":true}`)))
		}))
		defer srv.Close()
		c.setEndpoint(srv.URL)
		req := JSONRequest{Task: "t", System: "s", User: "u", MaxTokens: 10, JSONMode: true}
		if _, err := c.CompleteJSON(context.Background(), req); err != nil {
			t.Fatalf("CompleteJSON: %v", err)
		}
		if body["model"] != wantFreeRouter {
			t.Errorf("body model = %v, want %s", body["model"], wantFreeRouter)
		}
		if _, has := body["models"]; has {
			t.Errorf("body has models = %v, want absent", body["models"])
		}
	})
}

// [F1207-56] TestNewOpenRouterClient_F1207_56_BlankAndExplicit: blank Model is
// unset; an explicit Model or any Models list gets no default and no INFO.
func TestNewOpenRouterClient_F1207_56_BlankAndExplicit(t *testing.T) {
	const infoMsg = "llm: openrouter model not set, using default"
	cases := []struct {
		name      string
		cfg       OpenRouterConfig
		wantModel string
		wantInfo  bool
	}{
		{"blank model uses default", OpenRouterConfig{APIKey: "k", Model: "   "}, wantFreeRouter, true},
		{"explicit model", OpenRouterConfig{APIKey: "k", Model: "m"}, "m", false},
		{"models list", OpenRouterConfig{APIKey: "k", Models: []string{"a:free", "b:free"}}, "a:free|b:free", false},
		{
			"blank model with models list",
			OpenRouterConfig{APIKey: "k", Model: "   ", Models: []string{"a:free", "b:free"}},
			"a:free|b:free", false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLogs(t)
			c, err := NewOpenRouterClient(tc.cfg)
			if err != nil || c == nil {
				t.Fatalf("c = %v, err = %v", c, err)
			}
			if c.Model() != tc.wantModel {
				t.Errorf("Model() = %q, want %q", c.Model(), tc.wantModel)
			}
			if got := strings.Contains(buf.String(), infoMsg); got != tc.wantInfo {
				t.Errorf("INFO present = %v, want %v\n%s", got, tc.wantInfo, buf.String())
			}
			if !tc.wantInfo && strings.Contains(c.Model(), wantFreeRouter) {
				t.Errorf("default applied anyway: Model() = %q", c.Model())
			}
		})
	}
	t.Run("missing key stays nil without INFO", func(t *testing.T) {
		for _, cfg := range []OpenRouterConfig{{Model: wantFreeRouter}, {}} {
			buf := captureLogs(t)
			c, err := NewOpenRouterClient(cfg)
			if c != nil || err != nil {
				t.Errorf("cfg %+v: c = %v, err = %v, want nil, nil", cfg, c, err)
			}
			if strings.Contains(buf.String(), infoMsg) {
				t.Errorf("cfg %+v: INFO logged for an empty key", cfg)
			}
		}
	})
}

// TestNewOpenRouterClient_NilOnMissingKey covers the "missing key, skip"
// contract: empty API key returns (nil, nil) so the chain skips silently.
func TestNewOpenRouterClient_NilOnMissingKey(t *testing.T) {
	c, err := NewOpenRouterClient(OpenRouterConfig{Model: "openrouter/free"})
	if err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if c != nil {
		t.Errorf("client = %v, want nil (missing key sentinel)", c)
	}
}

// TestSanitiseTransportErr_WidenedPatterns verifies that sanitiseTransportErr
// redacts x-api-key, Authorization, and anthropic-organization-id credential
// patterns in addition to Bearer tokens.
func TestSanitiseTransportErr_WidenedPatterns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		errMsg          string
		wantContains    string // expected substring after redaction
		wantNotContains string // must NOT appear after redaction
	}{
		{
			name:            "x-api-key stripped",
			errMsg:          `request failed: x-api-key: sk-abcd1234 (unauthorized)`,
			wantContains:    "x-api-key: [REDACTED]",
			wantNotContains: "sk-abcd1234",
		},
		{
			name:            "anthropic-organization-id stripped",
			errMsg:          `transport error: anthropic-organization-id: org-xyz789`,
			wantContains:    "anthropic-organization-id: [REDACTED]",
			wantNotContains: "org-xyz789",
		},
		{
			name:            "Authorization header stripped",
			errMsg:          `dial error: Authorization: Bearer sk-secret99`,
			wantContains:    "[REDACTED]",
			wantNotContains: "sk-secret99",
		},
		{
			name:            "no credentials passes through unchanged",
			errMsg:          `connect: connection refused`,
			wantContains:    "connection refused",
			wantNotContains: "",
		},
		{
			name:            "Bearer pattern still redacted",
			errMsg:          `auth failed: Bearer tok-abc-123 reason`,
			wantContains:    "Bearer [REDACTED]",
			wantNotContains: "tok-abc-123",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			original := errors.New(tc.errMsg)
			result := sanitiseTransportErr(original)
			if result == nil {
				t.Fatal("sanitiseTransportErr returned nil for non-nil error")
			}
			got := result.Error()
			if !strings.Contains(got, tc.wantContains) {
				t.Errorf("sanitised error %q does not contain expected %q", got, tc.wantContains)
			}
			if tc.wantNotContains != "" && strings.Contains(got, tc.wantNotContains) {
				t.Errorf("sanitised error %q still contains sensitive value %q", got, tc.wantNotContains)
			}
		})
	}
}

// TestSanitiseTransportErr_Nil verifies that nil input returns nil.
func TestSanitiseTransportErr_Nil(t *testing.T) {
	if got := sanitiseTransportErr(nil); got != nil {
		t.Errorf("sanitiseTransportErr(nil) = %v, want nil", got)
	}
}

// [F1207-55] TestRedactHeader_F1207_55_Removed guards the deletion of the
// dead header-redaction helper: no non-test file of this package may declare
// a func with that name (it had no production caller; redactSecrets S2 owns
// header-style redaction). The name is built from parts so the repo-wide
// grep for the identifier stays empty.
func TestRedactHeader_F1207_55_Removed(t *testing.T) {
	name := "redact" + "Header"
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, perr := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", f, perr)
		}
		scanned++
		for _, d := range parsed.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
				t.Errorf("%s declares func %s again", f, name)
			}
		}
	}
	if scanned < 5 {
		t.Fatalf("positive control: scanned only %d non-test files", scanned)
	}
}

// TestF1207_08_OpenRouterParsesUsage: usage block parsed; absent -> 0.
// [F1207-08]
func TestF1207_08_OpenRouterParsesUsage(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantIn, want int
	}{
		{"usage present", `{"choices":[{"message":{"content":"{}"}}],"model":"x/y","usage":{"prompt_tokens":11,"completion_tokens":7}}`, 11, 7},
		{"usage absent", makeOpenRouterResponse("{}"), 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := newTestOpenRouterClient(t, srv.URL, "x/y", nil)
			_, u, err := c.CompleteJSONUsage(context.Background(), JSONRequest{Task: "t"})
			if err != nil {
				t.Fatalf("CompleteJSONUsage: %v", err)
			}
			if u.InputTokens != tc.wantIn || u.OutputTokens != tc.want {
				t.Errorf("usage = %+v, want in %d out %d", u, tc.wantIn, tc.want)
			}
		})
	}
}

// TestProviders429_F1207_32_HeaderOnly: OpenRouter and openai-compatible read
// Retry-After on 429 only and never parse the body.
func TestProviders429_F1207_32_HeaderOnly(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header string
		body   string
		want   time.Duration
	}{
		{"429 with header", http.StatusTooManyRequests, "60", `{"error":"slow down"}`, 60 * time.Second},
		{"500 ignores header", http.StatusInternalServerError, "60", `x`, 0},
		{"400 ignores header", http.StatusBadRequest, "60", `x`, 0},
		{"429 body phrase is not parsed", http.StatusTooManyRequests, "", `try again in 5m`, 0},
		{"429 bad header", http.StatusTooManyRequests, "banana", `x`, 0},
	}
	for _, tc := range tests {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		for name, p := range map[string]JSONClient{
			"openrouter":        newTestOpenRouterClient(t, srv.URL, "x/y", nil),
			"openai_compatible": newTestOAICompatClient(t, srv.URL, "m", ""),
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				_, err := p.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
				var retry *Retryable
				if !errors.As(err, &retry) {
					t.Fatalf("err = %v, want *Retryable", err)
				}
				if retry.RetryAfter != tc.want {
					t.Errorf("RetryAfter = %v, want %v", retry.RetryAfter, tc.want)
				}
				if tc.status == http.StatusTooManyRequests {
					if retry.Reason != reasonHTTP429 || !strings.HasPrefix(retry.Err.Error(), "status 429: ") {
						t.Errorf("Reason=%q Err=%q, want http_429 and status 429: prefix", retry.Reason, retry.Err)
					}
				}
			})
		}
		srv.Close()
	}
}

// ---------------------------------------------------------------------------
// [F1209-07..09] reasoning off by default, mandatory-400 resend
// ---------------------------------------------------------------------------

// reasoningServer records every request body. When mandatory is true it
// answers the flint-style 400 for any body that carries a "reasoning" key and
// 200 for the rest; when false it always answers 200.
type reasoningServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newReasoningServer(t *testing.T, mandatory bool) *reasoningServer {
	t.Helper()
	rs := &reasoningServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		rs.mu.Lock()
		rs.bodies = append(rs.bodies, body)
		rs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, has := body["reasoning"]; mandatory && has {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(mandatoryBody))
			return
		}
		_, _ = w.Write([]byte(makeOpenRouterResponse(reserveOKBody)))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *reasoningServer) snapshot() []map[string]any {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]map[string]any(nil), rs.bodies...)
}

var reasoningReq = JSONRequest{Task: "t", System: "sys", User: "user", MaxTokens: 100, JSONMode: true}

// TestOpenRouter_SendsReasoningDisabledByDefault: a fresh client puts
// reasoning {enabled:false} on the wire.
func TestOpenRouter_SendsReasoningDisabledByDefault(t *testing.T) {
	// [F1209-07]
	srv := newReasoningServer(t, false)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	if _, err := c.CompleteJSON(context.Background(), reasoningReq); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	got := srv.snapshot()
	if len(got) != 1 {
		t.Fatalf("requests = %d, want 1", len(got))
	}
	r, ok := got[0]["reasoning"].(map[string]any)
	if !ok {
		t.Fatalf("body has no reasoning object: %#v", got[0])
	}
	if r["enabled"] != false || len(r) != 1 {
		t.Errorf("reasoning = %#v, want exactly {enabled:false}", r)
	}
}

// TestOpenRouter_ReasoningMandatory400ResendsWithoutReasoning: the 400 is
// answered inside the same call by one resend without the key.
func TestOpenRouter_ReasoningMandatory400ResendsWithoutReasoning(t *testing.T) {
	// [F1209-08]
	captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	out, err := c.CompleteJSON(context.Background(), reasoningReq)
	if err != nil || out != reserveOKBody {
		t.Fatalf("out=%q err=%v, want the resent 200", out, err)
	}
	got := srv.snapshot()
	if len(got) != 2 {
		t.Fatalf("requests = %d, want exactly 2", len(got))
	}
	if _, has := got[0]["reasoning"]; !has {
		t.Error("first request lacks reasoning")
	}
	if _, has := got[1]["reasoning"]; has {
		t.Errorf("resent request still carries reasoning: %#v", got[1]["reasoning"])
	}
}

// TestOpenRouter_ReasoningMandatorySticky: after the flag is set a later call
// is one POST without the key.
func TestOpenRouter_ReasoningMandatorySticky(t *testing.T) {
	// [F1209-08]
	captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	for i := 0; i < 2; i++ {
		if _, err := c.CompleteJSON(context.Background(), reasoningReq); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	got := srv.snapshot()
	if len(got) != 3 {
		t.Fatalf("requests = %d, want 3 (2 for the first call, 1 for the second)", len(got))
	}
	if _, has := got[2]["reasoning"]; has {
		t.Error("third request carries reasoning despite the sticky flag")
	}
	if !c.reasoning.Mandatory() {
		t.Error("gate not mandatory after the 400")
	}
}

// TestOpenRouter_Other400IsNotResent: an unrelated 400 stays http_400, one
// request, gate untouched.
func TestOpenRouter_Other400IsNotResent(t *testing.T) {
	// [F1209-09]
	var reqs int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		reqs++
		mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid model"}}`))
	}))
	defer srv.Close()
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	_, err := c.CompleteJSON(context.Background(), reasoningReq)
	var re *Retryable
	if !errors.As(err, &re) || re.Reason != "http_400" {
		t.Fatalf("err = %v, want *Retryable http_400", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reqs != 1 {
		t.Errorf("requests = %d, want 1", reqs)
	}
	if c.reasoning.Mandatory() {
		t.Error("gate marked mandatory by an unrelated 400")
	}
}

// TestOpenRouter_MandatoryWarnsOnce: three calls, one "reasoning mandatory" log.
func TestOpenRouter_MandatoryWarnsOnce(t *testing.T) {
	// [F1209-08]
	buf := captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	for i := 0; i < 3; i++ {
		if _, err := c.CompleteJSON(context.Background(), reasoningReq); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if n := countLines(buf.String(), "reasoning mandatory"); n != 1 {
		t.Errorf("'reasoning mandatory' log lines = %d, want 1; log:\n%s", n, buf.String())
	}

	// The sequential calls above only reach MarkMandatory once (the flag is
	// sticky afterwards), so they cannot tell a once-only guard from none.
	// Hit the gate directly: 5 sequential marks, then 8 concurrent ones.
	for i := 0; i < 5; i++ {
		c.reasoning.MarkMandatory(c.Name())
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c.reasoning.MarkMandatory(c.Name())
		}()
	}
	close(start)
	wg.Wait()
	if n := countLines(buf.String(), "reasoning mandatory"); n != 1 {
		t.Errorf("after repeated and concurrent marks, 'reasoning mandatory' log lines = %d, want 1; log:\n%s", n, buf.String())
	}
}

// TestOpenRouter_ReasoningGateConcurrent: 20 callers share one fresh client
// against a mandatory server. All succeed, and once the flag is visible no
// request carries the key. Run with -race.
func TestOpenRouter_ReasoningGateConcurrent(t *testing.T) {
	// [F1209-08]
	captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	const callers = 20
	start := make(chan struct{})
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := c.CompleteJSON(context.Background(), reasoningReq)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent call failed: %v", err)
		}
	}
	if !c.reasoning.Mandatory() {
		t.Fatal("gate not mandatory after the concurrent calls")
	}
	before := len(srv.snapshot())
	if _, err := c.CompleteJSON(context.Background(), reasoningReq); err != nil {
		t.Fatalf("call after flag: %v", err)
	}
	got := srv.snapshot()
	if len(got) != before+1 {
		t.Fatalf("post-flag call made %d requests, want 1", len(got)-before)
	}
	if _, has := got[len(got)-1]["reasoning"]; has {
		t.Error("request after the flag still carries reasoning")
	}
}
