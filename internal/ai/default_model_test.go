package ai

import (
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
)

// [F1210-02] every Claude feature default must follow the single source
// llm.DefaultClaudeModel, and that source is pinned to a literal in the llm
// package so this test cannot pass by comparing a constant to itself.
func TestDefaultModels_FollowLLMDefault(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		got  string
	}{
		{"atomizer", defaultAtomizerModel},
		{"decision drafter", defaultDrafterModel},
		{"reflection", reflectionModel},
		{"summarizer", defaultSummarizerModel},
		{"reviewer", defaultReviewerModel},
		{"activity classifier", defaultClassifierModel},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.got != llm.DefaultClaudeModel {
				t.Errorf("%s default = %q; want llm.DefaultClaudeModel (%q)", tc.name, tc.got, llm.DefaultClaudeModel)
			}
		})
	}
}

// [F1210-02] CLAUDE_SUMMARY_MODEL still overrides; unset or empty falls back
// to the shared default.
func TestResolveModel_DefaultAndEnvOverride(t *testing.T) {
	t.Run("unset uses default", func(t *testing.T) {
		t.Setenv("CLAUDE_SUMMARY_MODEL", "")
		if got := resolveModel(); got != "claude-haiku-5-5" {
			t.Errorf("resolveModel() = %q; want claude-haiku-5-5", got)
		}
	})
	t.Run("env overrides", func(t *testing.T) {
		t.Setenv("CLAUDE_SUMMARY_MODEL", "x")
		if got := resolveModel(); got != "x" {
			t.Errorf("resolveModel() = %q; want x", got)
		}
	})
}
