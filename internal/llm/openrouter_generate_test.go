package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

// genRecorder is an httptest server that records every request body and
// header and answers with a fixed status/body. [F1209-20][F1209-21]
type genRecorder struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
}

func newGenRecorder(t *testing.T, status int, respBody string, respHeader map[string]string) *genRecorder {
	t.Helper()
	g := &genRecorder{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		g.mu.Lock()
		g.bodies = append(g.bodies, body)
		g.headers = append(g.headers, r.Header.Clone())
		g.mu.Unlock()
		for k, v := range respHeader {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *genRecorder) snapshot() ([]map[string]any, []http.Header) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.bodies...), append([]http.Header(nil), g.headers...)
}

func messagesOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("body has no messages array: %#v", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, m := range raw {
		mm, ok := m.(map[string]any)
		if !ok {
			t.Fatalf("message is not an object: %#v", m)
		}
		out = append(out, mm)
	}
	return out
}

const genOKBodyModelB = `{"choices":[{"message":{"content":" hi "},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":10,"completion_tokens":5},"model":"b"}`

const (
	roleUser   = "user"
	roleSystem = "system"
)

func TestOpenRouterGenerate_ModelsList_ParsesUsageStopModel(t *testing.T) {
	// [F1209-20]
	t.Run("single_model_and_model_fallback", checkOpenRouterSingleModelAndModelFallback)
	srv := newGenRecorder(t, 200, genOKBodyModelB, nil)
	c := newTestOpenRouterClient(t, srv.URL, "", []string{"a", "b"})

	res, err := c.Generate(context.Background(), GenerateRequest{System: "sys", User: "hello", Temperature: 0.3, MaxTokens: 300})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Text != "hi" || res.StopReason != "stop" || res.Usage != (Usage{InputTokens: 10, OutputTokens: 5}) ||
		res.Model != "b" || res.Provider != provOpenRouter || res.ErrorClass != "" || res.Latency <= 0 {
		t.Errorf("result = %+v", res)
	}
	bodies, _ := srv.snapshot()
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(bodies))
	}
	checkOpenRouterRequestBody(t, bodies[0])

	// Defaults: MaxTokens 0 -> 1024 + headroom, no system, no temperature.
	if _, err := c.Generate(context.Background(), GenerateRequest{User: "hello"}); err != nil {
		t.Fatalf("Generate (defaults): %v", err)
	}
	bodies, _ = srv.snapshot()
	checkOpenRouterDefaultBody(t, bodies[1])
}

func checkOpenRouterRequestBody(t *testing.T, b map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(b["models"], []any{"a", "b"}) {
		t.Errorf("models = %#v, want [a b]", b["models"])
	}
	if _, has := b["model"]; has {
		t.Errorf("body has both models and model: %#v", b)
	}
	if got := b["max_tokens"]; got != float64(openRouterMaxTokens(300)) {
		t.Errorf("max_tokens = %v, want %d", got, openRouterMaxTokens(300))
	}
	if got := b["temperature"]; got != 0.3 {
		t.Errorf("temperature = %v, want 0.3", got)
	}
	msgs := messagesOf(t, b)
	if len(msgs) != 2 || msgs[0]["role"] != roleSystem || msgs[0]["content"] != "sys" || msgs[1]["role"] != roleUser {
		t.Errorf("messages = %#v, want system then user", msgs)
	}
}

func checkOpenRouterDefaultBody(t *testing.T, b map[string]any) {
	t.Helper()
	if got := b["max_tokens"]; got != float64(openRouterMaxTokens(1024)) {
		t.Errorf("default max_tokens = %v, want %d", got, openRouterMaxTokens(1024))
	}
	if _, has := b["temperature"]; has {
		t.Errorf("temperature present for Temperature 0: %#v", b)
	}
	if msgs := messagesOf(t, b); len(msgs) != 1 || msgs[0]["role"] != roleUser {
		t.Errorf("messages = %#v, want a single user message", msgs)
	}
}

// checkOpenRouterSingleModelAndModelFallback: one model -> `model`; response
// without `model` -> c.Model(). [F1209-20]
func checkOpenRouterSingleModelAndModelFallback(t *testing.T) {
	srv := newGenRecorder(t, 200, `{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}]}`, nil)
	c := newTestOpenRouterClient(t, srv.URL, "", []string{"only"})
	res, err := c.Generate(context.Background(), GenerateRequest{User: "u"})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Model != "only" {
		t.Errorf("Model = %q, want fallback %q", res.Model, "only")
	}
	bodies, _ := srv.snapshot()
	if bodies[0]["model"] != "only" {
		t.Errorf("model = %#v, want only", bodies[0]["model"])
	}
	if _, has := bodies[0]["models"]; has {
		t.Errorf("single model must not send models: %#v", bodies[0])
	}
}

func TestOpenRouterGenerate_ReasoningOffThenMandatoryResend(t *testing.T) {
	// [F1209-20] mandatory 400 -> exactly one resend without the key; sticky.
	t.Run("other_400_and_gate_already_set", checkOpenRouterOther400AndGateAlreadySet)
	captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)

	res, err := c.Generate(context.Background(), GenerateRequest{User: "u"})
	if err != nil || res.Text != reserveOKBody {
		t.Fatalf("res=%+v err=%v, want the resent 200", res, err)
	}
	got := srv.snapshot()
	if len(got) != 2 {
		t.Fatalf("requests = %d, want 2", len(got))
	}
	r, ok := got[0]["reasoning"].(map[string]any)
	if !ok || r["enabled"] != false {
		t.Errorf("first body reasoning = %#v, want {enabled:false}", got[0]["reasoning"])
	}
	if _, has := got[1]["reasoning"]; has {
		t.Errorf("resend still carries reasoning: %#v", got[1])
	}
	if _, err := c.Generate(context.Background(), GenerateRequest{User: "u"}); err != nil {
		t.Fatalf("second Generate: %v", err)
	}
	got = srv.snapshot()
	if len(got) != 3 {
		t.Fatalf("requests after sticky call = %d, want 3 (one more)", len(got))
	}
	if _, has := got[2]["reasoning"]; has {
		t.Errorf("sticky call still carries reasoning: %#v", got[2])
	}
}

// checkOpenRouterOther400AndGateAlreadySet: a non-mandatory 400 is not
// resent, and an already-mandatory gate means exactly one POST. [F1209-20]
func checkOpenRouterOther400AndGateAlreadySet(t *testing.T) {
	other := newGenRecorder(t, 400, `{"error":{"message":"invalid model"}}`, nil)
	c := newTestOpenRouterClient(t, other.URL, "openrouter/free", nil)
	res, err := c.Generate(context.Background(), GenerateRequest{User: "u"})
	var retry *Retryable
	if !errors.As(err, &retry) || retry.Reason != reasonHTTP400 || res.ErrorClass != reasonHTTP400 {
		t.Fatalf("err=%v class=%q, want Retryable http_400", err, res.ErrorClass)
	}
	if bodies, _ := other.snapshot(); len(bodies) != 1 {
		t.Errorf("requests = %d, want 1 (no resend for a plain 400)", len(bodies))
	}

	// Gate already mandatory: the request carries no reasoning, so a mandatory
	// 400 is an ordinary 400 and only 1 POST goes out.
	captureLogsSafe(t)
	mand := newGenRecorder(t, 400, mandatoryBody, nil)
	c2 := newTestOpenRouterClient(t, mand.URL, "openrouter/free", nil)
	c2.reasoning.MarkMandatory(c2.Name())
	_, err = c2.Generate(context.Background(), GenerateRequest{User: "u"})
	if !errors.As(err, &retry) || retry.Reason != reasonHTTP400 {
		t.Fatalf("err = %v, want Retryable http_400", err)
	}
	if bodies, _ := mand.snapshot(); len(bodies) != 1 {
		t.Errorf("requests = %d, want exactly 1 when the gate is already mandatory", len(bodies))
	}
}

func TestOpenRouterGenerate_SharesGateWithCompleteJSON(t *testing.T) {
	// [F1209-20] a verdict learned by CompleteJSON holds for Generate.
	captureLogsSafe(t)
	srv := newReasoningServer(t, true)
	c := newTestOpenRouterClient(t, srv.URL, "openrouter/free", nil)
	if _, err := c.CompleteJSON(context.Background(), reasoningReq); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if n := len(srv.snapshot()); n != 2 {
		t.Fatalf("after CompleteJSON requests = %d, want 2", n)
	}
	if _, err := c.Generate(context.Background(), GenerateRequest{User: "u"}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got := srv.snapshot()
	if len(got) != 3 {
		t.Fatalf("requests = %d, want 3 (Generate sends one)", len(got))
	}
	if _, has := got[2]["reasoning"]; has {
		t.Errorf("Generate's first request carries reasoning despite the shared gate: %#v", got[2])
	}
}
