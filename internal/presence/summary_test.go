package presence

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/presence/store"
)

// fakeKey has the shape the redaction patterns look for; it is no real key.
const fakeKey = "sk-ant-FAKEFAKEFAKEFAKEFAKEFAKE0123456789"

// keyFragment is what must never be stored: the body of fakeKey.
const keyFragment = "FAKEFAKE"

func storedStrings(turns []store.Turn) []string {
	var out []string
	for _, t := range turns {
		out = append(out, t.User, t.Assistant, t.Proposal)
		out = append(out, t.Notes...)
	}
	return out
}

// noKeyWithin fails when any stored string holds part of fakeKey or is longer
// than max runes.
func noKeyWithin(t *testing.T, turns []store.Turn, maxRunes int) {
	t.Helper()
	for _, s := range storedStrings(turns) {
		if strings.Contains(s, "sk-ant") || strings.Contains(s, keyFragment) {
			t.Errorf("key material stored: %q", s)
		}
		if n := utf8.RuneCountInString(s); n > maxRunes {
			t.Errorf("stored string of %d runes, limit %d", n, maxRunes)
		}
	}
}

// [F1224-420] Three groups, redacted before clipped, four notes each.
func TestPresenceSummary_BoundedAndRedacted(t *testing.T) {
	s := newSession()
	long := strings.Repeat("é", 900)
	// The key straddles rune 200, so clipping first would leave half of it.
	split := strings.Repeat("x", 190) + " " + fakeKey
	s.appendTurnLocked("oldest", answerVersion{text: "gone"})
	s.appendTurnLocked(split, answerVersion{text: long + fakeKey})
	s.appendTurnLocked("zero\u200b "+fakeKey[:9]+"\u200b"+fakeKey[9:], answerVersion{text: fakeKey[:9] + "\x00" + fakeKey[9:]})
	s.appendTurnLocked(long, answerVersion{text: long, proposal: true})
	for i := 1; i <= 6; i++ {
		s.appendNoteLocked(fmt.Sprintf("n%d %s", i, long))
	}

	got := summarize(s.history, []string{"late " + fakeKey})
	if len(got) != 3 {
		t.Fatalf("groups = %d, want 3", len(got))
	}
	for _, v := range storedStrings(got) {
		if strings.Contains(v, "oldest") || v == "gone" {
			t.Errorf("the first turn was kept: %q", v)
		}
	}
	noKeyWithin(t, got, 401)
	for i, g := range got {
		if n := utf8.RuneCountInString(g.User); n > 201 {
			t.Errorf("group %d user = %d runes, limit 201", i, n)
		}
	}
	last := got[2]
	if last.Assistant != "" || last.Proposal == "" {
		t.Errorf("a selected proposal = assistant %.20q proposal %.20q", last.Assistant, last.Proposal)
	}
	if len(last.Notes) != 4 || !strings.HasPrefix(last.Notes[0], "n4 ") || !strings.HasPrefix(last.Notes[3], "late ") {
		t.Errorf("notes = %d, want the newest 4", len(last.Notes))
	}
}

// [F1224-420] What is stored, restored and summarised again does not change.
func TestPresenceSummary_RoundTripIsStable(t *testing.T) {
	long := strings.Repeat("é", 900)
	cases := map[string]func(*Session){
		"clipped": func(s *Session) {
			s.appendTurnLocked(long, answerVersion{text: long})
		},
		"note before any turn": func(s *Session) {
			s.appendNoteLocked("done " + long)
			s.appendTurnLocked("q", answerVersion{text: "a"})
		},
		"proposal not selected": func(s *Session) {
			id := s.appendTurnLocked("q", answerVersion{text: "a1"})
			s.addVersionLocked(id, answerVersion{text: "proposed", proposal: true})
			s.selectVersionLocked(id, 1)
		},
		"proposal selected": func(s *Session) {
			s.appendTurnLocked("q", answerVersion{text: "proposed", proposal: true})
		},
		"credential near the limit": func(s *Session) {
			s.appendTurnLocked(strings.Repeat("x", 185)+" password="+fakeKey, answerVersion{
				text: strings.Repeat("y", 390) + " Bearer " + fakeKey,
			})
		},
	}
	for name, fill := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSession()
			fill(s)
			first := summarize(s.history, nil)
			if len(first) == 0 {
				t.Fatal("nothing summarised")
			}
			again := first
			for range 3 {
				again = summarize(restoreHistory(again), nil)
			}
			if !reflect.DeepEqual(first, again) {
				t.Fatalf("after restoring:\n got %+v\nwant %+v", again, first)
			}
		})
	}
}
