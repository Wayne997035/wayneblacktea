package snapshot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

const (
	respReadSentinel   = "SENTINEL-TEXT-9f3"
	respReadHaiku55    = "claude-haiku-5-5"
	respReadHaiku45    = "claude-haiku-4-5"
	respReadEndTurn    = "end_turn"
	respReadMaxTokens  = "max_tokens"
	respReadTruncWarn  = "llm: response hit max_tokens"
	respReadPlainJSON  = `{"sprint_summary":"s","gap_analysis":"g","sota_catchup_pct":150,"pending_summary":"p"}`
	respReadFencedJSON = "```json\n" + respReadPlainJSON +
		"\n```\n\nNote: percentage is a rough estimate {see above}."
)

// respReadThinking is a thinking content block as the Messages API returns it.
func respReadThinking() map[string]any {
	return map[string]any{"type": "thinking", "thinking": "hmm", "signature": "sig"}
}

func respReadText(s string) map[string]any {
	return map[string]any{"type": "text", "text": s}
}

// respReadGenerator builds a Generator whose SDK client talks to an httptest
// server answering with the given content blocks and stop_reason. It returns
// the generator and a func yielding the last request body.
func respReadGenerator(t *testing.T, model string, content []map[string]any, stop string) (*snapshot.Generator, func() []byte) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"id": "msg_test", "type": "message", "role": "assistant", "model": model,
		"content":     content,
		"stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var (
		mu      sync.Mutex
		lastReq []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		lastReq = b
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	client := anthropic.NewClient(
		option.WithBaseURL(srv.URL),
		option.WithAPIKey("test-key"),
		option.WithMaxRetries(0),
	)
	return snapshot.NewGeneratorWithClient(&client, model), func() []byte {
		mu.Lock()
		defer mu.Unlock()
		return lastReq
	}
}

// respReadCaptureLog swaps slog.Default for a text handler writing to a buffer
// and restores it on cleanup. Callers must not use t.Parallel.
func respReadCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func respReadGenerate(g *snapshot.Generator) (*snapshot.StatusResult, error) {
	return g.Generate(context.Background(), "repo", capDecStore{}, capGTDStore{})
}

// [F1211-16] thinking block first, fenced JSON, trailing prose; pct is clamped.
func TestResponseReading_Generator_ThinkingThenFence(t *testing.T) {
	g, _ := respReadGenerator(t, respReadHaiku55,
		[]map[string]any{respReadThinking(), respReadText(respReadFencedJSON)}, respReadEndTurn)
	res, err := respReadGenerate(g)
	if err != nil {
		t.Fatalf("Generate error: %v", err)
	}
	if res.SotaCatchupPct != 100 {
		t.Errorf("SotaCatchupPct = %d, want 100 (clamped)", res.SotaCatchupPct)
	}
	if res.SprintSummary != "s" {
		t.Errorf("SprintSummary = %q, want %q", res.SprintSummary, "s")
	}
}

// [F1211-16] only a thinking block means an empty response, not a parse error.
func TestResponseReading_Generator_OnlyThinkingIsEmpty(t *testing.T) {
	g, _ := respReadGenerator(t, respReadHaiku55,
		[]map[string]any{respReadThinking()}, respReadEndTurn)
	_, err := respReadGenerate(g)
	if err == nil {
		t.Fatal("expected error for thinking-only response")
	}
	if !strings.Contains(err.Error(), "empty response from Haiku") {
		t.Errorf("error = %q, want it to contain %q", err.Error(), "empty response from Haiku")
	}
}

// [F1211-16] thinking is disabled only for claude-haiku-5-5.
func TestResponseReading_Generator_ThinkingOffOnlyForHaiku55(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		wantThinking bool
	}{
		{"haiku 5.5 disables thinking", respReadHaiku55, true},
		{"haiku 4.5 sends no thinking key", respReadHaiku45, false},
		{"unknown model sends no thinking key", "foo", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, lastReq := respReadGenerator(t, tc.model,
				[]map[string]any{respReadText(respReadPlainJSON)}, respReadEndTurn)
			if _, err := respReadGenerate(g); err != nil {
				t.Fatalf("Generate error: %v", err)
			}
			var req map[string]json.RawMessage
			if err := json.Unmarshal(lastReq(), &req); err != nil {
				t.Fatalf("decode request body: %v", err)
			}
			raw, has := req["thinking"]
			if has != tc.wantThinking {
				t.Fatalf("thinking key present = %v, want %v (body=%s)", has, tc.wantThinking, lastReq())
			}
			if tc.wantThinking && string(raw) != `{"type":"disabled"}` {
				t.Errorf("thinking = %s, want {\"type\":\"disabled\"}", raw)
			}
		})
	}
}

// [F1211-16] max_tokens leaves exactly one WARN tagged with the caller, even
// when the response holds only thinking (no text) -- NoteTruncation must run
// before the empty check.
func TestResponseReading_Generator_TruncationWarns(t *testing.T) {
	cases := []struct {
		name    string
		content []map[string]any
		wantErr bool
	}{
		{"truncated text", []map[string]any{respReadText(respReadFencedJSON)}, false},
		{"only thinking", []map[string]any{respReadThinking()}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := respReadCaptureLog(t)
			g, _ := respReadGenerator(t, respReadHaiku55, tc.content, respReadMaxTokens)
			_, err := respReadGenerate(g)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			out := logs.String()
			if n := strings.Count(out, respReadTruncWarn); n != 1 {
				t.Fatalf("truncation WARN count = %d, want 1; log=%s", n, out)
			}
			if !strings.Contains(out, "caller=snapshot.Generate") {
				t.Errorf("log missing caller=snapshot.Generate: %s", out)
			}
		})
	}
}

// [F1211-17] a parse failure logs only the length and never the model text.
func TestResponseReading_Generator_LogHasNoBody(t *testing.T) {
	logs := respReadCaptureLog(t)
	g, _ := respReadGenerator(t, respReadHaiku55,
		[]map[string]any{respReadText(respReadSentinel)}, respReadEndTurn)
	_, err := respReadGenerate(g)
	if err == nil {
		t.Fatal("expected parse error")
	}
	if !strings.Contains(logs.String(), "raw_len=") {
		t.Errorf("log missing raw_len=: %s", logs.String())
	}
	if strings.Contains(logs.String(), respReadSentinel) {
		t.Errorf("log leaked model text: %s", logs.String())
	}
	if strings.Contains(err.Error(), respReadSentinel) {
		t.Errorf("error leaked model text: %q", err.Error())
	}
}
