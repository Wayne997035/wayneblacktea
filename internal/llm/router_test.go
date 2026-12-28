package llm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// [F1124-50] [F1124-51] router tests use fake candidates only.

const (
	provGroq       = "groq"
	provOpenRouter = "openrouter"
	provOpenAICmp  = "openai-compatible"
)

type fakeRouteClient struct {
	name string
	caps Capabilities
}

func (f fakeRouteClient) Name() string               { return f.name }
func (f fakeRouteClient) Capabilities() Capabilities { return f.caps }
func (f fakeRouteClient) Generate(context.Context, GenerateRequest) (GenerateResult, error) {
	return GenerateResult{}, nil
}

func fc(name string, tools bool, ctx int) fakeRouteClient {
	return fakeRouteClient{name: name, caps: Capabilities{Text: true, ToolCalling: tools, MaxContext: ctx}}
}

func allHealthy(string) bool { return true }

func mustRouter(t *testing.T, cfg RouterConfig) *Router {
	t.Helper()
	if cfg.Healthy == nil {
		cfg.Healthy = allHealthy
	}
	r, err := NewRouter(cfg)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return r
}

func mustSelectName(t *testing.T, r *Router, req RoutingRequest) string {
	t.Helper()
	c, err := r.Select(req)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	return c.Name()
}

func mustSelectNone(t *testing.T, r *Router, req RoutingRequest) {
	t.Helper()
	c, err := r.Select(req)
	if !errors.Is(err, ErrNoCandidateSatisfiesRequest) || c != nil {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest and nil candidate, got %v %v", c, err)
	}
}

func TestNewRouter_RejectsMissingHealthOrCandidates(t *testing.T) {
	cands := []GenerateClient{fc(claudeProviderName, true, 1000)}
	tests := []struct {
		name string
		cfg  RouterConfig
	}{
		{"nil healthy", RouterConfig{Candidates: cands}},
		{"no candidates", RouterConfig{Healthy: allHealthy}},
		{"nil candidate entry", RouterConfig{Healthy: allHealthy, Candidates: []GenerateClient{nil}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if r, err := NewRouter(tt.cfg); err == nil || r != nil {
				t.Fatalf("want error and nil router, got %v %v", r, err)
			}
		})
	}
	if _, err := NewRouter(RouterConfig{Healthy: allHealthy, Candidates: cands}); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestRouter_SelectsProviderByTaskClass(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{
		fc(provOpenRouter, true, 1000), fc(claudeProviderName, true, 1000), fc(provGroq, true, 1000),
	}})
	tests := []struct {
		class TaskClass
		want  string
	}{
		{"chat", provGroq},
		{"classify", provGroq},
		{"deep_reasoning", claudeProviderName},
		{"", provOpenRouter},              // empty class: Candidates order
		{"no_such_class", provOpenRouter}, // unknown class: Candidates order
	}
	for _, tt := range tests {
		t.Run(string(tt.class), func(t *testing.T) {
			if got := mustSelectName(t, r, RoutingRequest{TaskClass: tt.class}); got != tt.want {
				t.Fatalf("class %q: got %s want %s", tt.class, got, tt.want)
			}
		})
	}
	// Unlisted candidate sorts after listed ones.
	r2 := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc("custom", true, 1000), fc(provOpenAICmp, true, 1000)}})
	if got := mustSelectName(t, r2, RoutingRequest{TaskClass: "chat"}); got != provOpenAICmp {
		t.Fatalf("listed must beat unlisted, got %s", got)
	}
}

func TestRouter_FallsBackWhenCapabilityMissing(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, false, 1000), fc(claudeProviderName, true, 1000)}})
	if got := mustSelectName(t, r, RoutingRequest{TaskClass: "chat", RequiresToolCalling: true}); got != claudeProviderName {
		t.Fatalf("got %s want claude", got)
	}
	only := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, false, 1000)}})
	if _, err := only.Select(RoutingRequest{RequiresToolCalling: true}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
	}
}

func TestRouter_ContextSizeExceedsAllCandidates(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 2000)}})
	if _, err := r.Select(RoutingRequest{ContextSizeTokens: 2001}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
	}
	if got := mustSelectName(t, r, RoutingRequest{ContextSizeTokens: 1500}); got != claudeProviderName {
		t.Fatalf("got %s want claude", got)
	}
	if got := mustSelectName(t, r, RoutingRequest{ContextSizeTokens: 1000}); got != provGroq {
		t.Fatalf("boundary equal must fit, got %s", got)
	}
}

func TestRouter_LatencyTargetDoesNotBlockSelection(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)}})
	done := make(chan string, 1)
	go func() {
		c, err := r.Select(RoutingRequest{LatencyTarget: time.Millisecond})
		if err != nil {
			done <- "err:" + err.Error()
			return
		}
		done <- c.Name()
	}()
	select {
	case got := <-done:
		if got != provGroq {
			t.Fatalf("got %s want groq (Candidates order)", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Select blocked")
	}
}

func TestRouter_ModalityFiltersCandidates(t *testing.T) {
	img := fakeRouteClient{name: provOpenRouter, caps: Capabilities{Text: true, ImageInput: true, MaxContext: 1000}}
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), img, fc(claudeProviderName, true, 1000)}})
	if got := mustSelectName(t, r, RoutingRequest{Modality: Capabilities{ImageInput: true}}); got != provOpenRouter {
		t.Fatalf("got %s want openrouter", got)
	}
	if _, err := r.Select(RoutingRequest{Modality: Capabilities{AudioInput: true}}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
	}
}

func TestRouter_CostBudgetExcludesExpensiveCandidates(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)}})
	// Positive control: same candidates, no budget -> selected.
	if got := mustSelectName(t, r, RoutingRequest{}); got != provGroq {
		t.Fatalf("control: got %s", got)
	}
	if _, err := r.Select(RoutingRequest{CostBudgetMicroUSD: 1}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
	}
	// preferred must not bypass the budget
	mustSelectNone(t, r, RoutingRequest{CostBudgetMicroUSD: 1_000_000, PreferredProvider: claudeProviderName})
}

func TestRouter_ExcludesUnhealthyProviders(t *testing.T) {
	healthy := func(p string) bool { return p != provGroq }
	r := mustRouter(t, RouterConfig{
		Healthy:    healthy,
		Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)},
	})
	if got := mustSelectName(t, r, RoutingRequest{TaskClass: "chat"}); got != claudeProviderName {
		t.Fatalf("got %s want claude", got)
	}
	none := mustRouter(t, RouterConfig{Healthy: func(string) bool { return false }, Candidates: []GenerateClient{fc(provGroq, true, 1000)}})
	if _, err := none.Select(RoutingRequest{}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
	}
}

func TestRouter_PreferredProviderOverridesTaskClassDefault(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)}})
	// chat default is groq; preferred claude wins.
	if got := mustSelectName(t, r, RoutingRequest{TaskClass: "chat", PreferredProvider: claudeProviderName}); got != claudeProviderName {
		t.Fatalf("got %s want claude", got)
	}
	t.Run("unhealthy preferred falls to healthy", func(t *testing.T) {
		rr := mustRouter(t, RouterConfig{
			Healthy:    func(p string) bool { return p != claudeProviderName },
			Candidates: []GenerateClient{fc(claudeProviderName, true, 1000), fc(provGroq, true, 1000)},
		})
		if got := mustSelectName(t, rr, RoutingRequest{TaskClass: "deep_reasoning", PreferredProvider: claudeProviderName}); got != provGroq {
			t.Fatalf("got %s want groq", got)
		}
	})
	t.Run("budget not bypassed by preferred", func(t *testing.T) {
		mustSelectNone(t, r, RoutingRequest{PreferredProvider: claudeProviderName, CostBudgetMicroUSD: 5})
	})
	t.Run("preferred lacking capability not chosen", func(t *testing.T) {
		rr := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, false, 1000), fc(claudeProviderName, true, 1000)}})
		if got := mustSelectName(t, rr, RoutingRequest{PreferredProvider: provGroq, RequiresToolCalling: true}); got != claudeProviderName {
			t.Fatalf("got %s want claude", got)
		}
	})
}

func TestRouter_SameInputProducesSameOutput(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{
		fc(provOpenRouter, true, 1000), fc(claudeProviderName, true, 1000), fc(provGroq, true, 1000), fc(provOpenAICmp, true, 1000),
	}})
	req := RoutingRequest{TaskClass: "classify", RequiresToolCalling: true, ContextSizeTokens: 10}
	first := mustSelectName(t, r, req)
	for i := 0; i < 50; i++ {
		if got := mustSelectName(t, r, req); got != first {
			t.Fatalf("iteration %d: got %s want %s", i, got, first)
		}
	}
}

func TestRouter_PrivacySensitivityRestrictsCandidates(t *testing.T) {
	cands := []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)}
	t.Run("empty allowlist rejects private", func(t *testing.T) {
		r := mustRouter(t, RouterConfig{Candidates: cands})
		if _, err := r.Select(RoutingRequest{Sensitivity: "private"}); !errors.Is(err, ErrNoCandidateSatisfiesRequest) {
			t.Fatalf("want ErrNoCandidateSatisfiesRequest, got %v", err)
		}
	})
	t.Run("allowlist restricts to listed", func(t *testing.T) {
		r := mustRouter(t, RouterConfig{Candidates: cands, PrivateProviders: []string{claudeProviderName}})
		if got := mustSelectName(t, r, RoutingRequest{Sensitivity: "private", TaskClass: "chat"}); got != claudeProviderName {
			t.Fatalf("got %s want claude", got)
		}
	})
	t.Run("public and empty unrestricted", func(t *testing.T) {
		r := mustRouter(t, RouterConfig{Candidates: cands, PrivateProviders: []string{claudeProviderName}})
		for _, s := range []string{"", "public"} {
			if got := mustSelectName(t, r, RoutingRequest{Sensitivity: s, TaskClass: "chat"}); got != provGroq {
				t.Fatalf("sensitivity %q: got %s want groq", s, got)
			}
		}
	})
	t.Run("preferred outside allowlist is not chosen", func(t *testing.T) {
		r := mustRouter(t, RouterConfig{Candidates: cands, PrivateProviders: []string{claudeProviderName}})
		if got := mustSelectName(t, r, RoutingRequest{Sensitivity: "private", PreferredProvider: provGroq}); got != claudeProviderName {
			t.Fatalf("got %s want claude", got)
		}
	})
	t.Run("empty allowlist with preferred still rejected", func(t *testing.T) {
		r := mustRouter(t, RouterConfig{Candidates: cands})
		mustSelectNone(t, r, RoutingRequest{Sensitivity: "private", PreferredProvider: provGroq})
	})
}

func TestRouter_UnknownSensitivityRejected(t *testing.T) {
	r := mustRouter(t, RouterConfig{
		Candidates:       []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)},
		PrivateProviders: []string{claudeProviderName},
	})
	for _, label := range []string{"Private", "secret", " private", "PUBLIC"} {
		for _, pref := range []string{"", claudeProviderName} {
			c, err := r.Select(RoutingRequest{Sensitivity: label, PreferredProvider: pref})
			if !errors.Is(err, ErrUnknownSensitivity) {
				t.Fatalf("label %q pref %q: want ErrUnknownSensitivity, got %v", label, pref, err)
			}
			if errors.Is(err, ErrNoCandidateSatisfiesRequest) {
				t.Fatalf("label %q: must not be ErrNoCandidateSatisfiesRequest", label)
			}
			if c != nil {
				t.Fatalf("label %q: returned candidate %s", label, c.Name())
			}
		}
	}
}

// modelRouteClient is a fakeRouteClient that also reports a model string.
type modelRouteClient struct {
	fakeRouteClient
	model string
}

func (m modelRouteClient) Model() string { return m.model }

func mc(name, model string) modelRouteClient {
	return modelRouteClient{fakeRouteClient: fc(name, true, 1000), model: model}
}

// [F1209-12]
func TestRouter_SelectExcluding_SkipsExcludedNames(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{
		fc(provOpenRouter, true, 1000), fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000),
	}})
	req := RoutingRequest{TaskClass: TaskClassConversation}
	// Positive control: nothing excluded -> claude (also Select parity).
	c, err := r.SelectExcluding(req, nil)
	if err != nil || c.Name() != claudeProviderName {
		t.Fatalf("control: got %v %v", c, err)
	}
	tests := []struct {
		name    string
		exclude map[string]struct{}
		want    string
	}{
		{"skip first", map[string]struct{}{claudeProviderName: {}}, provGroq},
		{"skip two", map[string]struct{}{claudeProviderName: {}, provGroq: {}}, provOpenRouter},
		{"unknown name excludes nothing", map[string]struct{}{"nope": {}}, claudeProviderName},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.SelectExcluding(req, tc.exclude)
			if err != nil || got.Name() != tc.want {
				t.Fatalf("got %v %v want %s", got, err, tc.want)
			}
		})
	}
	t.Run("preferred cannot resurrect excluded", func(t *testing.T) {
		p := req
		p.PreferredProvider = claudeProviderName
		got, err := r.SelectExcluding(p, map[string]struct{}{claudeProviderName: {}})
		if err != nil || got.Name() != provGroq {
			t.Fatalf("got %v %v want groq", got, err)
		}
	})
}

// [F1209-12]
func TestRouter_SelectExcluding_AllExcluded_ReturnsNoCandidate(t *testing.T) {
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000)}})
	c, err := r.SelectExcluding(RoutingRequest{}, map[string]struct{}{provGroq: {}, claudeProviderName: {}})
	if !errors.Is(err, ErrNoCandidateSatisfiesRequest) || c != nil {
		t.Fatalf("want ErrNoCandidateSatisfiesRequest and nil, got %v %v", c, err)
	}
}

// [F1209-13] [F1224-240]
func TestRouter_ConversationPriority_ClaudeGroqOpenRouter(t *testing.T) {
	cands := []GenerateClient{
		fc(provOpenAICmp, true, 1000), fc(claudeProviderName, true, 1000), fc(provGroq, true, 1000), fc(provOpenRouter, true, 1000),
	}
	exAll3 := map[string]struct{}{provOpenRouter: {}, provGroq: {}, claudeProviderName: {}}
	r := mustRouter(t, RouterConfig{Candidates: cands})
	tests := []struct {
		name    string
		class   TaskClass
		exclude map[string]struct{}
		want    string
	}{
		{"conversation picks claude", TaskClassConversation, nil, claudeProviderName},
		{"then groq", TaskClassConversation, map[string]struct{}{claudeProviderName: {}}, provGroq},
		{"then openrouter", TaskClassConversation, map[string]struct{}{claudeProviderName: {}, provGroq: {}}, provOpenRouter},
		{"then openai-compatible", TaskClassConversation, exAll3, provOpenAICmp},
		{"chat unchanged: groq first", "chat", nil, provGroq},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.SelectExcluding(RoutingRequest{TaskClass: tc.class}, tc.exclude)
			if err != nil || got.Name() != tc.want {
				t.Fatalf("got %v %v want %s", got, err, tc.want)
			}
		})
	}
}

// [F1209-14]
func TestRouter_CostBudget_KeepsOnlyRateKnownCandidates(t *testing.T) {
	known := mc(claudeProviderName, "claude-haiku-4-5")
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{
		mc(provGroq, "mystery-model"), // Model() present, rate unknown
		fc(provOpenAICmp, true, 1000), // no Model() at all
		known,
	}})
	req := RoutingRequest{TaskClass: "chat", CostBudgetMicroUSD: 1_000_000}
	// Positive control: without a budget groq wins by chat priority.
	if got := mustSelectName(t, r, RoutingRequest{TaskClass: "chat"}); got != provGroq {
		t.Fatalf("control: got %s", got)
	}
	if got := mustSelectName(t, r, req); got != claudeProviderName {
		t.Fatalf("got %s want claude (only rate-known)", got)
	}
	// Negative: preferred unknown provider does not bypass the filter.
	pref := req
	pref.PreferredProvider = provGroq
	if got := mustSelectName(t, r, pref); got != claudeProviderName {
		t.Fatalf("preferred unknown bypassed budget: got %s", got)
	}
	// Negative: only unknown candidates -> none.
	only := mustRouter(t, RouterConfig{Candidates: []GenerateClient{mc(provGroq, "mystery-model"), fc(provOpenAICmp, true, 1000)}})
	mustSelectNone(t, only, req)
	// Empty Model() string is unknown.
	mustSelectNone(t, mustRouter(t, RouterConfig{Candidates: []GenerateClient{mc(provGroq, "")}}), req)
}

// [F1209-14]
func TestRouter_CostBudget_OpenRouterAllModelsMustBeKnown(t *testing.T) {
	req := RoutingRequest{CostBudgetMicroUSD: 1}
	tests := []struct {
		name    string
		model   string
		wantErr bool
	}{
		{"all known", "a/b:free|openrouter/free|claude-haiku-4-5", false},
		{"first known second unknown", "a/b:free|c/d", true},
		{"first unknown second known", "c/d|a/b:free", true},
		{"single unknown", "c/d", true},
		{"empty segment", "a/b:free|", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{mc(provOpenRouter, tc.model)}})
			_, err := r.Select(req)
			if tc.wantErr != errors.Is(err, ErrNoCandidateSatisfiesRequest) || (!tc.wantErr && err != nil) {
				t.Fatalf("model %q: err=%v wantErr=%v", tc.model, err, tc.wantErr)
			}
		})
	}
}

// [F1224-113] a cost-capped request can select Groq on its default model.
func TestRouter_CostBudget_GroqDefaultModelEligible(t *testing.T) {
	groq, err := NewGroqClient(GroqConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	r := mustRouter(t, RouterConfig{Candidates: []GenerateClient{groq}})
	got, err := r.Select(RoutingRequest{CostBudgetMicroUSD: 1_000_000})
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if got.Name() != provGroq {
		t.Errorf("Select = %q, want %q", got.Name(), provGroq)
	}
}

// [F1224-653] Two candidates with one name cannot be told apart by health,
// exclude or priority, so the router is not built.
func TestNewRouter_RejectsDuplicateProviderNames(t *testing.T) {
	r, err := NewRouter(RouterConfig{Healthy: allHealthy, Candidates: []GenerateClient{
		fc(claudeProviderName, true, 1000), fc(provGroq, true, 1000), fc(claudeProviderName, true, 1000),
	}})
	if err == nil || r != nil {
		t.Fatalf("want error and nil router, got %v %v", r, err)
	}
	if !strings.Contains(err.Error(), claudeProviderName) || strings.Contains(err.Error(), provGroq) {
		t.Errorf("error %q must name the duplicate only", err)
	}
}
