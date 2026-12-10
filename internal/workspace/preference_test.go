package workspace_test

import (
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
)

// [F1210-03] haiku-5-5 is selectable, haiku-4-5 stays valid (stored
// preferences must not silently fall back), arbitrary strings are rejected.
func TestAllowedModels_IncludesHaiku55KeepsLegacy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		model string
		want  bool
	}{
		{"claude-haiku-5-5", true},
		{"claude-haiku-4-5", true},
		{"claude-sonnet-4-6", true},
		{"claude-opus-4-8", true},
		{"claude-haiku-9-9", false},
		{"", false},
		{"claude-haiku-5-5 ", false},
		{"CLAUDE-HAIKU-5-5", false},
	}
	for _, tc := range tests {
		t.Run(tc.model, func(t *testing.T) {
			t.Parallel()
			if got := workspace.IsAllowedModel(tc.model); got != tc.want {
				t.Errorf("IsAllowedModel(%q) = %v; want %v", tc.model, got, tc.want)
			}
		})
	}
}
