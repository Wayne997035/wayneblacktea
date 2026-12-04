package safetext

import "unicode/utf8"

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
func ClipSafe(s string, maxRunes int) string {
	// [F1204-05] single owner of clip + neutralise (MCP + context pack).
	return ClipRunes(NeutralizeBoundaryMarkers(ClipRunes(s, maxRunes)), maxRunes)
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
