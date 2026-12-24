package safetext_test

import (
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// [F1224-299]
func TestIsHidden(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rune
		want bool
	}{
		{"letter", 'a', false},
		{"han", '字', false},
		{"space", ' ', false},
		{"ideographic_space", '\u3000', false},
		{"emoji", '\U0001F600', false},
		{"combining_acute", '\u0301', false},
		{"newline", '\n', true},
		{"tab", '\t', true},
		{"nul", 0, true},
		{"rtl_override", '\u202e', true},
		{"arabic_letter_mark", '\u061c', true},
		{"word_joiner", '\u2060', true},
		{"soft_hyphen", '\u00ad', true},
		{"mongolian_vowel_separator", '\u180e', true},
		{"tag_letter", '\U000E0041', true},
		{"line_separator", '\u2028', true},
		{"private_use", '\ue000', true},
		{"unassigned", '\u0378', true},
		{"zwj", '\u200d', true},
		{"vs16", '\ufe0f', true},
		{"vs1", '\ufe00', true},
		{"grapheme_joiner", '\u034f', true},
		{"hangul_filler", '\u3164', true},
		{"braille_blank", '\u2800', true},
		{"null_notehead", '\U0001D159', true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := safetext.IsHidden(tc.r); got != tc.want {
				t.Errorf("IsHidden(%U) = %v, want %v", tc.r, got, tc.want)
			}
		})
	}
}
