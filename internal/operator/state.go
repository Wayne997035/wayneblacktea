package operator

// Every state rule lives here, as pure functions over State. The stores only
// lock a row and write it back. [F1224-592]

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Lifecycle is what the user, or repeated failure, set an operator to.
type Lifecycle string

// The stored lifecycles. "running" is not one: it is derived from the lease.
const (
	LifecycleActive   Lifecycle = "active"
	LifecyclePaused   Lifecycle = "paused"
	LifecycleDegraded Lifecycle = "degraded"
	LifecycleDisabled Lifecycle = "disabled"
)

// State is one operator_state row.
type State struct {
	Lifecycle     Lifecycle
	FailureStreak int
	NextRunAt     *time.Time
	BackoffUntil  *time.Time

	// The run in progress; all empty when there is none.
	RunToken     *uuid.UUID
	RunTrigger   Trigger
	RunStartedAt *time.Time
	LeaseUntil   *time.Time

	Cursor []string // newest first

	LastStartedAt    *time.Time
	LastFinishedAt   *time.Time
	LastSuccessAt    *time.Time
	LastFailureAt    *time.Time
	LastOutcome      Outcome
	LastErrorCode    string
	LastRunID        *uuid.UUID
	LastProposals    int
	LastCostMicroUSD int64

	SpendDay      string // Taipei date of SpendMicroUSD
	SpendMicroUSD int64
	LastDryRun    *DryRunResult
	UpdatedAt     time.Time
}

const (
	maxCursor    = 100
	firstBackoff = time.Hour
	nextBackoff  = 6 * time.Hour
)

// errNotDue answers a scheduled claim before its slot.
var errNotDue = errors.New("operator: not due")

func leaseValid(st State, now time.Time) bool {
	return st.RunToken != nil && st.LeaseUntil != nil && st.LeaseUntil.After(now)
}

func initialState(m Manifest, now time.Time) State {
	next := nextSlot(m.Schedule, now)
	return State{Lifecycle: LifecycleActive, NextRunAt: &next, UpdatedAt: now}
}

func pause(st *State) error {
	if st.Lifecycle == LifecycleDisabled {
		return ErrDisabled
	}
	st.Lifecycle = LifecyclePaused
	return nil
}

func resume(st *State, s Schedule, now time.Time) {
	if st.Lifecycle != LifecycleActive {
		activate(st, s, now)
	}
}

// activate clears the failures and moves to the next slot; a missed slot is not
// made up.
func activate(st *State, s Schedule, now time.Time) {
	next := nextSlot(s, now)
	st.Lifecycle, st.FailureStreak, st.BackoffUntil, st.NextRunAt = LifecycleActive, 0, nil, &next
}

// disable leaves the lease alone: the run in progress ends itself.
func disable(st *State) {
	if st.Lifecycle != LifecycleDisabled {
		st.Lifecycle, st.BackoffUntil = LifecycleDisabled, nil
	}
}

type claimRequest struct {
	token   uuid.UUID
	trigger Trigger
	lease   time.Duration
}

// claim starts a run. A scheduled one moves next_run_at on at once, so the same
// slot cannot start twice. [F1224-593] [F1224-594]
func claim(st *State, s Schedule, r claimRequest, now time.Time) error {
	expire(st, now)
	switch {
	case leaseValid(*st, now):
		return ErrAlreadyRunning
	case st.Lifecycle == LifecycleDisabled:
		return ErrDisabled
	}
	if r.trigger == TriggerSchedule {
		if st.Lifecycle != LifecycleActive || st.NextRunAt == nil || st.NextRunAt.After(now) {
			return errNotDue
		}
		next := nextSlot(s, now)
		st.NextRunAt = &next
	}
	token, started, until := r.token, now, now.Add(r.lease)
	st.RunToken, st.RunTrigger, st.RunStartedAt, st.LeaseUntil = &token, r.trigger, &started, &until
	return nil
}

func clearRun(st *State) {
	st.RunToken, st.RunTrigger, st.RunStartedAt, st.LeaseUntil = nil, "", nil, nil
}

// expire collects a run whose lease ran out, which is what a killed process
// leaves behind. It reports whether there was one. [F1224-594]
func expire(st *State, now time.Time) bool {
	if st.RunToken == nil || leaseValid(*st, now) {
		return false
	}
	if st.RunTrigger != TriggerDryRun {
		st.LastOutcome, st.LastErrorCode = OutcomeInterrupted, CodeInterrupted
		st.LastStartedAt, st.LastFinishedAt = st.RunStartedAt, st.LeaseUntil
		st.LastProposals, st.LastCostMicroUSD, st.LastRunID = 0, 0, nil
	}
	clearRun(st)
	return true
}

type finishedRun struct {
	token   uuid.UUID
	trigger Trigger
	cost    int64
	runID   *uuid.UUID // nil when no runtime_runs row exists
	result  Result
}

// finish records the end of a run. A run that no longer holds the token writes
// nothing. [F1224-592] [F1224-593]
func finish(st *State, s Schedule, r finishedRun, now time.Time) error {
	if st.RunToken == nil || *st.RunToken != r.token {
		return errLeaseLost
	}
	started := st.RunStartedAt
	clearRun(st)
	res := r.result
	if r.trigger == TriggerDryRun {
		st.LastDryRun = &DryRunResult{
			FinishedAt: now, Outcome: res.Outcome, ErrorCode: res.ErrorCode,
			CostMicroUSD: r.cost, Items: res.Preview,
		}
		return nil
	}
	finished := now
	st.LastStartedAt, st.LastFinishedAt = started, &finished
	st.LastOutcome, st.LastErrorCode, st.LastRunID = res.Outcome, res.ErrorCode, r.runID
	st.LastProposals, st.LastCostMicroUSD = res.Proposals, r.cost
	st.Cursor = mergeCursor(res.Digests, st.Cursor)
	switch res.Outcome {
	case OutcomeSucceeded, OutcomeNothingToDo, OutcomeNoNewInput:
		st.LastSuccessAt = &finished
		if st.Lifecycle == LifecycleActive || st.Lifecycle == LifecycleDegraded {
			activate(st, s, now)
		}
	case OutcomeFailed:
		st.LastFailureAt = &finished
		countFailure(st, s, res.ErrorCode, now)
	case OutcomeCancelled, OutcomeInterrupted:
	}
	return nil
}

// countFailure backs off and, at MaxFailureStreak, stops the schedule. A spent
// daily budget is not the operator's failure.
func countFailure(st *State, s Schedule, code string, now time.Time) {
	if code == CodeDailyBudget || st.Lifecycle != LifecycleActive {
		return
	}
	st.FailureStreak++
	if st.FailureStreak >= MaxFailureStreak {
		st.Lifecycle, st.BackoffUntil = LifecycleDegraded, nil
		return
	}
	wait := firstBackoff
	if st.FailureStreak > 1 {
		wait = nextBackoff
	}
	until := now.Add(wait)
	next := nextSlot(s, now)
	if until.Before(next) {
		next = until
	}
	st.BackoffUntil, st.NextRunAt = &until, &next
}

// mergeCursor puts fresh digests before old ones, without repeats, and keeps at
// most maxCursor.
func mergeCursor(fresh, old []string) []string {
	var out []string
	seen := make(map[string]bool, len(fresh)+len(old))
	for _, list := range [][]string{fresh, old} {
		for _, d := range list {
			if !seen[d] && len(out) < maxCursor {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

func taipeiDay(t time.Time) string { return t.In(taipei).Format(time.DateOnly) }

// spend adds to the total of day; another day starts over. [F1224-595]
func spend(st *State, day string, micro int64) {
	if st.SpendDay != day {
		st.SpendDay, st.SpendMicroUSD = day, 0
	}
	st.SpendMicroUSD += micro
}

func spentOn(st State, day string) int64 {
	if st.SpendDay != day {
		return 0
	}
	return st.SpendMicroUSD
}
