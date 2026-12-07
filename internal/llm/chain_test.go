package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// stubClient is a deterministic JSONClient used by chain tests.
type stubClient struct {
	name  string
	out   string
	err   error
	calls int
}

func (s *stubClient) Name() string { return s.name }

func (s *stubClient) CompleteJSON(_ context.Context, _ JSONRequest) (string, error) {
	s.calls++
	return s.out, s.err
}

// TestChain_EmptyReturnsErrNoProviders verifies that a chain with zero
// providers returns ErrNoProviders so callers can degrade to memory-only.
func TestChain_EmptyReturnsErrNoProviders(t *testing.T) {
	c := NewChain()
	if c.Len() != 0 {
		t.Errorf("Len = %d, want 0", c.Len())
	}
	out, err := c.CompleteJSON(context.Background(), JSONRequest{})
	if !errors.Is(err, ErrNoProviders) {
		t.Errorf("err = %v, want ErrNoProviders", err)
	}
	if out != "" {
		t.Errorf("out = %q, want empty", out)
	}
}

// TestChain_FirstSuccessShortCircuits verifies that the first successful
// provider stops the chain — secondary providers are not called.
func TestChain_FirstSuccessShortCircuits(t *testing.T) {
	a := &stubClient{name: "a", out: "ok"}
	b := &stubClient{name: "b", out: "should-not-be-called"}
	c := NewChain(a, b)
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "test"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if out != "ok" {
		t.Errorf("out = %q, want %q", out, "ok")
	}
	if a.calls != 1 {
		t.Errorf("a.calls = %d, want 1", a.calls)
	}
	if b.calls != 0 {
		t.Errorf("b.calls = %d, want 0 (chain should short-circuit)", b.calls)
	}
}

// TestChain_RetryableFailoverWalksList verifies that Retryable errors fall
// through and the next provider is tried.
func TestChain_RetryableFailoverWalksList(t *testing.T) {
	a := &stubClient{name: "a", err: &Retryable{Provider: "a", Reason: "http_429"}}
	b := &stubClient{name: "b", err: &Retryable{Provider: "b", Reason: "http_5xx"}}
	d := &stubClient{name: "d", out: "third-time-lucky"}
	c := NewChain(a, b, d)
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "test"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if out != "third-time-lucky" {
		t.Errorf("out = %q", out)
	}
	if a.calls != 1 || b.calls != 1 || d.calls != 1 {
		t.Errorf("calls a=%d b=%d d=%d, all want 1", a.calls, b.calls, d.calls)
	}
}

// TestChain_AllFailedReturnsAggregate verifies the aggregate error names
// every attempted provider so operators can debug the chain.
func TestChain_AllFailedReturnsAggregate(t *testing.T) {
	a := &stubClient{name: "a", err: &Retryable{Provider: "a", Reason: "timeout"}}
	b := &stubClient{name: "b", err: &Retryable{Provider: "b", Reason: "invalid_json"}}
	c := NewChain(a, b)
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "test"})
	var agg *ErrAllProvidersFailed
	if !errors.As(err, &agg) {
		t.Fatalf("err type = %T, want *ErrAllProvidersFailed", err)
	}
	if len(agg.Attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(agg.Attempts))
	}
	if agg.Attempts[0].Provider != "a" || agg.Attempts[0].Reason != "timeout" {
		t.Errorf("attempt[0] = %+v", agg.Attempts[0])
	}
	if agg.Attempts[1].Provider != "b" || agg.Attempts[1].Reason != "invalid_json" {
		t.Errorf("attempt[1] = %+v", agg.Attempts[1])
	}
	// Error message includes both provider names.
	if !strings.Contains(err.Error(), "a=timeout") || !strings.Contains(err.Error(), "b=invalid_json") {
		t.Errorf("err.Error = %q", err.Error())
	}
}

// TestChain_NilProvidersDropped verifies that NewChain silently drops nil
// entries — the constructor's "missing key, skip" contract.
func TestChain_NilProvidersDropped(t *testing.T) {
	a := &stubClient{name: "a", out: "ok"}
	c := NewChain(nil, a, nil)
	if c.Len() != 1 {
		t.Errorf("Len = %d, want 1", c.Len())
	}
	if got := c.Names(); len(got) != 1 || got[0] != "a" {
		t.Errorf("Names = %v, want [a]", got)
	}
}

// TestChain_ContextCancelStopsRetries verifies that a cancelled context
// stops the chain mid-walk — we do not keep punching cancelled contexts at
// downstream providers.
func TestChain_ContextCancelStopsRetries(t *testing.T) {
	a := &stubClient{name: "a", err: &Retryable{Provider: "a", Reason: "timeout"}}
	b := &stubClient{name: "b", out: "should-not-reach"}
	c := NewChain(a, b)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before call
	_, err := c.CompleteJSON(ctx, JSONRequest{Task: "test"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	// First provider is called once; chain aborts after seeing ctx.Err().
	if a.calls != 1 {
		t.Errorf("a.calls = %d, want 1", a.calls)
	}
	if b.calls != 0 {
		t.Errorf("b.calls = %d, want 0 (cancelled before fallback)", b.calls)
	}
}

// TestRetryableUnwrap verifies the embedded error is reachable via
// errors.Unwrap / errors.As — required for the chain's classification logic.
func TestRetryableUnwrap(t *testing.T) {
	inner := errors.New("inner")
	r := &Retryable{Provider: "x", Reason: "timeout", Err: inner}
	if !errors.Is(r, inner) {
		t.Errorf("errors.Is failed: %v", r)
	}
	if r.Error() != "x: timeout: inner" {
		t.Errorf("Error() = %q", r.Error())
	}
	r2 := &Retryable{Provider: "y", Reason: "empty"}
	if r2.Error() != "y: empty" {
		t.Errorf("Error() (no inner) = %q", r2.Error())
	}
}

// seqStub answers CompleteJSON from a fixed sequence (the last entry repeats)
// and records how many times it was called. onCall, when set, runs at the
// start of each call (1-based) before the answer is returned.
type seqStub struct {
	name    string
	model   string
	answers []seqAnswer
	calls   int
	onCall  func(n int)
}

type seqAnswer struct {
	out string
	err error
}

func (s *seqStub) Name() string  { return s.name }
func (s *seqStub) Model() string { return s.model }
func (s *seqStub) CompleteJSON(_ context.Context, _ JSONRequest) (string, error) {
	s.calls++
	if s.onCall != nil {
		s.onCall(s.calls)
	}
	i := s.calls - 1
	if i >= len(s.answers) {
		i = len(s.answers) - 1
	}
	return s.answers[i].out, s.answers[i].err
}

func http400() seqAnswer {
	return seqAnswer{err: &Retryable{Provider: "groq", Reason: "http_400", Err: errors.New("status 400: json_validate_failed")}}
}

// TestChain_FailureWarnLogsRedactedDetail pins that a provider failure Warn
// carries the Retryable.Err text, and omits the attribute when Err is nil.
func TestChain_FailureWarnLogsRedactedDetail(t *testing.T) {
	// [F1203-55]
	t.Run("detail present", func(t *testing.T) {
		buf := captureLogs(t)
		c := NewChain(&seqStub{name: "groq", answers: []seqAnswer{{err: &Retryable{
			Provider: "groq", Reason: "http_404", Err: errors.New("status 404: json_validate_failed"),
		}}}})
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
		got := buf.String()
		if !strings.Contains(got, "detail=") || !strings.Contains(got, "json_validate_failed") {
			t.Errorf("WARN lacks detail; log:\n%s", got)
		}
	})
	t.Run("nil Err adds no detail attribute", func(t *testing.T) {
		buf := captureLogs(t)
		c := NewChain(&seqStub{name: "groq", answers: []seqAnswer{{err: &Retryable{Provider: "groq", Reason: "http_404"}}}})
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "falling through") && strings.Contains(line, "detail=") {
				t.Errorf("WARN has detail= with nil Err: %s", line)
			}
		}
	})
}

// TestChain_HTTP400RetriesOnceOnSameProvider: first http_400, second success.
func TestChain_HTTP400RetriesOnceOnSameProvider(t *testing.T) {
	// [F1203-57]
	s := &seqStub{name: "groq", model: "m", answers: []seqAnswer{http400(), {out: `{"ok":true}`}}}
	c := NewChain(s)
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t", JSONMode: true})
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("out=%q err=%v, want success from the retry", out, err)
	}
	if s.calls != 2 {
		t.Errorf("calls = %d, want 2", s.calls)
	}
	h := c.Health()[0]
	if h.Failures != 1 || h.ConsecutiveFailures != 0 {
		t.Errorf("Failures=%d Consecutive=%d, want 1 and 0", h.Failures, h.ConsecutiveFailures)
	}
}

// TestChain_NonHTTP400FailureIsNotRetried: other reasons are never retried.
func TestChain_NonHTTP400FailureIsNotRetried(t *testing.T) {
	// [F1203-57]
	for _, reason := range []string{"http_404", "http_429", "http_5xx"} {
		t.Run(reason, func(t *testing.T) {
			s := &seqStub{name: "groq", answers: []seqAnswer{{err: &Retryable{Provider: "groq", Reason: reason, Err: errors.New("x")}}}}
			_, _ = NewChain(s).CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			if s.calls != 1 {
				t.Errorf("calls = %d, want 1 for %s", s.calls, reason)
			}
		})
	}
}

// TestChain_HTTP400NoRetryAfterContextCancelled: a cancelled ctx stops the retry.
func TestChain_HTTP400NoRetryAfterContextCancelled(t *testing.T) {
	// [F1203-57]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &seqStub{name: "groq", answers: []seqAnswer{http400()}, onCall: func(int) { cancel() }}
	_, err := NewChain(s).CompleteJSON(ctx, JSONRequest{Task: "t"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if s.calls != 1 {
		t.Errorf("calls = %d, want 1 (no retry after cancel)", s.calls)
	}
}

// TestChain_HTTP400BodyRedactedAndTruncatedInWarn drives a real GroqClient
// against an httptest server returning a hostile 400 body.
func TestChain_HTTP400BodyRedactedAndTruncatedInWarn(t *testing.T) {
	// [F1203-55]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("Bearer sk-SECRET-TOKEN " + strings.Repeat("x", 300) + "TAIL-MARKER"))
	}))
	defer srv.Close()
	g, err := NewGroqClient(GroqConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	g.setEndpoint(srv.URL + "/chat/completions")
	buf := captureLogs(t)
	_, _ = NewChain(g).CompleteJSON(context.Background(), JSONRequest{Task: "t", JSONMode: true})
	got := buf.String()
	if !strings.Contains(got, "detail=") {
		t.Fatalf("WARN lacks detail=; log:\n%s", got)
	}
	if strings.Contains(got, "sk-SECRET-TOKEN") {
		t.Errorf("log leaks the bearer token:\n%s", got)
	}
	if strings.Contains(got, "TAIL-MARKER") {
		t.Errorf("log carries the untruncated tail of the 400 body:\n%s", got)
	}
}

// TestChain_HTTP400RetryCountsEveryFailedAttempt: a retry must not hide the
// failure rate, so every failed attempt is counted in health and in the
// sustained-failure alert.
func TestChain_HTTP400RetryCountsEveryFailedAttempt(t *testing.T) {
	// [F1203-57]
	captureLogs(t)
	s := &seqStub{name: "groq", model: "m", answers: []seqAnswer{http400()}}
	n := newRecNotifier()
	c := NewChain(s)
	c.SetNotifier(n)

	_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if s.calls != 2 {
		t.Fatalf("calls after one CompleteJSON = %d, want 2", s.calls)
	}
	h := c.Health()[0]
	if h.Failures != 2 || h.ConsecutiveFailures != 2 {
		t.Errorf("Failures=%d Consecutive=%d, want 2 and 2", h.Failures, h.ConsecutiveFailures)
	}
	n.expect(t, 0)

	_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if s.calls != 6 {
		t.Errorf("calls after three CompleteJSON = %d, want 6", s.calls)
	}
	ev := n.expect(t, 1)[0]
	if ev.Kind != EventSustained || ev.ConsecutiveFailures != 5 {
		t.Errorf("event = %+v, want sustained at the 5th attempt", ev)
	}
}
