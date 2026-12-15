package safetext

import (
	"regexp"
	"strings"
)

// Fence names one prompt-fence family: the word that follows BEGIN / END in a
// "[BEGIN <word>]" ... "[END <word>]" block that wraps untrusted text sent to
// an external model.
//
// [F1213-63] One helper, one family per call, typed constants. Fences nest
// legitimately (AutoHandoff wraps every message in an UNTRUSTED fence and the
// whole thing in a TRANSCRIPT fence), so each call site neutralises only its
// own family; a marker of another family is somebody else's real fence and is
// left alone. A string list would turn a typo into a silent no-op; a typed
// constant turns it into a compile error.
type Fence string

const (
	// FenceUntrusted: classifier, drafter, per-message handler fence,
	// snapshot, discordbot analyzer ("UNTRUSTED CONTENT" shares the prefix).
	FenceUntrusted Fence = "UNTRUSTED"
	// FenceTranscript: summarizer.buildPromptText.
	FenceTranscript Fence = "TRANSCRIPT"
	// FenceText: Atomizer.Atomize.
	FenceText Fence = "TEXT"
	// FenceAtoms: Atomizer.Consolidate.
	FenceAtoms Fence = "ATOMS"
	// FenceActivities: Reflector.Propose.
	FenceActivities Fence = "ACTIVITIES"
)

const (
	// escapedBegin / escapedEnd replace the matched prefix. They contain no
	// family word and the bracket is not followed by BEGIN / END, so no
	// family's rule can match them again: the operation is idempotent.
	escapedBegin = "[ESCAPED_BEGIN_MARKER"
	escapedEnd   = "[ESCAPED_END_MARKER"
)

// promptFenceRes holds one precompiled rule per family (RE2: linear time, no
// backtracking blow-up on adversarial input).
var promptFenceRes = map[Fence]*regexp.Regexp{}

func init() {
	for _, f := range []Fence{FenceUntrusted, FenceTranscript, FenceText, FenceAtoms, FenceActivities} {
		promptFenceRes[f] = regexp.MustCompile(promptFencePattern(string(f)))
	}
}

// [F1214-01] invisible lists characters that can sit between the letters of a
// marker, or in the gap after BEGIN / END, without changing which letters a
// model reads: format characters (\p{Cf}: zero width space and joiners, word
// joiner, BOM), non-spacing marks that attach to the previous letter (\p{Mn}:
// combining grapheme joiner, variation selectors, accents), the Hangul /
// Braille fillers U+115F, U+1160, U+3164, U+FFA0 and U+2800, which render as
// blank space, and the musical null notehead U+1D159, which draws nothing
// [F1215-08].
const invisible = `\p{Cf}\p{Mn}\x{115F}\x{1160}\x{3164}\x{FFA0}\x{2800}\x{1D159}`

// fenceWord renders a word so every letter matches ASCII upper / lower case
// and the full-width forms, with invisible characters allowed between letters.
func fenceWord(w string) string {
	var b strings.Builder
	for i, c := range w {
		if i > 0 {
			b.WriteString(`[` + invisible + `]*`)
		}
		lower := c + ('a' - 'A')
		b.WriteString("[")
		b.WriteRune(c)
		b.WriteRune(lower)
		b.WriteRune(c - 'A' + 0xFF21) // full-width upper
		b.WriteRune(lower - 'a' + 0xFF41)
		b.WriteString("]")
	}
	return b.String()
}

// promptFencePattern: opening bracket (ASCII, full-width, lenticular), a gap
// of whitespace / separators / underscore / dot / hyphen / invisible
// characters, BEGIN or END, a gap, the family word, then a word-boundary
// check. Groups: 1 = BEGIN, 2 = END, 3 = family word. [F1214-09] The gap's
// whitespace is every unicode.IsSpace character: RE2's \s lacks \v and U+0085.
//
// The boundary only requires that the family word does not run on into
// another letter or digit: "[END TEXTURE]" is not a TEXT marker, while
// "[END_UNTRUSTED_CONTENT]" (underscore after the word) is an UNTRUSTED one.
// [F1214-06] Only zero-width characters (Cf, Mn) are skipped before the
// boundary; the fillers render as blank space, so they are the boundary
// ("[END UNTRUSTED" + U+2800 + "CONTENT]" reads as the analyzer's real end
// marker). U+2800 and U+1D159 are So and already fall in the negated class;
// the other four are letters (Lo) and are listed.
// It is spelled out (not \b) because RE2's \b is ASCII-only and would fail
// after a full-width final letter; the boundary character is consumed by the
// match but never replaced.
//
// Known limits, not recognised: look-alike letters from other scripts
// (Cyrillic U+0415 for E), mathematical alphanumerics, angle brackets and markdown
// emphasis around the word.
func promptFencePattern(word string) string {
	const gap = `[\s\v\x{85}\p{Z}_.\-` + invisible + `]*`
	return `[\[［【]` + gap +
		`(?:(` + fenceWord("BEGIN") + `)|(` + fenceWord("END") + `))` + gap +
		`(` + fenceWord(word) + `)` +
		`[\p{Cf}\p{Mn}]*(?:\z|[^\p{L}\p{N}\p{Cf}\p{Mn}]|[\x{115F}\x{1160}\x{3164}\x{FFA0}])`
}

// NeutralizePromptFence rewrites every forged BEGIN / END marker of family f
// in s to "[ESCAPED_BEGIN_MARKER" / "[ESCAPED_END_MARKER" so untrusted text
// cannot close (or reopen) the fence it is placed in. Only the prefix up to
// and including the family word is replaced; trailing words ("message 3",
// "CONTENT") and the closing bracket stay. All other text, including markers
// of other families, is returned byte-for-byte. An unknown Fence panics
// rather than silently letting text through.
func NeutralizePromptFence(s string, f Fence) string {
	re, ok := promptFenceRes[f]
	if !ok {
		panic("safetext: unknown prompt fence")
	}
	if s == "" {
		return s
	}
	var b strings.Builder
	pos := 0
	for pos < len(s) {
		m := re.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		// Replace [start, wordEnd); resume right after the family word so an
		// immediately following marker (the consumed boundary char may be its
		// opening bracket) is still seen.
		start, wordEnd := pos+m[0], pos+m[7]
		b.WriteString(s[pos:start])
		if m[2] >= 0 {
			b.WriteString(escapedBegin)
		} else {
			b.WriteString(escapedEnd)
		}
		pos = wordEnd
	}
	b.WriteString(s[pos:])
	return b.String()
}
