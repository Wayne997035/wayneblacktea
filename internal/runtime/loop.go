package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrInvalidBudget means the budget given to RunLoop has a non-positive
	// MaxTurns or MaxDuration. RunLoop fails closed instead of running with no
	// limit. [F1124-32]
	ErrInvalidBudget = errors.New("runtime: invalid budget")
	// ErrBudgetExceeded means a run stopped because a budget dimension was
	// exceeded (distinct from ErrInvalidBudget).
	ErrBudgetExceeded = errors.New("runtime: budget exceeded")
	// ErrCostBudgetUnsupported means the caller set Budget.MaxCostMicroUSD > 0.
	// Nothing in RunLoop fills Elapsed.CostMicroUSD until cost wiring lands in
	// slice 5c, so a positive cost cap would be silently ignored; RunLoop
	// rejects it up front instead. Not ErrInvalidBudget, not ErrBudgetExceeded.
	// [F1127-16]
	ErrCostBudgetUnsupported = errors.New("runtime: cost budget unsupported")
	// ErrDuplicateCallGuard means a run stopped because the model returned the
	// same Output DuplicateCallThreshold times in a row. It is not a budget
	// error: it does not wrap ErrBudgetExceeded. [F1127-11]
	ErrDuplicateCallGuard = errors.New("runtime: duplicate call guard tripped")
)

// StatusCancelled means the caller's context was cancelled mid-run.
const StatusCancelled Status = "cancelled"

const (
	// FinishReasonCancelled means the caller's context was cancelled.
	FinishReasonCancelled FinishReason = "cancelled"
	// FinishReasonProviderDeadlineExceeded means a single model call outlived
	// LoopOptions.ProviderCallDeadline while the run itself was still in budget.
	FinishReasonProviderDeadlineExceeded FinishReason = "provider_deadline_exceeded"
	// FinishReasonDuplicateCallGuard means the model returned identical Output
	// DuplicateCallThreshold turns in a row.
	FinishReasonDuplicateCallGuard FinishReason = "duplicate_call_guard"
)

const (
	// DefaultProviderCallDeadline is used when LoopOptions.ProviderCallDeadline is zero.
	DefaultProviderCallDeadline = 30 * time.Second
	// DefaultDuplicateCallThreshold is used when LoopOptions.DuplicateCallThreshold is zero.
	DefaultDuplicateCallThreshold = 3
)

// ErrorCode values stored in Run.ErrorCode.
const errorCodeModel = "model_error"

// LoopOptions carries optional loop behaviour.
type LoopOptions struct {
	// ProviderCallDeadline bounds one Generate call. Zero or negative means
	// DefaultProviderCallDeadline.
	ProviderCallDeadline time.Duration
	// DuplicateCallThreshold is how many consecutive byte-identical Output
	// values stop the run. Zero or negative means DefaultDuplicateCallThreshold.
	DuplicateCallThreshold int
}

// resolve returns the effective per-call deadline and duplicate threshold,
// replacing zero (or negative) values with the defaults.
func (o LoopOptions) resolve() (callDeadline time.Duration, dupThreshold int) {
	callDeadline, dupThreshold = o.ProviderCallDeadline, o.DuplicateCallThreshold
	if callDeadline <= 0 {
		callDeadline = DefaultProviderCallDeadline
	}
	if dupThreshold <= 0 {
		dupThreshold = DefaultDuplicateCallThreshold
	}
	return callDeadline, dupThreshold
}

// GenerateRequest is what the loop sends to a ModelCaller.
type GenerateRequest struct {
	ContextDigest string
	PriorTurns    []Turn
}

// GenerateResponse is what a ModelCaller returns. An empty FinishReason means
// the model has not signalled stop yet.
type GenerateResponse struct {
	Output             string
	FinishReason       FinishReason
	HadCapabilityWrite bool
	// RawReasoning is raw internal reasoning text a provider may return. Single
	// producer, zero consumers by design: RunLoop never reads it, so it can never
	// reach a persisted or logged surface. Do not "clean up" this seemingly
	// unused field or start forwarding it. [F1127-13]
	RawReasoning string
}

// ModelCaller produces one model turn.
type ModelCaller interface {
	Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error)
}

// fixedResponseModelCaller always returns the same canned response. It is the
// placeholder model client until slice 5c.
type fixedResponseModelCaller struct {
	Response GenerateResponse
	Err      error
}

func (f fixedResponseModelCaller) Generate(_ context.Context, _ GenerateRequest) (GenerateResponse, error) {
	return f.Response, f.Err
}

func sha256Digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(h[:])
}

// compileContext is a minimal stub: a digest of the trigger and principal.
func compileContext(p RunParams) string {
	return sha256Digest(p.Trigger.Type + p.Trigger.Ref + p.Principal.Kind + p.Principal.ID)
}

// classifyGenerateFailure turns a failed Generate call into the run's terminal
// status, finish reason and error. The order is fixed because the run deadline
// and the per-call deadline are both context.DeadlineExceeded and only the
// owning context tells them apart: (a) caller cancellation, (b) run
// MaxDuration, (c) this call's deadline only, (d) any other model error.
// modelErr is true only for (d), the one case that sets Run.ErrorCode.
// callErr is callCtx.Err() read before callCtx was cancelled.
func classifyGenerateFailure(
	origCtx, runCtx context.Context, callErr, genErr error, seq int, callDeadline time.Duration,
) (status Status, reason FinishReason, modelErr bool, err error) {
	switch {
	case origCtx.Err() != nil: // [F1127-15] (a) cancel wins over any timeout
		return StatusCancelled, FinishReasonCancelled, false,
			fmt.Errorf("runtime: generate turn %d cancelled: %w", seq, origCtx.Err())
	case errors.Is(runCtx.Err(), context.DeadlineExceeded): // (b) run MaxDuration
		return StatusFailed, FinishReasonMaxDuration, false,
			fmt.Errorf("%w: %s: %w", ErrBudgetExceeded, FinishReasonMaxDuration, runCtx.Err())
	case errors.Is(callErr, context.DeadlineExceeded): // [F1127-12] (c) this call only
		return StatusFailed, FinishReasonProviderDeadlineExceeded, false,
			fmt.Errorf("runtime: generate turn %d exceeded provider deadline %s: %w", seq, callDeadline, callErr)
	default: // (d) model error
		return StatusFailed, "", true, fmt.Errorf("runtime: generate turn %d: %w", seq, genErr)
	}
}

// RunLoop runs the minimal interactive loop: validate budget, compile context,
// then call the model once per turn until it signals stop, a safeguard trips,
// or the budget is exceeded.
//
// [F1124-32] A budget with MaxTurns <= 0 or MaxDuration <= 0 is rejected
// before compileContext and before any Generate call. MaxToolCalls <= 0 is not
// rejected (tool calls unevaluated). This is deliberately different from
// Budget.CheckExceeded, where <= 0 disables a dimension; do not unify the two.
//
// [F1127-16] MaxCostMicroUSD > 0 is also rejected up front with
// ErrCostBudgetUnsupported: until cost is measured in the loop, a positive cap
// would be silently ignored. Cost wiring belongs to slice 5c. MaxCostMicroUSD
// == 0 (no cost cap) is accepted.
//
// Context handling: origCtx is the caller's context. The whole run is bounded
// by runCtx = WithTimeout(origCtx, MaxDuration), and each Generate call by
// callCtx = WithTimeout(runCtx, ProviderCallDeadline), so a blocked model call
// is interrupted [F1127-14]. When Generate fails the cause is classified in a
// fixed order, because the run and call deadlines are both
// context.DeadlineExceeded and only the owning context tells them apart:
// caller cancellation (StatusCancelled) > run MaxDuration
// (FinishReasonMaxDuration) > single-call deadline
// (FinishReasonProviderDeadlineExceeded) > any other model error. Only that
// last case sets Run.ErrorCode; every loop-decided termination leaves it empty
// and is told apart by FinishReason.
func RunLoop(origCtx context.Context, caller ModelCaller, p RunParams, opts LoopOptions) (Run, error) {
	if p.Budget.MaxTurns <= 0 || p.Budget.MaxDuration <= 0 {
		return Run{}, fmt.Errorf("%w: MaxTurns=%d MaxDuration=%s must both be positive",
			ErrInvalidBudget, p.Budget.MaxTurns, p.Budget.MaxDuration)
	}
	// [F1127-16] Fail closed on a cost cap nothing enforces. Kept here, not in
	// CheckExceeded, where <= 0 means "disabled" (two-layer semantics).
	if p.Budget.MaxCostMicroUSD > 0 {
		return Run{}, fmt.Errorf("%w: MaxCostMicroUSD=%d, cost enforcement is not wired in the loop yet",
			ErrCostBudgetUnsupported, p.Budget.MaxCostMicroUSD)
	}

	callDeadline, dupThreshold := opts.resolve()

	// [F1127-14] runCtx makes MaxDuration interrupt a blocked Generate.
	runCtx, cancel := context.WithTimeout(origCtx, p.Budget.MaxDuration)
	defer cancel()

	start := time.Now()
	run := Run{
		ID:                uuid.New(),
		WorkspaceID:       p.WorkspaceID,
		Trigger:           p.Trigger,
		Principal:         p.Principal,
		PresenceSessionID: p.PresenceSessionID,
		Status:            StatusRunning,
		Budget:            p.Budget,
		ContextDigest:     compileContext(p),
		StartedAt:         start,
	}

	finish := func(status Status, reason FinishReason) {
		now := time.Now()
		run.Status = status
		run.FinishReason = reason
		run.FinishedAt = &now
	}

	var (
		lastOutput string
		dupRun     int
	)

	for seq := 1; ; seq++ {
		// [F1127-10] Caller cancellation is checked before the budget so a
		// cancelled run is never reported as a budget failure.
		if cerr := origCtx.Err(); cerr != nil {
			finish(StatusCancelled, FinishReasonCancelled)
			return run, fmt.Errorf("runtime: run cancelled before turn %d: %w", seq, cerr)
		}
		// [F1124-31] Judge the budget before the turn starts, with the
		// sequence number of the turn about to run (first turn = 1).
		if exceeded, reason := p.Budget.CheckExceeded(Elapsed{Turns: seq, Duration: time.Since(start)}); exceeded {
			finish(StatusFailed, reason)
			return run, fmt.Errorf("%w: %s", ErrBudgetExceeded, reason)
		}

		turnStart := time.Now()
		callCtx, ccancel := context.WithTimeout(runCtx, callDeadline)
		resp, err := caller.Generate(callCtx, GenerateRequest{
			ContextDigest: run.ContextDigest,
			PriorTurns:    run.Turns,
		})
		callErr := callCtx.Err() // read before ccancel, which sets Canceled
		ccancel()
		if err != nil {
			status, reason, modelErr, ferr := classifyGenerateFailure(origCtx, runCtx, callErr, err, seq, callDeadline)
			if modelErr {
				run.ErrorCode = errorCodeModel
			}
			finish(status, reason)
			return run, ferr
		}

		turnEnd := time.Now()
		run.Turns = append(run.Turns, Turn{
			ID:           uuid.New(),
			RunID:        run.ID,
			Sequence:     seq,
			InputDigest:  run.ContextDigest,
			OutputDigest: sha256Digest(resp.Output),
			StartedAt:    turnStart,
			FinishedAt:   &turnEnd,
			FinishReason: resp.FinishReason,
		})
		// [F1124-30] Carry the model output forward as the user-visible answer.
		run.FinalOutput = resp.Output
		run.HadCapabilityWrite = run.HadCapabilityWrite || resp.HadCapabilityWrite

		// [F1127-13] resp.RawReasoning is deliberately never read here: it is
		// not copied into Turn, Run, an error or a log record.

		if resp.FinishReason != "" {
			finish(StatusCompleted, resp.FinishReason)
			return run, nil
		}

		// [F1127-11] Duplicate-call guard: dupThreshold consecutive identical
		// outputs mean a stuck loop; stop before MaxTurns would.
		if seq > 1 && resp.Output == lastOutput {
			dupRun++
		} else {
			dupRun = 1
		}
		lastOutput = resp.Output
		if dupRun >= dupThreshold {
			finish(StatusFailed, FinishReasonDuplicateCallGuard)
			return run, fmt.Errorf("%w: %d consecutive identical outputs", ErrDuplicateCallGuard, dupRun)
		}
	}
}
