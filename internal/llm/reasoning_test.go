package llm

import (
	"sync"
	"testing"
)

// mandatoryBody is the 400 body OpenRouter returned for flint with
// reasoning.enabled=false, verbatim from or-probe-classify.txt case E/F.
const mandatoryBody = `{"error":{"message":"Reasoning is mandatory for this endpoint and cannot be disabled.",` +
	`"code":400,"metadata":{"provider_name":null}}}`

// TestIsReasoningMandatory pins F1209-09: only a 400 whose parsed
// error.message names both "reasoning" and "mandatory" counts.
func TestIsReasoningMandatory(t *testing.T) {
	// [F1209-09]
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"verbatim probe body", 400, mandatoryBody, true},
		{"lower case message", 400, `{"error":{"message":"reasoning is mandatory for this endpoint"}}`, true},
		{"other 400 message", 400, `{"error":{"message":"bad"}}`, false},
		{"mentions only reasoning", 400, `{"error":{"message":"unsupported reasoning effort"}}`, false},
		{"mentions only mandatory", 400, `{"error":{"message":"field x is mandatory"}}`, false},
		{"status 500", 500, mandatoryBody, false},
		{"status 200", 200, mandatoryBody, false},
		{"status 429", 429, mandatoryBody, false},
		{"not json", 400, `not json`, false},
		{"nil body", 400, "", false},
		{"error is a string", 400, `{"error":"Reasoning is mandatory"}`, false},
		{"no error key", 400, `{"message":"Reasoning is mandatory"}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var body []byte
			if tc.body != "" {
				body = []byte(tc.body)
			}
			if got := IsReasoningMandatory(tc.status, body); got != tc.want {
				t.Errorf("IsReasoningMandatory(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

// TestReasoningGate_Apply pins F1209-07 at the gate: fresh gate adds the key,
// a mandatory gate never does, an existing key is never overwritten.
func TestReasoningGate_Apply(t *testing.T) {
	// [F1209-07]
	t.Run("fresh gate sets reasoning off", func(t *testing.T) {
		var g ReasoningGate
		payload := map[string]any{}
		if !g.Apply(payload) {
			t.Fatal("Apply = false on a fresh gate, want true")
		}
		r, ok := payload["reasoning"].(map[string]any)
		if !ok || r["enabled"] != false || len(r) != 1 {
			t.Errorf("reasoning = %#v, want {enabled:false}", payload["reasoning"])
		}
	})
	t.Run("mandatory gate adds nothing", func(t *testing.T) {
		var g ReasoningGate
		g.MarkMandatory("openrouter")
		payload := map[string]any{}
		if g.Apply(payload) {
			t.Error("Apply = true on a mandatory gate, want false")
		}
		if _, has := payload["reasoning"]; has {
			t.Errorf("mandatory gate added reasoning: %#v", payload["reasoning"])
		}
	})
	t.Run("existing key is kept", func(t *testing.T) {
		var g ReasoningGate
		payload := map[string]any{"reasoning": map[string]any{"effort": "low"}}
		if g.Apply(payload) {
			t.Error("Apply = true with a pre-set key, want false")
		}
		r, _ := payload["reasoning"].(map[string]any)
		if r["effort"] != "low" || len(r) != 1 {
			t.Errorf("pre-set reasoning was overwritten: %#v", payload["reasoning"])
		}
	})
	t.Run("mandatory flag reads back", func(t *testing.T) {
		var g ReasoningGate
		if g.Mandatory() {
			t.Fatal("fresh gate is mandatory")
		}
		g.MarkMandatory("openrouter")
		if !g.Mandatory() {
			t.Error("Mandatory() = false after MarkMandatory")
		}
	})
}

// TestReasoningGate_ConcurrentMarkAndApply releases half the goroutines on
// MarkMandatory and half on Apply/Mandatory at the same instant, with no lock
// or channel ordering between the two groups; under -race a non-atomic flag
// is a DATA RACE.
func TestReasoningGate_ConcurrentMarkAndApply(t *testing.T) {
	// [F1209-08]
	captureLogsSafe(t)
	var g ReasoningGate
	const workers = 32
	const loops = 200
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(marker bool) {
			defer wg.Done()
			<-start
			for j := 0; j < loops; j++ {
				if marker {
					g.MarkMandatory("openrouter")
				} else {
					g.Apply(map[string]any{})
					_ = g.Mandatory()
				}
			}
		}(i%2 == 0)
	}
	close(start)
	wg.Wait()
	if !g.Mandatory() {
		t.Error("gate not mandatory after concurrent MarkMandatory")
	}
}
