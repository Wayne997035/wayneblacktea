package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// maxFieldRunes bounds Summary and every Metadata string; a clipped value gets
// one extra rune, the clip marker.
const maxFieldRunes = 200

// unsafeText replaces a whole value that cannot be redacted reliably.
const unsafeText = "[REDACTED:unsafe-text]"

// digestPattern is the only non-empty shape a stored digest may have.
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Sanitize redacts the whole of s. [F1223-40] The order is fixed: bad UTF-8
// becomes NUL, then credentials are redacted, also when invisible characters
// (NUL among them) hide them, then the NUL bytes are removed (Postgres rejects
// them), then boundary markers are neutralised because stored traces may be
// read back into a model context. It never clips: clipping belongs after it.
//
// [F1223-86] NUL stays until the credentials are redacted: removing it first
// would join what it separates, such as "bearer" and its token.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "\x00")
	s = redactHidden(s)
	s = strings.ReplaceAll(s, "\x00", "")
	return safetext.NeutralizeBoundaryMarkers(s)
}

// redactHidden redacts s so that characters that do not show cannot hide a
// credential. [F1223-72] The patterns see s as written and again without those
// characters. Text in which they never find a credential is kept as it is, so
// its digest is the one runtime_turns holds for the same output. [F1223-75]
//
// If s does hold such characters and a credential, no redacted version can be
// trusted: one match can eat the start of the next credential and leave the
// rest of it, so the whole value is replaced. [F1223-76]
//
// An invisible character right after "bearer" may stand for the space that the
// bearer pattern needs, so it counts as a credential. [F1223-74]
//
// A space that is not ASCII counts as a space after "bearer" but as part of a
// password in a URL, so the patterns see the text with it as " " and as
// written. They also see s without only its NUL bytes, which is how it is
// stored. [F1223-88] Some of those spaces show as nothing, or hardly, so the
// patterns also see the text without them: "redis:/", a line separator and
// "/:pass@h" read as one URL. [F1224-02] No look covers another: a value that
// starts with "[" is only taken for one while such a character precedes it.
//
// A boundary marker in the text without those characters replaces the whole
// value too: one split by them cannot be neutralised in the text as written.
// [F1223-85]
func redactHidden(s string) string {
	bare, spaced, afterBearer := stripInvisible(s)
	if bare == s {
		return redact.ForLLM(s)
	}
	if afterBearer || safetext.NeutralizeBoundaryMarkers(bare) != bare {
		return unsafeText
	}
	joined := strings.Map(func(r rune) rune {
		if oddSpace(r) {
			return -1
		}
		return r
	}, spaced)
	for _, v := range []string{s, bare, spaced, joined, strings.ReplaceAll(s, "\x00", "")} {
		if redact.ForLLM(v) != v {
			return unsafeText
		}
	}
	return s
}

// oddSpace reports whether r is a space other than " ", tab, newline, form feed
// and carriage return.
func oddSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\f', '\r':
		return false
	}
	return unicode.IsSpace(r) || unicode.Is(unicode.Z, r)
}

// stripInvisible drops the characters that may not show and turns every
// other non-ASCII or vertical space into " ". Tab, newline, form feed and
// carriage return stay: with " " they are what the patterns' \s matches.
// spaced is bare with those other spaces left as written.
// afterBearer reports whether a dropped character directly followed the word
// "bearer" (any case) in the result.
func stripInvisible(s string) (bare, spaced string, afterBearer bool) {
	const bearer = "bearer"
	out, kept := make([]byte, 0, len(s)), make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r == '\t', r == '\n', r == '\f', r == '\r':
			out, kept = utf8.AppendRune(out, r), utf8.AppendRune(kept, r)
		case oddSpace(r):
			out, kept = append(out, ' '), utf8.AppendRune(kept, r)
		case r == 0x2800, r == 0x1D159, // braille blank, musical null notehead
			!unicode.IsGraphic(r), // control, format, private use, unassigned
			unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			if n := len(out) - len(bearer); n >= 0 && strings.EqualFold(string(out[n:]), bearer) {
				afterBearer = true
			}
		default:
			out, kept = utf8.AppendRune(out, r), utf8.AppendRune(kept, r)
		}
	}
	return string(out), string(kept), afterBearer
}

// DigestText is "" for "", otherwise "sha256:<hex>" of Sanitize(s), so the
// digest of a text holding a credential cannot be used to confirm a guess of
// that credential. [F1223-46]
func DigestText(s string) string {
	if s == "" {
		return ""
	}
	h := sha256.Sum256([]byte(Sanitize(s)))
	return "sha256:" + hex.EncodeToString(h[:])
}

// Prepare returns a copy of spans that is safe to store, covering every string
// field. Type, Summary and the Metadata strings are redacted and THEN clipped
// (clipping first can cut a credential into a fragment the patterns no longer
// match). A digest that is not "" or "sha256:<64 hex>" is taken for raw text
// and replaced by its DigestText. Both InsertSpans implementations call it
// first, so a builder that forgets cannot leak. [F1223-40] [F1223-71]
func Prepare(spans []Span) []Span {
	out := slices.Clone(spans)
	for i := range out {
		s := &out[i]
		m := &s.Metadata
		s.Type = SpanType(safetext.ClipSafe(Sanitize(string(s.Type)), maxFieldRunes))
		for _, d := range []*string{&s.InputDigest, &s.OutputDigest} {
			if *d != "" && !digestPattern.MatchString(*d) {
				*d = DigestText(*d)
			}
		}
		for _, f := range []*string{
			&s.Summary, &m.Status, &m.TriggerType, &m.TriggerRef, &m.PrincipalKind,
			&m.Provider, &m.Model, &m.FinishReason, &m.ErrorCode,
			&m.Capability, // [F1224-231]
		} {
			*f = safetext.ClipSafe(Sanitize(*f), maxFieldRunes)
		}
	}
	return out
}
