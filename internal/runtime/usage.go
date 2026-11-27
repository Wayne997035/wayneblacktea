package runtime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ValidateUsageJSON reports whether a non-empty usage document can be stored
// by both backends and read back by NormalizeUsageJSON. It rejects, with
// ErrInvalidUsageJSON, input that json.Valid accepts but Postgres JSONB cannot
// hold (a \u0000 escape, a lone surrogate escape, invalid UTF-8 bytes) or
// whose numbers do not fit a float64. [F1127-91] [F1127-92] [F1127-93] [F1127-94]
func ValidateUsageJSON(raw string) error {
	if !utf8.ValidString(raw) {
		return fmt.Errorf("%w: not valid utf-8", ErrInvalidUsageJSON)
	}
	if !json.Valid([]byte(raw)) {
		return ErrInvalidUsageJSON
	}
	if err := checkUnicodeEscapes(raw); err != nil {
		return err
	}
	if _, err := NormalizeUsageJSON(raw); err != nil {
		return err
	}
	return nil
}

// checkUnicodeEscapes rejects \u0000 and surrogate escapes that are not a
// high surrogate immediately followed by a low surrogate escape. raw is valid
// JSON, so a backslash only occurs inside a string and starts an escape.
func checkUnicodeEscapes(raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if raw[i+1] != 'u' {
			i++ // two-byte escape such as \\ or \"
			continue
		}
		code := hex4(raw[i+2 : i+6])
		switch {
		case code == 0:
			return fmt.Errorf("%w: \\u0000 escape", ErrInvalidUsageJSON)
		case code >= 0xDC00 && code <= 0xDFFF:
			return fmt.Errorf("%w: lone low surrogate escape", ErrInvalidUsageJSON)
		case code >= 0xD800 && code <= 0xDBFF:
			next := i + 6
			if next+6 > len(raw) || raw[next] != '\\' || raw[next+1] != 'u' {
				return fmt.Errorf("%w: lone high surrogate escape", ErrInvalidUsageJSON)
			}
			if low := hex4(raw[next+2 : next+6]); low < 0xDC00 || low > 0xDFFF {
				return fmt.Errorf("%w: lone high surrogate escape", ErrInvalidUsageJSON)
			}
			i = next + 5
		default:
			i += 5
		}
	}
	return nil
}

// hex4 parses the four hex digits of a \u escape; json.Valid already checked them.
func hex4(s string) uint64 {
	v, _ := strconv.ParseUint(s, 16, 32)
	return v
}

// NormalizeUsageJSON returns the one spelling both backends read usage back
// in: object keys sorted, no insignificant whitespace, no HTML escaping, and
// numbers written from their float64 value with -0 as 0 (Postgres numeric has
// no negative zero). Integers beyond 2^53 lose precision; usage counters are
// far below that. [F1127-90]
func NormalizeUsageJSON(raw string) (string, error) {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidUsageJSON, err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(positiveZero(v)); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidUsageJSON, err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// positiveZero rewrites every -0 in a decoded JSON value to 0.
func positiveZero(v any) any {
	switch x := v.(type) {
	case float64:
		if x == 0 {
			return float64(0)
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = positiveZero(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = positiveZero(e)
		}
		return x
	default:
		return v
	}
}
