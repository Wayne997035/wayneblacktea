package presence

// A question that got no answer stays in the history of the conversation, marked
// as unanswered with a fixed code.

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// failedMsg is how the model reads a question that got no answer. The sentence
// is written out here on purpose: the test must not follow the product's text.
func failedMsg(code, question string) runtime.ChatMessage {
	return userMsg(fmt.Sprintf("(This message got no answer: the reply failed with code %s. "+
		"If the user asks to try again, this is the message to answer.) ", code) + question)
}

// [F1224-720] An unanswered question is one user message that says so, and says
// it had a picture when it did.
func TestHistory_FailedQuestionWithPicture(t *testing.T) {
	s := newSession()
	s.run = &runHandle{image: uuid.New()}
	s.appendFailedLocked("q", "model_error")

	got := flattenHistory(s.history)
	if want := []runtime.ChatMessage{failedMsg("model_error", imageNote+"q")}; !slices.Equal(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}
}

// step changes a history the way the session does.
type step func(*Session)

func fails(q, code string) step { return func(s *Session) { s.appendFailedLocked(q, code) } }

func errs(q string) step { return fails(q, "model_error") }

func answers(q, a string) step {
	return func(s *Session) { s.appendTurnLocked(q, answerVersion{text: a}) }
}

func says(note string) step { return func(s *Session) { s.appendNoteLocked(note) } }

// withPicture runs do as a run that was given a picture.
func withPicture(do step) step {
	return func(s *Session) {
		s.run = &runHandle{image: uuid.New()}
		do(s)
		s.run = nil
	}
}

// [F1224-721] What stays of the unanswered questions.
func TestHistory_FailedQuestionsKept(t *testing.T) {
	lost := func(q string) runtime.ChatMessage { return failedMsg("model_error", q) }
	cases := []struct {
		name  string
		steps []step
		want  []runtime.ChatMessage
	}{
		{
			"five in a row keep the first and the newest two",
			[]step{errs("q1"), errs("q2"), errs("q3"), errs("q4"), errs("q5")},
			[]runtime.ChatMessage{lost("q1"), lost("q4"), lost("q5")},
		},
		{
			"an answered turn starts the count again",
			[]step{errs("q1"), errs("q2"), errs("q3"), answers("q4", "a4"), errs("q5")},
			[]runtime.ChatMessage{lost("q1"), lost("q2"), lost("q3"), userMsg("q4"), botMsg("a4"), lost("q5")},
		},
		{
			"a sentence of the server starts the count again",
			[]step{errs("q1"), errs("q2"), errs("q3"), says("Approved."), errs("q4")},
			[]runtime.ChatMessage{lost("q1"), lost("q2"), lost("q3"), botMsg("Approved."), lost("q4")},
		},
		{
			"a refusal is not kept and drops the one before it",
			[]step{errs("q"), fails("again", "model_refused")},
			nil,
		},
		{
			"a refusal drops every unanswered question",
			[]step{errs("q1"), answers("q2", "a2"), errs("q3"), fails("again", "model_refused")},
			[]runtime.ChatMessage{userMsg("q2"), botMsg("a2")},
		},
		{ // [F1224-722] from here to the end: one question is never kept twice
			"the same question again, spaces aside",
			[]step{errs("q"), errs("again"), errs(" again ")},
			[]runtime.ChatMessage{lost("q"), lost(" again ")},
		},
		{
			"answered at once",
			[]step{errs("q"), answers("q", "a")},
			[]runtime.ChatMessage{userMsg("q"), botMsg("a")},
		},
		{
			"a later one answered",
			[]step{errs("q"), errs("again"), answers("again", "a")},
			[]runtime.ChatMessage{lost("q"), userMsg("again"), botMsg("a")},
		},
		{
			"the same words with a picture are another question",
			[]step{errs("q"), withPicture(answers("q", "a"))},
			[]runtime.ChatMessage{lost("q"), userMsg(imageNote + "q"), botMsg("a")},
		},
		{
			"the first of a row keeps its place and takes the new code",
			[]step{errs("q"), errs("again"), fails("q", "runtime_error"), errs("retry"), errs("once more")},
			[]runtime.ChatMessage{failedMsg("runtime_error", "q"), lost("retry"), lost("once more")},
		},
		{
			"from before an answered turn it moves to the end",
			[]step{errs("q"), answers("x", "a"), errs("q")},
			[]runtime.ChatMessage{userMsg("x"), botMsg("a"), lost("q")},
		},
		{
			"from before a sentence of the server it moves to the end",
			[]step{errs("q"), says("Approved."), errs("q")},
			[]runtime.ChatMessage{botMsg("Approved."), lost("q")},
		},
		{
			"only two codes are written",
			[]step{fails("q1", "provider_said_so"), fails("q2", "")},
			[]runtime.ChatMessage{failedMsg("runtime_error", "q1"), failedMsg("runtime_error", "q2")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession()
			for _, do := range tc.steps {
				do(s)
			}
			if got := flattenHistory(s.history); !slices.Equal(got, tc.want) {
				t.Fatalf("history = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// [F1224-723] An unanswered question is in neither the stored row, the
// context.updated of a resume, nor the history of a resumed conversation.
func TestPresenceSummary_LeavesOutFailedQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presence.db")
	st := openStore(t, path)
	before := newEnv(t, Config{Store: st, Starter: &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		if n == 2 {
			return completedRun("a2", 1), nil
		}
		return runtime.Run{Status: runtime.StatusFailed, ErrorCode: "model_error"}, nil
	}}})
	conn, id := before.chat("q1")
	if got, ok := row(t, st, id); !ok || len(got.Turns) != 0 {
		t.Fatalf("row after a failed question = %v %+v, want no group", ok, got.Turns)
	}

	ask(t, conn, "q2")
	ask(t, conn, "q3")
	before.hub.AppendHistory(uuid.MustParse(id), "Approved.")
	got, _ := row(t, st, id)
	if len(got.Turns) != 1 || got.Turns[0].User != "q2" || got.Turns[0].Assistant != "a2" ||
		!slices.Equal(got.Turns[0].Notes, []string{"Approved."}) {
		t.Fatalf("row = %+v, want one group: q2 with the sentence", got.Turns)
	}
	before.leave(conn, id)

	after := recording("b")
	env := newEnv(t, Config{Store: openStore(t, path), Starter: after})
	conn, frames := env.resume(id)
	if summary := summaryOf(t, frames); len(summary) != 1 {
		t.Fatalf("context.updated summary = %+v, want one group", summary)
	}
	ask(t, conn, "q4")
	wantHistory(t, after.history(1), userMsg("q2"), botMsg("a2"), botMsg("Approved."))
}

// [F1224-724] Re-answering a "try again" shows the stronger model what was to be
// tried again, and nothing that failed later.
func TestSession_Retry_SeesFailedQuestion(t *testing.T) {
	normal := &recorder{fn: func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
		if n == 2 {
			return completedRun("a2", 1), nil
		}
		return runtime.Run{Status: runtime.StatusFailed, ErrorCode: "model_error"}, nil
	}}
	strong := &recorder{fn: answersWith("s", "claude-sonnet-5-6")}
	env := newEnv(t, Config{Starter: normal, Retry: strong})
	conn, _ := env.mustConnect()
	ask(t, conn, "q1")
	id := ask(t, conn, "try again").str("turn_id")
	ask(t, conn, "q3")

	wantResult(t, retryTurn(t, conn, id), map[string]any{"version": 2, "text": "s1"})
	wantHistory(t, strong.history(1), failedMsg("model_error", "q1"))
}
