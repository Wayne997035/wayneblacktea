package ai

import (
	"reflect"
	"strings"
	"testing"
)

// [F1213-03] RedactCredentialSlice redacts each element into a new slice, keeps
// nil and empty as they are, and never mutates its input.
func TestRedactCredentialSlice(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 30)
	const masked = "[REDACTED:github-token]"
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"credential and clean", []string{token, "go"}, []string{masked, "go"}},
		{"credential last", []string{"go", token}, []string{"go", masked}},
		{"credential first and last", []string{token, "go", token}, []string{masked, "go", masked}},
		{"all clean", []string{"go", "sql"}, []string{"go", "sql"}},
		{"nil stays nil", nil, nil},
		{"empty stays non-nil empty", []string{}, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var before []string
			if tc.in != nil {
				before = append([]string{}, tc.in...)
			}
			got := RedactCredentialSlice(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("RedactCredentialSlice(%v) = %#v, want %#v", tc.in, got, tc.want)
			}
			if (got == nil) != (tc.want == nil) {
				t.Errorf("nil-ness: got nil=%v, want nil=%v", got == nil, tc.want == nil)
			}
			if !reflect.DeepEqual(tc.in, before) {
				t.Errorf("input mutated: %v, was %v", tc.in, before)
			}
		})
	}
}
