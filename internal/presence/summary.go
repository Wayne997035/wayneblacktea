package presence

// The short summary of a conversation that is stored and restored. Everything
// here is a pure function of the history: nothing is read or written.

import (
	"slices"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
)

// Limits of the summary. [F1224-420]
const (
	summaryGroups         = 3
	summaryNotes          = 4
	summaryUserRunes      = 200
	summaryAssistantRunes = 400
	summaryProposalRunes  = 400
	summaryNoteRunes      = 400

	// cleanPasses bounds the search for a form that cleaning leaves unchanged.
	cleanPasses = 4
)

// clean redacts s and then clips it, in that order: clipping first could cut a
// credential in half and leave a part no pattern recognises. The result is one
// that cleaning again leaves alone, so a summary that is restored and derived
// again does not keep shrinking; text that never settles is dropped.
// [F1224-420]
func clean(s string, maxRunes int) string {
	out := safetext.ClipSafe(trace.Sanitize(s), maxRunes)
	for range cleanPasses {
		next := safetext.ClipSafe(trace.Sanitize(out), maxRunes)
		if next == out {
			return out
		}
		out = next
	}
	return ""
}

// summarize derives what is stored from the history: one group per turn with
// the notes that follow it, then lateNotes on the last group, the newest
// summaryGroups of them. Only the selected answer is kept, and a question that
// got no answer is left out. [F1224-420] [F1224-427]
func summarize(history []historyEntry, lateNotes []string) []store.Turn {
	var out []store.Turn
	for _, e := range history {
		if e.failed != "" { // kept in memory only [F1224-723]
			continue
		}
		if e.isTurn() {
			out = append(out, turnSummary(e))
			continue
		}
		out = addNote(out, e.note)
	}
	for _, n := range lateNotes {
		out = addNote(out, n)
	}
	return finishSummary(out)
}

// mergeNote adds one sentence to a stored summary, by the same rules as
// summarize: it is redacted and clipped, never appended as written. It is for a
// session that is not in memory, so there is no history to derive from.
// [F1224-425]
func mergeNote(turns []store.Turn, note string) []store.Turn {
	turns, unfinished := splitUnfinished(turns)
	return withUnfinished(finishSummary(addNote(slices.Clone(turns), note)), unfinished)
}

// unfinishedTurn is the stored form of a question that has no answer yet: whole,
// not cut to summaryUserRunes, because it can be sent again. It is nil when
// nothing of the text can be kept. [F1224-789]
func unfinishedTurn(question string, hasImage bool) *store.Turn {
	text := clean(question, maxTextRunes)
	if text == "" {
		return nil
	}
	return &store.Turn{User: text, Image: hasImage, Unfinished: true}
}

// withUnfinished puts the unfinished question, if any, behind the groups of a
// summary: it takes no group's place and gets no notes. [F1224-789]
func withUnfinished(turns []store.Turn, unfinished *store.Turn) []store.Turn {
	if unfinished == nil {
		return turns
	}
	return append(turns, *unfinished)
}

// splitUnfinished undoes withUnfinished. [F1224-789]
func splitUnfinished(turns []store.Turn) ([]store.Turn, *store.Turn) {
	n := len(turns) - 1
	if n < 0 || !turns[n].Unfinished {
		return turns, nil
	}
	last := turns[n]
	return turns[:n], &last
}

// turnSummary is the group of one turn, not yet redacted. The assistant text is
// empty when the selected answer is the proposal; the proposal sentence is kept
// whichever answer is selected. [F1224-427]
func turnSummary(e historyEntry) store.Turn {
	t := store.Turn{User: e.question, Proposal: e.pinned, Image: e.hasImage} // [F1224-536]
	if v := e.versions[e.selected-1]; !v.proposal {
		t.Assistant = v.text
	}
	if i := slices.IndexFunc(e.versions, func(v answerVersion) bool { return v.proposal }); i >= 0 {
		t.Proposal = e.versions[i].text
	}
	return t
}

// addNote puts note on the last group, making an empty group when there is none.
func addNote(turns []store.Turn, note string) []store.Turn {
	if len(turns) == 0 {
		turns = append(turns, store.Turn{})
	}
	last := &turns[len(turns)-1]
	last.Notes = append(slices.Clip(last.Notes), note)
	return turns
}

// finishSummary applies the limits to turns, which it owns.
func finishSummary(turns []store.Turn) []store.Turn {
	if n := len(turns); n > summaryGroups {
		turns = turns[n-summaryGroups:]
	}
	for i := range turns {
		t := &turns[i]
		t.User = clean(t.User, summaryUserRunes)
		t.Assistant = clean(t.Assistant, summaryAssistantRunes)
		t.Proposal = clean(t.Proposal, summaryProposalRunes)
		notes := t.Notes
		if n := len(notes); n > summaryNotes {
			notes = notes[n-summaryNotes:]
		}
		t.Notes = nil
		for _, note := range notes {
			if c := clean(note, summaryNoteRunes); c != "" {
				t.Notes = append(t.Notes, c)
			}
		}
	}
	return turns
}

// restoreHistory turns a stored summary back into history entries. A restored
// turn gets an id that lives only in memory and is never sent to the client,
// and it cannot be re-answered. The unfinished question comes back as one that
// got no answer. [F1224-422] [F1224-427] [F1224-789]
func restoreHistory(turns []store.Turn) []historyEntry {
	var out []historyEntry
	for _, t := range turns {
		if t.Unfinished {
			out = append(out, historyEntry{question: t.User, failed: errCodeRuntimeErr, hasImage: t.Image})
			continue
		}
		if t.User != "" || t.Assistant != "" || t.Proposal != "" {
			out = append(out, historyEntry{
				turnID: uuid.New(), question: t.User, versions: []answerVersion{{text: t.Assistant}},
				selected: 1, restored: true, pinned: t.Proposal, hasImage: t.Image,
			})
		}
		for _, n := range t.Notes {
			out = append(out, historyEntry{note: n})
		}
	}
	return out
}
