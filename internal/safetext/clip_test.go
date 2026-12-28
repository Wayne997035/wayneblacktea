package safetext_test

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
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
		// [F1224-655] a negative cap counts as 0.
		{name: "negative cap", in: "abc", max: -1, want: "…"},
		{name: "zero cap", in: "abc", max: 0, want: "…"},
		{name: "negative cap on empty", in: "", max: -1, want: ""},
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

// p230bRefDropKind classifies what the reference dropMarkerFragment did.
type p230bRefDropKind int

const (
	p230bKindNone    p230bRefDropKind = iota // not a fragment case at all
	p230bKindDropped                         // a 4+ rune marker opening was removed
	p230bKindKept3                           // a 3-rune "===" tail was kept
)

// p230bRefDropMarkerFragment is the rune-based dropMarkerFragment copied
// verbatim from master db0b71b. [F1213-08] It is the oracle the allocation-free
// rewrite must match byte for byte.
func p230bRefDropMarkerFragment(clipped string) (string, p230bRefDropKind) {
	body, ok := strings.CutSuffix(clipped, safetext.ClipMarker)
	if !ok {
		return clipped, p230bKindNone
	}
	r := []rune(body)
	longest := 0
	for _, m := range safetext.BoundaryMarkers() {
		mr := []rune(m)
		for k := min(len(mr)-1, len(r)); k > longest && k >= 4; k-- {
			if string(r[len(r)-k:]) == string(mr[:k]) {
				longest = k
				break
			}
		}
	}
	if longest == 0 {
		if strings.HasSuffix(body, "===") {
			return clipped, p230bKindKept3
		}
		return clipped, p230bKindNone
	}
	return string(r[:len(r)-longest]) + safetext.ClipMarker, p230bKindDropped
}

// p230bRefClipSafe re-implements ClipSafe on top of the public pieces and the
// reference dropMarkerFragment.
func p230bRefClipSafe(s string, maxRunes int) (string, p230bRefDropKind) {
	first := safetext.ClipRunes(s, maxRunes)
	neutral := safetext.NeutralizeBoundaryMarkers(first)
	out := safetext.ClipRunes(neutral, maxRunes)
	if first == s && out == neutral {
		return out, p230bKindNone
	}
	return p230bRefDropMarkerFragment(out)
}

// p230bRng is a fixed-seed splitmix64 generator. math/rand is on the repo's
// depguard deny list, and the corpus only needs to be reproducible.
type p230bRng struct{ state uint64 }

func (r *p230bRng) intn(n int) int {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	z ^= z >> 31
	return int(z % uint64(n)) //nolint:gosec // G115: n is a small positive constant, no overflow
}

// [F1213-08] The suffix-comparison rewrite must give the same bytes as the old
// rune-slice implementation for every input, including the multi-byte "—" in
// StoredDataNotice. The corpus must hit all three outcomes or the test could
// pass on an easy set.
func TestClipSafe_MatchesReferenceImplementation(t *testing.T) {
	rng := &p230bRng{state: 1}
	fillers := []string{"a", "b", "字", "x y", "測試", "=", "== ", "…"}
	caps := []int{5, 20, 200}
	markers := safetext.BoundaryMarkers()
	var dropped, kept3, none int
	for i := 0; i < 20000; i++ {
		var sb strings.Builder
		for n := rng.intn(60); n > 0; n-- {
			sb.WriteString(fillers[rng.intn(len(fillers))])
		}
		if rng.intn(4) != 0 {
			mr := []rune(markers[rng.intn(len(markers))])
			sb.WriteString(string(mr[:1+rng.intn(len(mr)-1)]))
		}
		switch rng.intn(3) {
		case 0:
			sb.WriteString(safetext.ClipMarker)
		case 1:
			sb.WriteString(strings.Repeat("z", rng.intn(40)))
		}
		in := sb.String()
		c := caps[rng.intn(len(caps))]
		want, kind := p230bRefClipSafe(in, c)
		switch kind {
		case p230bKindDropped:
			dropped++
		case p230bKindKept3:
			kept3++
		case p230bKindNone:
			none++
		}
		if got := safetext.ClipSafe(in, c); got != want {
			t.Fatalf("case %d ClipSafe(%q, %d) = %q, reference %q", i, in, c, got, want)
		}
	}
	if dropped == 0 || kept3 == 0 || none == 0 {
		t.Fatalf("corpus too easy: dropped=%d kept3=%d none=%d, each must be > 0", dropped, kept3, none)
	}
}

// [F1213-08] The random corpus rarely builds a long opening, so walk every
// marker at every opening length, clipped right after it, and compare with the
// reference. The last drop per marker must happen at its full length minus one.
func TestClipSafe_MatchesReferenceOnEveryMarkerPrefix(t *testing.T) {
	const lead = "字字"
	for _, m := range safetext.BoundaryMarkers() {
		mr := []rune(m)
		longestDropped := 0
		for k := 1; k < len(mr); k++ {
			in := lead + string(mr[:k]) + "zz"
			limit := len([]rune(lead)) + k // the clip glyph is added on top of the limit
			want, kind := p230bRefClipSafe(in, limit)
			if got := safetext.ClipSafe(in, limit); got != want {
				t.Fatalf("marker %q opening %d: ClipSafe = %q, reference %q", m, k, got, want)
			}
			if kind == p230bKindDropped {
				longestDropped = k
			}
		}
		if longestDropped != len(mr)-1 {
			t.Errorf("marker %q: longest dropped opening = %d, want %d", m, longestDropped, len(mr)-1)
		}
	}
}

// [F1213-08] An unclipped field that merely ends in a marker-looking fragment
// plus the clip glyph is real text and must come back untouched. The existing
// "note: === END P" case lacks the trailing glyph, so CutSuffix fails first and
// it cannot catch a dropped `first == s && out == neutral` guard.
func TestClipSafe_UnclippedTrailingMarkerFragmentKept(t *testing.T) {
	const in = "note: === END P…"
	if got := safetext.ClipSafe(in, 200); got != in {
		t.Fatalf("ClipSafe(%q, 200) = %q, want unchanged", in, got)
	}
}
