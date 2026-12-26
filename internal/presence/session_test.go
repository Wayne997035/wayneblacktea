package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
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

// [F1224-721] Only a failed run leaves its question, under one of two codes; a
// refusal drops every unanswered question and a cancelled run leaves none.
func TestPresenceSession_FailedRunInHistory(t *testing.T) {
	failed := func(code string) (runtime.Run, error) {
		return runtime.Run{Status: runtime.StatusFailed, ErrorCode: code}, nil
	}
	rec := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		switch n {
		case 1:
			return failed("model_error")
		case 2:
			return runtime.Run{Status: runtime.StatusCancelled}, nil
		case 3:
			return runtime.Run{}, fmt.Errorf("provider down")
		case 4:
			return failed("model_refused")
		case 5:
			return failed("provider_said_so")
		default:
			return completedRun(fmt.Sprintf("a%d", n), 0), nil
		}
	}}
	env := newEnv(t, Config{Starter: rec})
	conn, _ := env.mustConnect()
	for i := 1; i <= 7; i++ {
		sendText(t, conn, fmt.Sprintf("t%d", i))
		readRun(t, conn)
	}
	t1 := failedMsg("model_error", "t1")
	t5 := failedMsg("runtime_error", "t5")
	want := [][]runtime.ChatMessage{
		nil,
		{t1},
		{t1},
		{t1, failedMsg("runtime_error", "t3")},
		nil,
		{t5},
		{t5, userMsg("t6"), botMsg("a6")},
	}
	for i, w := range want {
		if got := rec.history(i + 1); !slices.Equal(got, w) {
			t.Fatalf("call %d history = %+v, want %+v", i+1, got, w)
		}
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

// --- re-answering ------------------------------------------------------

// answerRun is a completed run answered by model.
func answerRun(out, model string, finish runtime.FinishReason) runtime.Run {
	r := completedRun(out, 1)
	r.FinishReason = finish
	r.Turns[0].ModelID = model
	return r
}

// answersWith answers call n with prefix+n from model.
func answersWith(prefix, model string) func(int, []runtime.ChatMessage) (runtime.Run, error) {
	return func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		return answerRun(fmt.Sprintf("%s%d", prefix, n), model, "stop"), nil
	}
}

func (r *recorder) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.hists)
}

func (r *recorder) question(call int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.texts[call-1]
}

func sendFrame(t *testing.T, conn *websocket.Conn, typ string, payload any) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "payload": payload})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func sendRetry(t *testing.T, conn *websocket.Conn, turnID string) {
	t.Helper()
	sendFrame(t, conn, frameAnswerRetry, answerRetryPayload{TurnID: turnID})
}

func sendSelect(t *testing.T, conn *websocket.Conn, turnID string, version int) {
	t.Helper()
	sendFrame(t, conn, frameAnswerSelect, answerSelectPayload{TurnID: turnID, Version: version})
}

func resultOf(t *testing.T, frames []rframe) rframe {
	t.Helper()
	for _, f := range frames {
		if f.Type == frameResult {
			return f
		}
	}
	t.Fatalf("no runtime.result in %+v", frames)
	return rframe{}
}

func ask(t *testing.T, conn *websocket.Conn, text string) rframe {
	t.Helper()
	sendText(t, conn, text)
	return resultOf(t, readRun(t, conn))
}

func retryTurn(t *testing.T, conn *websocket.Conn, turnID string) rframe {
	t.Helper()
	sendRetry(t, conn, turnID)
	return resultOf(t, readRun(t, conn))
}

// wantResult compares the named payload fields of a runtime.result.
func wantResult(t *testing.T, f rframe, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if n, ok := v.(int); ok {
			v = float64(n)
		}
		if got := f.Payload[k]; got != v {
			t.Errorf("result %s = %#v, want %#v (%s)", k, got, v, f.raw)
		}
	}
}

// refused reads the one frame of a refused answer.retry.
func refused(t *testing.T, conn *websocket.Conn, turnID, code string) {
	t.Helper()
	sendRetry(t, conn, turnID)
	f := readFrame(t, conn)
	if f.Type != frameResult {
		t.Fatalf("frame = %s, want the rejection", f.raw)
	}
	wantResult(t, f, map[string]any{
		"status": statusRejected, "error_code": code, "turn_id": turnID, "retry": true,
		"version": 0, "model": "", "can_reanswer": false, "text": "",
	})
}

func wantHistory(t *testing.T, got []runtime.ChatMessage, want ...runtime.ChatMessage) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}
}

func twoModels(t *testing.T) (normal, strong *recorder, conn *websocket.Conn) {
	t.Helper()
	normal = &recorder{fn: answersWith("a", "claude-haiku-5-5")}
	strong = &recorder{fn: answersWith("s", "claude-sonnet-5-6")}
	env := newEnv(t, Config{Starter: normal, Retry: strong})
	conn, _ = env.mustConnect()
	return normal, strong, conn
}

// [F1224-351] The stronger model gets the question with the history from before
// that turn and never the first answer.
func TestSession_Retry_UsesHistoryBeforeTurn(t *testing.T) {
	normal, strong, conn := twoModels(t)
	ask(t, conn, "q1")
	first := ask(t, conn, "q2")
	wantResult(t, first, map[string]any{
		"version": 1, "model": "claude-haiku-5-5", "can_reanswer": true, "retry": false,
	})
	id := first.str("turn_id")
	if id == "" {
		t.Fatalf("completed result has no turn_id: %s", first.raw)
	}

	second := retryTurn(t, conn, id)
	wantResult(t, second, map[string]any{
		"status": "completed", "turn_id": id, "version": 2, "retry": true,
		"can_reanswer": false, "model": "claude-sonnet-5-6", "text": "s1",
	})
	if strong.calls() != 1 || normal.calls() != 2 || strong.question(1) != "q2" {
		t.Fatalf("strong=%d normal=%d", strong.calls(), normal.calls())
	}
	wantHistory(t, strong.history(1), userMsg("q1"), botMsg("a1"))

	ask(t, conn, "q3")
	wantHistory(t, normal.history(3), userMsg("q1"), botMsg("a1"), userMsg("q2"), botMsg("s1"))
}

// [F1224-350] Selecting a version changes what the next turn reads; an unknown
// turn or version changes nothing and answers nothing.
func TestSession_Select_SwitchesHistory(t *testing.T) {
	normal, _, conn := twoModels(t)
	id := ask(t, conn, "q1").str("turn_id")
	retryTurn(t, conn, id)

	sendSelect(t, conn, id, 1)
	sendSelect(t, conn, id, 3)
	sendSelect(t, conn, id, 0)
	sendSelect(t, conn, uuid.NewString(), 2)
	sendSelect(t, conn, "junk", 2)
	sendText(t, conn, "q2")
	frames := readRun(t, conn)
	if frames[0].Type != frameState || frames[0].state() != StateReasoning {
		t.Fatalf("answer.select produced a frame: %s", frames[0].raw)
	}
	wantHistory(t, normal.history(2), userMsg("q1"), botMsg("a1"))

	sendSelect(t, conn, id, 2)
	ask(t, conn, "q3")
	wantHistory(t, normal.history(3), userMsg("q1"), botMsg("s1"), userMsg("q2"), botMsg("a2"))
}

// [F1224-351] An older turn can be re-answered; the later turns stay.
func TestSession_Retry_OlderTurn(t *testing.T) {
	normal, strong, conn := twoModels(t)
	id := ask(t, conn, "q1").str("turn_id")
	ask(t, conn, "q2")
	ask(t, conn, "q3")

	wantResult(t, retryTurn(t, conn, id), map[string]any{"turn_id": id, "version": 2})
	if strong.question(1) != "q1" || len(strong.history(1)) != 0 {
		t.Fatalf("strong got %q with %+v, want q1 with no history", strong.question(1), strong.history(1))
	}
	ask(t, conn, "q4")
	wantHistory(t, normal.history(4),
		userMsg("q1"), botMsg("s1"), userMsg("q2"), botMsg("a2"), userMsg("q3"), botMsg("a3"))
}

// [F1224-352] No model is called for a turn that cannot be re-answered.
func TestSession_Retry_Ineligible(t *testing.T) {
	t.Run("already two versions, unknown turn, junk id", func(t *testing.T) {
		_, strong, conn := twoModels(t)
		id := ask(t, conn, "q1").str("turn_id")
		retryTurn(t, conn, id)
		refused(t, conn, id, errCodeReanswerUnavailable)
		refused(t, conn, uuid.NewString(), errCodeReanswerUnavailable)
		refused(t, conn, "junk", errCodeReanswerUnavailable)
		refused(t, conn, "", errCodeReanswerUnavailable)
		if strong.calls() != 1 {
			t.Fatalf("strong calls = %d, want only the admitted one", strong.calls())
		}
	})
	t.Run("older than the newest 20 turns", func(t *testing.T) {
		_, strong, conn := twoModels(t)
		var ids []string
		for i := 1; i <= MaxReanswerTurns+1; i++ {
			ids = append(ids, ask(t, conn, fmt.Sprintf("q%d", i)).str("turn_id"))
		}
		refused(t, conn, ids[0], errCodeReanswerUnavailable)
		if strong.calls() != 0 {
			t.Fatalf("strong calls = %d, want 0", strong.calls())
		}
		wantResult(t, retryTurn(t, conn, ids[1]), map[string]any{"version": 2})
	})
	t.Run("no stronger model", func(t *testing.T) {
		normal := &recorder{fn: answersWith("a", "claude-haiku-5-5")}
		env := newEnv(t, Config{Starter: normal})
		conn, _ := env.mustConnect()
		first := ask(t, conn, "q1")
		wantResult(t, first, map[string]any{"version": 1, "can_reanswer": false})
		refused(t, conn, first.str("turn_id"), errCodeReanswerUnavailable)
		if normal.calls() != 1 {
			t.Fatalf("normal calls = %d: the retry reached a model", normal.calls())
		}
	})
}

// [F1224-352] One run at a time, whichever kind came first.
func TestSession_Retry_BusyGuard(t *testing.T) {
	release := make(chan struct{})
	strong := &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
		<-release
		return answerRun("s1", "claude-sonnet-5-6", "stop"), nil
	}}
	normal := &recorder{fn: answersWith("a", "claude-haiku-5-5")}
	env := newEnv(t, Config{Starter: normal, Retry: strong})
	conn, _ := env.mustConnect()
	id := ask(t, conn, "q1").str("turn_id")

	sendRetry(t, conn, id)
	if f := readFrame(t, conn); f.state() != StateReasoning {
		t.Fatalf("frame = %s", f.raw)
	}
	sendText(t, conn, "q2")
	wantResult(t, readFrame(t, conn), map[string]any{
		"status": statusRejected, "error_code": errCodeBusy, "retry": false, "turn_id": "",
	})
	refused(t, conn, id, errCodeBusy)
	close(release)
	wantResult(t, resultOf(t, readRun(t, conn)), map[string]any{"version": 2, "retry": true})
	if strong.calls() != 1 || normal.calls() != 1 {
		t.Fatalf("strong=%d normal=%d, want one each", strong.calls(), normal.calls())
	}
}

// [F1224-353] A failed, refused or cancelled re-answer leaves the answer and
// the history alone and can be asked again.
func TestSession_Retry_FailureKeepsOriginal(t *testing.T) {
	normal := &recorder{fn: answersWith("a", "claude-haiku-5-5")}
	strong := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		switch n {
		case 1:
			return runtime.Run{Status: runtime.StatusFailed, ErrorCode: "model_refused", FinalOutput: "partial"}, nil
		case 2:
			return runtime.Run{}, fmt.Errorf("provider down")
		case 3:
			return runtime.Run{Status: runtime.StatusCancelled}, nil
		default:
			return answerRun("s", "claude-sonnet-5-6", "stop"), nil
		}
	}}
	env := newEnv(t, Config{Starter: normal, Retry: strong})
	conn, _ := env.mustConnect()
	id := ask(t, conn, "q1").str("turn_id")

	for _, want := range []struct{ status, code string }{
		{"failed", "model_refused"}, {"failed", errCodeRuntimeErr}, {"cancelled", ""},
	} {
		wantResult(t, retryTurn(t, conn, id), map[string]any{
			"status": want.status, "error_code": want.code, "turn_id": id, "retry": true,
			"version": 0, "model": "", "text": "", "can_reanswer": false,
		})
	}
	ask(t, conn, "q2")
	wantHistory(t, normal.history(2), userMsg("q1"), botMsg("a1"))
	wantResult(t, retryTurn(t, conn, id), map[string]any{"version": 2, "text": "s"})
}

// [F1224-352] A turn that proposed a write, and every turn before it, cannot be
// re-answered: it could be proposed twice.
func TestSession_Retry_BlockedByProposal(t *testing.T) {
	t.Run("the first answer proposed", func(t *testing.T) {
		normal := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
			finish := runtime.FinishReason("stop")
			if n == 2 {
				finish = runtime.FinishReasonApprovalRequired
			}
			return answerRun(fmt.Sprintf("a%d", n), "claude-haiku-5-5", finish), nil
		}}
		strong := &recorder{fn: answersWith("s", "claude-sonnet-5-6")}
		env := newEnv(t, Config{Starter: normal, Retry: strong})
		conn, _ := env.mustConnect()
		one := ask(t, conn, "q1").str("turn_id")
		two := ask(t, conn, "q2")
		wantResult(t, two, map[string]any{"version": 1, "can_reanswer": false})
		three := ask(t, conn, "q3").str("turn_id")

		refused(t, conn, one, errCodeReanswerUnavailable)
		refused(t, conn, two.str("turn_id"), errCodeReanswerUnavailable)
		if strong.calls() != 0 {
			t.Fatalf("strong calls = %d, want 0", strong.calls())
		}
		wantResult(t, retryTurn(t, conn, three), map[string]any{"version": 2})
	})
	t.Run("the second answer proposed", func(t *testing.T) {
		normal := &recorder{fn: answersWith("a", "claude-haiku-5-5")}
		strong := &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
			return answerRun("proposed", "claude-sonnet-5-6", runtime.FinishReasonApprovalRequired), nil
		}}
		env := newEnv(t, Config{Starter: normal, Retry: strong})
		conn, _ := env.mustConnect()
		one := ask(t, conn, "q1").str("turn_id")
		two := ask(t, conn, "q2").str("turn_id")
		wantResult(t, retryTurn(t, conn, two), map[string]any{
			"version": 2, "finish_reason": "approval_required",
		})
		refused(t, conn, one, errCodeReanswerUnavailable)
		sendSelect(t, conn, two, 1)
		refused(t, conn, one, errCodeReanswerUnavailable)
		ask(t, conn, "q3")
		wantHistory(t, normal.history(3),
			userMsg("q1"), botMsg("a1"), userMsg("q2"), botMsg("a2"), botMsg("proposed"))
		if strong.calls() != 1 {
			t.Fatalf("strong calls = %d, want 1", strong.calls())
		}
	})
}

// turnsRun is a completed run of two turns that called recs.
func turnsRun(recs ...runtime.CapabilityRecord) runtime.Run {
	r := completedRun("a", 2)
	r.Capabilities = recs
	return r
}

func record(turn int, code string) runtime.CapabilityRecord {
	return runtime.CapabilityRecord{Turn: turn, Outcome: capability.Outcome{ErrorCode: code}}
}

// wantAlerts checks which runtime.step payloads carry the alert key at all: a
// step without a timeout has no key, not a false one.
func wantAlerts(t *testing.T, frames []rframe, want ...bool) {
	t.Helper()
	var steps []rframe
	for _, f := range frames {
		if f.Type == frameStep {
			steps = append(steps, f)
		}
	}
	if len(steps) != len(want) {
		t.Fatalf("steps = %d, want %d: %+v", len(steps), len(want), frames)
	}
	for i, f := range steps {
		v, ok := f.Payload["alert"]
		if ok != want[i] || (ok && v != true) {
			t.Errorf("step %d = %s, want alert present %v", i+1, f.raw, want[i])
		}
	}
}

func TestPresenceSession_StepAlertsOnCapabilityTimeout(t *testing.T) { // [F1224-490]
	for _, c := range []struct {
		name string
		run  runtime.Run
		want []bool
	}{
		{"timeout in the first turn", turnsRun(record(1, "timeout")), []bool{true, false}},
		{"success then timeout in one turn", turnsRun(record(2, ""), record(2, "timeout")), []bool{false, true}},
		{"ordinary failure", turnsRun(record(1, "execution_error")), []bool{false, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newEnv(t, Config{Starter: &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
				return c.run, nil
			}}})
			conn, _ := env.mustConnect()
			sendText(t, conn, "q")
			wantAlerts(t, readRun(t, conn), c.want...)
		})
	}
	t.Run("re-answer", func(t *testing.T) {
		strong := &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
			return turnsRun(record(1, "timeout")), nil
		}}
		env := newEnv(t, Config{Starter: &recorder{fn: echoAnswers}, Retry: strong})
		conn, _ := env.mustConnect()
		turnID := ask(t, conn, "q").str("turn_id")
		sendRetry(t, conn, turnID)
		wantAlerts(t, readRun(t, conn), true, false)
	})
}

// slowRead is a read that never answers within its own time budget.
type slowRead struct{}

func (slowRead) Spec() capability.Spec {
	return capability.Spec{
		Name: "slow_read", Version: "1", EffectClass: policy.EffectRead, RiskTier: risk.T1,
		Timeout: 10 * time.Millisecond,
	}
}

func (slowRead) Execute(ctx context.Context, _ capability.Request) (capability.Result, error) {
	<-ctx.Done()
	return capability.Result{}, ctx.Err()
}

// discardActions is an audit store that accepts everything.
type discardActions struct{ capability.ActionStore }

func (discardActions) Create(context.Context, capability.Action) error { return nil }

func (discardActions) Finish(context.Context, uuid.UUID, capability.Status, string, time.Time) error {
	return nil
}

// The code comes from the real gateway, so renaming it on either side fails
// here. [F1224-492]
func TestPresenceSession_StepAlertMatchesGatewayTimeout(t *testing.T) {
	reg, err := capability.NewRegistry(capability.Registration{
		Capability: slowRead{},
		Normalize:  func(raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	gw, err := capability.NewGateway(reg, discardActions{})
	if err != nil {
		t.Fatalf("gateway: %v", err)
	}
	out := gw.Invoke(context.Background(), capability.Invocation{
		RunID: uuid.New(), Principal: policy.Principal{Kind: policy.KindHuman, ID: "web"},
		Name: "slow_read", Args: json.RawMessage(`{}`),
	})
	if out.Status != capability.StatusFailed {
		t.Fatalf("outcome = %+v, want a failed run of the capability", out)
	}

	env := newEnv(t, Config{Starter: &recorder{fn: func(int, []runtime.ChatMessage) (runtime.Run, error) {
		return turnsRun(runtime.CapabilityRecord{Turn: 1, Outcome: out}), nil
	}}})
	conn, _ := env.mustConnect()
	sendText(t, conn, "q")
	wantAlerts(t, readRun(t, conn), true, false)
}

// [F1224-663] A run that ends after the page went away writes nothing to the
// closed socket, so nothing is logged about it.
func TestPresenceSession_DisconnectMidRunWritesNothing(t *testing.T) {
	log := captureLog(t)
	started := make(chan struct{})
	env := newEnv(t, Config{Starter: starterFunc(func(
		ctx context.Context, _ uuid.UUID, _ string, _ []runtime.ChatMessage,
	) (runtime.Run, error) {
		close(started)
		<-ctx.Done()
		return completedRun("late", 3), nil
	})})
	conn, id := env.mustConnect()
	sendText(t, conn, "long task")
	<-started
	if err := conn.Close(); err != nil {
		t.Fatalf("client close: %v", err)
	}
	waitFor(t, "the session to be removed", func() bool {
		_, ok := env.hub.reg.get(uuid.MustParse(id))
		return !ok
	})
	if n := strings.Count(log.String(), "presence: write failed"); n != 0 {
		t.Fatalf("write failures logged = %d, want 0: %s", n, log.String())
	}
}

// closedServerConn is the server end of a WebSocket that is already closed.
func closedServerConn(t *testing.T) *websocket.Conn {
	t.Helper()
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
		}
		conns <- conn
	}))
	t.Cleanup(srv.Close)
	client, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = resp.Body.Close()
	t.Cleanup(func() { _ = client.Close() })
	conn := <-conns
	if conn == nil {
		t.Fatal("no server connection")
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return conn
}

// [F1224-663] The first failed write ends the writing: one line, not one per
// frame, and the run is still wound down.
func TestPresenceSession_FailedWriteIsLoggedOnce(t *testing.T) {
	conn := closedServerConn(t)
	log := captureLog(t)
	s := newSession()
	s.conn, s.inFlight = conn, true
	s.finishRun("q", completedRun("a", 3), nil)

	if n := strings.Count(log.String(), "presence: write failed"); n != 1 {
		t.Fatalf("write failures logged = %d, want 1: %s", n, log.String())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight || len(s.history) != 1 {
		t.Fatalf("inFlight = %v, turns = %d, want false and 1", s.inFlight, len(s.history))
	}
}

// [F1224-667] A failed re-answer leaves one WARN with the error code, and
// neither the question nor the answer of the turn.
func TestFinishRetry_LogsFailureWithoutUserText(t *testing.T) {
	log := captureLog(t)
	s := newSession()
	s.mu.Lock()
	id := s.appendTurnLocked("secret question", answerVersion{text: "secret answer"})
	s.mu.Unlock()
	s.finishRetry(id, id.String(), runtime.Run{}, fmt.Errorf("boom"))

	out := log.String()
	if n := strings.Count(out, "run ended without an answer"); n != 1 || !strings.Contains(out, "error_code=runtime_error") {
		t.Fatalf("failure logs = %d, want 1 with error_code: %q", n, out)
	}
	if strings.Contains(out, "secret") {
		t.Fatalf("failure log leaked the turn: %q", out)
	}
}
