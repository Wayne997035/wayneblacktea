package presence

import (
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

func userMsg(s string) runtime.ChatMessage { return runtime.ChatMessage{Role: "user", Content: s} }

func botMsg(s string) runtime.ChatMessage {
	return runtime.ChatMessage{Role: "assistant", Content: s}
}

// sessionWithTurn holds one turn Q/A1 that was re-answered with a2.
func sessionWithTurn(a2 answerVersion) (*Session, uuid.UUID) {
	s := newSession()
	id := s.appendTurnLocked("Q", answerVersion{text: "A1"})
	s.addVersionLocked(id, a2)
	return s, id
}

// [F1224-350] The history follows the version on screen.
func TestHistory_FollowsSelectedVersion(t *testing.T) {
	s, id := sessionWithTurn(answerVersion{text: "A2"})
	if got, want := flattenHistory(s.history), []runtime.ChatMessage{userMsg("Q"), botMsg("A2")}; !slices.Equal(got, want) {
		t.Fatalf("history after a re-answer = %+v, want %+v", got, want)
	}
	s.selectVersionLocked(id, 1)
	if got, want := flattenHistory(s.history), []runtime.ChatMessage{userMsg("Q"), botMsg("A1")}; !slices.Equal(got, want) {
		t.Fatalf("history after selecting version 1 = %+v, want %+v", got, want)
	}
}

// [F1224-350] A proposal stays in the history whichever version is selected, so
// the next turn does not propose the same thing again.
func TestHistory_PinsProposalSentence(t *testing.T) {
	const proposed = "I have proposed it."
	s, id := sessionWithTurn(answerVersion{text: proposed, proposal: true})
	if got, want := flattenHistory(s.history), []runtime.ChatMessage{userMsg("Q"), botMsg(proposed)}; !slices.Equal(got, want) {
		t.Fatalf("history with version 2 selected = %+v, want %+v", got, want)
	}
	s.selectVersionLocked(id, 1)
	want := []runtime.ChatMessage{userMsg("Q"), botMsg("A1"), botMsg(proposed)}
	if got := flattenHistory(s.history); !slices.Equal(got, want) {
		t.Fatalf("history with version 1 selected = %+v, want %+v", got, want)
	}
}

// [F1224-350] Only the newest MaxHistoryTurns turns and the notes between them
// are kept.
func TestHistory_BoundsEntries(t *testing.T) {
	s := newSession()
	var ids []uuid.UUID
	const turns = 30
	for i := 1; i <= turns; i++ {
		ids = append(ids, s.appendTurnLocked(fmt.Sprintf("q%d", i), answerVersion{text: fmt.Sprintf("a%d", i)}))
		s.appendNoteLocked(fmt.Sprintf("n%d", i))
	}
	var questions, notes []string
	for _, e := range s.history {
		if e.isTurn() {
			questions = append(questions, e.question)
		} else {
			notes = append(notes, e.note)
		}
	}
	if len(questions) != MaxHistoryTurns || questions[0] != "q6" || questions[len(questions)-1] != "q30" {
		t.Fatalf("kept turns = %v, want q6..q30", questions)
	}
	if len(notes) != MaxHistoryTurns || notes[0] != "n6" || notes[len(notes)-1] != "n30" {
		t.Fatalf("kept notes = %v, want n6..n30", notes)
	}
	if s.turnIndexLocked(ids[4]) >= 0 || s.turnIndexLocked(ids[5]) != 0 {
		t.Fatalf("turn 5 must be gone and turn 6 first")
	}
	if got := flattenHistory(s.history); len(got) != runtime.MaxHistoryMessages || got[len(got)-1] != botMsg("n30") {
		t.Fatalf("flattened = %+v", got)
	}
}
