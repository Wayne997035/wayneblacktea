package handler

import (
	"context"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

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

// PrepareAutoHandoffTranscriptForTest exposes prepareAutoHandoffTranscript so
// a test can pin the exact per-message fence text ([F1213-65]).
func PrepareAutoHandoffTranscriptForTest(transcript []ai.Message) error {
	return prepareAutoHandoffTranscript(transcript)
}

// MaybeClassifyAsyncForTest exposes maybeClassifyAsync ([F1213-67] cap log).
func (h *AutologHandler) MaybeClassifyAsyncForTest(actor, action, notes string) {
	h.maybeClassifyAsync(actor, action, notes)
}

// FillClassifySemForTest occupies every free classifySem slot and returns the
// function that gives exactly those slots back ([F1213-67]).
func FillClassifySemForTest() (release func()) {
	n := 0
	for {
		select {
		case classifySem <- struct{}{}:
			n++
			continue
		default:
		}
		break
	}
	return func() {
		for i := 0; i < n; i++ {
			<-classifySem
		}
	}
}

// ResetClassifyDailyForTest clears the per-day classify count ([F1224-220]).
func ResetClassifyDailyForTest() {
	classifyDaily.mu.Lock()
	defer classifyDaily.mu.Unlock()
	classifyDaily.day = ""
	classifyDaily.count = 0
}

// TryAcquireDailyClassifyForTest exposes tryAcquireDailyClassify so a test can
// choose the time ([F1224-220]).
func TryAcquireDailyClassifyForTest(now time.Time) bool {
	return tryAcquireDailyClassify(now)
}

// ClassifySemInUseForTest reports how many classifySem slots are held.
func ClassifySemInUseForTest() int {
	return len(classifySem)
}

// AutoCreateTaskFromClassifierForTest exposes autoCreateTaskFromClassifier
// ([F1213-67] success-path logs).
func (h *AutologHandler) AutoCreateTaskFromClassifierForTest(
	ctx context.Context,
	title, actor, action, notes, rationale string,
	confidence float64,
) error {
	return h.autoCreateTaskFromClassifier(ctx, title, actor, action, notes, rationale, confidence)
}

// EnqueueTaskProposalForTest exposes enqueueTaskProposal ([F1213-67] oversize log).
func EnqueueTaskProposalForTest(
	ctx context.Context,
	createFn func(context.Context, proposal.CreateParams) (*db.PendingProposal, error),
	payload proposal.TaskPayload,
	actor string,
) (*db.PendingProposal, error) {
	return enqueueTaskProposal(ctx, createFn, payload, actor)
}
