package presence

// A question that got no answer stays in the history of the conversation, marked
// as unanswered with a fixed code.

import (
	"fmt"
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
