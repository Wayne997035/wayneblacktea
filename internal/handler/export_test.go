package handler

import "context"

// Exported wrappers for internal functions — only compiled in test builds.

// BuildAuthTokenForTest exposes buildAuthToken for unit testing.
func BuildAuthTokenForTest(apiKey, ts string) string {
	return buildAuthToken(apiKey, ts)
}

// ValidateBranchNameForTest exposes validateBranchName for unit testing.
// Empty return string == valid; non-empty == error message.
func ValidateBranchNameForTest(s string) string {
	return validateBranchName(s)
}

// ShouldAutoAcceptForTest exposes shouldAutoAccept for unit testing.
func ShouldAutoAcceptForTest(confidence float64, description string) bool {
	return shouldAutoAccept(confidence, description)
}

// ValidateAuthTokenForTest exposes validateAuthToken for unit testing.
func ValidateAuthTokenForTest(apiKey, token string) bool {
	return validateAuthToken(apiKey, token)
}

// AutoCreateTaskForTest exposes autoCreateTask so a test can check that the
// store error stays wrapped with %w ([F1213-42]).
func (h *AutologHandler) AutoCreateTaskForTest(ctx context.Context, title string) error {
	return h.autoCreateTask(ctx, title)
}

// NewAutologHandlerForTest creates an AutologHandler with a test-injectable summarizer stub.
// The stub must satisfy the same transcriptSummarizer interface used internally.
func NewAutologHandlerForTest(g autologGTDStore, s autologSessionStore, d autologDecisionStore, sum transcriptSummarizer) *AutologHandler {
	return &AutologHandler{gtd: g, sess: s, decision: d, summarizer: sum}
}

// NewAutologHandlerWithClassifierForTest creates an AutologHandler with both a summarizer
// and an activity classifier stub — for testing the auto-decision capture path.
func NewAutologHandlerWithClassifierForTest(
	g autologGTDStore,
	s autologSessionStore,
	d autologDecisionStore,
	sum transcriptSummarizer,
	clf activityClassifier,
) *AutologHandler {
	return &AutologHandler{gtd: g, sess: s, decision: d, summarizer: sum, classifier: clf}
}

// NewAutologHandlerWithClassifierAndProposalForTest is the test-only ctor
// variant that injects all four collaborators including the proposalStore —
// required to exercise the TASK-2 proposal-queue path.
func NewAutologHandlerWithClassifierAndProposalForTest(
	g autologGTDStore,
	s autologSessionStore,
	d autologDecisionStore,
	sum transcriptSummarizer,
	clf activityClassifier,
	proposalStore autologProposalStore,
) *AutologHandler {
	return &AutologHandler{
		gtd: g, sess: s, decision: d, summarizer: sum,
		classifier: clf, proposalStore: proposalStore,
	}
}
