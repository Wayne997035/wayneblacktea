package runtime

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrInvalidText is returned by PersistRun and PersistTurn when a TEXT column
// value holds a NUL byte or is not valid UTF-8. Both backends reject it up
// front, for the same reason as ErrInvalidUsageJSON: Postgres cannot store such
// text while SQLite would, so only an up-front rejection keeps the two the same.
// The value is rejected, never rewritten.
var ErrInvalidText = errors.New("runtime: text field has a NUL byte or invalid UTF-8")

// badText reports whether s cannot be stored by Postgres TEXT: invalid UTF-8
// or a NUL byte.
func badText(s string) bool {
	return !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0
}

type textField struct {
	name  string
	value string
}

// checkText returns ErrInvalidText naming the first bad field. The message
// carries the field name only, never the value (it may be arbitrary external text).
func checkText(fields []textField) error {
	for _, f := range fields {
		if badText(f.value) {
			return fmt.Errorf("%w: %s", ErrInvalidText, f.name)
		}
	}
	return nil
}

// ValidateRunText rejects a Run whose TEXT columns hold a NUL byte or invalid
// UTF-8. Both store backends call it before writing.
func ValidateRunText(r Run) error {
	// [F1204-03] reject, never rewrite; the error names the field, not the value.
	return checkText([]textField{
		{"Trigger.Type", r.Trigger.Type},
		{"Trigger.Ref", r.Trigger.Ref},
		{"Principal.Kind", r.Principal.Kind},
		{"Principal.ID", r.Principal.ID},
		{"Status", string(r.Status)},
		{"ContextDigest", r.ContextDigest},
		{"FinishReason", string(r.FinishReason)},
		{"ErrorCode", r.ErrorCode},
	})
}

// ValidateTurnText rejects a Turn whose TEXT columns hold a NUL byte or invalid
// UTF-8. Both store backends call it before writing.
func ValidateTurnText(t Turn) error {
	// [F1204-03] reject, never rewrite; the error names the field, not the value.
	return checkText([]textField{
		{"ModelProvider", t.ModelProvider},
		{"ModelID", t.ModelID},
		{"InputDigest", t.InputDigest},
		{"OutputDigest", t.OutputDigest},
		{"FinishReason", string(t.FinishReason)},
	})
}
