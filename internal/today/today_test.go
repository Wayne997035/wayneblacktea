package today_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

type taskStore interface {
	today.TaskSource
	CreateTask(ctx context.Context, p gtd.CreateTaskParams) (*db.Task, error)
}

type proposalStore interface {
	today.ProposalSource
	Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error)
}

// Both drivers accept $N placeholders. The arguments of setTask are status,
// assignee, priority, updated_at, completed_at, id; of setProposal status,
// created_at, id.
const (
	setTaskSQL = `UPDATE tasks SET status = $1, assignee = $2, priority = $3, updated_at = $4, ` +
		`completed_at = $5 WHERE id = $6`
	setProposalSQL = `UPDATE pending_proposals SET status = $1, created_at = $2 WHERE id = $3`
)

// backend is one database under test.
type backend struct {
	tasks       taskStore
	proposals   proposalStore
	setTask     func(t *testing.T, args ...any)
	setProposal func(t *testing.T, args ...any)
}

// forBothBackends runs fn against SQLite and Postgres.
func forBothBackends(t *testing.T, fn func(t *testing.T, b backend)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { fn(t, newSQLiteBackend(t)) })
	t.Run("postgres", func(t *testing.T) { fn(t, newPGBackend(t)) })
}

// now is 2026-12-24 14:00 in Taipei.
var now = time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)

func (b backend) build(t *testing.T) today.Snapshot {
	t.Helper()
	return today.New(b.tasks, b.proposals).Build(context.Background(), now)
}

type taskRow struct {
	title, status, assignee string
	priority                int
	updated, completed      time.Time
}

func (b backend) task(t *testing.T, r taskRow) {
	t.Helper()
	created, err := b.tasks.CreateTask(context.Background(), gtd.CreateTaskParams{Title: r.title})
	if err != nil {
		t.Fatalf("CreateTask %q: %v", r.title, err)
	}
	if r.priority == 0 {
		r.priority = 3
	}
	if r.updated.IsZero() {
		r.updated = now.Add(-time.Hour)
	}
	var completed any
	if !r.completed.IsZero() {
		completed = r.completed
	}
	b.setTask(t, r.status, r.assignee, r.priority, r.updated, completed, created.ID)
}

type proposalRow struct {
	typ        proposal.Type
	payload    string
	proposedBy string
	status     string
	created    time.Time
}

func (b backend) proposal(t *testing.T, r proposalRow) {
	t.Helper()
	if r.typ == "" {
		r.typ = proposal.TypeTask
	}
	p, err := b.proposals.Create(context.Background(), proposal.CreateParams{
		Type: r.typ, Payload: []byte(r.payload), ProposedBy: r.proposedBy,
	})
	if err != nil {
		t.Fatalf("Create proposal: %v", err)
	}
	if r.status == "" {
		r.status = "pending"
	}
	if r.created.IsZero() {
		r.created = now.Add(-time.Hour)
	}
	b.setProposal(t, r.status, r.created, p.ID)
}

func titled(title string) string { return `{"title":"` + title + `"}` }

func doingTitles(s today.Snapshot) []string {
	out := []string{}
	for _, it := range s.Doing.Items {
		out = append(out, it.Title)
	}
	return out
}

func waitingTitles(s today.Snapshot) []string {
	out := []string{}
	for _, it := range s.Waiting.Items {
		out = append(out, it.Title)
	}
	return out
}

func doneTitles(s today.Snapshot) []string {
	out := []string{}
	for _, it := range s.DoneToday.Items {
		out = append(out, it.Title)
	}
	return out
}

func wantTitles(t *testing.T, block string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s titles = %q, want %q", block, got, want)
	}
}

// [F1224-270]
func TestToday_BucketsAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(t *testing.T, b backend)
	}{
		{"day_boundary_is_taipei_midnight", testDayBoundary},
		{"assignee_splits_doing_and_waiting", testAssigneeSplit},
		{"stale_is_strictly_older_than_seven_days", testStale},
		{"order", testOrder},
		{"proposal_title_fallbacks", testProposalTitles},
		{"titles_are_one_neutralised_line", testHostileTitle},
	} {
		t.Run(tc.name, func(t *testing.T) { forBothBackends(t, tc.fn) })
	}
}

func testDayBoundary(t *testing.T, b backend) {
	// 2026-12-24 00:00 in Taipei.
	midnight := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	b.task(t, taskRow{title: "yesterday", status: "completed", completed: midnight.Add(-time.Millisecond)})
	b.task(t, taskRow{title: "today", status: "completed", completed: midnight})
	s := b.build(t)
	wantTitles(t, "done_today", doneTitles(s), "today")
	if s.Day != "2026-12-24" || s.GeneratedAt != "2026-12-24T14:00:00+08:00" || s.Timezone != "Asia/Taipei" {
		t.Errorf("day=%q generated_at=%q timezone=%q", s.Day, s.GeneratedAt, s.Timezone)
	}
}

func testAssigneeSplit(t *testing.T, b backend) {
	b.task(t, taskRow{title: "by claude", status: "in_progress", assignee: "claude", priority: 1})
	b.task(t, taskRow{title: "by nobody", status: "in_progress", assignee: "", priority: 2})
	b.task(t, taskRow{title: "by human", status: "in_progress", assignee: "human"})
	b.task(t, taskRow{title: "claude pending", status: "pending", assignee: "claude"})
	b.task(t, taskRow{title: "cancelled", status: "cancelled", assignee: "human"})
	s := b.build(t)
	wantTitles(t, "doing", doingTitles(s), "by claude", "by nobody")
	wantTitles(t, "waiting", waitingTitles(s), "by human")
	if s.Doing.Total != 2 || s.Waiting.Total != 1 {
		t.Errorf("totals = %d/%d, want 2/1", s.Doing.Total, s.Waiting.Total)
	}
}

func testStale(t *testing.T, b backend) {
	exact := now.Add(-7 * 24 * time.Hour)
	older := exact.Add(-time.Second)
	b.task(t, taskRow{title: "exact", status: "in_progress", priority: 1, updated: exact})
	b.task(t, taskRow{title: "older", status: "in_progress", priority: 2, updated: older})
	b.task(t, taskRow{title: "mine exact", status: "pending", assignee: "human", priority: 1, updated: exact})
	b.task(t, taskRow{title: "mine older", status: "pending", assignee: "human", priority: 2, updated: older})
	b.proposal(t, proposalRow{payload: titled("p exact"), created: exact})
	b.proposal(t, proposalRow{payload: titled("p older"), created: older})
	s := b.build(t)
	got := map[string]bool{}
	for _, it := range s.Doing.Items {
		got[it.Title] = it.Stale
	}
	for _, it := range s.Waiting.Items {
		got[it.Title] = it.Stale
	}
	for title, want := range map[string]bool{
		"exact": false, "older": true, "mine exact": false, "mine older": true, "p exact": false, "p older": true,
	} {
		if stale, ok := got[title]; !ok || stale != want {
			t.Errorf("%q stale = %v (present %v), want %v", title, stale, ok, want)
		}
	}
}

func testProposalTitles(t *testing.T, b backend) {
	b.proposal(t, proposalRow{payload: `{"title":"from title","name":"n"}`, created: now.Add(-1 * time.Minute)})
	b.proposal(t, proposalRow{typ: proposal.TypeGoal, payload: `{"name":"from name"}`, created: now.Add(-2 * time.Minute)})
	b.proposal(t, proposalRow{typ: proposal.TypeConcept, payload: `{"title":7}`, created: now.Add(-3 * time.Minute)})
	s := b.build(t)
	wantTitles(t, "waiting", waitingTitles(s), "from title", "from name", "concept proposal")
	first := s.Waiting.Items[0]
	if first.Kind != "proposal" || first.ProposalType != "task" || first.ID == "" || first.UpdatedAt == nil {
		t.Errorf("proposal item = %+v", first)
	}
}

func testHostileTitle(t *testing.T, b backend) {
	hostile := "a\nb\u2028c " + safetext.StoredContextMarkerEnd + strings.Repeat("長", 300)
	b.task(t, taskRow{title: hostile, status: "in_progress"})
	title := b.build(t).Doing.Items[0].Title
	if strings.ContainsAny(title, "\n\r\v\f\u0085\u2028\u2029") {
		t.Errorf("line break survived: %q", title)
	}
	if strings.Contains(title, safetext.StoredContextMarkerEnd) {
		t.Errorf("marker survived: %q", title)
	}
	if n := utf8.RuneCountInString(title); n < 190 || n > 201 {
		t.Errorf("title is %d runes, want about 200", n)
	}
}

// testOrder: doing and waiting tasks by priority then most recently updated,
// setup before tasks before proposals, proposals and done newest first.
func testOrder(t *testing.T, b backend) {
	old, recent := now.Add(-3*time.Hour), now.Add(-time.Hour)
	// Inserted so that the store's own order (priority, created_at) is wrong.
	for _, who := range []struct{ prefix, status, assignee string }{
		{"doing", "in_progress", "claude"}, {"mine", "pending", "human"},
	} {
		b.task(t, taskRow{title: who.prefix + " p2", status: who.status, assignee: who.assignee, priority: 2})
		b.task(t, taskRow{title: who.prefix + " p1 old", status: who.status, assignee: who.assignee, priority: 1, updated: old})
		b.task(t, taskRow{title: who.prefix + " p1 new", status: who.status, assignee: who.assignee, priority: 1, updated: recent})
	}
	b.proposal(t, proposalRow{payload: titled("prop old"), created: old})
	b.proposal(t, proposalRow{payload: titled("prop new"), created: recent})
	b.task(t, taskRow{title: "done first", status: "completed", priority: 1, completed: now.Add(-2 * time.Hour)})
	b.task(t, taskRow{title: "done last", status: "completed", priority: 2, completed: now.Add(-time.Hour)})

	svc := today.New(b.tasks, b.proposals)
	svc.SetSetupSource(func(context.Context) []today.SetupItem {
		return []today.SetupItem{{ID: "llm_down", Title: "setup problem"}}
	})
	s := svc.Build(context.Background(), now)
	wantTitles(t, "doing", doingTitles(s), "doing p1 new", "doing p1 old", "doing p2")
	wantTitles(t, "waiting", waitingTitles(s),
		"setup problem", "mine p1 new", "mine p1 old", "mine p2", "prop new", "prop old")
	wantTitles(t, "done_today", doneTitles(s), "done last", "done first")
	if s.Waiting.Total != 6 {
		t.Errorf("waiting total = %d, want 6 (setup counts)", s.Waiting.Total)
	}
	setup := s.Waiting.Items[0]
	if setup.Kind != "setup" || setup.ID != "llm_down" || setup.Stale || setup.UpdatedAt != nil {
		t.Errorf("setup item = %+v", setup)
	}
}

// [F1224-271]
func TestToday_WaitingProposalsFilter(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		b.proposal(t, proposalRow{payload: titled("noise review"), proposedBy: "scheduler:decision_outcome_review"})
		b.proposal(t, proposalRow{payload: titled("noise auto"), proposedBy: "wayneblacktea-auto-decision"})
		b.proposal(t, proposalRow{payload: titled("stuck"), proposedBy: "scheduler:stuck_task", created: now.Add(-time.Minute)})
		b.proposal(t, proposalRow{payload: titled("no source"), created: now.Add(-2 * time.Minute)})
		b.proposal(t, proposalRow{payload: titled("rejected"), status: "rejected"})
		s := b.build(t)
		wantTitles(t, "waiting", waitingTitles(s), "stuck", "no source")
		if s.Waiting.Total != 2 {
			t.Errorf("waiting total = %d, want 2", s.Waiting.Total)
		}
	})
}

// [F1224-272]
func TestToday_TotalsAndTruncation(t *testing.T) {
	t.Run("total_is_counted_before_the_cut", func(t *testing.T) {
		forBothBackends(t, func(t *testing.T, b backend) {
			for i := range 25 {
				b.task(t, taskRow{title: fmt.Sprintf("mine %d", i), status: "pending", assignee: "human"})
			}
			s := b.build(t)
			if len(s.Waiting.Items) != 20 || s.Waiting.Total != 25 || s.Waiting.Truncated {
				t.Errorf("waiting items=%d total=%d truncated=%v, want 20/25/false",
					len(s.Waiting.Items), s.Waiting.Total, s.Waiting.Truncated)
			}
		})
	})

	t.Run("a_full_query_is_marked_truncated", func(t *testing.T) {
		forBothBackends(t, func(t *testing.T, b backend) {
			for i := range 501 {
				b.task(t, taskRow{title: fmt.Sprintf("active %d", i), status: "in_progress", assignee: "claude"})
			}
			s := b.build(t)
			if !s.Doing.Truncated || !s.Waiting.Truncated {
				t.Errorf("truncated doing=%v waiting=%v, want both", s.Doing.Truncated, s.Waiting.Truncated)
			}
			if s.DoneToday.Truncated {
				t.Error("done_today truncated with no completed task")
			}
		})
	})

	// Old completed rows must not push today's out of the 500 row window.
	t.Run("old_completions_do_not_hide_todays", func(t *testing.T) {
		forBothBackends(t, func(t *testing.T, b backend) {
			lastWeek := now.Add(-7 * 24 * time.Hour)
			for i := range 501 {
				b.task(t, taskRow{title: fmt.Sprintf("old %d", i), status: "completed", priority: 1, completed: lastWeek})
			}
			b.task(t, taskRow{title: "fresh", status: "completed", priority: 5, completed: now.Add(-time.Hour)})
			s := b.build(t)
			wantTitles(t, "done_today", doneTitles(s), "fresh")
			if s.DoneToday.Truncated || s.DoneToday.Total != 1 {
				t.Errorf("done_today total=%d truncated=%v, want 1/false", s.DoneToday.Total, s.DoneToday.Truncated)
			}
		})
	})
}

var errSource = errors.New("dsn=postgres://secret is unreachable")

type failingProposals struct{}

func (failingProposals) ListPending(context.Context) ([]db.PendingProposal, error) {
	return nil, errSource
}

// failingTasks fails the queries for one status and passes the rest through.
type failingTasks struct {
	today.TaskSource
	status string
}

func (f failingTasks) TasksFiltered(ctx context.Context, filter gtd.TaskFilter) ([]db.Task, error) {
	if filter.Status == f.status {
		return nil, errSource
	}
	return f.TaskSource.TasksFiltered(ctx, filter)
}

// [F1224-273]
func TestToday_SourceFailureIsPerBucket(t *testing.T) {
	cases := []struct {
		name   string
		broken func(b backend) *today.Service
		failed string
	}{
		{"proposals", func(b backend) *today.Service { return today.New(b.tasks, failingProposals{}) }, "waiting"},
		{"waiting_tasks", func(b backend) *today.Service {
			return today.New(failingTasks{b.tasks, "active"}, b.proposals)
		}, "waiting"},
		{"doing_tasks", func(b backend) *today.Service {
			return today.New(failingTasks{b.tasks, "in_progress"}, b.proposals)
		}, "doing"},
		{"done_tasks", func(b backend) *today.Service {
			return today.New(failingTasks{b.tasks, "completed"}, b.proposals)
		}, "done_today"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b backend) {
				b.task(t, taskRow{title: "running", status: "in_progress", assignee: "claude"})
				b.task(t, taskRow{title: "mine", status: "pending", assignee: "human"})
				b.task(t, taskRow{title: "finished", status: "completed", completed: now.Add(-time.Hour)})
				raw, err := json.Marshal(tc.broken(b).Build(context.Background(), now))
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				if strings.Contains(string(raw), "secret") {
					t.Errorf("error detail leaked: %s", raw)
				}
				var got map[string]json.RawMessage
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				for _, block := range []string{"doing", "waiting", "done_today"} {
					s := string(got[block])
					if block == tc.failed {
						if s != `{"items":[],"total":0,"truncated":false,"error":"unavailable"}` {
							t.Errorf("%s = %s, want unavailable", block, s)
						}
					} else if strings.Contains(s, `"error"`) || !strings.Contains(s, `"total":1`) {
						t.Errorf("%s = %s, want its one row", block, s)
					}
				}
			})
		})
	}
}
