package presence

// Stopping a reply: user.interrupt. The message names and outcomes are written
// out here, as the web client sends and reads them.

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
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
	t.Run("twice after two answers", func(t *testing.T) {
		rec := &recorder{fn: echoAnswers}
		env := newEnv(t, Config{Starter: rec})
		conn, _ := env.mustConnect()
		ask(t, conn, "q1")
		ask(t, conn, "q2")
		sendInterrupt(t, conn)
		sendInterrupt(t, conn)
		wantAck(t, conn, "retracted", false)
		wantAck(t, conn, "none", false)
		ask(t, conn, "q3")
		wantHistory(t, rec.history(3), userMsg("q1"), botMsg("a1"))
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

// [F1224-499] An answer already sent is taken out of the history when the user
// stops before seeing it; the sentences after it stay.
func TestPresenceInterrupt_RetractsSentResult(t *testing.T) {
	t.Run("the turn", func(t *testing.T) {
		rec := &recorder{fn: echoAnswers}
		env := newEnv(t, Config{Starter: rec})
		conn, _ := env.mustConnect()
		ask(t, conn, "q1")
		sendInterrupt(t, conn)
		wantAck(t, conn, "retracted", false)
		ask(t, conn, "q2")
		wantHistory(t, rec.history(2))
	})
	t.Run("a sentence appended after it stays", func(t *testing.T) {
		rec := &recorder{fn: echoAnswers}
		env := newEnv(t, Config{Starter: rec})
		conn, id := env.mustConnect()
		ask(t, conn, "q1")
		env.hub.AppendHistory(uuid.MustParse(id), "approved")
		sendInterrupt(t, conn)
		wantAck(t, conn, "retracted", false)
		ask(t, conn, "q2")
		wantHistory(t, rec.history(2), botMsg("approved"))
	})
}

// [F1224-499] After a refused or unanswered request there is nothing to take
// back: the turn before it stays.
func TestPresenceInterrupt_RejectedDoesNotRetractPrevious(t *testing.T) {
	cases := map[string]func(t *testing.T, conn *websocket.Conn){
		"text too long": func(t *testing.T, conn *websocket.Conn) {
			t.Helper()
			sendText(t, conn, strings.Repeat("a", maxTextRunes+1))
			wantResult(t, readFrame(t, conn), map[string]any{"error_code": errCodeInvalidText})
		},
		"refused retry": func(t *testing.T, conn *websocket.Conn) {
			t.Helper()
			refused(t, conn, uuid.NewString(), errCodeReanswerUnavailable)
		},
		"failed run": func(t *testing.T, conn *websocket.Conn) {
			t.Helper()
			wantResult(t, ask(t, conn, "boom"), map[string]any{"status": "failed"})
		},
	}
	for name, then := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
				if name == "failed run" && n == 2 {
					return runtime.Run{Status: runtime.StatusFailed}, nil
				}
				return completedRun("a1", 1), nil
			}}
			env := newEnv(t, Config{Starter: rec})
			conn, _ := env.mustConnect()
			ask(t, conn, "q1")
			then(t, conn)
			sendInterrupt(t, conn)
			wantAck(t, conn, "none", false)
			ask(t, conn, "q2")
			want := []runtime.ChatMessage{userMsg("q1"), botMsg("a1")}
			if name == "failed run" { // the unanswered question stays [F1224-721]
				want = append(want, failedMsg("runtime_error", "boom"))
			}
			wantHistory(t, rec.history(rec.calls()), want...)
		})
	}
}

// [F1224-499] Stopping a re-answer leaves the first answer selected and it can
// be asked for again, whether or not the model heeded the stop.
func TestPresenceInterrupt_RetryKeepsOriginal(t *testing.T) {
	for _, deaf := range []bool{false, true} {
		name := "the model stops"
		if deaf {
			name = "the model completes anyway"
		}
		t.Run(name, func(t *testing.T) {
			h := newHeld()
			normal := &recorder{fn: echoAnswers}
			strong := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
				switch {
				case n > 1:
					return completedRun("s2", 1), nil
				case deaf:
					return h.deaf(ctx, completedRun("s1", 1))
				default:
					return h.stoppable(ctx)
				}
			}}
			env := newEnv(t, Config{Starter: normal, Retry: strong})
			conn, _ := env.mustConnect()
			id := ask(t, conn, "q1").str("turn_id")

			startRun(t, conn, h, func() { sendRetry(t, conn, id) })
			if deaf {
				stopDeaf(t, conn, h, false)
			} else {
				sendInterrupt(t, conn)
				stopped(t, conn, false)
			}
			ask(t, conn, "q2")
			wantHistory(t, normal.history(2), userMsg("q1"), botMsg("a1"))
			wantResult(t, retryTurn(t, conn, id), map[string]any{"version": 2, "text": "s2"})
		})
	}
}

// [F1224-499] A re-answer already sent is removed: the first answer is selected
// again and can be re-answered.
func TestPresenceInterrupt_RetractsRetryVersion(t *testing.T) {
	normal, _, conn := twoModels(t)
	id := ask(t, conn, "q1").str("turn_id")
	retryTurn(t, conn, id)
	sendInterrupt(t, conn)
	wantAck(t, conn, "retracted", false)
	ask(t, conn, "q2")
	wantHistory(t, normal.history(2), userMsg("q1"), botMsg("a1"))
	wantResult(t, retryTurn(t, conn, id), map[string]any{"version": 2, "text": "s2"})
}

// [F1224-497] A stop and a completion in either order, and at once: one answer
// each, and the turn is never remembered.
func TestPresenceInterrupt_RaceWithFinish(t *testing.T) {
	var current atomic.Pointer[held]
	starter := &scripted{fn: func(ctx context.Context, _ int) (runtime.Run, error) {
		h := current.Load()
		if h == nil {
			return completedRun("probe", 1), nil
		}
		return h.deaf(ctx, completedRun("A", 1))
	}}
	env := newEnv(t, Config{Starter: starter})
	conn, _ := env.mustConnect()

	const rounds = 50
	for i := range rounds {
		h := newHeld()
		current.Store(h)
		startRun(t, conn, h, func() { sendText(t, conn, "q") })
		switch i % 3 {
		case 0: // the stop first
			stopDeaf(t, conn, h, false)
		case 1: // the completion first
			h.release <- struct{}{}
			wantResult(t, resultOf(t, readRun(t, conn)), map[string]any{"text": "A"})
			sendInterrupt(t, conn)
			wantAck(t, conn, "retracted", false)
		default:
			raceStop(t, conn, h)
		}
		wantHistory(t, starter.history(i+1))
	}
	current.Store(nil)
	ask(t, conn, "probe")
	wantHistory(t, starter.history(rounds+1))
}

// raceStop releases the run and sends the stop at once, then reads up to the
// answer: cancelled or retracted are both right.
func raceStop(t *testing.T, conn *websocket.Conn, h *held) {
	t.Helper()
	var wg sync.WaitGroup
	var werr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		h.release <- struct{}{}
	}()
	go func() {
		defer wg.Done()
		werr = conn.WriteMessage(websocket.TextMessage, []byte(wireInterrupt))
	}()
	wg.Wait()
	if werr != nil {
		t.Fatalf("write: %v", werr)
	}
	for range 5 {
		f := readFrame(t, conn)
		if f.Type != wireInterrupted {
			continue
		}
		if o := f.str("outcome"); o != "cancelled" && o != "retracted" {
			t.Fatalf("outcome = %s", f.raw)
		}
		return
	}
	t.Fatal("no answer to the stop")
}

// proposalRun is a run that ended with a write waiting for the user.
func proposalRun() runtime.Run {
	return answerRun("proposed", "m", runtime.FinishReasonApprovalRequired)
}

// [F1224-500] A stopped run that had already proposed a write keeps the card:
// the question and the proposal sentence stay in the history.
func TestPresenceInterrupt_KeepsProposal(t *testing.T) {
	h := newHeld()
	starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
		if n > 1 {
			return completedRun("a2", 1), nil
		}
		return h.deaf(ctx, proposalRun())
	}}
	env := newEnv(t, Config{Starter: starter})
	conn, _ := env.mustConnect()

	startRun(t, conn, h, func() { sendText(t, conn, "q1") })
	stopDeaf(t, conn, h, true)
	ask(t, conn, "q2")
	wantHistory(t, starter.history(2), userMsg("q1"), botMsg("proposed"))
}

// [F1224-500] A stopped re-answer that had proposed adds no version, keeps the
// sentence for the model and blocks re-answering here and before.
func TestPresenceInterrupt_RetryProposalPinned(t *testing.T) {
	h := newHeld()
	normal := &recorder{fn: echoAnswers}
	strong := &scripted{fn: func(ctx context.Context, _ int) (runtime.Run, error) {
		return h.deaf(ctx, proposalRun())
	}}
	env := newEnv(t, Config{Starter: normal, Retry: strong})
	conn, _ := env.mustConnect()
	first := ask(t, conn, "q0").str("turn_id")
	id := ask(t, conn, "q1").str("turn_id")

	startRun(t, conn, h, func() { sendRetry(t, conn, id) })
	stopDeaf(t, conn, h, true)
	refused(t, conn, id, errCodeReanswerUnavailable)
	refused(t, conn, first, errCodeReanswerUnavailable)
	ask(t, conn, "q2")
	wantHistory(t, normal.history(3),
		userMsg("q0"), botMsg("a1"), userMsg("q1"), botMsg("a2"), botMsg("proposed"))
}

// [F1224-500] A proposal already sent is not taken back; a re-answer still
// falls back to the first answer.
func TestPresenceInterrupt_KeepsSentProposal(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		rec := &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) { return proposalRun(), nil }}
		env := newEnv(t, Config{Starter: rec})
		conn, _ := env.mustConnect()
		ask(t, conn, "q1")
		sendInterrupt(t, conn)
		wantAck(t, conn, "none", true)
		sendInterrupt(t, conn)
		wantAck(t, conn, "none", false)
		ask(t, conn, "q2")
		wantHistory(t, rec.history(2), userMsg("q1"), botMsg("proposed"))
	})
	t.Run("a re-answer", func(t *testing.T) {
		normal := &recorder{fn: echoAnswers}
		strong := &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) { return proposalRun(), nil }}
		env := newEnv(t, Config{Starter: normal, Retry: strong})
		conn, _ := env.mustConnect()
		id := ask(t, conn, "q1").str("turn_id")
		retryTurn(t, conn, id)
		sendInterrupt(t, conn)
		wantAck(t, conn, "none", true)
		refused(t, conn, id, errCodeReanswerUnavailable)
		ask(t, conn, "q2")
		wantHistory(t, normal.history(2), userMsg("q1"), botMsg("a1"), botMsg("proposed"))
	})
}

// [F1224-501] Once the stop is answered, the stored summary has no stopped turn
// (a proposal aside) and the run is recorded as cancelled.
func TestRecovery_InterruptedTurnNotSummarised(t *testing.T) {
	cases := []struct {
		name     string
		sentFull bool // the result is read before the stop
		proposal bool
		outcome  string
	}{
		{name: "stopped during the run", outcome: "cancelled"},
		{name: "stopped after the result", sentFull: true, outcome: "retracted"},
		{name: "stopped after a proposal", sentFull: true, proposal: true, outcome: "none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeld()
			starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
				switch {
				case n == 1:
					return completedRun("a0", 1), nil
				case !tc.sentFull:
					return h.stoppable(ctx)
				case tc.proposal:
					return proposalRun(), nil
				default:
					return completedRun("a1", 1), nil
				}
			}}
			st := &hookStore{Store: newStore(t)}
			st.set(nil, delay(50*time.Millisecond), nil) // an answer sent early reads a stale row
			env := newEnv(t, Config{Starter: starter, Store: st})
			conn, id := env.mustConnect()
			ask(t, conn, "q0")

			if tc.sentFull {
				ask(t, conn, "q1")
				sendInterrupt(t, conn)
			} else {
				startRun(t, conn, h, func() { sendText(t, conn, "q1") })
				sendInterrupt(t, conn)
				wantState(t, conn, StateReady)
			}
			wantAck(t, conn, tc.outcome, tc.proposal)
			got, ok := row(t, st.Store, id)
			if !ok {
				t.Fatal("no row")
			}

			want := []store.Turn{{User: "q0", Assistant: "a0"}}
			if tc.proposal {
				want = append(want, store.Turn{User: "q1", Proposal: "proposed"})
			}
			if !reflect.DeepEqual(got.Turns, want) {
				t.Errorf("turns = %+v, want %+v", got.Turns, want)
			}
			var statuses []string
			for _, r := range got.Runs {
				statuses = append(statuses, r.Status)
			}
			if !slices.Equal(statuses, []string{"completed", "cancelled"}) {
				t.Errorf("recent runs = %q, want completed then cancelled", statuses)
			}
		})
	}
}
