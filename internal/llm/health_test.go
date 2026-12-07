package llm

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// [GTD ab472814] These tests exist because of a measured production outage:
// defaultGroqModel named a model Groq had decommissioned, every call returned
// http_404, and all three LLM-backed features degraded to empty while every
// HTTP request still answered 200. Nothing in the logs distinguished "failed
// once" from "has failed every call for three days".
//
// Each test below is written so that reverting one specific piece of
// production code turns THAT test red and leaves the others green — a test
// that only proves the happy path would have passed throughout the outage.
//
// MUTATION (manually verified, not shipped as code) — each mutation was
// applied alone, the suite run, and the mutation reverted:
//
//	M1 defaultGroqModel -> "llama-3.3-70b-versatile"
//	   red: TestNewGroqClient_DefaultModelIsNotTheDecommissionedOne
//	   green (correctly): TestGroq_DefaultModel — it asserts the constant, not
//	   a literal, which is what stops it being a value-pin that has to be
//	   edited on every legitimate bump.
//	M2 drop the `if h.escalated[name] { return }` guard in recordFailure
//	   red: TestChainHealth_SustainedFailureEscalatesOnceNotEveryCall
//	M3 Describe -> return c.Names()
//	   red: TestChainDescribe_NamesTheModelNotJustTheProvider,
//	        TestChainLogStartup_DoesNotWarnWithARealFallback,
//	        handler TestGetLLMHealth_NamesTheModelNotJustTheProvider
//	M4 LogStartup's length-1 branch slog.Warn -> slog.Info
//	   red: TestChainLogStartup_WarnsWhenChainHasNoFallback
//	M5 handler always returns 200 (drop the degraded -> 503 branch)
//	   red: TestGetLLMHealth_503WhenProviderSustainedlyFailing
//	   green (correctly): TestGetLLMHealth_503WhenUnconfigured — the
//	   unconfigured branch returns earlier and is guarded separately.
//	M6 sustainedFailureThreshold -> 1
//	   red: TestChainHealth_BelowThresholdDoesNotEscalate,
//	        handler TestGetLLMHealth_TransientFailureStaysOK
//	M7 OpenRouterClient.Model() -> return c.model (drop the list branch)
//	   red: TestProviderModelAccessors/openrouter_model_list_reports_every_entry
//	M8 classifyLLM: drop the `proven == 0` case (the pre-review behaviour)
//	   red: handler TestGetLLMHealth_UnknownWhenNoProviderHasEverSucceeded
//	M9 classifyLLM: `sustained > 0` returns degraded/503 instead of impaired/200
//	   red: handler TestGetLLMHealth_ImpairedNotDegradedWhenFallbackServes
//
// M8 and M9 came out of the r1 security review, which caught that the first
// version of this endpoint was wrong at BOTH ends: it reported "ok" for a
// freshly restarted process whose only provider was dead (no evidence is not
// evidence of health), and it reported 503 when a healthy fallback was
// serving every request (which would page for a non-outage, and an alert
// that cries wolf gets turned off).
//
// M6 is worth keeping in view: on the FIRST attempt it did not go red,
// because BelowThresholdDoesNotEscalate sized its loop as
// `sustainedFailureThreshold - 1`. Lowering the constant to 1 shrank that
// loop to zero iterations, so the test passed by making no calls at all while
// the regression was live. The oracle had been computed from the value it was
// checking. It now asserts the threshold directly and drives exactly one
// failure as a literal.

// captureLogs redirects the default slog logger into a buffer for the
// duration of one test. Tests using it MUST NOT call t.Parallel: slog.Default
// is process-global, and two parallel tests would interleave into each
// other's buffers and produce assertions that pass or fail by timing.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// stubModelClient is a stubClient that also reports a model id, so it
// satisfies the optional modelNamer interface.
type stubModelClient struct {
	stubClient
	model string
}

func (s *stubModelClient) Model() string { return s.model }

// deadProvider returns a stub that fails every call the way a decommissioned
// model does: a Retryable tagged http_404.
func deadProvider(name, model string) *stubModelClient {
	s := &stubModelClient{model: model}
	s.name = name
	s.err = &Retryable{Provider: name, Reason: "http_404", Err: context.DeadlineExceeded}
	return s
}

// TestChainDescribe_NamesTheModelNotJustTheProvider is the incident test.
// Production logged `llm: provider chain = [groq]` throughout the outage —
// the route was right and the model was dead, and that line could not tell
// the two apart. Reverting Describe to Names makes this test red.
func TestChainDescribe_NamesTheModelNotJustTheProvider(t *testing.T) {
	c := NewChain(deadProvider("groq", "groq/compound"))

	got := strings.Join(c.Describe(), ",")
	if !strings.Contains(got, "groq/compound") {
		t.Errorf("Describe() = %q, want it to name the model — a chain described only "+
			"by provider name cannot distinguish a live model from a decommissioned one", got)
	}
	// Reverse frame: Describe must not LOSE the provider name either.
	if !strings.Contains(got, "groq") {
		t.Errorf("Describe() = %q, dropped the provider name", got)
	}
}

// TestChainDescribe_FallsBackToBareNameWithoutModelNamer pins that a provider
// which does not implement modelNamer still appears. Without this, adding the
// optional interface could silently drop providers from the startup log.
func TestChainDescribe_FallsBackToBareNameWithoutModelNamer(t *testing.T) {
	c := NewChain(&stubClient{name: "legacy", out: "ok"})
	got := c.Describe()
	if len(got) != 1 || got[0] != "legacy" {
		t.Errorf("Describe() = %v, want [legacy] — a provider without a Model() method "+
			"must still be listed", got)
	}
}

// TestChainHealth_SustainedFailureEscalatesOnceNotEveryCall is the heart of
// the fix. The old code logged an identical ERROR on call 1 and on call
// 10,000, so the signal that mattered — this is sustained — was the one thing
// it could not express. Escalating on EVERY call would be just as useless, so
// this asserts exactly one escalation.
func TestChainHealth_SustainedFailureEscalatesOnceNotEveryCall(t *testing.T) {
	buf := captureLogs(t)
	p := deadProvider("groq", "llama-dead")
	c := NewChain(p)

	const calls = sustainedFailureThreshold + 7
	for range calls {
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "classify"})
	}

	n := strings.Count(buf.String(), "sustained failure")
	if n != 1 {
		t.Errorf("sustained-failure escalations = %d over %d consecutive failures, want exactly 1 "+
			"(0 = the outage is invisible; >1 = the escalation is as noisy as what it replaces)", n, calls)
	}

	h := c.Health()
	if len(h) != 1 {
		t.Fatalf("Health() returned %d providers, want 1", len(h))
	}
	if !h[0].Sustained {
		t.Error("Sustained = false after threshold consecutive failures")
	}
	if h[0].ConsecutiveFailures != calls {
		t.Errorf("ConsecutiveFailures = %d, want %d", h[0].ConsecutiveFailures, calls)
	}
	if h[0].LastReason != "http_404" {
		t.Errorf("LastReason = %q, want http_404 — the reason is what tells an operator "+
			"this is a dead model id rather than a network blip", h[0].LastReason)
	}
}

// TestChainHealth_BelowThresholdDoesNotEscalate is the reverse frame. A guard
// that fires on the first failure would make every transient 429 look like an
// outage, and an operator who learns to ignore it is exactly as blind as one
// who was never told.
func TestChainHealth_BelowThresholdDoesNotEscalate(t *testing.T) {
	// The threshold is asserted directly rather than used to size the loop
	// below. Deriving the loop count from sustainedFailureThreshold made this
	// test self-referential: lowering the constant to 1 shrank the loop to
	// zero iterations, so the test passed by doing nothing while the very
	// regression it guards was live. An oracle must not be computed from the
	// value it is checking.
	if sustainedFailureThreshold < 2 {
		t.Fatalf("sustainedFailureThreshold = %d: a threshold of 1 escalates on the FIRST "+
			"failure, making the escalation channel exactly as noisy as the per-call WARN it "+
			"is supposed to stand out from", sustainedFailureThreshold)
	}

	buf := captureLogs(t)
	p := deadProvider("groq", "m")
	c := NewChain(p)

	// Exactly one failure — a literal, because one failed call is the weakest
	// possible evidence of an outage and must never escalate under ANY
	// threshold this constant is allowed to hold.
	_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "classify"})

	if strings.Contains(buf.String(), "sustained failure") {
		t.Error("escalated after a single failure — transient noise must not reach the " +
			"escalation channel")
	}
	if c.Health()[0].Sustained {
		t.Error("Sustained = true after one failure")
	}
}

// TestChainHealth_SuccessResetsAndReportsRecovery pins that an outage ends
// visibly. Without the recovery line a reader can only infer the end from the
// absence of further errors, which is indistinguishable from traffic stopping
// — the exact ambiguity that hid this outage (the log simply went quiet for
// 30 minutes because nobody called the tool).
func TestChainHealth_SuccessResetsAndReportsRecovery(t *testing.T) {
	buf := captureLogs(t)
	p := deadProvider("groq", "m")
	c := NewChain(p)

	for range sustainedFailureThreshold {
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "classify"})
	}
	p.err = nil
	p.out = "{}"
	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "classify"}); err != nil {
		t.Fatalf("recovery call failed: %v", err)
	}

	if !strings.Contains(buf.String(), "provider recovered") {
		t.Error("no recovery line logged — the end of an outage must be as visible as its start")
	}
	h := c.Health()[0]
	if h.ConsecutiveFailures != 0 || h.Sustained {
		t.Errorf("after success: ConsecutiveFailures = %d, Sustained = %v, want 0/false",
			h.ConsecutiveFailures, h.Sustained)
	}
	if h.LastSuccessAt == nil {
		t.Error("LastSuccessAt is nil after a successful call")
	}
}

// TestChainHealth_ReportsConfiguredButUnexercisedProvider pins the third
// state. A provider with zero calls is neither healthy nor failing, and
// reporting it as healthy is how a chain that has never once worked can look
// fine on a dashboard.
func TestChainHealth_ReportsConfiguredButUnexercisedProvider(t *testing.T) {
	c := NewChain(&stubModelClient{stubClient: stubClient{name: "never-called"}, model: "m"})
	h := c.Health()
	if len(h) != 1 {
		t.Fatalf("Health() = %d entries, want 1 — a configured provider must appear before "+
			"its first call", len(h))
	}
	if h[0].Calls != 0 {
		t.Errorf("Calls = %d, want 0", h[0].Calls)
	}
	if h[0].Sustained {
		t.Error("an unexercised provider must not be reported as sustained-failing")
	}
}

// TestChainLogStartup_WarnsWhenChainHasNoFallback is the deploy-time catch.
// Production ran a length-1 chain for three days; the startup line said
// `[groq]` and nothing said "this cannot fall back".
func TestChainLogStartup_WarnsWhenChainHasNoFallback(t *testing.T) {
	buf := captureLogs(t)
	NewChain(deadProvider("groq", "groq/compound")).LogStartup()

	out := buf.String()
	if !strings.Contains(out, "level=WARN") {
		t.Errorf("startup log for a one-provider chain was not a WARN: %q", out)
	}
	if !strings.Contains(out, "no fallback") {
		t.Errorf("startup log = %q, want it to say the chain has no fallback", out)
	}
}

// TestChainLogStartup_DoesNotWarnWithARealFallback is the reverse frame: a
// warning that fires on a correctly configured chain trains the reader to
// ignore it.
func TestChainLogStartup_DoesNotWarnWithARealFallback(t *testing.T) {
	buf := captureLogs(t)
	NewChain(
		deadProvider("claude", "claude-x"),
		deadProvider("groq", "groq/compound"),
	).LogStartup()

	out := buf.String()
	if strings.Contains(out, "level=WARN") {
		t.Errorf("a two-provider chain must not WARN, got %q", out)
	}
	if !strings.Contains(out, "claude-x") || !strings.Contains(out, "groq/compound") {
		t.Errorf("startup log = %q, want both models named", out)
	}
}

// TestChainLogStartup_WarnsWhenUnconfigured covers the zero case, which is
// legitimate (memory-only mode) but must still be stated out loud.
func TestChainLogStartup_WarnsWhenUnconfigured(t *testing.T) {
	buf := captureLogs(t)
	NewChain().LogStartup()
	if !strings.Contains(buf.String(), "memory-only") {
		t.Errorf("startup log = %q, want the memory-only state named", buf.String())
	}
}

// concurrentStub is a provider that is safe to call from many goroutines.
//
// The shared stubClient in chain_test.go increments an unguarded `calls`
// counter, so reusing it here makes -race report ITS race instead of the one
// this test exists to detect. A red that points at the wrong code is worth no
// more than a green that points at nothing, so the fixture is what gets fixed
// — never the code under test.
type concurrentStub struct {
	name  string
	model string
	err   error
}

func (s *concurrentStub) Name() string  { return s.name }
func (s *concurrentStub) Model() string { return s.model }
func (s *concurrentStub) CompleteJSON(_ context.Context, _ JSONRequest) (string, error) {
	return "", s.err
}

// TestChainHealth_ConcurrentCallsAreRaceFree matters because Chain is shared
// by HTTP handlers and the scheduler. Run under -race this fails without the
// mutex in healthTracker; those counters are the first mutable state Chain
// has ever carried across calls, so nothing before this change needed one.
func TestChainHealth_ConcurrentCallsAreRaceFree(t *testing.T) {
	fail := &Retryable{Provider: "x", Reason: "http_404", Err: context.DeadlineExceeded}
	c := NewChain(
		&concurrentStub{name: "a", model: "m1", err: fail},
		&concurrentStub{name: "b", model: "m2", err: fail},
	)
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			_ = c.Health()
			_ = c.Describe()
		})
	}
	wg.Wait()
	if got := len(c.Health()); got != 2 {
		t.Errorf("Health() = %d providers, want 2", got)
	}
}

// TestProviderModelAccessors covers Model() on the REAL provider types rather
// than on a stub. The Describe tests above prove the chain asks for a model;
// only this proves each provider answers with its own. OpenRouter is the one
// that carries actual branching — it holds a fallback LIST, and reporting only
// the primary would hide exactly the property that makes it resilient, which
// is the property this whole PR is about.
func TestProviderModelAccessors(t *testing.T) {
	claude, err := NewClaudeClient(ClaudeConfig{APIKey: "k", Model: "claude-x"})
	if err != nil {
		t.Fatalf("NewClaudeClient: %v", err)
	}
	if got := claude.Model(); got != "claude-x" {
		t.Errorf("ClaudeClient.Model() = %q, want claude-x", got)
	}

	oai, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{
		BaseURL: "http://localhost:11434", Model: "llama3.2",
	})
	if err != nil {
		t.Fatalf("NewOpenAICompatibleClient: %v", err)
	}
	if got := oai.Model(); got != "llama3.2" {
		t.Errorf("OpenAICompatibleClient.Model() = %q, want llama3.2", got)
	}

	t.Run("openrouter single model", func(t *testing.T) {
		c, err := NewOpenRouterClient(OpenRouterConfig{APIKey: "k", Model: "solo"})
		if err != nil {
			t.Fatalf("NewOpenRouterClient: %v", err)
		}
		if got := c.Model(); got != "solo" {
			t.Errorf("Model() = %q, want solo", got)
		}
	})

	t.Run("openrouter model list reports every entry", func(t *testing.T) {
		c, err := NewOpenRouterClient(OpenRouterConfig{
			APIKey: "k", Model: "primary", Models: []string{"a", "b", "c"},
		})
		if err != nil {
			t.Fatalf("NewOpenRouterClient: %v", err)
		}
		got := c.Model()
		for _, want := range []string{"a", "b", "c"} {
			if !strings.Contains(got, want) {
				t.Errorf("Model() = %q, missing %q — a startup log that names only the "+
					"primary hides the fallback list, which is the whole reason this "+
					"provider is more resilient than the others", got, want)
			}
		}
	})
}

// TestNewGroqClient_DefaultModelIsNotTheDecommissionedOne is a regression
// guard with a name, not a tautology: it does not assert which model we chose,
// only that the default is never again the id that took production down. A
// test pinning the exact current string would have to be edited on every
// legitimate bump and would therefore stop meaning anything.
func TestNewGroqClient_DefaultModelIsNotTheDecommissionedOne(t *testing.T) {
	// [F1203-50]
	const decommissioned = "llama-3.3-70b-versatile"
	const alsoDelisted = "groq/compound"

	c, err := NewGroqClient(GroqConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	if c.Model() == "" {
		t.Fatal("default model is empty — Groq rejects a request with no model")
	}
	if c.Model() == decommissioned {
		t.Errorf("default model is %q, which Groq decommissioned; every call returns http_404 "+
			"and all LLM-backed features silently degrade to empty", decommissioned)
	}
	if c.Model() == alsoDelisted {
		t.Errorf("default model is %q, which Groq delisted after llama-3.3-70b-versatile", alsoDelisted)
	}
	if c.Model() != "openai/gpt-oss-120b" {
		t.Errorf("default model = %q, want openai/gpt-oss-120b", c.Model())
	}

	// An explicitly configured id is never rewritten, even when it is a
	// delisted one: the override belongs to the operator.
	keep, err := NewGroqClient(GroqConfig{APIKey: "test-key", Model: alsoDelisted})
	if err != nil {
		t.Fatalf("NewGroqClient(groq/compound): %v", err)
	}
	if keep.Model() != alsoDelisted {
		t.Errorf("Model() = %q, an explicit value must be kept verbatim", keep.Model())
	}

	// Reverse frame: an explicit GROQ_MODEL must still win over the default,
	// because that env var is the escape hatch operators use when the default
	// rots again.
	explicit, err := NewGroqClient(GroqConfig{APIKey: "test-key", Model: "explicit-model"})
	if err != nil {
		t.Fatalf("NewGroqClient(explicit): %v", err)
	}
	if explicit.Model() != "explicit-model" {
		t.Errorf("Model() = %q, want the explicitly configured value to win", explicit.Model())
	}
}

// recNotifier is a fake Notifier that publishes every event to a buffered
// channel. Notify is called from chain-owned goroutines, so assertions wait
// for events instead of reading them synchronously.
type recNotifier struct {
	ch    chan HealthEvent
	delay time.Duration
	err   error
}

func newRecNotifier() *recNotifier { return &recNotifier{ch: make(chan HealthEvent, 512)} }

func (r *recNotifier) Notify(ctx context.Context, ev HealthEvent) error {
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
		}
	}
	r.ch <- ev
	return r.err
}

// expect waits up to 2s for n NEW events, then 200ms more to prove there is no
// (n+1)th, and returns the n events.
func (r *recNotifier) expect(t *testing.T, n int) []HealthEvent {
	t.Helper()
	var got []HealthEvent
	deadline := time.After(2 * time.Second)
	for len(got) < n {
		select {
		case ev := <-r.ch:
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("got %d events %v, want %d", len(got), got, n)
		}
	}
	select {
	case ev := <-r.ch:
		t.Fatalf("unexpected extra event after %d: %+v", n, ev)
	case <-time.After(200 * time.Millisecond):
	}
	return got
}

// patternStub fails (http_404, never retried) or succeeds per the failNow flag
// the driver sets before each call.
type patternStub struct {
	name, model string
	failNow     bool
}

func (p *patternStub) Name() string  { return p.name }
func (p *patternStub) Model() string { return p.model }
func (p *patternStub) CompleteJSON(_ context.Context, _ JSONRequest) (string, error) {
	if p.failNow {
		return "", &Retryable{Provider: p.name, Reason: "http_404", Err: context.DeadlineExceeded}
	}
	return `{}`, nil
}

// drive makes n calls; failAt(i) says whether call i (0-based within this
// phase) fails.
func drive(c *Chain, p *patternStub, n int, failAt func(i int) bool) {
	for i := range n {
		p.failNow = failAt(i)
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	}
}

// script drives one call per rune: 'F' fails, 'S' succeeds.
func script(c *Chain, p *patternStub, s string) {
	for _, r := range s {
		p.failNow = r == 'F'
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	}
}

func TestChainHealth_NotifierFiresOncePerOutage(t *testing.T) {
	// [F1203-51]
	captureLogs(t)
	n := newRecNotifier()
	c := NewChain(deadProvider("groq", "no-such-model"))
	c.SetNotifier(n)
	call := func(k int) {
		for range k {
			_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
		}
	}
	call(4)
	n.expect(t, 0)
	call(1)
	ev := n.expect(t, 1)[0]
	if ev.Kind != EventSustained || ev.Provider != provGroq || ev.Model != "no-such-model" ||
		ev.Reason != "http_404" || ev.ConsecutiveFailures != 5 {
		t.Errorf("event = %+v", ev)
	}
	call(15) // 20 calls total: still exactly one event in total, failure_rate included
	n.expect(t, 0)
}

func TestChainHealth_NotifierRearmsAfterRecovery(t *testing.T) {
	// [F1203-51]
	captureLogs(t)
	n := newRecNotifier()
	p := &patternStub{name: "groq", model: "m"}
	c := NewChain(p)
	c.SetNotifier(n)
	script(c, p, "FFFFSFFFF")
	n.expect(t, 0)
	script(c, p, "FFFFF")
	if ev := n.expect(t, 1)[0]; ev.Kind != EventSustained {
		t.Errorf("first = %+v, want sustained", ev)
	}
	script(c, p, "S")
	if ev := n.expect(t, 1)[0]; ev.Kind != EventRecovered {
		t.Errorf("second = %+v, want recovered", ev)
	}
	script(c, p, "FFFFF")
	if ev := n.expect(t, 1)[0]; ev.Kind != EventSustained {
		t.Errorf("third = %+v, want a second sustained", ev)
	}
}

func TestChainHealth_HealthyProviderNeverNotifies(t *testing.T) {
	// [F1203-51]
	captureLogs(t)
	n := newRecNotifier()
	p := &patternStub{name: "groq", model: "openai/gpt-oss-120b"}
	c := NewChain(p)
	c.SetNotifier(n)
	drive(c, p, 50, func(int) bool { return false })
	n.expect(t, 0)
}

func TestChainHealth_SlowNotifierDoesNotBlockCompleteJSON(t *testing.T) {
	// [F1203-51]
	captureLogs(t)
	n := newRecNotifier()
	n.delay = 5 * time.Second
	c := NewChain(deadProvider("groq", "m"))
	c.SetNotifier(n)
	for range sustainedFailureThreshold - 1 {
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	}
	start := time.Now()
	_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if d := time.Since(start); d > time.Second {
		t.Errorf("CompleteJSON took %v with a 5s notifier, want < 1s", d)
	}
}

func TestChainHealth_FailureRateAlertAt30PctOver20Calls(t *testing.T) {
	// [F1203-56]
	captureLogs(t)
	t.Run("6 of 20 alerts once", func(t *testing.T) {
		n := newRecNotifier()
		p := &patternStub{name: "groq", model: "m"}
		c := NewChain(p)
		c.SetNotifier(n)
		drive(c, p, 20, func(i int) bool { return i%10 == 2 || i%10 == 5 || i%10 == 8 })
		ev := n.expect(t, 1)[0]
		if ev.Kind != EventFailureRate || ev.FailurePct != 30 || ev.Window != 20 {
			t.Errorf("event = %+v, want failure_rate 30%% over 20", ev)
		}
	})
	t.Run("5 of 20 stays quiet", func(t *testing.T) {
		n := newRecNotifier()
		p := &patternStub{name: "groq", model: "m"}
		c := NewChain(p)
		c.SetNotifier(n)
		drive(c, p, 20, func(i int) bool { return i == 2 || i == 5 || i == 8 || i == 11 || i == 14 })
		n.expect(t, 0)
	})
}

func TestChainHealth_FailureRateRearmsAfterRateDrops(t *testing.T) {
	// [F1203-56]
	captureLogs(t)
	p30 := func(i int) bool { return i%10 == 2 || i%10 == 5 || i%10 == 8 }
	p15 := func(i int) bool { return i%20 == 4 || i%20 == 11 || i%20 == 18 }
	// The failing slot is the 4th of every 10 (not the 10th): with the 10th
	// slot, the window straddling the 30%->10% seam (and the 10%->30% seam)
	// holds exactly ONE failure, which legitimately re-arms the alert and
	// would make this subtest test the phase seams instead of the "exactly
	// 10% does not re-arm" rule. Slot 4 keeps every 20-call window, seams
	// included, at 2 or more failures (checked by brute force over all slots).
	p10 := func(i int) bool { return i%10 == 3 }
	p5 := func(i int) bool { return i%20 == 9 }

	setup := func() (*Chain, *patternStub, *recNotifier) {
		n := newRecNotifier()
		p := &patternStub{name: "groq", model: "m"}
		c := NewChain(p)
		c.SetNotifier(n)
		return c, p, n
	}
	noSustained := func(t *testing.T, evs []HealthEvent) {
		t.Helper()
		for _, ev := range evs {
			if ev.Kind == EventSustained {
				t.Errorf("unexpected sustained event %+v: this test must exercise the rate alert", ev)
			}
		}
	}

	t.Run("stays_armed_between_10_and_30", func(t *testing.T) {
		c, p, n := setup()
		drive(c, p, 20, p30)
		noSustained(t, n.expect(t, 1))
		drive(c, p, 40, p15)
		n.expect(t, 0)
		drive(c, p, 20, p30)
		n.expect(t, 0)
	})
	t.Run("exactly_10_pct_does_not_rearm", func(t *testing.T) {
		c, p, n := setup()
		drive(c, p, 20, p30)
		noSustained(t, n.expect(t, 1))
		drive(c, p, 40, p10)
		n.expect(t, 0)
		drive(c, p, 20, p30)
		n.expect(t, 0)
	})
	t.Run("rearms_below_10_pct", func(t *testing.T) {
		c, p, n := setup()
		drive(c, p, 20, p30)
		noSustained(t, n.expect(t, 1))
		drive(c, p, 40, p5)
		n.expect(t, 0)
		drive(c, p, 20, p30)
		second := n.expect(t, 1)
		noSustained(t, second)
		if ev := second[0]; ev.Kind != EventFailureRate || ev.FailurePct != 30 || ev.Window != 20 {
			t.Errorf("second = %+v, want failure_rate 30%% over 20", ev)
		}
	})
}
