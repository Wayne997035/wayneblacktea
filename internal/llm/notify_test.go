package llm

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuf is a bytes.Buffer safe for a test goroutine to read while a
// chain-owned notification goroutine is still logging into it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// captureLogsSafe is captureLogs with a concurrency-safe buffer, for tests
// whose assertions race with notification goroutines. Same no-t.Parallel rule.
func captureLogsSafe(t *testing.T) *syncBuf {
	t.Helper()
	buf := &syncBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// fakeSender records every message handed to Send.
type fakeSender struct {
	mu   sync.Mutex
	msgs []string
	err  error
}

func (f *fakeSender) Send(_ context.Context, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, message)
	return f.err
}

func (f *fakeSender) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.msgs...)
}

// waitMsgs waits until exactly n messages are recorded: up to 2s to reach n,
// then 200ms to prove there is no (n+1)th.
func (f *fakeSender) waitMsgs(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(f.snapshot()) < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	got := f.snapshot()
	if len(got) != n {
		t.Fatalf("got %d messages %q, want %d", len(got), got, n)
	}
	return got
}

func TestLLMAlert_DiscordSenderOneMessagePerOutage(t *testing.T) {
	// [F1203-52]
	captureLogs(t)
	fs := &fakeSender{}
	p := &patternStub{name: "groq", model: "no-such-model"}
	c := NewChain(p)
	c.SetNotifier(NewSenderNotifier(fs))

	script(c, p, "FFFF")
	fs.waitMsgs(t, 0)
	script(c, p, "F")
	msgs := fs.waitMsgs(t, 1)
	for _, want := range []string{"groq", "no-such-model", "http_404"} {
		if !strings.Contains(msgs[0], want) {
			t.Errorf("message %q lacks %q", msgs[0], want)
		}
	}
	script(c, p, strings.Repeat("F", 15)) // 20 calls total
	fs.waitMsgs(t, 1)
	script(c, p, "S") // recovery pushes nothing
	fs.waitMsgs(t, 1)
	script(c, p, "FFFFF")
	fs.waitMsgs(t, 2)
}

func TestLLMAlert_SenderErrorDoesNotAffectCompleteJSON(t *testing.T) {
	// [F1203-52]
	buf := captureLogsSafe(t)
	run := func(c *Chain) error {
		var err error
		for range sustainedFailureThreshold {
			_, err = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
		}
		return err
	}
	baseline := run(NewChain(deadProvider("groq", "m")))

	fs := &fakeSender{err: errors.New("webhook down")}
	c := NewChain(deadProvider("groq", "m"))
	c.SetNotifier(NewSenderNotifier(fs))
	got := run(c)

	var wantT, gotT *ErrAllProvidersFailed
	if !errors.As(baseline, &wantT) || !errors.As(got, &gotT) {
		t.Fatalf("errors are not ErrAllProvidersFailed: baseline=%v got=%v", baseline, got)
	}
	if got.Error() != baseline.Error() {
		t.Errorf("error with failing sender = %q, want %q", got, baseline)
	}
	fs.waitMsgs(t, 1)
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "health notification failed") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(buf.String(), "health notification failed") {
		t.Errorf("no WARN for the failed notification; log:\n%s", buf.String())
	}
}

func TestLLMAlert_MessageOmitsErrorDetail(t *testing.T) {
	// [F1203-52]
	captureLogs(t)
	fs := &fakeSender{}
	s := &seqStub{name: "groq", model: "m", answers: []seqAnswer{{err: &Retryable{
		Provider: "groq", Reason: "http_404", Err: errors.New("status 404: SECRET-BODY-MARKER"),
	}}}}
	c := NewChain(s)
	c.SetNotifier(NewSenderNotifier(fs))
	for range sustainedFailureThreshold {
		_, _ = c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	}
	msgs := fs.waitMsgs(t, 1)
	if strings.Contains(msgs[0], "SECRET-BODY-MARKER") {
		t.Errorf("message leaks the provider error body: %q", msgs[0])
	}
}

// Failure-rate and model-not-listed events carry their own fields into the
// message; recovery is never sent.
func TestLLMAlert_MessagePerEventKind(t *testing.T) {
	// [F1203-52]
	tests := []struct {
		name     string
		ev       HealthEvent
		wantSend bool
		want     []string
	}{
		{
			"failure rate",
			HealthEvent{Kind: EventFailureRate, Provider: provGroq, Model: "m", Reason: "http_400", FailurePct: 30, Window: 20},
			true,
			[]string{"30%", "20", "http_400"},
		},
		{
			"model not listed",
			HealthEvent{Kind: EventModelNotListed, Provider: provGroq, Model: "gone", Reason: "model_not_listed"},
			true,
			[]string{"gone", provGroq},
		},
		{"recovered is silent", HealthEvent{Kind: EventRecovered, Provider: "groq", Model: "m"}, false, nil},
		{"unknown kind is silent", HealthEvent{Kind: "bogus"}, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := &fakeSender{}
			if err := NewSenderNotifier(fs).Notify(context.Background(), tt.ev); err != nil {
				t.Fatalf("Notify: %v", err)
			}
			got := fs.snapshot()
			if !tt.wantSend {
				if len(got) != 0 {
					t.Errorf("sent %q, want nothing", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("sent %d messages, want 1", len(got))
			}
			for _, w := range tt.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("message %q lacks %q", got[0], w)
				}
			}
		})
	}
	if NewSenderNotifier(nil) != nil {
		t.Error("NewSenderNotifier(nil) must return a nil Notifier")
	}
}
