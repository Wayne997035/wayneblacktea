package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// respReadServer answers every request with a Messages envelope built from
// contentJSON / stopReason and records the request bodies it saw.
type respReadServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newRespReadServer(t *testing.T, contentJSON, stopReason string) *respReadServer {
	t.Helper()
	rs := &respReadServer{}
	resp := `{"id":"msg_t","type":"message","role":"assistant","model":"m","content":` + contentJSON +
		`,"stop_reason":"` + stopReason + `","stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":22}}`
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rs.mu.Lock()
		rs.bodies = append(rs.bodies, string(b))
		rs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *respReadServer) lastBody(t *testing.T) string {
	t.Helper()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if len(rs.bodies) == 0 {
		t.Fatal("server saw no request")
	}
	return rs.bodies[len(rs.bodies)-1]
}

func respReadClient(url, model string) *ClaudeClient {
	c := anthropic.NewClient(option.WithAPIKey("test-key"), option.WithBaseURL(url))
	return NewClaudeClientWithSDK(&c, model)
}

// [F1211-10]
func TestClaudeClient_CompleteJSON_ThinkingFirst(t *testing.T) {
	rs := newRespReadServer(t, `[`+respReadThinking+`,{"type":"text","text":"{\"a\":1}"}]`, "end_turn")
	c := respReadClient(rs.URL, respReadHaiku45)
	out, usage, err := c.CompleteJSONUsage(context.Background(), JSONRequest{Task: "classify", User: "x"})
	if err != nil {
		t.Fatalf("CompleteJSONUsage: %v", err)
	}
	if out != respReadObjA1 {
		t.Errorf("out = %q, want %q", out, respReadObjA1)
	}
	if usage.InputTokens != 11 || usage.OutputTokens != 22 {
		t.Errorf("usage = %+v, want 11/22", usage)
	}
}

// [F1211-10] Only a thinking block, cut off by max_tokens: the call still fails
// as empty_content (never a fake success), usage is still reported, and one
// truncation WARN is written.
func TestClaudeClient_CompleteJSON_OnlyThinkingWarnsTruncation(t *testing.T) {
	buf := respReadCaptureLog(t)
	rs := newRespReadServer(t, `[`+respReadThinking+`]`, "max_tokens")
	c := respReadClient(rs.URL, respReadHaiku55)
	out, usage, err := c.CompleteJSONUsage(context.Background(), JSONRequest{Task: "classify", User: "x", MaxTokens: 384})
	if out != "" {
		t.Errorf("out = %q, want empty", out)
	}
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T (%v), want *Retryable", err, err)
	}
	if retry.Reason != reasonEmptyContent {
		t.Errorf("reason = %q, want %q", retry.Reason, reasonEmptyContent)
	}
	if usage.OutputTokens != 22 {
		t.Errorf("usage = %+v, want OutputTokens 22", usage)
	}
	log := buf.String()
	if n := strings.Count(log, respReadWarnMsg); n != 1 {
		t.Fatalf("WARN count = %d, want 1; log=%q", n, log)
	}
	for _, want := range []string{"caller=classify", "max_tokens=384", "text_blocks=0", "thinking_blocks=1"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q: %q", want, log)
		}
	}
}

// [F1211-10] haiku-5-5 gets thinking disabled on the wire; haiku-4-5 does not.
func TestClaudeClient_CompleteJSON_ThinkingDisabledForHaiku55(t *testing.T) {
	cases := []struct {
		model string
		want  bool
	}{
		{respReadHaiku55, true},
		{respReadHaiku45, false},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			rs := newRespReadServer(t, `[{"type":"text","text":"{}"}]`, "end_turn")
			c := respReadClient(rs.URL, tc.model)
			if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "classify", User: "x"}); err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			body := rs.lastBody(t)
			if got := strings.Contains(body, `"thinking":{"type":"disabled"}`); got != tc.want {
				t.Errorf("thinking disabled present = %v, want %v; body=%s", got, tc.want, body)
			}
			if !tc.want && strings.Contains(body, `"thinking"`) {
				t.Errorf("unexpected thinking key: %s", body)
			}
		})
	}
}

// [F1211-08] The request never carries sampling parameters, even when the
// caller supplies a Temperature.
func TestClaudeRequest_NoSamplingParams(t *testing.T) {
	rs := newRespReadServer(t, `[{"type":"text","text":"{}"}]`, "end_turn")
	c := respReadClient(rs.URL, respReadHaiku55)
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "classify", User: "x", Temperature: 0.2, JSONMode: true}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	body := rs.lastBody(t)
	for _, key := range []string{`"temperature"`, `"top_p"`, `"top_k"`} {
		if strings.Contains(body, key) {
			t.Errorf("body contains %s: %s", key, body)
		}
	}
}
