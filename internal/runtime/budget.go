package runtime

import "time"

// FinishReason is the reason a Runtime run stopped.
type FinishReason string

const (
	// FinishReasonMaxTurns means the turn count exceeded Budget.MaxTurns.
	FinishReasonMaxTurns FinishReason = "max_turns_exceeded"
	// FinishReasonMaxDuration means the wall-clock duration exceeded Budget.MaxDuration.
	FinishReasonMaxDuration FinishReason = "max_duration_exceeded"
	// FinishReasonMaxCost means the cost exceeded Budget.MaxCostMicroUSD.
	FinishReasonMaxCost FinishReason = "max_cost_exceeded"
)

// Interactive defaults. There is deliberately no cost default: the spec pack
// only says "configurable cost ceiling" with no number.
const (
	DefaultInteractiveMaxTurns     = 12
	DefaultInteractiveMaxToolCalls = 20
	DefaultInteractiveMaxDuration  = 120 * time.Second

	// [F1127-20] External writes are denied in Phase 1-2 (GTD decision 7a77498c).
	DefaultInteractiveMaxExternalWrites = 0
	DefaultOperatorMaxExternalWrites    = 0
)

// Budget is the set of per-run limits. A limit <= 0 means "unset": that
// dimension is not checked. Callers that forget to fill a limit therefore get
// no enforcement for it, so the wiring layer must populate defaults.
type Budget struct {
	MaxTurns int
	// MaxToolCalls is configuration only. [F1123-31] CheckExceeded does NOT
	// evaluate it: Elapsed has no tool-call counter until a later slice.
	MaxToolCalls    int
	MaxDuration     time.Duration
	MaxCostMicroUSD int64
	// MaxExternalWrites is the number of external writes a run may attempt.
	// [F1127-20] Opposite zero-value semantics to every other dimension:
	// 0 = deny every external write (not 'disabled'); other dimensions treat
	// <= 0 as unset. Evaluated only through ExternalWriteAllowed, never by
	// CheckExceeded. The JSON key is the Go field name (no tag); do not rename.
	MaxExternalWrites int
}

// Elapsed holds the running counters compared against a Budget.
type Elapsed struct {
	Turns        int
	Duration     time.Duration
	CostMicroUSD int64
}

// CheckExceeded reports whether any budget dimension is exceeded and why.
//
// [F1123-31] When several dimensions are exceeded at once, the evaluation
// order is duration, then cost, then turns (a slow/hung call is the most
// urgent stop signal). Do not reorder. Comparison is strictly greater-than:
// a value exactly equal to its limit is not exceeded.
//
// [F1123-32] A limit <= 0 disables that dimension's check (0 never means
// "any usage exceeds"). Within limits it returns (false, "").
func (b Budget) CheckExceeded(e Elapsed) (exceeded bool, reason FinishReason) {
	if b.MaxDuration > 0 && e.Duration > b.MaxDuration {
		return true, FinishReasonMaxDuration
	}
	if b.MaxCostMicroUSD > 0 && e.CostMicroUSD > b.MaxCostMicroUSD {
		return true, FinishReasonMaxCost
	}
	if b.MaxTurns > 0 && e.Turns > b.MaxTurns {
		return true, FinishReasonMaxTurns
	}
	return false, ""
}

// ExternalWriteAllowed reports whether attemptedCount external writes fit in
// the budget. [F1127-21] A real comparison, not a constant: with
// MaxExternalWrites == 0 every attempt (>= 1) is denied. It is deliberately
// NOT called by CheckExceeded, whose <= 0 means "disabled".
func (b Budget) ExternalWriteAllowed(attemptedCount int) bool {
	return attemptedCount <= b.MaxExternalWrites
}

// NewInteractiveBudget returns the default budget for an interactive run.
// MaxCostMicroUSD stays 0 (no default cost ceiling, see above). [F1124-33]
// Wiring layers use this instead of a zero Budget{}: RunLoop rejects a
// non-positive MaxTurns/MaxDuration, while CheckExceeded keeps treating
// <= 0 as "dimension disabled". A positive MaxCostMicroUSD is enforced by the
// loop, which feeds the accumulated cost into CheckExceeded. [F1209-24]
// MaxExternalWrites is set explicitly to 0 (deny all). [F1127-22]
func NewInteractiveBudget() Budget {
	return Budget{
		MaxTurns:          DefaultInteractiveMaxTurns,
		MaxToolCalls:      DefaultInteractiveMaxToolCalls,
		MaxDuration:       DefaultInteractiveMaxDuration,
		MaxExternalWrites: DefaultInteractiveMaxExternalWrites,
	}
}
