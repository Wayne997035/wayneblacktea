package safetext_test

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

func TestClipRunes(t *testing.T) {
	// [F1204-05]
	long := strings.Repeat("字", 20100)
	tests := []struct {
		name      string
		in        string
		max       int
		want      string
		wantRunes int // 0 = compare want only
	}{
		{name: "shortened with marker", in: "héllo", max: 3, want: "hél…"},
		{name: "exactly at cap is untouched", in: "abc", max: 3, want: "abc"},
		{name: "empty stays empty", in: "", max: 3, want: ""},
		{name: "CJK over cap", in: long, max: 20000, wantRunes: 20001},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := safetext.ClipRunes(tc.in, tc.max)
			if tc.wantRunes > 0 {
				if n := utf8.RuneCountInString(got); n != tc.wantRunes {
					t.Fatalf("rune count = %d, want %d", n, tc.wantRunes)
				}
				if !strings.HasSuffix(got, "…") {
					t.Fatalf("missing literal truncation marker suffix")
				}
			} else if got != tc.want {
				t.Fatalf("ClipRunes(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
		})
	}
}

func TestClipSafe_HardBoundAfterNeutralising(t *testing.T) {
	// [F1204-05]
	if utf8.RuneCountInString(safetext.BoundaryMarkerPlaceholder) <= utf8.RuneCountInString(safetext.ArchSnapshotMarkerEnd) {
		t.Fatalf("premise broken: placeholder must be longer than ArchSnapshotMarkerEnd")
	}
	in := strings.Repeat(safetext.ArchSnapshotMarkerEnd, 2000)
	got := safetext.ClipSafe(in, 20000)
	if n := utf8.RuneCountInString(got); n != 20001 {
		t.Fatalf("rune count = %d, want 20001 (cap + marker)", n)
	}
	for _, m := range safetext.BoundaryMarkers() {
		if strings.Contains(got, m) {
			t.Fatalf("result still contains boundary marker %q", m)
		}
	}
}

// [PR230 QA-R2-02] A marker straddling the clip point used to be cut into a
// fragment the literal-match neutraliser cannot see ("=== END ST…"). Only
// clipped results are touched, and only fragments of 4+ runes.
func TestClipSafe_DropsMarkerFragmentAtClipPoint(t *testing.T) {
	const capRunes = 200
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			"end marker straddles", strings.Repeat("a", 190) + safetext.StoredContextMarkerEnd + "zzz",
			strings.Repeat("a", 190) + safetext.ClipMarker,
		},
		{
			"start marker straddles", strings.Repeat("b", 180) + safetext.StoredContextMarkerStart,
			strings.Repeat("b", 180) + safetext.ClipMarker,
		},
		{
			"stored-data notice straddles", strings.Repeat("c", 195) + safetext.StoredDataNotice,
			strings.Repeat("c", 195) + safetext.ClipMarker,
		},
		{"unclipped text ending in a fragment is left alone", "note: === END P", "note: === END P"},
		{
			"fragment shorter than 4 runes is kept", strings.Repeat("d", 198) + "==zzzz",
			strings.Repeat("d", 198) + "==" + safetext.ClipMarker,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := safetext.ClipSafe(tc.in, capRunes)
			if got != tc.want {
				t.Fatalf("ClipSafe tail = %q, want %q", tail(got), tail(tc.want))
			}
		})
	}
}

func tail(s string) string {
	r := []rune(s)
	if len(r) <= 24 {
		return s
	}
	return "…" + string(r[len(r)-24:])
}

func TestClipSafe_NeutralisesShortField(t *testing.T) {
	// [F1204-05]
	in := "x " + safetext.StoredContextMarkerEnd + " y"
	got := safetext.ClipSafe(in, 20000)
	if strings.Contains(got, safetext.StoredContextMarkerEnd) {
		t.Fatalf("marker survived: %q", got)
	}
	if !strings.Contains(got, safetext.BoundaryMarkerPlaceholder) {
		t.Fatalf("placeholder missing: %q", got)
	}
}

func TestClipSafeSlice(t *testing.T) {
	// [F1204-05]
	if got := safetext.ClipSafeSlice(nil, 3); got != nil {
		t.Fatalf("nil in must give nil out, got %#v", got)
	}
	empty := safetext.ClipSafeSlice([]string{}, 3)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty in must give non-nil empty out, got %#v", empty)
	}
	got := safetext.ClipSafeSlice([]string{"héllo", "x"}, 3)
	want := []string{"hél…", "x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}
