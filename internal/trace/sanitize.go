package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/redact"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// maxFieldRunes bounds Summary and every Metadata string; a clipped value gets
// one extra rune, the clip marker.
const maxFieldRunes = 200

// Sanitize redacts the whole of s. [F1223-40] The order is fixed: bad UTF-8 and
// NUL bytes are removed first (Postgres rejects both, and either one inside a
// credential would hide it from the patterns), then credentials are redacted,
// then boundary markers are neutralised because stored traces may be read back
// into a model context. It never clips: clipping belongs after it.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\x00", "")
	s = redact.ForLLM(s)
	return safetext.NeutralizeBoundaryMarkers(s)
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

// Prepare returns a copy of spans that is safe to store: Summary and every
// Metadata string are redacted and THEN clipped (clipping first can cut a
// credential into a fragment the patterns no longer match). Both InsertSpans
// implementations call it first, so a builder that forgets cannot leak.
// [F1223-40]
func Prepare(spans []Span) []Span {
	out := slices.Clone(spans)
	for i := range out {
		s := &out[i]
		m := &s.Metadata
		for _, f := range []*string{
			&s.Summary, &m.Status, &m.TriggerType, &m.TriggerRef, &m.PrincipalKind,
			&m.Provider, &m.Model, &m.FinishReason, &m.ErrorCode,
		} {
			*f = safetext.ClipSafe(Sanitize(*f), maxFieldRunes)
		}
	}
	return out
}
