package operator

import (
	"context"
	"errors"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
	"github.com/google/uuid"
)

// Trigger says what started a run.
type Trigger string

// The triggers of a run.
const (
	TriggerSchedule Trigger = "schedule"
	TriggerManual   Trigger = "manual"
	TriggerDryRun   Trigger = "dry_run"
)

// Outcome is how a run ended.
type Outcome string

// The outcomes of a run.
const (
	OutcomeSucceeded   Outcome = "succeeded"
	OutcomeNothingToDo Outcome = "nothing_to_do" // too little data, no model call
	OutcomeNoNewInput  Outcome = "no_new_input"  // everything was handled before, no model call
	OutcomeFailed      Outcome = "failed"
	OutcomeCancelled   Outcome = "cancelled"   // the user disabled it
	OutcomeInterrupted Outcome = "interrupted" // the process or its lease went away
)

// Error codes of a failed or interrupted run.
const (
	CodeMaxCalls    = "max_turns_exceeded"
	CodeMaxCost     = "max_cost_exceeded"
	CodeMaxDuration = "max_duration_exceeded"
	CodeDailyBudget = "daily_budget_exceeded"
	CodeModel       = "model_error"
	CodeReply       = "unusable_reply"
	CodeRead        = "read_failed"
	CodeWrite       = "write_failed"
	CodeState       = "state_unavailable"
	CodeInternal    = "internal_error"
	CodeInterrupted = "interrupted"
)

// Mission does the work of one run. It must stop soon after ctx ends.
type Mission func(ctx context.Context, run RunContext) Result

// RunContext is what a mission knows about its run. The three functions are safe
// for concurrent use and never nil.
type RunContext struct {
	RunID      uuid.UUID // also the id of the runtime_runs row, if the mission writes one
	OperatorID uuid.UUID
	Key        string
	Trigger    Trigger
	DryRun     bool
	Cursor     []string // digests of inputs handled before, newest first

	// Allow must return nil right before every model call; a nil return counts
	// the call. CanWrite must return nil right before every proposal write.
	// AddSpend books what one call cost, also after ctx ended.
	Allow    func() error
	CanWrite func() error
	AddSpend func(microUSD int64) error
}

// Result is what a mission reports.
type Result struct {
	Outcome   Outcome
	ErrorCode string        // set when Outcome is failed or interrupted
	Proposals int           // proposals stored; 0 in a dry run
	Digests   []string      // inputs this run handled; ignored in a dry run
	Preview   []PreviewItem // dry run only
	Recorded  bool          // a runtime_runs row with RunID exists
}

// PreviewItem is one proposal a dry run would have stored.
type PreviewItem struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

// Why a run's context ended, or why it may not go on.
var (
	errShutdown    = errors.New("operator: shutting down")
	errLeaseLost   = errors.New("operator: lease lost")
	errMaxDuration = errors.New("operator: run took too long")
	errMaxCalls    = errors.New("operator: run used all its model calls")
	errMaxCost     = errors.New("operator: run spent its budget")
)

// StopReason says why a run may not go on: from the cause ctx ended with, else
// from err, an error returned by Allow, CanWrite or AddSpend. stopped is false
// while ctx is alive and err is nil. [F1224-593] [F1224-595]
func StopReason(ctx context.Context, err error) (outcome Outcome, code string, stopped bool) {
	if ctx.Err() != nil {
		cause := context.Cause(ctx)
		switch {
		case errors.Is(cause, ErrDisabled):
			return OutcomeCancelled, "", true
		case errors.Is(cause, errMaxDuration):
			return OutcomeFailed, CodeMaxDuration, true
		default: // shutdown, lease lost, or ended by someone else
			return OutcomeInterrupted, CodeInterrupted, true
		}
	}
	switch {
	case err == nil:
		return "", "", false
	case errors.Is(err, errMaxCalls):
		return OutcomeFailed, CodeMaxCalls, true
	case errors.Is(err, errMaxCost):
		return OutcomeFailed, CodeMaxCost, true
	case errors.Is(err, ErrDailyBudget):
		return OutcomeFailed, CodeDailyBudget, true
	case errors.Is(err, ErrDisabled):
		return OutcomeCancelled, "", true
	case errors.Is(err, errShutdown), errors.Is(err, errLeaseLost):
		return OutcomeInterrupted, CodeInterrupted, true
	default:
		return OutcomeFailed, CodeState, true
	}
}

// CallCost prices one finished model call in micro USD. A model without a known
// price costs UnknownCallMicroUSD, never 0. [F1224-595]
func CallCost(model string, inputTokens, outputTokens int64) int64 {
	micro, known := aicost.CostMicroUSD(model, inputTokens, outputTokens)
	if !known {
		return UnknownCallMicroUSD
	}
	return micro
}
