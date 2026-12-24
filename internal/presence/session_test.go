package presence

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// recorder is a fake starter that records the history of every call.
type recorder struct {
	mu    sync.Mutex
	hists [][]runtime.ChatMessage
	texts []string
	fn    func(n int, hist []runtime.ChatMessage) (runtime.Run, error)
}

func (r *recorder) Run(_ context.Context, _ uuid.UUID, text string, hist []runtime.ChatMessage) (runtime.Run, error) {
	r.mu.Lock()
	r.hists = append(r.hists, append([]runtime.ChatMessage(nil), hist...))
	r.texts = append(r.texts, text)
	n := len(r.hists)
	r.mu.Unlock()
	return r.fn(n, hist)
}

func (r *recorder) history(call int) []runtime.ChatMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hists[call-1]
}

func echoAnswers(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
	return completedRun(fmt.Sprintf("a%d", n), 1), nil
}

func TestPresenceSession_DisconnectCancelsRun(t *testing.T) { // [F1209-29]
	cancelled := make(chan struct{})
	started := make(chan struct{})
	env := newEnv(t, Config{Starter: starterFunc(func(
		ctx context.Context, _ uuid.UUID, _ string, _ []runtime.ChatMessage,
	) (runtime.Run, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return runtime.Run{Status: runtime.StatusCancelled}, ctx.Err()
	})})

	baseline := goruntime.NumGoroutine()
	conn, id := env.mustConnect()
	sendText(t, conn, "long task")
	<-started
	if err := conn.Close(); err != nil {
		t.Fatalf("client close: %v", err)
	}

	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("starter ctx not cancelled within 1s of disconnect")
	}

	h := apiKeyHeader()
	h.Set("Origin", testOrigin)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, status := env.dial(id, h)
		if status == http.StatusNotFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session still in registry after disconnect (status %d)", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	deadline = time.Now().Add(3 * time.Second)
	for goruntime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d, baseline %d: leak after disconnect", goruntime.NumGoroutine(), baseline)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// One ordered scenario (history, no busy, READY before REASONING) guards
// M15/M24/M25; splitting it would split the race window it measures.
//
//nolint:gocyclo // see above
func TestPresenceSession_HistoryCarriedToNextRun(t *testing.T) { // [F1209-29]
	rec := &recorder{fn: echoAnswers}
	env := newEnv(t, Config{Starter: rec})
	conn, _ := env.mustConnect()

	sendText(t, conn, "t1")
	var res rframe
	for {
		f := readFrame(t, conn)
		if f.Type == frameResult {
			res = f
			break
		}
	}
	if res.str("text") != "a1" {
		t.Fatalf("first result = %s", res.raw)
	}
	// Send the second text right after the result, without waiting for READY.
	sendText(t, conn, "t2")

	var after []rframe
	for len(after) < 5 {
		f := readFrame(t, conn)
		after = append(after, f)
		if f.Type == frameResult {
			break
		}
	}
	var states []rframe
	for _, f := range after {
		if f.Type == frameResult && f.str("status") == statusRejected {
			t.Fatalf("second text was rejected: %s", f.raw)
		}
		if f.Type == frameState {
			states = append(states, f)
		}
	}
	if len(states) != 2 || states[0].state() != StateReady || states[1].state() != StateReasoning {
		t.Fatalf("states after first result = %+v, want READY then REASONING", states)
	}
	if states[0].Seq >= states[1].Seq {
		t.Fatalf("READY seq %d not before REASONING seq %d", states[0].Seq, states[1].Seq)
	}

	want := []runtime.ChatMessage{{Role: "user", Content: "t1"}, {Role: "assistant", Content: "a1"}}
	got := rec.history(2)
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("second run history = %+v, want %+v", got, want)
	}
	if h := rec.history(1); len(h) != 0 {
		t.Fatalf("first run history = %+v, want empty", h)
	}
}

func TestPresenceSession_HistoryCappedAtMaxMessages(t *testing.T) { // [F1209-29]
	rec := &recorder{fn: echoAnswers}
	env := newEnv(t, Config{Starter: rec})
	conn, _ := env.mustConnect()

	const runs = 8 // 16 messages produced, cap is runtime.MaxHistoryMessages
	for i := 1; i <= runs; i++ {
		sendText(t, conn, fmt.Sprintf("t%d", i))
		readRun(t, conn)
	}
	for call := 1; call <= runs; call++ {
		if n := len(rec.history(call)); n > runtime.MaxHistoryMessages {
			t.Fatalf("call %d got %d history messages, cap %d", call, n, runtime.MaxHistoryMessages)
		}
	}
	last := rec.history(runs)
	if len(last) != runtime.MaxHistoryMessages {
		t.Fatalf("last history len = %d, want %d", len(last), runtime.MaxHistoryMessages)
	}
	// newest kept: the final two messages are run 7's user/assistant pair.
	if last[len(last)-2].Content != "t7" || last[len(last)-1].Content != "a7" {
		t.Fatalf("newest messages = %+v", last[len(last)-2:])
	}
	// oldest dropped: run 1 and 2 are gone, run 3 is the oldest kept.
	if last[0].Content != "t3" {
		t.Fatalf("oldest kept = %+v, want t3", last[0])
	}
}

func TestPresenceSession_FailedRunNotAddedToHistory(t *testing.T) { // [F1209-29]
	rec := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		switch n {
		case 1:
			return runtime.Run{Status: runtime.StatusFailed, ErrorCode: "model_error"}, nil
		case 2:
			return runtime.Run{Status: runtime.StatusCancelled}, nil
		case 3:
			return runtime.Run{}, fmt.Errorf("provider down")
		default:
			return completedRun(fmt.Sprintf("a%d", n), 0), nil
		}
	}}
	env := newEnv(t, Config{Starter: rec})
	conn, _ := env.mustConnect()
	for i := 1; i <= 5; i++ {
		sendText(t, conn, fmt.Sprintf("t%d", i))
		readRun(t, conn)
	}
	for call := 2; call <= 4; call++ {
		if h := rec.history(call); len(h) != 0 {
			t.Fatalf("call %d history = %+v: failed/cancelled/errored run leaked into history", call, h)
		}
	}
	got := rec.history(5)
	if len(got) != 2 || got[0].Content != "t4" || got[1].Content != "a4" {
		t.Fatalf("call 5 history = %+v, want only run 4's pair", got)
	}
}

func TestPresenceSession_StarterMutatingHistoryDoesNotAffectSession(t *testing.T) { // [F1209-29]
	rec := &recorder{fn: func(n int, hist []runtime.ChatMessage) (runtime.Run, error) {
		if n == 2 {
			for i := range hist {
				hist[i].Content = "HACKED"
			}
			_ = append(hist, runtime.ChatMessage{Role: "user", Content: "INJECTED"})
		}
		return completedRun(fmt.Sprintf("a%d", n), 0), nil
	}}
	env := newEnv(t, Config{Starter: rec})
	conn, _ := env.mustConnect()
	for i := 1; i <= 3; i++ {
		sendText(t, conn, fmt.Sprintf("t%d", i))
		readRun(t, conn)
	}
	got := rec.history(3)
	if len(got) != 4 {
		t.Fatalf("call 3 history = %+v, want 4 messages", got)
	}
	want := []string{"t1", "a1", "t2", "a2"}
	for i, w := range want {
		if got[i].Content != w {
			t.Fatalf("call 3 history[%d] = %q, want %q (starter mutation leaked)", i, got[i].Content, w)
		}
	}
}

// [SE229-05] A run that ends without an answer leaves one WARN in the server
// log with the error code, and never the user's text.
func TestFinishRun_LogsFailureWithoutUserText(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	s := newSession()
	s.finishRun("secret-question", runtime.Run{}, fmt.Errorf("boom"))

	out := buf.String()
	if !strings.Contains(out, "run ended without an answer") || !strings.Contains(out, "error_code=runtime_error") {
		t.Fatalf("no failure log with error_code: %q", out)
	}
	if strings.Contains(out, "secret-question") {
		t.Fatalf("failure log leaked the user's text: %q", out)
	}
}

// [SE229-R2-02] A provider error carries a slice of the provider's response
// body (OpenRouter's moderation 403 echoes part of the prompt); the failure
// log names the provider and reason only.
func TestFinishRun_ProviderErrorLogsNoBody(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	provErr := &llm.Retryable{
		Provider: "openrouter", Reason: "http_403",
		Err: fmt.Errorf(`status 403: {"flagged_input":"secret-fragment"}`),
	}
	s := newSession()
	s.finishRun("q", runtime.Run{}, fmt.Errorf("presence: starter run: %w", provErr))

	out := buf.String()
	if !strings.Contains(out, "openrouter") || !strings.Contains(out, "http_403") {
		t.Fatalf("failure log lost the provider and reason: %q", out)
	}
	if strings.Contains(out, "secret-fragment") {
		t.Fatalf("failure log leaked the provider body: %q", out)
	}
}

// [F1224-312] A sentence appended through the Hub reaches the next run of that
// session as one assistant message, inside the same history cap; an unknown or
// closed session and a nil Hub are ignored.
func TestHub_AppendHistory(t *testing.T) {
	rec := &recorder{fn: echoAnswers}
	env := newEnv(t, Config{Starter: rec})
	conn, id := env.mustConnect()
	sid := uuid.MustParse(id)

	sendText(t, conn, "t1")
	readRun(t, conn)
	env.hub.AppendHistory(sid, "done")
	env.hub.AppendHistory(uuid.New(), "other session")
	sendText(t, conn, "t2")
	readRun(t, conn)

	want := []runtime.ChatMessage{
		{Role: "user", Content: "t1"}, {Role: "assistant", Content: "a1"}, {Role: "assistant", Content: "done"},
	}
	if got := rec.history(2); !slices.Equal(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}

	for i := 0; i < runtime.MaxHistoryMessages+3; i++ {
		env.hub.AppendHistory(sid, fmt.Sprintf("s%d", i))
	}
	sendText(t, conn, "t3")
	readRun(t, conn)
	got := rec.history(3)
	if len(got) != runtime.MaxHistoryMessages || got[len(got)-1].Content != fmt.Sprintf("s%d", runtime.MaxHistoryMessages+2) {
		t.Fatalf("capped history len = %d, last = %+v", len(got), got[len(got)-1])
	}
}

// [F1224-312] A closed session takes nothing more, and no Hub is not a panic.
func TestHub_AppendHistory_GoneSession(t *testing.T) {
	var nilHub *Hub
	nilHub.AppendHistory(uuid.New(), "x")

	reg := newRegistry(1, time.Minute)
	s, err := reg.create()
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	s.markClosed()
	(&Hub{reg: reg}).AppendHistory(s.id, "late")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.history) != 0 {
		t.Fatalf("closed session history = %+v, want empty", s.history)
	}
}
