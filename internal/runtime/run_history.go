package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
)

// ErrInvalidRunQuery is a filter or cursor RunHistory.Page does not accept.
var ErrInvalidRunQuery = errors.New("runtime: invalid run query")

// The filters of the run history; "" is every run. [F1224-568]
const (
	RunFilterFailed   = "failed"
	RunFilterAwaiting = "awaiting"
	RunFilterDenied   = "denied"
)

const (
	runApprovalAwaiting = "awaiting"
	runApprovalExpired  = "expired"

	runPageSize = 20
	// maxCursorMillis is the end of the year 9999; a larger value overflows the
	// time the database is asked for.
	maxCursorMillis = 253402300799999
)

// RunCursor is the last run of the previous page.
type RunCursor struct {
	StartedAt time.Time
	ID        uuid.UUID
}

// RunQuery is one read of the run list, newest first and by id descending at
// the same time.
type RunQuery struct {
	Filter string
	Before *RunCursor // nil is the first page
	Now    time.Time  // what a proposal's expiry is judged against
	Limit  int
}

// RunRow is the part of a runtime_runs row the history shows.
type RunRow struct {
	ID           uuid.UUID
	TriggerType  string
	Status       string
	FinishReason string
	ErrorCode    string
	StartedAt    time.Time
}

// SpanRow is the part of a trace_spans row the history reads.
type SpanRow struct {
	RunID      uuid.UUID
	Type       trace.SpanType
	StartedAt  time.Time
	FinishedAt time.Time
	Metadata   trace.Metadata
}

// ActionRow is a runtime_actions row with the state of its proposal;
// ApprovalState is "" for an action that needed no approval.
type ActionRow struct {
	RunID         uuid.UUID
	Capability    string
	Status        string
	ErrorCode     string
	ApprovalState string
	ExpiresAt     time.Time
}

// RunHistoryStore reads what finished runs left behind. NewPGRunHistoryStore and
// sqlite.NewRunHistoryStore implement it.
type RunHistoryStore interface {
	ListRuns(ctx context.Context, q RunQuery) ([]RunRow, error)
	// ListSpans returns the spans of the runs, each run's ordered by sequence.
	ListSpans(ctx context.Context, runIDs []uuid.UUID) ([]SpanRow, error)
	// ListActions returns the actions of the runs, ordered by started_at.
	ListActions(ctx context.Context, runIDs []uuid.UUID) ([]ActionRow, error)
}

// RunPage is one page of GET /api/runtime/runs.
type RunPage struct {
	Runs       []RunSummary `json:"runs"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// RunSummary is one run. It has no field for conversation text, tool arguments
// or error messages.
type RunSummary struct {
	ID           uuid.UUID   `json:"id"`
	TriggerType  string      `json:"trigger_type"`
	Status       string      `json:"status"`
	FinishReason string      `json:"finish_reason,omitempty"`
	ErrorCode    string      `json:"error_code,omitempty"`
	StartedAt    time.Time   `json:"started_at"`
	StepCount    int         `json:"step_count"`
	Models       []string    `json:"models"`
	CostMicroUSD int64       `json:"cost_micro_usd"`
	CostComplete bool        `json:"cost_complete"`
	Actions      []RunAction `json:"actions"`
	Steps        []RunStep   `json:"steps"`
}

// RunAction is one capability a run asked for.
type RunAction struct {
	Capability string `json:"capability"`
	Status     string `json:"status"`
	ErrorCode  string `json:"error_code,omitempty"`
	Approval   string `json:"approval,omitempty"`
}

// RunStep is one trace span of a run.
type RunStep struct {
	Type         trace.SpanType `json:"type"`
	DurationMS   int64          `json:"duration_ms"`
	Turn         int            `json:"turn,omitempty"`
	Status       string         `json:"status,omitempty"`
	Model        string         `json:"model,omitempty"`
	Capability   string         `json:"capability,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
	ErrorCode    string         `json:"error_code,omitempty"`
}

// RunHistory is the read side of the runs. [F1224-565]
type RunHistory struct {
	store RunHistoryStore
	now   func() time.Time
}

// NewRunHistory reads through store. A nil now means time.Now.
func NewRunHistory(store RunHistoryStore, now func() time.Time) *RunHistory {
	if now == nil {
		now = time.Now
	}
	return &RunHistory{store: store, now: now}
}

// Page returns up to 20 runs after cursor ("" is the first page). The filter and
// the cursor are checked before the store is touched. [F1224-565] [F1224-568]
func (h *RunHistory) Page(ctx context.Context, filter, cursor string) (RunPage, error) {
	switch filter {
	case "", RunFilterFailed, RunFilterAwaiting, RunFilterDenied:
	default:
		return RunPage{}, ErrInvalidRunQuery
	}
	// One row more than the page says whether there is a next one.
	q := RunQuery{Filter: filter, Limit: runPageSize + 1}
	if cursor != "" {
		before, ok := parseRunCursor(cursor)
		if !ok {
			return RunPage{}, ErrInvalidRunQuery
		}
		q.Before = &before
	}
	q.Now = h.now().UTC().Truncate(time.Millisecond)

	page := RunPage{Runs: []RunSummary{}}
	rows, err := h.store.ListRuns(ctx, q)
	if err != nil {
		return RunPage{}, fmt.Errorf("run history: list runs: %w", err)
	}
	if len(rows) == 0 {
		return page, nil
	}
	if len(rows) > runPageSize {
		rows = rows[:runPageSize]
		page.NextCursor = formatRunCursor(rows[runPageSize-1])
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	spans, err := h.store.ListSpans(ctx, ids)
	if err != nil {
		return RunPage{}, fmt.Errorf("run history: list spans: %w", err)
	}
	actions, err := h.store.ListActions(ctx, ids)
	if err != nil {
		return RunPage{}, fmt.Errorf("run history: list actions: %w", err)
	}
	spansOf := map[uuid.UUID][]SpanRow{}
	for _, s := range spans {
		spansOf[s.RunID] = append(spansOf[s.RunID], s)
	}
	actionsOf := map[uuid.UUID][]ActionRow{}
	for _, a := range actions {
		actionsOf[a.RunID] = append(actionsOf[a.RunID], a)
	}
	for _, r := range rows {
		page.Runs = append(page.Runs, summarizeRun(r, spansOf[r.ID], actionsOf[r.ID], q.Now))
	}
	return page, nil
}

// formatRunCursor relies on every writer truncating started_at to milliseconds
// (pgTime, sqlite.rtTime): the cursor then holds the stored value exactly.
func formatRunCursor(r RunRow) string {
	return strconv.FormatInt(r.StartedAt.UnixMilli(), 10) + "." + r.ID.String()
}

// parseRunCursor reads "<unix milliseconds>.<uuid>". [F1224-565]
func parseRunCursor(s string) (RunCursor, bool) {
	millis, id, found := strings.Cut(s, ".")
	if !found {
		return RunCursor{}, false
	}
	ms, err := strconv.ParseUint(millis, 10, 64)
	if err != nil || ms < 1 || ms > maxCursorMillis {
		return RunCursor{}, false
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return RunCursor{}, false
	}
	return RunCursor{StartedAt: time.UnixMilli(int64(ms)).UTC(), ID: parsed}, true
}

// summarizeRun is what one run did. Steps, models and cost come from the spans:
// a failed model call has a span but no runtime_turns row. [F1224-566]
func summarizeRun(r RunRow, spans []SpanRow, actions []ActionRow, now time.Time) RunSummary {
	out := RunSummary{
		ID: r.ID, TriggerType: r.TriggerType, Status: r.Status,
		FinishReason: r.FinishReason, ErrorCode: r.ErrorCode, StartedAt: r.StartedAt.UTC(),
		Models: []string{}, Actions: []RunAction{}, Steps: []RunStep{},
		// With no trace at all nothing is known about what was spent.
		CostComplete: len(spans) > 0,
	}
	for _, s := range spans {
		m := s.Metadata
		out.Steps = append(out.Steps, RunStep{
			Type: s.Type, DurationMS: max(0, s.FinishedAt.Sub(s.StartedAt).Milliseconds()),
			Turn: m.Turn, Status: m.Status, Model: m.Model, Capability: m.Capability,
			FinishReason: m.FinishReason, ErrorCode: m.ErrorCode,
		})
		if s.Type != trace.SpanModelCall {
			continue
		}
		out.StepCount++
		if m.Model != "" && !slices.Contains(out.Models, m.Model) {
			out.Models = append(out.Models, m.Model)
		}
		out.CostMicroUSD += m.CostMicroUSD
		// A failed call may still be charged by the provider.
		if m.Status != spanStatusOK || !costKnown(m) {
			out.CostComplete = false
		}
	}
	for _, a := range actions {
		out.Actions = append(out.Actions, RunAction{
			Capability: a.Capability, Status: a.Status, ErrorCode: a.ErrorCode,
			Approval: approvalOf(a, now),
		})
	}
	return out
}

// approvalOf is the proposal state as of now. An awaiting proposal expires at
// its expires_at, the rule capability.approvalView applies. [F1224-567]
func approvalOf(a ActionRow, now time.Time) string {
	if a.ApprovalState == runApprovalAwaiting && !now.Before(a.ExpiresAt) {
		return runApprovalExpired
	}
	return a.ApprovalState
}

// costKnown reports whether the recorded cost of a call is the whole cost: an
// amount above zero, or zero for tokens on a model that is free. A model with no
// price is recorded as zero and must not read as free. [F1224-566]
func costKnown(m trace.Metadata) bool {
	if m.CostMicroUSD > 0 {
		return true
	}
	if m.InputTokens+m.OutputTokens <= 0 {
		return false
	}
	micro, known := aicost.CostMicroUSD(m.Model, int64(m.InputTokens), int64(m.OutputTokens))
	return known && micro == 0
}
