package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/google/uuid"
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

// ---------------------------------------------------------------------------
// [F1207-08] cost ledger recording
// ---------------------------------------------------------------------------

// costEntry is one recorded ledger call.
type costEntry struct {
	workspaceID *uuid.UUID
	params      aicost.RecordParams
}

// fakeCostRecorder captures every Record call.
type fakeCostRecorder struct {
	mu      sync.Mutex
	entries []costEntry
}

func (f *fakeCostRecorder) Record(_ context.Context, ws *uuid.UUID, p aicost.RecordParams) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, costEntry{workspaceID: ws, params: p})
}

func (f *fakeCostRecorder) snapshot() []costEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]costEntry(nil), f.entries...)
}

// usageStub is a provider that reports usage (UsageReporter) and a model.
type usageStub struct {
	name  string
	model string
	out   string
	err   error
	usage Usage
	// errs, when non-empty, is consumed one per call before out/err apply.
	errs []error
}

func (u *usageStub) Name() string  { return u.name }
func (u *usageStub) Model() string { return u.model }
func (u *usageStub) CompleteJSON(ctx context.Context, req JSONRequest) (string, error) {
	out, _, err := u.CompleteJSONUsage(ctx, req)
	return out, err
}

func (u *usageStub) CompleteJSONUsage(_ context.Context, _ JSONRequest) (string, Usage, error) {
	if len(u.errs) > 0 {
		e := u.errs[0]
		u.errs = u.errs[1:]
		return "", Usage{}, e
	}
	if u.err != nil {
		return "", Usage{}, u.err
	}
	return u.out, u.usage, nil
}

// TestF1207_08_ChainRecordsUsageOnSuccess: a provider reporting prompt 11 /
// completion 7 produces exactly one ledger entry carrying those numbers, the
// provider's model and the request Task as caller. [F1207-08]
func TestF1207_08_ChainRecordsUsageOnSuccess(t *testing.T) {
	rec := &fakeCostRecorder{}
	p := &usageStub{name: "groq", model: "m-1", out: "{}", usage: Usage{InputTokens: 11, OutputTokens: 7}}
	c := NewChain(p)
	c.SetCostRecorder(rec, nil)

	if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "classify"}); err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	got := rec.snapshot()
	if len(got) != 1 {
		t.Fatalf("recorded %d entries, want 1", len(got))
	}
	e := got[0].params
	if e.InputTokens != 11 || e.OutputTokens != 7 || e.Model != "m-1" || e.Caller != "classify" {
		t.Errorf("entry = %+v, want input 11 output 7 model m-1 caller classify", e)
	}
}

// TestF1207_08_ChainRecordsEveryAttempt: first provider fails, second
// succeeds -> two entries (failure with zero tokens, success with usage); an
// http_400 retry on the same provider is a call too. [F1207-08]
func TestF1207_08_ChainRecordsEveryAttempt(t *testing.T) {
	tests := []struct {
		name      string
		providers func() []JSONClient
		wantCalls []costEntryWant
	}{
		{
			name: "first fails second succeeds",
			providers: func() []JSONClient {
				return []JSONClient{
					&usageStub{name: "a", model: "ma", err: &Retryable{Provider: "a", Reason: "http_429"}},
					&usageStub{name: "b", model: "mb", out: "{}", usage: Usage{InputTokens: 11, OutputTokens: 7}},
				}
			},
			wantCalls: []costEntryWant{{"ma", 0, 0}, {"mb", 11, 7}},
		},
		{
			name: "http_400 retried on same provider",
			providers: func() []JSONClient {
				return []JSONClient{
					&usageStub{
						name: "a", model: "ma", out: "{}", usage: Usage{InputTokens: 5, OutputTokens: 3},
						errs: []error{&Retryable{Provider: "a", Reason: "http_400"}},
					},
				}
			},
			wantCalls: []costEntryWant{{"ma", 0, 0}, {"ma", 5, 3}},
		},
		{
			name: "all fail still records each",
			providers: func() []JSONClient {
				return []JSONClient{
					&usageStub{name: "a", model: "ma", err: &Retryable{Provider: "a", Reason: "http_5xx"}},
					&usageStub{name: "b", model: "mb", err: &Retryable{Provider: "b", Reason: "timeout"}},
				}
			},
			wantCalls: []costEntryWant{{"ma", 0, 0}, {"mb", 0, 0}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fakeCostRecorder{}
			c := NewChain(tc.providers()...)
			c.SetCostRecorder(rec, nil)
			_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
			got := rec.snapshot()
			if len(got) != len(tc.wantCalls) {
				t.Fatalf("recorded %d entries, want %d: %+v", len(got), len(tc.wantCalls), got)
			}
			for i, w := range tc.wantCalls {
				p := got[i].params
				if p.Model != w.model || p.InputTokens != w.in || p.OutputTokens != w.out {
					t.Errorf("entry %d = {%s %d %d}, want {%s %d %d}", i, p.Model, p.InputTokens, p.OutputTokens, w.model, w.in, w.out)
				}
			}
		})
	}
}

type costEntryWant struct {
	model   string
	in, out int64
}

// TestF1207_08_ChainRecordsWorkspaceAndCaller: the workspace passed to
// SetCostRecorder reaches Record unchanged, the caller is the request Task,
// and an empty Task falls back to "llm.chain". A provider without
// UsageReporter is recorded with zero tokens and its name as model.
// [F1207-08]
func TestF1207_08_ChainRecordsWorkspaceAndCaller(t *testing.T) {
	ws := uuid.New()
	tests := []struct {
		name       string
		provider   JSONClient
		task       string
		wantCaller string
		wantModel  string
	}{
		{"task becomes caller", &usageStub{name: "g", model: "gm", out: "{}"}, "decision_draft", "decision_draft", "gm"},
		{"empty task falls back", &usageStub{name: "g", model: "gm", out: "{}"}, "", "llm.chain", "gm"},
		{"no usage reporter, no model", &stubClient{name: "plain", out: "{}"}, "x", "x", "plain"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fakeCostRecorder{}
			c := NewChain(tc.provider)
			c.SetCostRecorder(rec, &ws)
			if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: tc.task}); err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			got := rec.snapshot()
			if len(got) != 1 {
				t.Fatalf("recorded %d entries, want 1", len(got))
			}
			if got[0].workspaceID == nil || *got[0].workspaceID != ws {
				t.Errorf("workspaceID = %v, want %v", got[0].workspaceID, ws)
			}
			if got[0].params.Caller != tc.wantCaller || got[0].params.Model != tc.wantModel {
				t.Errorf("caller/model = %q/%q, want %q/%q", got[0].params.Caller, got[0].params.Model, tc.wantCaller, tc.wantModel)
			}
		})
	}
}

// TestF1207_08_ChainNilAndNopRecorderRecordNothing: nil and NopRecorder are
// "do not record" and must not panic. [F1207-08]
func TestF1207_08_ChainNilAndNopRecorderRecordNothing(t *testing.T) {
	for name, rec := range map[string]aicost.Recorder{"nil": nil, "nop": aicost.NopRecorder{}} {
		t.Run(name, func(t *testing.T) {
			c := NewChain(&usageStub{name: "g", model: "gm", out: "{}"})
			c.SetCostRecorder(rec, nil)
			if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"}); err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			if c.cost.Load() != nil {
				t.Errorf("%s recorder left a sink installed", name)
			}
		})
	}
}
