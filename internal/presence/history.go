package presence

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// answerVersion is one answer to a turn. proposal says it ended with a write
// waiting for the user.
type answerVersion struct {
	text     string
	proposal bool
}

// historyEntry is a turn (turnID set: a question with one or two answers), a
// question that got no answer (failed set), or a note (a sentence the server
// added through the Hub). The list of
// entries is the only copy of the conversation; what a model reads is flattened
// from it. [F1224-350]
type historyEntry struct {
	turnID   uuid.UUID
	question string
	versions []answerVersion
	selected int // 1-based index into versions

	note string

	// failed is the fixed code of a question that got no answer, "" for every
	// other entry. Such an entry has no turnID and no answer, so it can be
	// neither re-answered nor selected. [F1224-720]
	failed string

	// hasImage says the question carried a picture; imageID names it, uuid.Nil
	// on a restored turn. [F1224-535] [F1224-536]
	hasImage bool
	imageID  uuid.UUID

	// restored marks a turn rebuilt from a stored summary. [F1224-427]
	// pinned is a proposal sentence no version holds: that of a restored turn,
	// or of a re-answer the user stopped. A turn with one cannot be
	// re-answered. [F1224-500]
	restored bool
	pinned   string
}

func (e historyEntry) isTurn() bool { return e.turnID != uuid.Nil }

func (e historyEntry) hasProposal() bool {
	return e.pinned != "" || slices.ContainsFunc(e.versions, func(v answerVersion) bool { return v.proposal })
}

// imageNote precedes a question that had a picture: the model no longer gets
// it, and must not answer as if it did. [F1224-536]
const imageNote = "(This message had an image you can no longer see. " +
	"If the answer depends on it, ask for it again.) "

// failedNote precedes a question the model never answered; %s is the code. It
// comes first so that cutting a long question does not lose it. [F1224-720]
const failedNote = "(This message got no answer: the reply failed with code %s. " +
	"If the user asks to try again, this is the message to answer.) "

// The failure codes of internal/runtime that are treated on their own; every
// other one is recorded as errCodeRuntimeErr. [F1224-721]
const (
	codeModelError   = "model_error"
	codeModelRefused = "model_refused"
)

// maxFailedInRow bounds the unanswered questions that follow one another.
// [F1224-721]
const maxFailedInRow = 3

// flattenHistory is the conversation as a model reads it: each question with
// the selected answer, then any proposal made by the other answer, and the
// unanswered questions and notes in place; the newest runtime.MaxHistoryMessages. The result is a new
// slice, nil when empty. [F1224-350]
func flattenHistory(entries []historyEntry) []runtime.ChatMessage {
	var out []runtime.ChatMessage
	say := func(role, content string) {
		out = append(out, runtime.ChatMessage{Role: role, Content: content})
	}
	for _, e := range entries {
		if e.failed != "" { // [F1224-720]
			question := e.question
			if e.hasImage {
				question = imageNote + question
			}
			say("user", fmt.Sprintf(failedNote, e.failed)+question)
			continue
		}
		if !e.isTurn() {
			say("assistant", e.note)
			continue
		}
		// A restored turn may have no question or answer text left; an empty
		// message is not sent.
		if !e.restored || e.question != "" {
			question := e.question
			if e.hasImage {
				question = imageNote + question
			}
			say("user", question)
		}
		if answer := e.versions[e.selected-1].text; !e.restored || answer != "" {
			say("assistant", answer)
		}
		for i, v := range e.versions {
			if v.proposal && i != e.selected-1 {
				say("assistant", v.text)
			}
		}
		if e.pinned != "" {
			say("assistant", e.pinned)
		}
	}
	if n := len(out); n > runtime.MaxHistoryMessages {
		out = slices.Clone(out[n-runtime.MaxHistoryMessages:])
	}
	return out
}

// appendTurnLocked records a completed turn and returns its id. Entries older
// than the newest MaxHistoryTurns turns are dropped. The turn takes the
// picture of the run in progress. Caller holds s.mu.
func (s *Session) appendTurnLocked(question string, answer answerVersion) uuid.UUID {
	id := uuid.New()
	entry := historyEntry{turnID: id, question: question, versions: []answerVersion{answer}, selected: 1}
	if s.run != nil && s.run.image != uuid.Nil { // [F1224-535]
		entry.hasImage, entry.imageID = true, s.run.image
	}
	s.dropFailedLocked(question, entry.hasImage) // answered now [F1224-722]
	s.history = append(s.history, entry)
	turns := 0
	for i := len(s.history) - 1; i >= 0; i-- {
		if !s.history[i].isTurn() {
			continue
		}
		if turns++; turns == MaxHistoryTurns {
			s.history = slices.Clone(s.history[i:])
			break
		}
	}
	return id
}

// appendFailedLocked records a question whose run failed with code. It takes
// the picture flag of the run in progress. Caller holds s.mu. [F1224-720]
//
// A refused question is not kept, and it takes every other unanswered one with
// it: refused content left in the history gets the later requests refused too,
// and the refused request carried them. Of several in a row the first, which is
// the real question, and the newest ones stay. [F1224-721]
func (s *Session) appendFailedLocked(question, code string) {
	if code == codeModelRefused {
		s.history = slices.DeleteFunc(s.history, func(e historyEntry) bool { return e.failed != "" })
		return
	}
	if code != codeModelError {
		code = errCodeRuntimeErr
	}
	hasImage := s.run != nil && s.run.image != uuid.Nil
	// The same question is kept once. As the first of the unanswered ones at the
	// end it stays where it is: a resend would otherwise move it behind a "try
	// again" and let the limit drop it. Anywhere else it moves to the end, as
	// the question that just failed. [F1224-722]
	if at := s.failedStartLocked(); at < len(s.history) && s.history[at].sameFailed(question, hasImage) {
		s.history[at].failed = code
		return
	}
	s.dropFailedLocked(question, hasImage)
	s.history = append(s.history, historyEntry{question: question, failed: code, hasImage: hasImage})
	start := s.failedStartLocked()
	if len(s.history)-start > maxFailedInRow {
		s.history = slices.Delete(s.history, start+1, len(s.history)-(maxFailedInRow-1))
	}
}

// sameFailed reports whether e is that question, unanswered: the same words,
// leading and trailing space aside, with a picture or without one alike.
// [F1224-722]
func (e historyEntry) sameFailed(question string, hasImage bool) bool {
	return e.failed != "" && e.hasImage == hasImage && strings.TrimSpace(e.question) == strings.TrimSpace(question)
}

// dropFailedLocked removes that question from the unanswered ones. Caller holds
// s.mu. [F1224-722]
func (s *Session) dropFailedLocked(question string, hasImage bool) {
	s.history = slices.DeleteFunc(s.history, func(e historyEntry) bool { return e.sameFailed(question, hasImage) })
}

// failedStartLocked is where the unanswered questions at the end of the history
// begin, len(s.history) when it does not end with one. [F1224-721]
func (s *Session) failedStartLocked() int {
	at := len(s.history)
	for at > 0 && s.history[at-1].failed != "" {
		at--
	}
	return at
}

// appendNoteLocked records a sentence the server said. Caller holds s.mu.
func (s *Session) appendNoteLocked(text string) {
	s.history = append(s.history, historyEntry{note: text})
}

// turnIndexLocked is the position of turn id in s.history, or -1.
func (s *Session) turnIndexLocked(id uuid.UUID) int {
	if id == uuid.Nil {
		return -1
	}
	return slices.IndexFunc(s.history, func(e historyEntry) bool { return e.turnID == id })
}

// retryIndexLocked is the position of turn id when it may be re-answered: one
// of the newest MaxReanswerTurns turns, with one answer, and with no proposal
// at or after it (asking again could propose the same thing twice). [F1224-352]
func (s *Session) retryIndexLocked(id uuid.UUID) (int, bool) {
	at := s.turnIndexLocked(id)
	if at < 0 || s.history[at].restored || len(s.history[at].versions) != 1 {
		return 0, false
	}
	newer := 0
	for _, e := range s.history[at:] {
		if !e.isTurn() {
			continue
		}
		if e.hasProposal() {
			return 0, false
		}
		newer++
	}
	return at, newer <= MaxReanswerTurns
}

// addVersionLocked stores a second answer for turn id and selects it. It
// reports false when the turn is gone or already has two. [F1224-353]
func (s *Session) addVersionLocked(id uuid.UUID, answer answerVersion) bool {
	at := s.turnIndexLocked(id)
	if at < 0 || len(s.history[at].versions) != 1 {
		return false
	}
	e := &s.history[at]
	e.versions = append(e.versions, answer)
	e.selected = len(e.versions)
	return true
}

// selectVersionLocked picks the answer of turn id that the user is looking at.
// An unknown turn or version changes nothing. [F1224-350]
func (s *Session) selectVersionLocked(id uuid.UUID, version int) {
	at := s.turnIndexLocked(id)
	if at < 0 || version < 1 || version > len(s.history[at].versions) {
		return
	}
	s.history[at].selected = version
}
