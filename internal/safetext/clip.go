package safetext

import (
	"strings"
	"unicode/utf8"
)

// ClipMarker is the single-rune (U+2026) marker appended to clipped text. One
// rune, so a clipped field costs cap+1 runes and the marker can never be split
// across a truncation boundary.
const ClipMarker = "…"

// ClipRunes returns s capped at maxRunes, appending ClipMarker if, and only
// if, s was actually shortened. Rune-based, so multi-byte text (CJK) is never
// cut mid-rune and the result is always valid UTF-8.
func ClipRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + ClipMarker
}

// ClipSafe clips to maxRunes, strips any boundary marker the content carries,
// then clips again. Clipping first keeps the replacement scan off a huge
// input; clipping again afterwards is what makes maxRunes a hard bound,
// because one marker in the set is a rune shorter than the placeholder that
// replaces it and marker-dense content would otherwise grow back past the cap.
//
// Without the neutralisation step, stored text could carry a verbatim closing
// marker and make whatever follows it look like it sits outside the fence
// wrapped around the field.
//
// [PR230 QA-R2-02] A marker that straddles the clip point is cut into a
// fragment the literal-match neutraliser cannot see, so a clipped result
// also drops a dangling marker opening (see dropMarkerFragment). Unclipped
// results are returned exactly as neutralised.
func ClipSafe(s string, maxRunes int) string {
	// [F1204-05] single owner of clip + neutralise (MCP + context pack).
	first := ClipRunes(s, maxRunes)
	neutral := NeutralizeBoundaryMarkers(first)
	out := ClipRunes(neutral, maxRunes)
	if first == s && out == neutral {
		return out
	}
	return dropMarkerFragment(out)
}

// markerFragmentMinRunes is the shortest dangling marker opening that
// dropMarkerFragment removes. Every paired marker opens with "=== "; a 1-3
// rune tail ("=", "==", "S") has no marker shape and is ordinary text.
const markerFragmentMinRunes = 4

// dropMarkerFragment removes the longest tail (at least markerFragmentMinRunes
// runes) that is the opening of a boundary marker, keeping the trailing
// ClipMarker. Only called on results ClipSafe actually clipped.
func dropMarkerFragment(clipped string) string {
	body, ok := strings.CutSuffix(clipped, ClipMarker)
	if !ok {
		return clipped
	}
	r := []rune(body)
	longest := 0
	for _, m := range BoundaryMarkers() {
		mr := []rune(m)
		for k := min(len(mr)-1, len(r)); k > longest && k >= markerFragmentMinRunes; k-- {
			if string(r[len(r)-k:]) == string(mr[:k]) {
				longest = k
				break
			}
		}
	}
	if longest == 0 {
		return clipped
	}
	return string(r[:len(r)-longest]) + ClipMarker
}

// ClipSafeSlice applies ClipSafe to every element. nil in, nil out; an empty
// non-nil slice in gives an empty non-nil slice out.
func ClipSafeSlice(ss []string, maxRunes int) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = ClipSafe(s, maxRunes)
	}
	return out
}
