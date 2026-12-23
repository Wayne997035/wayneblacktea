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

// unsafeText replaces a whole value whose two redactions disagree.
const unsafeText = "[REDACTED:unsafe-text]"

// digestPattern is the only non-empty shape a stored digest may have.
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Sanitize redacts the whole of s. [F1223-40] The order is fixed: bad UTF-8 and
// NUL bytes are removed first (Postgres rejects both, and either one inside a
// credential would hide it from the patterns), then credentials are redacted,
// with and without invisible characters, then boundary markers are neutralised
// because stored traces may be read back into a model context. It never clips:
// clipping belongs after it.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\x00", "")
	s = redactHidden(s)
	return safetext.NeutralizeBoundaryMarkers(s)
}

// redactHidden redacts s so that invisible characters inside a credential do
// not hide it. [F1223-72] The redaction of s as written is kept unless the
// stripped text shows something more. The stripped result is used only when it
// covers everything the first redaction did; when the two disagree neither is
// safe and the whole value is replaced. A redacted result is never stripped
// and redacted again: half a key would already be a placeholder and the rest of
// it would be stored.
//
// An invisible character right after "bearer" may stand for the space that the
// bearer pattern needs, so the whole value is replaced. [F1223-74] Putting a
// space there instead would cut a key that happens to end in "bearer" and store
// the rest of it.
func redactHidden(s string) string {
	written := redact.ForLLM(s)
	bare, afterBearer := stripInvisible(s)
	if afterBearer {
		return unsafeText
	}
	if bare == s {
		return written
	}
	stripped := redact.ForLLM(bare)
	if written == s {
		return stripped
	}
	if w, _ := stripInvisible(written); w == stripped {
		return stripped
	}
	return unsafeText
}

// stripInvisible drops the characters that render as nothing and turns every
// other non-ASCII or vertical space into " ". Tab, newline, form feed and
// carriage return stay: with " " they are what the patterns' \s matches.
// afterBearer reports whether a dropped character directly followed the word
// "bearer" (any case) in the result.
func stripInvisible(s string) (bare string, afterBearer bool) {
	const bearer = "bearer"
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r == '\t', r == '\n', r == '\f', r == '\r':
			out = utf8.AppendRune(out, r)
		case unicode.IsSpace(r), unicode.Is(unicode.Z, r):
			out = append(out, ' ')
		case r == 0x2800, r == 0x1D159, // braille blank, musical null notehead
			unicode.In(r, unicode.Cf, unicode.Cc,
				unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			if n := len(out) - len(bearer); n >= 0 && strings.EqualFold(string(out[n:]), bearer) {
				afterBearer = true
			}
		default:
			out = utf8.AppendRune(out, r)
		}
	}
	return string(out), afterBearer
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
		} {
			*f = safetext.ClipSafe(Sanitize(*f), maxFieldRunes)
		}
	}
	return out
}
