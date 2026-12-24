package presence

// Stopping a reply: user.interrupt. The message names and outcomes are written
// out here, as the web client sends and reads them.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

const (
	wireInterrupt   = `{"type":"user.interrupt"}`
	wireInterrupted = "runtime.interrupted"
)

// scripted is a starter that sees its context and records every history.
type scripted struct {
	mu    sync.Mutex
	hists [][]runtime.ChatMessage
	fn    func(ctx context.Context, n int) (runtime.Run, error)
}

func (s *scripted) Run(
	ctx context.Context, _ uuid.UUID, _ string, hist []runtime.ChatMessage,
) (runtime.Run, error) {
	s.mu.Lock()
	s.hists = append(s.hists, append([]runtime.ChatMessage(nil), hist...))
	n := len(s.hists)
	s.mu.Unlock()
	return s.fn(ctx, n)
}

func (s *scripted) history(call int) []runtime.ChatMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hists[call-1]
}

// held is one run a test controls: started when it begins, cancelled when its
// context ends, release to let a run that ignores its context return.
type held struct {
	started, cancelled, release chan struct{}
}

func newHeld() *held {
	return &held{
		started:   make(chan struct{}, 1),
		cancelled: make(chan struct{}, 1),
		release:   make(chan struct{}, 1),
	}
}

// stoppable returns as cancelled when its context ends.
func (h *held) stoppable(ctx context.Context) (runtime.Run, error) {
	h.started <- struct{}{}
	select {
	case <-ctx.Done():
		h.cancelled <- struct{}{}
		return runtime.Run{ID: uuid.New(), Status: runtime.StatusCancelled}, ctx.Err()
	case <-time.After(10 * time.Second):
		return runtime.Run{}, context.DeadlineExceeded
	}
}

// deaf ignores its context: it reports that the context ended and still returns
// run once released.
func (h *held) deaf(ctx context.Context, run runtime.Run) (runtime.Run, error) {
	h.started <- struct{}{}
	select {
	case <-h.release:
		return run, nil
	case <-ctx.Done():
		h.cancelled <- struct{}{}
	}
	select {
	case <-h.release:
	case <-time.After(10 * time.Second):
	}
	return run, nil
}

func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func sendInterrupt(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(wireInterrupt)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// wantAck reads one frame: it must be the answer to a user.interrupt.
func wantAck(t *testing.T, conn *websocket.Conn, outcome string, proposal bool) {
	t.Helper()
	f := readFrame(t, conn)
	if f.Type != wireInterrupted || len(f.Payload) != 2 ||
		f.Payload["outcome"] != outcome || f.Payload["proposal"] != proposal {
		t.Fatalf("frame = %s, want %s {%s, %v}", f.raw, wireInterrupted, outcome, proposal)
	}
}

func wantState(t *testing.T, conn *websocket.Conn, state string) {
	t.Helper()
	if f := readFrame(t, conn); f.Type != frameState || f.state() != state {
		t.Fatalf("frame = %s, want presence.state %s", f.raw, state)
	}
}

// startRun sends a frame that starts a run and waits until the run has begun.
func startRun(t *testing.T, conn *websocket.Conn, h *held, send func()) {
	t.Helper()
	send()
	wantState(t, conn, StateReasoning)
	await(t, h.started, "the run to start")
}

// stopped reads the two frames of a stopped run and nothing else.
func stopped(t *testing.T, conn *websocket.Conn, proposal bool) {
	t.Helper()
	wantState(t, conn, StateReady)
	wantAck(t, conn, "cancelled", proposal)
}

// stopDeaf stops a run that ignores its context, releasing it only once the
// context has ended.
func stopDeaf(t *testing.T, conn *websocket.Conn, h *held, proposal bool) {
	t.Helper()
	sendInterrupt(t, conn)
	await(t, h.cancelled, "the run context to end")
	h.release <- struct{}{}
	stopped(t, conn, proposal)
}

// [F1224-497] The run is cancelled, sends no step or result, leaves no history
// and is logged once without the question; the socket stays open.
func TestPresenceInterrupt_CancelsRun(t *testing.T) {
	logs := captureLog(t)
	h := newHeld()
	var runErr atomic.Value
	starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
		if n > 1 {
			return completedRun("a2", 1), nil
		}
		run, err := h.stoppable(ctx)
		if cerr := ctx.Err(); cerr != nil {
			runErr.Store(cerr)
		}
		return run, err
	}}
	env := newEnv(t, Config{Starter: starter})
	conn, _ := env.mustConnect()

	startRun(t, conn, h, func() { sendText(t, conn, "secret-question") })
	sendInterrupt(t, conn)
	stopped(t, conn, false)

	if err, _ := runErr.Load().(error); err != context.Canceled {
		t.Errorf("run ctx.Err = %v, want Canceled", err)
	}
	out := logs.String()
	if strings.Count(out, "level=INFO") != 1 || strings.Contains(out, "level=WARN") {
		t.Errorf("log = %q, want one Info and no Warn", out)
	}
	if strings.Contains(out, "secret-question") {
		t.Errorf("log carries the question: %q", out)
	}
	ask(t, conn, "q2")
	wantHistory(t, starter.history(2))
}

// [F1224-497] One answer per user.interrupt, in order.
func TestPresenceInterrupt_Idempotent(t *testing.T) {
	t.Run("twice during a run", func(t *testing.T) {
		h := newHeld()
		env := newEnv(t, Config{Starter: &scripted{fn: func(ctx context.Context, _ int) (runtime.Run, error) {
			return h.stoppable(ctx)
		}}})
		conn, _ := env.mustConnect()
		startRun(t, conn, h, func() { sendText(t, conn, "q1") })
		sendInterrupt(t, conn)
		sendInterrupt(t, conn)
		stopped(t, conn, false)
		wantAck(t, conn, "none", false)
		expectNoFrame(t, conn)
	})
	t.Run("a new conversation", func(t *testing.T) {
		env := newEnv(t, Config{})
		conn, _ := env.mustConnect()
		sendInterrupt(t, conn)
		wantAck(t, conn, "none", false)
		expectNoFrame(t, conn)
	})
}

// [F1224-498] A message sent right behind the stop is admitted, runs alone and
// comes after the answer to the stop.
func TestPresenceInterrupt_NextTextNotBusy(t *testing.T) {
	h := newHeld()
	var active, most atomic.Int32
	starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
		now := active.Add(1)
		defer active.Add(-1)
		for {
			old := most.Load()
			if now <= old || most.CompareAndSwap(old, now) {
				break
			}
		}
		if n > 1 {
			return completedRun("a2", 1), nil
		}
		run, err := h.stoppable(ctx)
		time.Sleep(200 * time.Millisecond) // slow to wind down
		return run, err
	}}
	env := newEnv(t, Config{Starter: starter})
	conn, _ := env.mustConnect()

	startRun(t, conn, h, func() { sendText(t, conn, "q1") })
	sendInterrupt(t, conn)
	sendText(t, conn, "q2")
	stopped(t, conn, false)
	wantState(t, conn, StateReasoning)
	wantResult(t, resultOf(t, readRun(t, conn)), map[string]any{"status": "completed", "text": "a2"})
	wantHistory(t, starter.history(2))
	if n := most.Load(); n != 1 {
		t.Errorf("most runs at once = %d, want 1", n)
	}
}

// [F1224-498] A run that completes after it was stopped is thrown away.
func TestPresenceInterrupt_LateCompletionDiscarded(t *testing.T) {
	h := newHeld()
	starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
		if n > 1 {
			return completedRun("a2", 1), nil
		}
		return h.deaf(ctx, completedRun("A", 1))
	}}
	env := newEnv(t, Config{Starter: starter})
	conn, _ := env.mustConnect()

	startRun(t, conn, h, func() { sendText(t, conn, "q1") })
	stopDeaf(t, conn, h, false)
	wantResult(t, ask(t, conn, "q2"), map[string]any{"text": "a2"})
	wantHistory(t, starter.history(2))
}

// [F1224-503] A revoked session is closed before anything is stopped or
// answered.
func TestPresenceInterrupt_RequiresVerify(t *testing.T) {
	var revoked atomic.Bool
	cred := &fakeCredential{verify: func(int) (bool, error) { return !revoked.Load(), nil }}
	env := newEnv(t, Config{Starter: &recorder{fn: echoAnswers}, PingInterval: time.Hour, Credential: cred.source})
	conn, _ := env.mustConnect()
	ask(t, conn, "q1")

	revoked.Store(true)
	sendInterrupt(t, conn)
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	for {
		_, data, err := conn.ReadMessage()
		if err == nil {
			if strings.Contains(string(data), wireInterrupted) {
				t.Fatalf("answered after revocation: %s", data)
			}
			continue
		}
		if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) || !strings.Contains(err.Error(), reasonRevoked) {
			t.Fatalf("close = %v, want 1008 %s", err, reasonRevoked)
		}
		return
	}
}

// [F1224-503] Stopping does not count as use of the credential.
func TestPresenceInterrupt_DoesNotTouch(t *testing.T) {
	cred := &fakeCredential{}
	env := newEnv(t, Config{PingInterval: time.Hour, Credential: cred.source})
	conn, _ := env.mustConnect()
	sendInterrupt(t, conn)
	wantAck(t, conn, "none", false)
	sendText(t, conn, " ") // once this is refused the interrupt is fully handled
	wantResult(t, readFrame(t, conn), map[string]any{"error_code": errCodeInvalidText})
	if n := cred.touched(); n != 0 {
		t.Fatalf("touches = %d, want 0", n)
	}
}
