package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// TestRouterModelCaller_DrivesRealOpenRouterClient wires the production path
// (real OpenRouterClient -> llm.Router -> runtime.RouterModelCaller) against
// an httptest server: the request must reach the provider with the models
// list and the objective, and the reply must come back as the turn output.
// [F1209-37]
func TestRouterModelCaller_DrivesRealOpenRouterClient(t *testing.T) {
	var hits atomic.Int32
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"b","choices":[{"message":{"content":"hi from b"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer srv.Close()

	or, err := llm.NewOpenRouterClient(llm.OpenRouterConfig{APIKey: "sk-test", Models: []string{"a", "b"}})
	if err != nil || or == nil {
		t.Fatalf("NewOpenRouterClient: %v", err)
	}
	llm.SetOpenRouterEndpointForTest(or, srv.URL)
	router, err := llm.NewRouter(llm.RouterConfig{
		Candidates: []llm.GenerateClient{or},
		Healthy:    func(string) bool { return true },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	caller := wbtruntime.NewRouterModelCaller(router, wbtruntime.RouterCallerOptions{})

	resp, err := caller.Generate(context.Background(), wbtruntime.GenerateRequest{
		ContextPack: &contextpack.Pack{Objective: "say hello to WBT"},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("provider received %d requests, want 1", n)
	}
	if got, ok := body["models"].([]any); !ok || len(got) != 2 {
		t.Errorf("request models = %v, want [a b]", body["models"])
	}
	if !strings.Contains(string(mustJSON(t, body["messages"])), "say hello to WBT") {
		t.Errorf("request messages do not carry the objective: %v", body["messages"])
	}
	if resp.Output != "hi from b" || resp.Provider != "openrouter" || resp.Model != "b" {
		t.Errorf("response = %+v, want output %q provider openrouter model b", resp, "hi from b")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
