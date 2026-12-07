package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// makeGroqResponse mirrors the Groq chat completion envelope.
func makeGroqResponse(content string) string {
	resp := map[string]any{
		"choices": []map[string]any{
			{"message": map[string]string{"content": content}},
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

func newTestGroqClient(t *testing.T, srvURL, model string) *GroqClient {
	t.Helper()
	c, err := NewGroqClient(GroqConfig{APIKey: "test-key", Model: model})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	c.setEndpoint(srvURL)
	return c
}

// TestGroq_BearerAuth verifies API key sent in Authorization header only.
func TestGroq_BearerAuth(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(makeGroqResponse(`{"ok":true}`)))
	}))
	defer srv.Close()
	c := newTestGroqClient(t, srv.URL, "")
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("auth = %q", gotAuth)
	}
}

// TestGroq_ParsesContent verifies content extraction.
func TestGroq_ParsesContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(makeGroqResponse(`{"x":1}`)))
	}))
	defer srv.Close()
	c := newTestGroqClient(t, srv.URL, "")
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if out != `{"x":1}` {
		t.Errorf("out = %q", out)
	}
}

// TestGroq_RetryableErrors covers 429 / 5xx classification.
func TestGroq_RetryableErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		status     int
		wantReason string
	}{
		{"429", http.StatusTooManyRequests, "http_429"},
		{"500", http.StatusInternalServerError, "http_5xx"},
		{"503", http.StatusServiceUnavailable, "http_5xx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", tc.status)
			}))
			defer srv.Close()
			c := newTestGroqClient(t, srv.URL, "")
			_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			var retry *Retryable
			if !errors.As(err, &retry) {
				t.Fatalf("err type = %T", err)
			}
			if retry.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", retry.Reason, tc.wantReason)
			}
		})
	}
}

// TestGroq_DefaultModel verifies the WIRE behaviour: an empty GroqConfig.Model
// must put defaultGroqModel into the outgoing payload. It deliberately does
// not name a model — see the assertion below for why, and
// TestNewGroqClient_DefaultModelIsNotTheDecommissionedOne for the guard that
// does pin a value.
func TestGroq_DefaultModel(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(r.Body)
		_ = dec.Decode(&got)
		_, _ = w.Write([]byte(makeGroqResponse(`{"ok":true}`)))
	}))
	defer srv.Close()
	c := newTestGroqClient(t, srv.URL, "")
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	// [GTD ab472814] Asserted against the constant, not against a literal.
	// What this test is for is the WIRE behaviour — an empty GroqConfig.Model
	// must put the default in the outgoing payload — and that is still fully
	// checked here. Pinning the literal instead made the test fail on every
	// legitimate model bump, which trains the next maintainer to edit the
	// expectation rather than read it.
	//
	// The value itself is guarded separately and for a different reason by
	// TestNewGroqClient_DefaultModelIsNotTheDecommissionedOne: that one
	// asserts the default is never again the id that took production down,
	// which is a claim a literal-pin cannot make.
	if got["model"] != defaultGroqModel {
		t.Errorf("default model on the wire = %v, want %v", got["model"], defaultGroqModel)
	}
}

// TestNewGroqClient_NilOnMissingKey covers the missing-key sentinel.
func TestNewGroqClient_NilOnMissingKey(t *testing.T) {
	c, err := NewGroqClient(GroqConfig{})
	if err != nil {
		t.Errorf("err = %v", err)
	}
	if c != nil {
		t.Errorf("client = %v, want nil", c)
	}
}

// TestF1207_08_GroqParsesUsage: the response's usage block is parsed into
// input/output tokens; a response without one reports zero. [F1207-08]
func TestF1207_08_GroqParsesUsage(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantIn, want int
	}{
		{"usage present", `{"choices":[{"message":{"content":"{}"}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`, 11, 7},
		{"usage absent", makeGroqResponse("{}"), 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := newTestGroqClient(t, srv.URL, "")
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

// TestF1207_08_GroqUsageZeroOnError: a failed call reports zero usage.
func TestF1207_08_GroqUsageZeroOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"usage":{"prompt_tokens":9,"completion_tokens":9}}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := newTestGroqClient(t, srv.URL, "")
	_, u, err := c.CompleteJSONUsage(context.Background(), JSONRequest{Task: "t"})
	if err == nil {
		t.Fatal("expected an error for HTTP 500")
	}
	if u != (Usage{}) {
		t.Errorf("usage on error = %+v, want zero", u)
	}
}

// groq429 serves a 429 with an optional Retry-After header and the given body.
func groq429(header, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if header != "" {
			w.Header().Set("Retry-After", header)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(body))
	}))
}

// TestGroq429_F1207_32_RetryAfterSources: header wins; body "try again in" is
// the fallback whenever the header gave nothing usable.
func TestGroq429_F1207_32_RetryAfterSources(t *testing.T) {
	const phrase = `{"error":{"message":"tokens per day (TPD): Please try again in 5m12.336s."}}`
	tests := []struct {
		name, header, body string
		want               time.Duration
	}{
		{"a header wins over body", "300", phrase, 300 * time.Second},
		{"b bad header falls back to body", "banana", phrase, 312336 * time.Millisecond},
		{"c zero header falls back to body", "0", phrase, 312336 * time.Millisecond},
		{"d unparseable body phrase", "", `try again in banana`, 0},
		{"e no header no phrase", "", `{"error":{"message":"rate limited"}}`, 0},
		{"f case-insensitive ms", "", `Try Again In 850ms.`, 850 * time.Millisecond},
		{"g body hint capped", "", `try again in 99h`, 30 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := groq429(tc.header, tc.body)
			defer srv.Close()
			c := newTestGroqClient(t, srv.URL, "")
			_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			var retry *Retryable
			if !errors.As(err, &retry) {
				t.Fatalf("err = %v, want *Retryable", err)
			}
			if retry.Reason != reasonHTTP429 || retry.RetryAfter != tc.want {
				t.Errorf("Reason=%q RetryAfter=%v, want http_429 and %v", retry.Reason, retry.RetryAfter, tc.want)
			}
		})
	}
}
