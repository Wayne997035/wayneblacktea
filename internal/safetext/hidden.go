package safetext

import "unicode"

// IsHidden reports whether r may not show on screen: controls, format
// characters, private use, unassigned code points, line and paragraph
// separators, default ignorables, variation selectors, the braille blank and
// the musical null notehead. Spaces are not hidden. It decides by category, not
// by a list of known bad characters. [F1224-299]
func IsHidden(r rune) bool {
	return r == 0x2800 || r == 0x1D159 ||
		!unicode.IsGraphic(r) ||
		unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}
