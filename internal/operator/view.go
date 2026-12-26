package operator

import (
	"time"

	"github.com/google/uuid"
)

// Statuses that are not a lifecycle.
const (
	statusRunning       = "running"
	statusNotConfigured = "not_configured"
)

// Overview, View, LastRun and DryRunResult are the bodies of /api/operators.
// [F1224-596]
type Overview struct {
	Operators          []View `json:"operators"`
	DailySpentMicroUSD int64  `json:"daily_spent_micro_usd"`
	DailyLimitMicroUSD int64  `json:"daily_limit_micro_usd"`
}

// View is one operator as the user sees it.
type View struct {
	Key                string        `json:"key"`
	Version            int           `json:"version"`
	Manifest           Manifest      `json:"manifest"`
	Status             string        `json:"status"`
	Lifecycle          Lifecycle     `json:"lifecycle"`
	FailureStreak      int           `json:"failure_streak"`
	NextRunAt          *time.Time    `json:"next_run_at,omitempty"`
	BackoffUntil       *time.Time    `json:"backoff_until,omitempty"`
	LastRun            *LastRun      `json:"last_run,omitempty"`
	TodaySpentMicroUSD int64         `json:"today_spent_micro_usd"`
	DryRun             *DryRunResult `json:"dry_run,omitempty"`
}

// LastRun is the latest run that was not a dry run.
type LastRun struct {
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   time.Time  `json:"finished_at"`
	Outcome      Outcome    `json:"outcome"`
	ErrorCode    string     `json:"error_code,omitempty"`
	Proposals    int        `json:"proposals"`
	CostMicroUSD int64      `json:"cost_micro_usd"`
	RunID        *uuid.UUID `json:"run_id,omitempty"`
}

// DryRunResult is what the latest dry run would have done.
type DryRunResult struct {
	FinishedAt   time.Time     `json:"finished_at"`
	Outcome      Outcome       `json:"outcome"`
	ErrorCode    string        `json:"error_code,omitempty"`
	CostMicroUSD int64         `json:"cost_micro_usd"`
	Items        []PreviewItem `json:"items"`
}

func apiTime(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func apiTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	out := apiTime(*t)
	return &out
}

// viewOf renders one operator. An expired lease that Tick has not collected yet
// shows as not running. [F1224-596]
func viewOf(m Manifest, st State, configured bool, now time.Time) View {
	v := View{
		Key: m.Key, Version: m.Version, Manifest: m,
		Status: string(st.Lifecycle), Lifecycle: st.Lifecycle, FailureStreak: st.FailureStreak,
		BackoffUntil:       apiTimePtr(st.BackoffUntil),
		LastRun:            lastRunOf(st),
		TodaySpentMicroUSD: spentOn(st, taipeiDay(now)),
		DryRun:             dryRunOf(st.LastDryRun),
	}
	switch {
	case leaseValid(st, now):
		v.Status = statusRunning
	case !configured:
		v.Status = statusNotConfigured
	}
	if configured && st.Lifecycle == LifecycleActive {
		v.NextRunAt = apiTimePtr(st.NextRunAt)
	}
	return v
}

func lastRunOf(st State) *LastRun {
	if st.LastFinishedAt == nil {
		return nil
	}
	run := &LastRun{
		FinishedAt: apiTime(*st.LastFinishedAt), Outcome: st.LastOutcome, ErrorCode: st.LastErrorCode,
		Proposals: st.LastProposals, CostMicroUSD: st.LastCostMicroUSD, RunID: st.LastRunID,
	}
	if st.LastStartedAt != nil {
		run.StartedAt = apiTime(*st.LastStartedAt)
	}
	return run
}

// dryRunOf always returns a non-nil items list.
func dryRunOf(d *DryRunResult) *DryRunResult {
	if d == nil {
		return nil
	}
	out := *d
	out.FinishedAt = apiTime(d.FinishedAt)
	out.Items = append([]PreviewItem{}, d.Items...)
	return &out
}
