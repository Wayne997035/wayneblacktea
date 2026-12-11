package llm

import (
	"encoding/json"
	"strings"
)

const (
	// jsonFence is the Markdown code-fence marker (three backticks).
	jsonFence = "```"
	// jsonLeadingTrim is skipped before the fence check: a BOM (built from a
	// rune because a literal BOM in Go source is a compile error), space, tab,
	// CR and LF.
	jsonLeadingTrim = string(rune(0xFEFF)) + " \t\r\n"
	// jsonFenceSpace separates the fence line from the JSON value.
	jsonFenceSpace = " \t\r\n"
)

// isFenceLangChar reports whether r may appear in a fence language tag
// ([A-Za-z0-9_+-]).
func isFenceLangChar(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return r == '_' || r == '+' || r == '-'
}

// ExtractJSON returns the JSON value a model meant to hand back.
//
//   - Input that does not start (after BOM / whitespace) with a three-backtick
//     fence is returned byte-for-byte, so callers behave exactly as with a bare
//     json.Unmarshal.
//   - Input that starts with a fence: the opening fence, its optional language
//     tag and the following whitespace are skipped. If the next character is
//     '{' or '[', the first complete JSON value is returned and everything
//     after it (closing fence, prose) is dropped. A JSON-aware decoder is used,
//     so backticks inside a string value cannot end the value early.
//   - Otherwise (not an object/array, or the value is cut off) the text after
//     the opening fence is returned so json.Unmarshal reports the error. This
//     function never swallows an error or invents a value.
//
// The model output is untrusted: acceptance is widened only for the
// fence-first shape and only to the first complete value; downstream
// validation is unchanged. No regex; one pass, bounded by the caller's
// response-size cap. [F1211-02] [F1211-03] [F1211-04] [F1211-05]
func ExtractJSON(raw string) string {
	s := strings.TrimLeft(raw, jsonLeadingTrim)
	if !strings.HasPrefix(s, jsonFence) {
		return raw
	}
	rest := s[len(jsonFence):]
	rest = strings.TrimLeftFunc(rest, isFenceLangChar)
	rest = strings.TrimLeft(rest, jsonFenceSpace)
	if rest == "" || (rest[0] != '{' && rest[0] != '[') {
		return rest
	}
	var m json.RawMessage
	if err := json.NewDecoder(strings.NewReader(rest)).Decode(&m); err != nil {
		return rest
	}
	return string(m)
}

// UnmarshalModelJSON is json.Unmarshal over ExtractJSON(raw). The error is
// returned as-is (not wrapped) because every call site already adds its own
// prefix and tests depend on those strings. [F1211-06]
func UnmarshalModelJSON(raw string, v any) error {
	//nolint:wrapcheck // callers add their own prefix; wrapping changes existing error strings
	return json.Unmarshal([]byte(ExtractJSON(raw)), v)
}
