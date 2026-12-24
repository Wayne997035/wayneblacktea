// Package today is the one query behind "what is being worked on, what is
// waiting on the user, what got done today". The web page (GET /api/today) and
// the get_progress capability both read it, so they cannot disagree.
package today

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/buildinfo"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// Timezone is the zone "today" is counted in. Taiwan has no daylight saving,
// so a fixed offset is exact and cannot fail to load.
const Timezone = "Asia/Taipei"

var zone = time.FixedZone(Timezone, 8*60*60)

const (
	queryLimit    = 500
	maxItems      = 20
	maxTitleRunes = 200
	staleAfter    = 7 * 24 * time.Hour
	unavailable   = "unavailable"
	human         = "human"
)

// noiseProposers are automated sources whose proposals are not worth the
// user's attention. A proposal without a source is kept. [F1224-271]
var noiseProposers = map[string]bool{
	"scheduler:decision_outcome_review": true,
	"wayneblacktea-auto-decision":       true,
}

var lineBreaks = strings.NewReplacer(
	"\n", " ", "\r", " ", "\v", " ", "\f", " ", "\u0085", " ", "\u2028", " ", "\u2029", " ",
)

// clean makes stored text a single line with no boundary marker. Line breaks go
// first, so a marker split across lines is whole when ClipSafe looks for it.
func clean(s string) string { return safetext.ClipSafe(lineBreaks.Replace(s), maxTitleRunes) }

// TaskSource is the one gtd read the service needs.
type TaskSource interface {
	TasksFiltered(ctx context.Context, f gtd.TaskFilter) ([]db.Task, error)
}

// ProposalSource is the one proposal read the service needs.
type ProposalSource interface {
	ListPending(ctx context.Context) ([]db.PendingProposal, error)
}

// SetupItem is something the user has to configure or repair.
type SetupItem struct {
	ID    string
	Title string
}

// Version is the identity of the running build.
type Version struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
}

// Bucket is one of the three lists. Total counts the rows before the list was
// cut; Error is "unavailable" when the source could not be read.
type Bucket[T any] struct {
	Items     []T    `json:"items"`
	Total     int    `json:"total"`
	Truncated bool   `json:"truncated"`
	Error     string `json:"error,omitempty"`
}

// DoingItem is a task in progress.
type DoingItem struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Assignee  string    `json:"assignee"`
	UpdatedAt time.Time `json:"updated_at"`
	Stale     bool      `json:"stale"`
}

// WaitingItem is a setup problem, a task assigned to the user or a pending
// proposal. For a proposal UpdatedAt is its creation time.
type WaitingItem struct {
	Kind         string     `json:"kind"`
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	ProposalType string     `json:"proposal_type,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	Stale        bool       `json:"stale"`
}

// DoneItem is a task completed today.
type DoneItem struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Assignee    string    `json:"assignee"`
	CompletedAt time.Time `json:"completed_at"`
}

// Snapshot is the answer at one instant.
type Snapshot struct {
	// At is the instant in Timezone, for text renderings.
	At          time.Time           `json:"-"`
	GeneratedAt string              `json:"generated_at"`
	Timezone    string              `json:"timezone"`
	Day         string              `json:"day"`
	Version     Version             `json:"version"`
	Doing       Bucket[DoingItem]   `json:"doing"`
	Waiting     Bucket[WaitingItem] `json:"waiting"`
	DoneToday   Bucket[DoneItem]    `json:"done_today"`
	// Notice is the one thing worth saying now; absent when there is nothing.
	Notice *Notice `json:"notice,omitempty"`
}

// Service builds snapshots. It holds no state between calls.
type Service struct {
	tasks     TaskSource
	proposals ProposalSource
	setup     func(context.Context) []SetupItem
	mutes     MuteStore
	clock     ActionClock
}

// New returns a Service reading tasks and proposals.
func New(tasks TaskSource, proposals ProposalSource) *Service {
	return &Service{tasks: tasks, proposals: proposals}
}

// SetSetupSource sets where setup problems come from. It MUST be called before
// the server starts serving and never after: Build reads it without a lock.
func (s *Service) SetSetupSource(f func(context.Context) []SetupItem) { s.setup = f }

// Build reads the three lists as of now. A source that fails marks its own
// block and leaves the others. [F1224-270] [F1224-273]
func (s *Service) Build(ctx context.Context, now time.Time) Snapshot {
	local := now.In(zone)
	year, month, day := local.Date()
	dayStart := time.Date(year, month, day, 0, 0, 0, 0, zone)
	return Snapshot{
		At:          local,
		GeneratedAt: local.Format(time.RFC3339),
		Timezone:    Timezone,
		Day:         local.Format(time.DateOnly),
		Version: Version{
			Version:   buildinfo.EffectiveVersion(),
			Commit:    buildinfo.Commit,
			BuildDate: buildinfo.Date,
		},
		Doing:     s.doing(ctx, now),
		Waiting:   s.waiting(ctx, now),
		DoneToday: s.doneToday(ctx, dayStart),
		Notice:    s.notice(ctx, now),
	}
}

// newBucket counts the rows before cutting the list. [F1224-272]
func newBucket[T any](items []T, truncated bool) Bucket[T] {
	total := len(items)
	items = items[:min(total, maxItems)]
	if items == nil {
		items = []T{}
	}
	return Bucket[T]{Items: items, Total: total, Truncated: truncated}
}

// failedBucket logs the cause; the caller is only told it is unavailable.
func failedBucket[T any](block string, err error) Bucket[T] {
	slog.Warn("today: source failed", "block", block, "error", err)
	return Bucket[T]{Items: []T{}, Error: unavailable}
}

// queryTasks reports whether the query came back full, meaning rows may be
// missing.
func (s *Service) queryTasks(ctx context.Context, f gtd.TaskFilter) ([]db.Task, bool, error) {
	f.Limit = queryLimit
	rows, err := s.tasks.TasksFiltered(ctx, f)
	if err != nil {
		return nil, false, fmt.Errorf("today: %s tasks: %w", f.Status, err)
	}
	return rows, len(rows) >= queryLimit, nil
}

func assignee(t db.Task) string {
	if canonical, err := gtd.NormalizeActor(t.Assignee.String); err == nil {
		return canonical
	}
	return clean(t.Assignee.String)
}

// openTasks keeps the rows that are (or are not) the user's, by priority and
// then most recently updated.
func openTasks(rows []db.Task, mine bool) []db.Task {
	out := slices.DeleteFunc(slices.Clone(rows), func(t db.Task) bool { return (assignee(t) == human) != mine })
	slices.SortStableFunc(out, func(a, b db.Task) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), b.UpdatedAt.Time.Compare(a.UpdatedAt.Time))
	})
	return out
}

func stale(now, t time.Time) bool { return now.Sub(t) > staleAfter }

func (s *Service) doing(ctx context.Context, now time.Time) Bucket[DoingItem] {
	rows, full, err := s.queryTasks(ctx, gtd.TaskFilter{Status: string(gtd.TaskStatusInProgress)})
	if err != nil {
		return failedBucket[DoingItem]("doing", err)
	}
	var items []DoingItem
	for _, t := range openTasks(rows, false) {
		items = append(items, DoingItem{
			ID: t.ID.String(), Title: clean(t.Title), Assignee: assignee(t),
			UpdatedAt: t.UpdatedAt.Time.UTC(), Stale: stale(now, t.UpdatedAt.Time),
		})
	}
	return newBucket(items, full)
}

// waiting lists setup problems, then the user's open tasks, then proposals.
func (s *Service) waiting(ctx context.Context, now time.Time) Bucket[WaitingItem] {
	rows, full, err := s.queryTasks(ctx, gtd.TaskFilter{Status: "active"})
	if err != nil {
		return failedBucket[WaitingItem]("waiting", err)
	}
	proposals, err := s.pendingProposals(ctx)
	if err != nil {
		return failedBucket[WaitingItem]("waiting", err)
	}
	items := s.setupItems(ctx)
	for _, t := range openTasks(rows, true) {
		updated := t.UpdatedAt.Time.UTC()
		items = append(items, WaitingItem{
			Kind: "task", ID: t.ID.String(), Title: clean(t.Title),
			UpdatedAt: &updated, Stale: stale(now, updated),
		})
	}
	for _, p := range proposals {
		created := p.CreatedAt.Time.UTC()
		items = append(items, WaitingItem{
			Kind: "proposal", ID: p.ID.String(), Title: proposalTitle(p), ProposalType: clean(p.Type),
			UpdatedAt: &created, Stale: stale(now, created),
		})
	}
	return newBucket(items, full)
}

func (s *Service) setupItems(ctx context.Context) []WaitingItem {
	if s.setup == nil {
		return nil
	}
	var items []WaitingItem
	for _, it := range s.setup(ctx) {
		items = append(items, WaitingItem{Kind: "setup", ID: it.ID, Title: clean(it.Title)})
	}
	return items
}

// pendingProposals drops the noise sources and puts the newest first.
func (s *Service) pendingProposals(ctx context.Context) ([]db.PendingProposal, error) {
	rows, err := s.proposals.ListPending(ctx)
	if err != nil {
		return nil, fmt.Errorf("today: pending proposals: %w", err)
	}
	out := slices.DeleteFunc(slices.Clone(rows), func(p db.PendingProposal) bool {
		return p.ProposedBy.Valid && noiseProposers[p.ProposedBy.String]
	})
	slices.SortStableFunc(out, func(a, b db.PendingProposal) int { return b.CreatedAt.Time.Compare(a.CreatedAt.Time) })
	return out, nil
}

// proposalTitle is the payload's title, else its name, else its type.
func proposalTitle(p db.PendingProposal) string {
	var payload map[string]any
	if err := json.Unmarshal(p.Payload, &payload); err == nil {
		for _, key := range []string{"title", "name"} {
			if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
				return clean(v)
			}
		}
	}
	return clean(p.Type + " proposal")
}

// doneToday filters by completion time in the query: the row limit would
// otherwise be spent on old completions. [F1224-272]
func (s *Service) doneToday(ctx context.Context, dayStart time.Time) Bucket[DoneItem] {
	rows, full, err := s.queryTasks(ctx, gtd.TaskFilter{
		Status: string(gtd.TaskStatusCompleted), CompletedSince: &dayStart,
	})
	if err != nil {
		return failedBucket[DoneItem]("done_today", err)
	}
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b db.Task) int { return b.CompletedAt.Time.Compare(a.CompletedAt.Time) })
	var items []DoneItem
	for _, t := range rows {
		items = append(items, DoneItem{
			ID: t.ID.String(), Title: clean(t.Title), Assignee: assignee(t), CompletedAt: t.CompletedAt.Time.UTC(),
		})
	}
	return newBucket(items, full)
}
