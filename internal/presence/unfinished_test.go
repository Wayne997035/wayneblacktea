package presence

// The last question when the page went away before it was told how the run ended.

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// wantUnfinished requires the unfinished question of the context.updated in
// frames; want nil means that the key is absent.
func wantUnfinished(t *testing.T, frames []rframe, want map[string]any) {
	t.Helper()
	summaryOf(t, frames) // requires the frame
	i := slices.IndexFunc(frames, func(f rframe) bool { return f.Type == frameContext })
	got, present := frames[i].Payload["unfinished"]
	if present != (want != nil) || (present && !reflect.DeepEqual(got, want)) {
		t.Fatalf("unfinished = %+v (present %v), want %+v", got, present, want)
	}
}

func textOnly(text string) map[string]any { return map[string]any{"text": text, "image": false} }

// leaveMidRun starts a run with send, closes the page and lets the run return.
func (e *testEnv) leaveMidRun(conn *websocket.Conn, id string, h *held, send func()) {
	e.t.Helper()
	startRun(e.t, conn, h, send)
	_ = conn.Close()
	await(e.t, h.cancelled, "the run context to end")
	h.release <- struct{}{} // read by deaf only
	e.leave(conn, id)
}

// [F1224-789] A question the page left behind comes back whole, to the page and
// to the model, until something newer takes its place.
func TestPresenceSession_ReloadMidRun_KeepsTheQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presence.db")
	h := newHeld()
	starter := &scripted{fn: func(ctx context.Context, n int) (runtime.Run, error) {
		if n == 1 {
			return h.stoppable(ctx)
		}
		return echoAnswers(n, nil)
	}}
	env := newEnv(t, Config{Store: openStore(t, path), Starter: starter})
	question := strings.Repeat("long ", 100) + "end"
	conn, id := env.mustConnect()
	env.leaveMidRun(conn, id, h, func() { sendText(t, conn, question) })

	// A reload that asks nothing does not use it up.
	for range 2 {
		var frames []rframe
		conn, frames = env.resume(id)
		wantUnfinished(t, frames, textOnly(question))
		if summary := summaryOf(t, frames); len(summary) != 0 {
			t.Fatalf("summary = %+v, want none", summary)
		}
		env.leave(conn, id)
	}

	conn, _ = env.resume(id)
	ask(t, conn, "try again")
	wantHistory(t, starter.history(2), failedMsg("runtime_error", question))
	env.leave(conn, id)
	_, frames := env.resume(id)
	wantUnfinished(t, frames, nil)
	if summary := summaryOf(t, frames); len(summary) != 1 {
		t.Fatalf("summary = %+v, want the answered question only", summary)
	}
}

// [F1224-789] Only an outcome that no page was told leaves the question behind.
func TestPresenceSession_UnfinishedOnlyWhenUntold(t *testing.T) {
	failed := func(code string) runtime.Run {
		return runtime.Run{ID: uuid.New(), Status: runtime.StatusFailed, ErrorCode: code}
	}
	for name, tc := range map[string]struct {
		run    runtime.Run
		do     func(e *testEnv, conn *websocket.Conn, id string, h *held)
		want   map[string]any
		groups int
	}{
		"failed after the page left":   {run: failed("model_error"), want: textOnly("q")},
		"refused after the page left":  {run: failed("model_refused")},
		"answered after the page left": {run: completedRun("a", 1), groups: 1},
		"failed in front of the page": {run: failed("model_error"), do: func(e *testEnv, conn *websocket.Conn, id string, h *held) {
			startRun(e.t, conn, h, func() { sendText(e.t, conn, "q") })
			h.release <- struct{}{}
			for f := readFrame(e.t, conn); f.state() != StateReady; f = readFrame(e.t, conn) {
			}
			e.leave(conn, id)
		}},
		"stopped by the user": {run: failed("model_error"), do: func(e *testEnv, conn *websocket.Conn, id string, h *held) {
			startRun(e.t, conn, h, func() { sendText(e.t, conn, "q") })
			stopDeaf(e.t, conn, h, false)
			e.leave(conn, id)
		}},
		"stopped, then the page left": {run: failed("model_error"), do: func(e *testEnv, conn *websocket.Conn, id string, h *held) {
			startRun(e.t, conn, h, func() { sendText(e.t, conn, "q") })
			sendInterrupt(e.t, conn)
			await(e.t, h.cancelled, "the run context to end")
			_ = conn.Close()
			h.release <- struct{}{}
			e.leave(conn, id)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHeld()
			env := newEnv(t, Config{Store: newStore(t), Starter: &scripted{
				fn: func(ctx context.Context, _ int) (runtime.Run, error) { return h.deaf(ctx, tc.run) },
			}})
			conn, id := env.mustConnect()
			if tc.do == nil {
				env.leaveMidRun(conn, id, h, func() { sendText(t, conn, "q") })
			} else {
				tc.do(env, conn, id, h)
			}
			_, frames := env.resume(id)
			wantUnfinished(t, frames, tc.want)
			if summary := summaryOf(t, frames); len(summary) != tc.groups {
				t.Fatalf("summary = %+v, want %d groups", summary, tc.groups)
			}
		})
	}
}

// [F1224-789] The question stays behind the groups: it takes no group's place,
// and a sentence said meanwhile goes to the last answered turn. It is stored
// redacted, with the fact that it had a picture.
func TestPresenceSummary_UnfinishedStaysLast(t *testing.T) {
	st := newStore(t)
	h := newHeld()
	env := imageEnv(t, Config{Store: st, Starter: heldImages{imageRecorder: newImageRecorder(), h: h}}, true)
	conn, id := env.chat("q1", "q2", "q3")
	picture := env.upload(jpegOf(t, 8, 8))
	env.leaveMidRun(conn, id, h, func() {
		sendImageText(t, conn, "what is this? password="+fakeKey, picture)
	})
	env.hub.AppendHistory(uuid.MustParse(id), "Approved.")

	got, _ := row(t, st, id)
	want := []store.Turn{
		{User: "q1", Assistant: "a1"},
		{User: "q2", Assistant: "a2"},
		{User: "q3", Assistant: "a3", Notes: []string{"Approved."}},
	}
	if len(got.Turns) != 4 || !reflect.DeepEqual(got.Turns[:3], want) {
		t.Fatalf("groups = %+v, want %+v and the question", got.Turns, want)
	}
	last := got.Turns[3]
	if !last.Unfinished || !last.Image || last.Notes != nil || !strings.HasPrefix(last.User, "what is this? ") {
		t.Fatalf("last = %+v, want the unfinished question", last)
	}
	noKeyWithin(t, got.Turns, maxTextRunes)

	// A refused message leaves it alone: the next write still has it.
	for range 2 {
		again, frames := env.resume(id)
		wantUnfinished(t, frames, map[string]any{"text": last.User, "image": true})
		if summary := summaryOf(t, frames); len(summary) != 3 {
			t.Fatalf("summary = %+v, want the three answered turns", summary)
		}
		sendText(t, again, "  ")
		wantResult(t, readFrame(t, again), map[string]any{"status": "rejected", "error_code": "invalid_text"})
		env.hub.AppendHistory(uuid.MustParse(id), "Approved.")
		env.leave(again, id)
	}
}
