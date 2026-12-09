package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/discordbot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

func TestResolveAllowedOrigins(t *testing.T) {
	// t.Setenv modifies global state; subtests must NOT call t.Parallel().
	tests := []struct {
		name       string
		origins    string
		appEnv     string
		port       string
		wantResult string
		wantErr    bool
	}{
		{
			name:    "wildcard always errors regardless of APP_ENV",
			origins: "*",
			appEnv:  "",
			port:    "8080",
			wantErr: true,
		},
		{
			name:    "wildcard errors even in production",
			origins: "*",
			appEnv:  "production",
			port:    "8080",
			wantErr: true,
		},
		{
			name:    "production with empty origins errors",
			origins: "",
			appEnv:  "production",
			port:    "8080",
			wantErr: true,
		},
		{
			name:       "local dev empty origins defaults to localhost",
			origins:    "",
			appEnv:     "",
			port:       "8080",
			wantResult: "http://localhost:8080,http://127.0.0.1:8080",
			wantErr:    false,
		},
		{
			name:       "non-production APP_ENV empty origins defaults to localhost",
			origins:    "",
			appEnv:     "development",
			port:       "3000",
			wantResult: "http://localhost:3000,http://127.0.0.1:3000",
			wantErr:    false,
		},
		{
			name:       "explicit value returned as-is in production",
			origins:    "https://app.example.com",
			appEnv:     "production",
			port:       "8080",
			wantResult: "https://app.example.com",
			wantErr:    false,
		},
		{
			name:       "explicit multi-origin value returned as-is",
			origins:    "https://app.example.com,https://staging.example.com",
			appEnv:     "",
			port:       "8080",
			wantResult: "https://app.example.com,https://staging.example.com",
			wantErr:    false,
		},
		{
			name:       "whitespace-only ALLOWED_ORIGINS treated as empty in local mode",
			origins:    "   ",
			appEnv:     "",
			port:       "9090",
			wantResult: "http://localhost:9090,http://127.0.0.1:9090",
			wantErr:    false,
		},
		{
			name:    "whitespace-only ALLOWED_ORIGINS treated as empty in production",
			origins: "   ",
			appEnv:  "production",
			port:    "8080",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOWED_ORIGINS", tc.origins)
			t.Setenv("APP_ENV", tc.appEnv)

			got, err := resolveAllowedOrigins(tc.port)

			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (result=%q)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantResult {
				t.Errorf("resolveAllowedOrigins(%q) = %q, want %q", tc.port, got, tc.wantResult)
			}
		})
	}
}

func TestValidateAPIKey(t *testing.T) {
	tests := []struct {
		name    string
		apiKey  string
		wantErr bool
	}{
		{name: "missing", apiKey: "", wantErr: true},
		{name: "too short", apiKey: "short", wantErr: true},
		{name: "minimum length", apiKey: "12345678901234567890123456789012", wantErr: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAPIKey(tc.apiKey)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateAPIKey() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestResolveIPExtractor_DefaultIgnoresSpoofedXFF(t *testing.T) {
	extractor, err := resolveIPExtractor("")
	if err != nil {
		t.Fatalf("resolveIPExtractor: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.10:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.99")

	if got := extractor(req); got != "198.51.100.10" {
		t.Fatalf("extracted IP = %q, want socket peer", got)
	}
}

func TestResolveIPExtractor_TrustedProxyCIDRUsesXFF(t *testing.T) {
	extractor, err := resolveIPExtractor("198.51.100.0/24")
	if err != nil {
		t.Fatalf("resolveIPExtractor: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.10:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.99, 198.51.100.10")

	if got := extractor(req); got != "203.0.113.99" {
		t.Fatalf("extracted IP = %q, want XFF client", got)
	}
}

func TestResolveIPExtractor_InvalidCIDR(t *testing.T) {
	if _, err := resolveIPExtractor("not-a-cidr"); err == nil {
		t.Fatal("resolveIPExtractor() err = nil, want error")
	}
}

// TestRateLimiter_FloodsOneIdentityGets429 verifies the /mcp rate limit:
// /mcp previously had no rate limit at all — every other route family in
// this file (mutationRL, activityRL,
// postToolUseRL, etc.) already had one. Exercises newMCPRateLimiter()
// directly against a minimal Echo instance (mirrors how resolveIPExtractor's
// tests above exercise their function in isolation, without wiring the full
// server) rather than the full server's DB/store dependencies, which are
// orthogonal to what this test proves.
//
// (1) flooding one identity (IP) with rapid requests eventually gets a 429.
// (2) a second, different identity is NOT throttled by the first's flood —
// echo's RateLimiterMemoryStore keys by IP by default (the same default
// every other rate limiter in this file already relies on), so isolation is
// a property of the shared store, not something newMCPRateLimiter adds.
func TestRateLimiter_FloodsOneIdentityGets429(t *testing.T) {
	e := echo.New()
	e.Any("/mcp", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}, newMCPRateLimiter())

	request := func(remoteIP string) int {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/mcp", nil)
		req.RemoteAddr = remoteIP + ":12345"
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}

	const floodIdentity = "203.0.113.5"
	got429 := false
	// mcpRateLimit is also the default Burst size (echo's
	// NewRateLimiterMemoryStore doc comment: "Burst will be set to the
	// rounded down value of the configured rate if not provided") — this
	// many rapid, no-sleep requests exhausts the token bucket within the
	// loop, no real time delay needed.
	const attempts = mcpRateLimit + 20
	for range attempts {
		if code := request(floodIdentity); code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("flooding one identity with %d rapid requests never received a 429", attempts)
	}

	const otherIdentity = "203.0.113.9"
	if code := request(otherIdentity); code == http.StatusTooManyRequests {
		t.Error("a different identity was throttled by the first identity's flood — " +
			"rate limiter isolation is broken")
	}
}

// --- [F185-05] startBotAndHealth / startDiscordBotIfConfigured -----------

// fakeDiscordStarter is a discordStarter test double. Never touches a real
// Discord connection: startErr/panicMsg/block select which of Start()'s
// three failure modes (and the success mode) to exercise, matching the four
// paths the production incident history forced onto this design (dispatch
// "原本那個 bug 還能不能發生" table).
type fakeDiscordStarter struct {
	startErr error
	errs     []error       // errs[i] is returned by the (i+1)-th Start() call; beyond the slice startErr is used
	panicMsg string        // non-empty: Start() panics with this instead of returning
	block    bool          // true: Start() blocks forever (select{}), like an un-deadlined ReadMessage
	done     chan struct{} // closed (once) immediately before the first Start() returns or panics; nil is fine if unused
	release  chan struct{} // non-nil: Start() waits for it to close before returning
	called   chan int      // buffered (cap 64): receives the call number as soon as Start() is entered; nil is fine if unused

	doneOnce   sync.Once
	calls      atomic.Int32
	stopCount  atomic.Int32
	stopCalled atomic.Bool
}

func (f *fakeDiscordStarter) Start() error {
	n := int(f.calls.Add(1))
	if f.done != nil {
		defer f.doneOnce.Do(func() { close(f.done) })
	}
	if f.called != nil {
		f.called <- n
	}
	if f.block {
		select {} // never returns — mirrors discordgo's un-deadlined ReadMessage
	}
	if f.release != nil {
		<-f.release
	}
	if f.panicMsg != "" {
		panic(f.panicMsg)
	}
	if n-1 < len(f.errs) {
		return f.errs[n-1]
	}
	return f.startErr
}

func (f *fakeDiscordStarter) Stop() {
	f.stopCount.Add(1)
	f.stopCalled.Store(true)
}

// fastRetry retries quickly so tests that exercise the retry loop finish in
// milliseconds.
var fastRetry = discordRetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond}

// waitDone blocks until fake.done closes or the timeout elapses, whichever
// comes first. This is the "共用規定" sync point from the dispatch — used for
// every test whose fake actually returns or panics, so no test asserts on
// startBotAndHealth's async Set() before it is guaranteed to have happened.
func waitDone(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fake Start() never signalled completion within 2s")
	}
}

// waitForStatus polls health until it reports want or timeout elapses.
// Only used by the two tests (1f/1g) whose fake never returns — there is no
// "done" event to synchronize on for a timeout-driven state transition, so a
// bounded poll is the only deterministic option left (this is not the
// forbidden single blind time.Sleep-then-assert: it retries against a
// deadline instead of guessing a fixed delay).
func waitForStatus(t *testing.T, health *handler.DiscordHealthHandler, want string, timeout time.Duration) handler.DiscordHealthState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := health.Load()
		if s.Status == want {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("health state never reached %q within %s; last=%+v", want, timeout, s)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// [F1208-101] A single-attempt policy degrades with the "exhausted" detail.
func TestStartBotAndHealth_StartFailureDegrades(t *testing.T) {
	done := make(chan struct{})
	fake := &fakeDiscordStarter{startErr: errors.New("open discord session: boom"), done: done}
	health := handler.NewDiscordHealthHandler()
	onceRetry := discordRetryPolicy{MaxAttempts: 1, BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond}

	stop := startBotAndHealth(fake, health, time.Minute, onceRetry)
	waitDone(t, done) // Start() has returned...
	// ...but health.Set() is a few more statements further down the same
	// goroutine, so waitDone alone does not guarantee it has landed yet —
	// waitForStatus closes that gap with a short bounded poll instead of
	// racing straight into health.Load().
	got := waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)
	if got.Detail != "start failed after 1 attempts: open discord session: boom" {
		t.Fatalf("detail = %q, want the exhausted-attempts text wrapping the error", got.Detail)
	}
	if stop == nil {
		t.Fatal("stop = nil, want non-nil")
	}
}

func TestStartBotAndHealth_StartSuccess(t *testing.T) {
	done := make(chan struct{})
	fake := &fakeDiscordStarter{done: done}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, time.Minute, fastRetry)
	waitDone(t, done)
	got := waitForStatus(t, health, handler.DiscordStatusOK, 2*time.Second)
	if got.Detail != "" {
		t.Fatalf("detail = %q, want empty on success", got.Detail)
	}
}

func TestStartBotAndHealth_StartPanicDegrades(t *testing.T) {
	done := make(chan struct{})
	fake := &fakeDiscordStarter{panicMsg: "boom", done: done}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, time.Minute, fastRetry)
	waitDone(t, done)
	// Reaching this line at all proves the panic did not escape the
	// goroutine and kill the test binary — that is the process-survival
	// assertion. waitForStatus's bounded poll also covers the gap between
	// "Start() returned/panicked" (done) and the recover branch's own
	// writeOnce.Do(health.Set(...)) landing a few statements later.
	waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for !fake.stopCalled.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !fake.stopCalled.Load() {
		t.Fatal("bot.Stop() was never called after the panic — a live half-open session would leak")
	}
}

func TestStartBotAndHealth_StartBlocksDoesNotBlockBoot(t *testing.T) {
	fake := &fakeDiscordStarter{block: true}
	health := handler.NewDiscordHealthHandler()

	start := time.Now()
	startBotAndHealth(fake, health, time.Minute, fastRetry)
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("startBotAndHealth took %s to return, want <50ms — it must never wait on Start()", elapsed)
	}

	got := health.Load()
	if got.Status != handler.DiscordStatusStarting {
		t.Fatalf("status = %q, want %q immediately after a still-blocked Start()", got.Status, handler.DiscordStatusStarting)
	}
}

func TestStartBotAndHealth_StopDoesNotBlockWhenStarting(t *testing.T) {
	fake := &fakeDiscordStarter{block: true}
	health := handler.NewDiscordHealthHandler()
	stop := startBotAndHealth(fake, health, time.Minute, fastRetry)

	start := time.Now()
	stop()
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("stop() took %s to return while Start() was still blocked, want <50ms (D5)", elapsed)
	}
}

func TestStartBotAndHealth_StartTimeoutDegrades(t *testing.T) {
	fake := &fakeDiscordStarter{block: true}
	health := handler.NewDiscordHealthHandler()
	const tinyTimeout = 20 * time.Millisecond

	startBotAndHealth(fake, health, tinyTimeout, fastRetry)

	got := waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)
	if got.Detail == "" {
		t.Fatal("detail = empty, want a recognizable timeout message")
	}
	t.Logf("timeout detail: %q", got.Detail)
}

func TestStartBotAndHealth_StopDoesNotBlockAfterTimeout(t *testing.T) {
	// [D5 x D6] The regression this test alone catches: if stop() ever reads
	// health's status instead of the startReturned channel, this test hangs
	// while TestStartBotAndHealth_StopDoesNotBlockWhenStarting (above) still
	// passes, because that test never lets the state leave "starting".
	fake := &fakeDiscordStarter{block: true}
	health := handler.NewDiscordHealthHandler()
	const tinyTimeout = 20 * time.Millisecond

	stop := startBotAndHealth(fake, health, tinyTimeout, fastRetry)
	waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)

	start := time.Now()
	stop()
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("stop() took %s to return after the D6 timeout fired while Start() was still blocked, want <50ms", elapsed)
	}
}

// waitForDetail polls health until its Detail satisfies match or timeout
// elapses (bounded poll, never a single blind sleep).
func waitForDetail(
	t *testing.T, health *handler.DiscordHealthHandler, match func(string) bool, desc string, timeout time.Duration,
) handler.DiscordHealthState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := health.Load()
		if match(s.Detail) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("health detail never %s within %s; last=%+v", desc, timeout, s)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func detailEquals(want string) func(string) bool {
	return func(got string) bool { return got == want }
}

func detailContains(sub string) func(string) bool {
	return func(got string) bool { return strings.Contains(got, sub) }
}

func waitForCall(t *testing.T, called chan int, want int) {
	t.Helper()
	select {
	case n := <-called:
		if n != want {
			t.Fatalf("Start() call number = %d, want %d", n, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Start() call %d never entered within 2s", want)
	}
}

var errDiscordBoom = errors.New("open discord session: boom")

// [F1208-100]
func TestF1208_100_RetryRecoversAfterTransientFailure(t *testing.T) {
	fake := &fakeDiscordStarter{errs: []error{errDiscordBoom, nil}}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, time.Minute, fastRetry)
	got := waitForStatus(t, health, handler.DiscordStatusOK, 2*time.Second)
	if got.Detail != "" {
		t.Fatalf("detail = %q, want empty after recovery", got.Detail)
	}
	if n := fake.calls.Load(); n != 2 {
		t.Fatalf("Start() calls = %d, want 2", n)
	}
}

// [F1208-101]
func TestF1208_101_RetryStopsAtMaxAttempts(t *testing.T) {
	fake := &fakeDiscordStarter{startErr: errDiscordBoom}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, time.Minute, fastRetry)
	want := "start failed after 3 attempts: open discord session: boom"
	waitForDetail(t, health, detailEquals(want), "equal the exhausted text", 2*time.Second)
	time.Sleep(50 * time.Millisecond) // 10x MaxDelay: any extra attempt would have fired
	if n := fake.calls.Load(); n != 3 {
		t.Fatalf("Start() calls = %d, want exactly MaxAttempts (3)", n)
	}
}

// [F1208-101]
func TestF1208_101_ZeroMaxAttemptsRunsOnce(t *testing.T) {
	fake := &fakeDiscordStarter{startErr: errDiscordBoom}
	health := handler.NewDiscordHealthHandler()
	zero := discordRetryPolicy{MaxAttempts: 0, BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond}

	startBotAndHealth(fake, health, time.Minute, zero)
	want := "start failed after 1 attempts: open discord session: boom"
	waitForDetail(t, health, detailEquals(want), "equal the exhausted text", 2*time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d, want 1 for MaxAttempts < 1", n)
	}
}

// [F1208-102]
func TestF1208_102_RetryDelaySchedule(t *testing.T) {
	tests := []struct {
		k    int
		want time.Duration
	}{
		{1, 30 * time.Second},
		{2, time.Minute},
		{5, 8 * time.Minute},
		{6, 10 * time.Minute},
		{9, 10 * time.Minute},
		{100, 10 * time.Minute},
		{1 << 20, 10 * time.Minute},
	}
	for _, tc := range tests {
		if got := discordRetryDelay(discordStartRetry, tc.k); got != tc.want {
			t.Errorf("discordRetryDelay(k=%d) = %s, want %s", tc.k, got, tc.want)
		}
	}
}

// [F1208-102]
func TestF1208_102_ProductionRetryPolicy(t *testing.T) {
	want := discordRetryPolicy{MaxAttempts: 10, BaseDelay: 30 * time.Second, MaxDelay: 10 * time.Minute}
	if discordStartRetry != want {
		t.Fatalf("discordStartRetry = %+v, want %+v", discordStartRetry, want)
	}
}

// [F1208-103]
func TestF1208_103_HealthShowsRetryingDuringBackoff(t *testing.T) {
	fake := &fakeDiscordStarter{startErr: errDiscordBoom}
	health := handler.NewDiscordHealthHandler()
	p := discordRetryPolicy{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Minute}

	stop := startBotAndHealth(fake, health, time.Minute, p)
	want := "start attempt 1/3 failed, retrying in 1m0s: open discord session: boom"
	got := waitForDetail(t, health, detailEquals(want), "equal the retrying text", 2*time.Second)
	if got.Status != handler.DiscordStatusDegraded {
		t.Fatalf("status = %q, want degraded while retrying", got.Status)
	}
	stop()
}

// [F1208-104]
func TestF1208_104_StopDuringBackoffCancelsRetry(t *testing.T) {
	fake := &fakeDiscordStarter{startErr: errDiscordBoom}
	health := handler.NewDiscordHealthHandler()
	p := discordRetryPolicy{MaxAttempts: 3, BaseDelay: 200 * time.Millisecond, MaxDelay: 200 * time.Millisecond}

	stop := startBotAndHealth(fake, health, time.Minute, p)
	waitForDetail(t, health, detailContains("retrying in"), "contain retrying in", 2*time.Second)

	start := time.Now()
	stop()
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("stop() took %s during backoff, want <50ms", elapsed)
	}
	time.Sleep(2 * time.Second) // well past the 200ms backoff: a surviving retry would have called Start()
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d after stop during backoff, want 1", n)
	}
	if n := fake.stopCount.Load(); n != 1 {
		t.Fatalf("Stop() count = %d, want 1", n)
	}
}

// [F1208-105]
func TestF1208_105_StopDuringInFlightAttemptClosesAfterSuccess(t *testing.T) {
	fake := &fakeDiscordStarter{errs: []error{nil}, release: make(chan struct{}), called: make(chan int, 64)}
	health := handler.NewDiscordHealthHandler()

	stop := startBotAndHealth(fake, health, time.Minute, fastRetry)
	waitForCall(t, fake.called, 1)

	start := time.Now()
	stop()
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("stop() took %s with Start() in flight, want <50ms", elapsed)
	}
	if n := fake.stopCount.Load(); n != 0 {
		t.Fatalf("Stop() count = %d while Start() in flight, want 0 (D5)", n)
	}

	close(fake.release)
	deadline := time.Now().Add(2 * time.Second)
	for fake.stopCount.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := fake.stopCount.Load(); n != 1 {
		t.Fatalf("Stop() count = %d after the in-flight attempt succeeded, want 1", n)
	}
	// onSuccess writes health before it calls Stop(), so by now an ok write
	// would already be visible: shutting down must not report ok.
	if got := health.Load().Status; got == handler.DiscordStatusOK {
		t.Fatalf("health status = %q after success during shutdown, want not %q", got, handler.DiscordStatusOK)
	}
	time.Sleep(50 * time.Millisecond)
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d, want 1 (no further attempt after stop)", n)
	}
}

// [F1208-106]
func TestF1208_106_NilStateStopsThenRetries(t *testing.T) {
	// Mirrors bot.go's Start() returning ErrSessionStateUnavailable when
	// session.Open() succeeds but State.User is still nil. Open() already
	// succeeded, so bot.Stop() must run before the retry backs off.
	fake := &fakeDiscordStarter{errs: []error{discordbot.ErrSessionStateUnavailable, nil}}
	health := handler.NewDiscordHealthHandler()
	p := discordRetryPolicy{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Minute}

	stop := startBotAndHealth(fake, health, time.Minute, p)
	got := waitForDetail(t, health, detailContains("retrying in"), "contain retrying in", 2*time.Second)
	if !strings.Contains(got.Detail, "session state unavailable") {
		t.Fatalf("health detail = %q, want it to name the sentinel %q", got.Detail, "session state unavailable")
	}
	if n := fake.stopCount.Load(); n != 1 {
		t.Fatalf("Stop() count = %d at backoff start, want 1 (session closed before retry)", n)
	}
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d at backoff start, want 1", n)
	}
	stop()
}

// [F1208-106]
func TestF1208_106_StopDuringInFlightSentinelClosesSession(t *testing.T) {
	fake := &fakeDiscordStarter{errs: []error{discordbot.ErrSessionStateUnavailable}, release: make(chan struct{}), called: make(chan int, 64)}
	health := handler.NewDiscordHealthHandler()

	stop := startBotAndHealth(fake, health, time.Minute, fastRetry)
	waitForCall(t, fake.called, 1)
	stop()
	close(fake.release)

	deadline := time.Now().Add(2 * time.Second)
	for fake.stopCount.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := fake.stopCount.Load(); n != 1 {
		t.Fatalf("Stop() count = %d, want 1 (loop closes the half-open session)", n)
	}
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d, want 1 (no retry after stop)", n)
	}
}

// [F1208-107]
func TestF1208_107_TimedOutAttemptLaterSuccessIsHonored(t *testing.T) {
	fake := &fakeDiscordStarter{errs: []error{nil}, release: make(chan struct{}), called: make(chan int, 64)}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, 20*time.Millisecond, fastRetry)
	waitForCall(t, fake.called, 1)
	got := waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)
	want := "start attempt 1/3 timed out after 20ms, still waiting for it to return"
	if got.Detail != want {
		t.Fatalf("detail = %q, want %q", got.Detail, want)
	}
	close(fake.release)
	waitForStatus(t, health, handler.DiscordStatusOK, 2*time.Second)
}

// [F1208-108]
func TestF1208_108_PanicIsNotRetried(t *testing.T) {
	fake := &fakeDiscordStarter{panicMsg: "boom"}
	health := handler.NewDiscordHealthHandler()

	startBotAndHealth(fake, health, time.Minute, fastRetry)
	got := waitForStatus(t, health, handler.DiscordStatusDegraded, 2*time.Second)
	if got.Detail != "start panicked: boom" {
		t.Fatalf("detail = %q, want %q", got.Detail, "start panicked: boom")
	}
	time.Sleep(50 * time.Millisecond)
	if n := fake.calls.Load(); n != 1 {
		t.Fatalf("Start() calls = %d, want 1 (panic is terminal)", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !fake.stopCalled.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !fake.stopCalled.Load() {
		t.Fatal("bot.Stop() was never called after the panic")
	}
}

func TestStartDiscordBotIfConfigured_NewFailureStaysFatal(t *testing.T) {
	t.Setenv("DISCORD_ENV", "")
	t.Setenv("DISCORD_BOT_TOKEN", "fake-token-value-not-a-real-secret")
	t.Setenv("DISCORD_ALLOWED_USER_IDS", "") // empty allowlist -> New()'s fail-closed guard errors, no network touched
	health := handler.NewDiscordHealthHandler()

	_, err := startDiscordBotIfConfigured("8420", "dummy-api-key-not-a-real-secret", nil, health)
	if err == nil {
		t.Fatal("err = nil, want non-nil — New()'s fail-closed misconfiguration guard must stay fatal (D1)")
	}
}

func TestStartDiscordBotIfConfigured_NoTokenUnconfigured(t *testing.T) {
	t.Setenv("DISCORD_ENV", "")
	t.Setenv("DISCORD_BOT_TOKEN", "")
	health := handler.NewDiscordHealthHandler()

	_, err := startDiscordBotIfConfigured("8420", "dummy-api-key-not-a-real-secret", nil, health)
	if err != nil {
		t.Fatalf("err = %v, want nil when no token is configured", err)
	}
	got := health.Load()
	if got.Status != handler.DiscordStatusUnconfigured {
		t.Fatalf("status = %q, want %q", got.Status, handler.DiscordStatusUnconfigured)
	}
}

// TestStartDiscordBotIfConfigured_StartFailureNoLongerFatal is acceptance
// criterion 0's positive control, in its post-change form. Before this
// task's changes, startDiscordBotIfConfigured returned a non-nil error when
// bot.Start() failed (the production incident this task fixes); after, it
// must not, regardless of why Start() eventually fails.
//
// This test does not (and must not) wait for Start() to actually finish: the
// only thing it asserts is startDiscordBotIfConfigured's own return value,
// which startBotAndHealth's async dispatch (D4) makes available immediately
// regardless of network reachability. discordbot.New() with a non-empty
// allowlist never errors on a garbage token (v0.29.0's discordgo.New()
// cannot fail — see bot.go's Start() doc / dispatch Threat Surface note), so
// this reaches the Start()-is-now-non-fatal branch without needing a real
// Discord connection to succeed or even be reachable.
func TestStartDiscordBotIfConfigured_StartFailureNoLongerFatal(t *testing.T) {
	t.Setenv("DISCORD_ENV", "")
	t.Setenv("DISCORD_BOT_TOKEN", "fake-token-value-not-a-real-secret")
	t.Setenv("DISCORD_ALLOWED_USER_IDS", "123456789012345678")
	t.Setenv("DISCORD_GUILD_ID", "")
	health := handler.NewDiscordHealthHandler()

	stop, err := startDiscordBotIfConfigured("8420", "dummy-api-key-not-a-real-secret", nil, health)
	if err != nil {
		t.Fatalf("err = %v, want nil — a bot.Start() failure must no longer be fatal (this task's entire point)", err)
	}
	if stop != nil {
		stop()
	}
}

// TestWireDiscordBot_NewFailurePropagates verifies wireDiscordBot (F0929-63,
// the run()-facing wrapper extracted from the inline guard at run()'s
// startDiscordBotIfConfigured call site) still propagates a discordbot.New()
// construction failure as a non-nil error — same D1 fail-closed guard as
// TestStartDiscordBotIfConfigured_NewFailureStaysFatal, but exercised through
// the extracted wrapper so the propagation itself (not just
// startDiscordBotIfConfigured's own return value) is independently tested.
func TestWireDiscordBot_NewFailurePropagates(t *testing.T) {
	t.Setenv("DISCORD_ENV", "")
	t.Setenv("DISCORD_BOT_TOKEN", "fake-token-value-not-a-real-secret")
	t.Setenv("DISCORD_ALLOWED_USER_IDS", "") // empty allowlist -> New()'s fail-closed guard errors, no network touched
	health := handler.NewDiscordHealthHandler()

	stop, err := wireDiscordBot("8420", "dummy-api-key-not-a-real-secret", nil, health)
	if err == nil {
		t.Fatal("err = nil, want non-nil — wireDiscordBot must propagate New()'s fail-closed misconfiguration guard (D1)")
	}
	if stop != nil {
		t.Error("stop = non-nil, want nil on the error path")
	}
}

// TestWireDiscordBot_NoTokenReturnsCallableStop verifies wireDiscordBot's
// nil-error path hands back a callable stop func (not nil) when Discord is
// simply unconfigured (no token) — the second half of the acceptance table's
// mutation proof: the same `if err == nil {` mutation that turns
// TestWireDiscordBot_NewFailurePropagates red also turns this test red, by
// wrongly taking the error-return branch here (err is nil for this input).
func TestWireDiscordBot_NoTokenReturnsCallableStop(t *testing.T) {
	t.Setenv("DISCORD_ENV", "")
	t.Setenv("DISCORD_BOT_TOKEN", "")
	health := handler.NewDiscordHealthHandler()

	stop, err := wireDiscordBot("8420", "dummy-api-key-not-a-real-secret", nil, health)
	if err != nil {
		t.Fatalf("err = %v, want nil when no token is configured", err)
	}
	if stop == nil {
		t.Fatal("stop = nil, want a callable stop func")
	}
	stop()
}

// recordingCostRecorder captures aicost.Record calls for the wireAI test.
type recordingCostRecorder struct {
	mu      sync.Mutex
	callers []string
	wsIDs   []*uuid.UUID
}

func (r *recordingCostRecorder) Record(_ context.Context, ws *uuid.UUID, p aicost.RecordParams) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.callers = append(r.callers, p.Caller)
	r.wsIDs = append(r.wsIDs, ws)
}

// okProvider is a minimal llm.JSONClient that always succeeds.
type okProvider struct{}

func (okProvider) Name() string { return "ok" }
func (okProvider) CompleteJSON(_ context.Context, _ llm.JSONRequest) (string, error) {
	return "{}", nil
}

// TestF1207_08_WireAIInjectsCostRecorderIntoChain proves wireAI hands the
// chain a non-Nop recorder together with the store's workspace id: a call
// through the chain wireAI returned reaches the (replaced) recorder with the
// request Task as caller and stores.WorkspaceID() as workspace. No PG is
// involved: the recorder and chain constructors are the seams. [F1207-08]
func TestF1207_08_WireAIInjectsCostRecorderIntoChain(t *testing.T) {
	// WORKSPACE_ID gives the SQLite bundle a non-nil workspace (t.Setenv: this
	// test must not run in parallel).
	t.Setenv("WORKSPACE_ID", uuid.NewString())
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: filepath.Join(t.TempDir(), "wireai.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	if stores.WorkspaceID() == nil {
		t.Fatal("test fixture: stores.WorkspaceID() is nil, cannot prove the workspace is passed through")
	}

	rec := &recordingCostRecorder{}
	origChain, origRec := buildChainFromEnv, newCostRecorder
	t.Cleanup(func() { buildChainFromEnv, newCostRecorder = origChain, origRec })
	buildChainFromEnv = func() *llm.Chain { return llm.NewChain(okProvider{}) }
	newCostRecorder = func(storage.ServerStores) aicost.Recorder { return rec }

	aiw := wireAI(stores)
	if _, err := aiw.chain.CompleteJSON(context.Background(), llm.JSONRequest{Task: "wire-probe"}); err != nil {
		t.Fatalf("chain.CompleteJSON: %v", err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.callers) != 1 || rec.callers[0] != "wire-probe" {
		t.Fatalf("recorded callers = %v, want exactly [wire-probe] (chain not wired to the recorder?)", rec.callers)
	}
	if rec.wsIDs[0] == nil || *rec.wsIDs[0] != *stores.WorkspaceID() {
		t.Errorf("recorded workspace = %v, want stores.WorkspaceID() %v", rec.wsIDs[0], stores.WorkspaceID())
	}
}
