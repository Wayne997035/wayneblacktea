package today_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

var errNoticeSource = errors.New("unreachable")

// noticeMutes is a MuteStore that keeps the rows in memory.
type noticeMutes struct {
	rows []today.Mute
	err  error
}

func (m *noticeMutes) ListMutes(context.Context) ([]today.Mute, error) { return m.rows, m.err }

func (m *noticeMutes) PutMute(_ context.Context, key string, until *time.Time, at time.Time) error {
	m.rows = append(m.rows, today.Mute{Key: key, Until: until, CreatedAt: at})
	return nil
}

func (m *noticeMutes) DeleteMute(context.Context, string) error                 { return nil }
func (m *noticeMutes) PruneOlderThan(context.Context, time.Time) (int64, error) { return 0, nil }

// old mutes each key since yesterday, so that it is not counted against today.
func (m *noticeMutes) old(keys ...string) {
	for _, key := range keys {
		m.rows = append(m.rows, today.Mute{Key: key, CreatedAt: now.Add(-24 * time.Hour)})
	}
}

// noticeClock answers LatestActionAt from a map of job name to failure time.
type noticeClock struct {
	failed map[string]time.Time
	err    error
}

func (c noticeClock) LatestActionAt(_ context.Context, action string) (*time.Time, error) {
	if c.err != nil {
		return nil, c.err
	}
	at, ok := c.failed[strings.TrimPrefix(action, today.JobFailedAction)]
	if !ok || !strings.HasPrefix(action, today.JobFailedAction) {
		return nil, nil
	}
	return &at, nil
}

func noticeService(b backend, mutes today.MuteStore, clock today.ActionClock, setup ...today.SetupItem) *today.Service {
	svc := today.New(b.tasks, b.proposals)
	svc.SetNoticeSources(mutes, clock)
	svc.SetSetupSource(func(context.Context) []today.SetupItem { return setup })
	return svc
}

func noticeAt(svc *today.Service, at time.Time) *today.Notice {
	return svc.Build(context.Background(), at).Notice
}

// noticeTask adds a task with a due date and returns the key of its notice on
// that date.
func noticeTask(t *testing.T, b backend, r taskRow, due time.Time) string {
	t.Helper()
	created, err := b.tasks.CreateTask(context.Background(), gtd.CreateTaskParams{Title: r.title, DueDate: &due})
	if err != nil {
		t.Fatalf("CreateTask %q: %v", r.title, err)
	}
	if r.status == "" {
		r.status = "pending"
	}
	if r.priority == 0 {
		r.priority = 3
	}
	var completed any
	if r.status == "completed" {
		completed = now.Add(-time.Hour)
	}
	b.setTask(t, r.status, r.assignee, r.priority, now.Add(-time.Hour), completed, created.ID)
	day := due.In(time.FixedZone("Asia/Taipei", 8*60*60)).Format(time.DateOnly)
	return "due:" + created.ID.String() + ":" + day
}

// noticeDay is the all-day due date of a December 2026 day.
func noticeDay(day int) time.Time { return time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC) }

func wantNotice(t *testing.T, got *today.Notice, want today.Notice) {
	t.Helper()
	if got == nil {
		t.Fatalf("no notice, want %+v", want)
	}
	if *got != want {
		t.Errorf("notice = %+v, want %+v", *got, want)
	}
}

func wantQuiet(t *testing.T, got *today.Notice) {
	t.Helper()
	if got != nil {
		t.Errorf("notice = %+v, want none", *got)
	}
}

// [F1224-441]
func TestNotice_DueToday_UsesTaipeiDate(t *testing.T) {
	for name, due := range map[string]time.Time{
		"all_day":                  noticeDay(24),
		"one_in_the_taipei_night":  time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC),
		"last_minute_of_taipei":    time.Date(2026, 12, 24, 15, 59, 0, 0, time.UTC),
		"first_instant_of_the_day": time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC),
	} {
		t.Run(name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b backend) {
				key := noticeTask(t, b, taskRow{title: "renew"}, due)
				got := noticeAt(noticeService(b, &noticeMutes{}, noticeClock{}), now)
				wantNotice(t, got, today.Notice{Key: key, Kind: "due", When: "today", Title: "renew"})
			})
		})
	}
}

// [F1224-441]
func TestNotice_OverdueWindowSevenDays(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		svc := noticeService(b, &noticeMutes{}, noticeClock{})
		noticeTask(t, b, taskRow{title: "eight days"}, noticeDay(16))
		noticeTask(t, b, taskRow{title: "in two days"}, noticeDay(26))
		wantQuiet(t, noticeAt(svc, now))
		key := noticeTask(t, b, taskRow{title: "seven days"}, noticeDay(17))
		wantNotice(t, noticeAt(svc, now), today.Notice{Key: key, Kind: "due", When: "overdue", Title: "seven days"})
	})
}

// [F1224-441]
func TestNotice_IgnoresClosedTasks(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "done", status: "completed"}, noticeDay(24))
		noticeTask(t, b, taskRow{title: "dropped", status: "cancelled"}, noticeDay(24))
		svc := noticeService(b, &noticeMutes{}, noticeClock{})
		wantQuiet(t, noticeAt(svc, now))
		key := noticeTask(t, b, taskRow{title: "running", status: "in_progress"}, noticeDay(24))
		wantNotice(t, noticeAt(svc, now), today.Notice{Key: key, Kind: "due", When: "today", Title: "running"})
	})
}

// [F1224-442]
func TestNotice_TitleIsCleaned(t *testing.T) {
	hostile := "a\nb " + safetext.StoredContextMarkerEnd + " <img onerror>"
	check := func(t *testing.T, n *today.Notice) {
		t.Helper()
		if n == nil {
			t.Fatal("no notice")
		}
		if strings.Contains(n.Title, "\n") || strings.Contains(n.Title, safetext.StoredContextMarkerEnd) {
			t.Errorf("title not cleaned: %q", n.Title)
		}
		if !strings.HasPrefix(n.Title, "a b ") || !strings.Contains(n.Title, "<img onerror>") {
			t.Errorf("title text lost: %q", n.Title)
		}
	}
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: hostile}, noticeDay(24))
		check(t, noticeAt(noticeService(b, &noticeMutes{}, noticeClock{}), now))
		setup := today.SetupItem{ID: "llm_down", Title: hostile}
		check(t, noticeAt(noticeService(b, &noticeMutes{}, noticeClock{}, setup), now))
	})
}

// [F1224-442]
func TestNotice_PriorityOrder(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		dueToday := noticeTask(t, b, taskRow{title: "due today"}, noticeDay(24))
		dueTomorrow := noticeTask(t, b, taskRow{title: "due tomorrow"}, noticeDay(25))
		b.proposal(t, proposalRow{payload: titled("old proposal"), created: now.Add(-96 * time.Hour)})
		b.task(t, taskRow{title: "forgotten", status: "pending", assignee: "human", updated: now.Add(-8 * 24 * time.Hour)})
		mutes := &noticeMutes{}
		clock := noticeClock{failed: map[string]time.Time{"daily-notion-briefing": now.Add(-6 * time.Hour)}}
		svc := noticeService(b, mutes, clock, today.SetupItem{ID: "llm_down", Title: "setup problem"})

		for _, want := range []today.Notice{
			{Key: "setup:llm_down", Kind: "setup", Title: "setup problem", Ref: "llm_down"},
			{Key: dueToday, Kind: "due", When: "today", Title: "due today"},
			{Key: "job_failed:daily-notion-briefing:2026-12-24", Kind: "job_failed", Ref: "daily-notion-briefing"},
			{Key: dueTomorrow, Kind: "due", When: "tomorrow", Title: "due tomorrow"},
			{Key: "proposals_waiting:2026-W52", Kind: "proposals_waiting", Count: 1},
			{Key: "tasks_stale:2026-W52", Kind: "tasks_stale", Count: 1},
		} {
			wantNotice(t, noticeAt(svc, now), want)
			mutes.old(want.Key)
		}
		wantQuiet(t, noticeAt(svc, now))
	})
}

// [F1224-442]
func TestNotice_ProposalsAggregatedWithoutNoise(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		for i := range 5 {
			b.proposal(t, proposalRow{
				payload: titled(fmt.Sprintf("noise %d", i)), proposedBy: "wayneblacktea-auto-decision",
				created: now.Add(-96 * time.Hour),
			})
		}
		b.proposal(t, proposalRow{payload: titled("exactly 72h"), created: now.Add(-72 * time.Hour)})
		svc := noticeService(b, &noticeMutes{}, noticeClock{})
		wantQuiet(t, noticeAt(svc, now))
		for i := range 3 {
			b.proposal(t, proposalRow{payload: titled(fmt.Sprintf("human %d", i)), created: now.Add(-96 * time.Hour)})
		}
		want := today.Notice{Key: "proposals_waiting:2026-W52", Kind: "proposals_waiting", Count: 3}
		wantNotice(t, noticeAt(svc, now), want)
	})
}

// [F1224-442]
func TestNotice_StaleHumanTasksAggregated(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		older := now.Add(-8 * 24 * time.Hour)
		b.task(t, taskRow{title: "mine 1", status: "pending", assignee: "human", updated: older})
		b.task(t, taskRow{title: "mine 2", status: "in_progress", assignee: "human", updated: older})
		b.task(t, taskRow{title: "mine fresh", status: "pending", assignee: "human"})
		b.task(t, taskRow{title: "not mine", status: "pending", assignee: "claude", updated: older})
		got := noticeAt(noticeService(b, &noticeMutes{}, noticeClock{}), now)
		wantNotice(t, got, today.Notice{Key: "tasks_stale:2026-W52", Kind: "tasks_stale", Count: 2})
	})
}

// [F1224-442]
func TestNotice_DueCountsOthers(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		// Inserted so that neither insertion order nor priority alone is right.
		lowToday := noticeTask(t, b, taskRow{title: "today p3", priority: 3}, noticeDay(24))
		recent := noticeTask(t, b, taskRow{title: "overdue 22", priority: 1}, noticeDay(22))
		oldest := noticeTask(t, b, taskRow{title: "overdue 20", priority: 5}, noticeDay(20))
		highToday := noticeTask(t, b, taskRow{title: "today p1", priority: 1}, noticeDay(24))
		midToday := noticeTask(t, b, taskRow{title: "today p2", priority: 2}, noticeDay(24))
		noticeTask(t, b, taskRow{title: "tomorrow a"}, noticeDay(25))
		noticeTask(t, b, taskRow{title: "tomorrow b"}, noticeDay(25))
		mutes := &noticeMutes{}
		svc := noticeService(b, mutes, noticeClock{})

		for _, want := range []today.Notice{
			{Key: oldest, When: "overdue", Title: "overdue 20", Count: 1},
			{Key: recent, When: "overdue", Title: "overdue 22", Count: 0},
			{Key: highToday, When: "today", Title: "today p1", Count: 2},
			{Key: midToday, When: "today", Title: "today p2", Count: 1},
			{Key: lowToday, When: "today", Title: "today p3", Count: 0},
		} {
			want.Kind = "due"
			wantNotice(t, noticeAt(svc, now), want)
			mutes.old(want.Key)
		}
		if got := noticeAt(svc, now); got == nil || got.When != "tomorrow" || got.Count != 1 {
			t.Errorf("notice = %+v, want tomorrow with 1 other", got)
		}
	})
}

// [F1224-443]
func TestNotice_JobFailureExpires(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		at := func(failed map[string]time.Time) *today.Notice {
			return noticeAt(noticeService(b, &noticeMutes{}, noticeClock{failed: failed}), now)
		}
		wantQuiet(t, at(map[string]time.Time{"daily-notion-briefing": now.Add(-25 * time.Hour)}))
		want := today.Notice{
			Key: "job_failed:daily-notion-briefing:2026-12-23", Kind: "job_failed", Ref: "daily-notion-briefing",
		}
		wantNotice(t, at(map[string]time.Time{"daily-notion-briefing": now.Add(-23 * time.Hour)}), want)
		// Two failures: the order of WatchedJobs decides, not the time.
		first := at(map[string]time.Time{
			"weekly-ai-concept-review": now.Add(-time.Minute), "daily-review-reminder": now.Add(-2 * time.Hour),
		})
		if first == nil || first.Ref != "daily-review-reminder" {
			t.Errorf("notice = %+v, want daily-review-reminder", first)
		}
	})
}

// [F1224-444]
func TestNotice_KindAndAllMutes(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "due today"}, noticeDay(24))
		noticeTask(t, b, taskRow{title: "due tomorrow"}, noticeDay(25))
		clock := noticeClock{failed: map[string]time.Time{"daily-notion-briefing": now.Add(-time.Hour)}}
		mutes := &noticeMutes{}
		mutes.old("kind:due")
		svc := noticeService(b, mutes, clock)
		if got := noticeAt(svc, now); got == nil || got.Kind != "job_failed" {
			t.Errorf("notice = %+v, want job_failed", got)
		}
		mutes.old("kind:job_failed")
		wantQuiet(t, noticeAt(svc, now))

		all := &noticeMutes{}
		all.old("all")
		wantQuiet(t, noticeAt(noticeService(b, all, clock), now))
	})
}

// [F1224-444]
func TestNotice_ExpiredMuteComesBack(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		key := noticeTask(t, b, taskRow{title: "renew"}, noticeDay(24))
		for _, muted := range []string{key, "kind:due", "all"} {
			for _, tc := range []struct {
				left  time.Duration
				quiet bool
			}{{-time.Second, false}, {0, false}, {time.Second, true}} {
				until := now.Add(tc.left)
				mutes := &noticeMutes{rows: []today.Mute{{Key: muted, Until: &until, CreatedAt: now.Add(-48 * time.Hour)}}}
				got := noticeAt(noticeService(b, mutes, noticeClock{}), now)
				if (got == nil) != tc.quiet {
					t.Errorf("%s ending in %v: notice = %+v, want quiet %v", muted, tc.left, got, tc.quiet)
				}
			}
		}
	})
}

// [F1224-444]
func TestNotice_DailyCapThree(t *testing.T) {
	// 2026-12-24 00:00 and 2026-12-25 00:00 in Taipei.
	midnight := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	next := midnight.Add(24 * time.Hour)
	ended := now.Add(-time.Minute)
	single := func(at time.Time) today.Mute {
		return today.Mute{Key: "setup:other", Until: &ended, CreatedAt: at}
	}
	broad := func(key string) today.Mute { return today.Mute{Key: key, CreatedAt: now} }
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "fourth"}, noticeDay(24))
		for _, tc := range []struct {
			name  string
			rows  []today.Mute
			at    time.Time
			quiet bool
		}{
			{"three_today", []today.Mute{single(midnight), single(now), single(now)}, now, true},
			{"last_instant_of_the_day", []today.Mute{single(midnight), single(now), single(now)}, next.Add(-time.Second), true},
			{"after_midnight", []today.Mute{single(midnight), single(now), single(now)}, next, false},
			{"one_was_yesterday", []today.Mute{single(midnight.Add(-time.Second)), single(now), single(now)}, now, false},
			{"kind_is_not_counted", []today.Mute{single(now), single(now), broad("kind:setup")}, now, false},
			{"kinds_are_not_counted", []today.Mute{broad("kind:setup"), broad("kind:job_failed"), broad("kind:tasks_stale")}, now, false},
		} {
			got := noticeAt(noticeService(b, &noticeMutes{rows: tc.rows}, noticeClock{}), tc.at)
			if (got == nil) != tc.quiet {
				t.Errorf("%s: notice = %+v, want quiet %v", tc.name, got, tc.quiet)
			}
		}
	})
}

// [F1224-444]
func TestNotice_AckedSetupStaysQuietNextDay(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		mutes := &noticeMutes{}
		svc := noticeService(b, mutes, noticeClock{}, today.SetupItem{ID: "llm_down", Title: "setup problem"})
		got := noticeAt(svc, now)
		if got == nil {
			t.Fatal("no notice")
		}
		until, ok := today.MuteUntil(got.Key, "ack", now)
		if !ok {
			t.Fatalf("MuteUntil refused %q", got.Key)
		}
		if err := mutes.PutMute(context.Background(), got.Key, until, now); err != nil {
			t.Fatalf("PutMute: %v", err)
		}
		wantQuiet(t, noticeAt(svc, now.Add(24*time.Hour)))
	})
}

// [F1224-445]
func TestNotice_MuteReadFailureStaysQuiet(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		b.task(t, taskRow{title: "running", status: "in_progress", assignee: "claude"})
		b.task(t, taskRow{title: "finished", status: "completed", completed: now.Add(-time.Hour)})
		noticeTask(t, b, taskRow{title: "mine", assignee: "human"}, noticeDay(24))
		mutes := &noticeMutes{err: errNoticeSource}
		s := noticeService(b, mutes, noticeClock{}).Build(context.Background(), now)
		wantQuiet(t, s.Notice)
		wantTitles(t, "doing", doingTitles(s), "running")
		wantTitles(t, "waiting", waitingTitles(s), "mine")
		wantTitles(t, "done_today", doneTitles(s), "finished")
	})
}

// [F1224-445]
func TestNotice_SourceFailureSkipsThatRule(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "due tomorrow"}, noticeDay(25))
		b.task(t, taskRow{title: "forgotten", status: "pending", assignee: "human", updated: now.Add(-8 * 24 * time.Hour)})
		b.proposal(t, proposalRow{payload: titled("old"), created: now.Add(-96 * time.Hour)})
		ok := noticeClock{failed: map[string]time.Time{"daily-notion-briefing": now.Add(-time.Hour)}}
		broken := noticeClock{err: errNoticeSource}
		for _, tc := range []struct {
			name      string
			tasks     today.TaskSource
			proposals today.ProposalSource
			clock     noticeClock
			want      []string // kinds in order, muting each in turn
		}{
			{"clock", b.tasks, b.proposals, broken, []string{"due", "proposals_waiting", "tasks_stale"}},
			{"proposals", b.tasks, failingProposals{}, ok, []string{"job_failed", "due", "tasks_stale"}},
			{"tasks", failingTasks{b.tasks, "active"}, b.proposals, ok, []string{"job_failed", "proposals_waiting"}},
		} {
			mutes := &noticeMutes{}
			svc := today.New(tc.tasks, tc.proposals)
			svc.SetNoticeSources(mutes, tc.clock)
			var got []string
			for n := noticeAt(svc, now); n != nil && len(got) < 10; n = noticeAt(svc, now) {
				got = append(got, n.Kind)
				mutes.old(n.Key)
			}
			wantTitles(t, tc.name, got, tc.want...)
		}
	})
}

// [F1224-445]
func TestSnapshot_OmitsNotice(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		marshal := func(svc *today.Service) string {
			raw, err := json.Marshal(svc.Build(context.Background(), now))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			return string(raw)
		}
		quiet := noticeService(b, &noticeMutes{}, noticeClock{})
		if got := marshal(quiet); strings.Contains(got, `"notice"`) {
			t.Errorf("nothing to say, got %s", got)
		}
		noticeTask(t, b, taskRow{title: "renew"}, noticeDay(24))
		if got := marshal(today.New(b.tasks, b.proposals)); strings.Contains(got, `"notice"`) {
			t.Errorf("no sources set, got %s", got)
		}
		if got := marshal(quiet); !strings.Contains(got, `"notice":{"key":"due:`) {
			t.Errorf("notice missing: %s", got)
		}
	})
}

// [F1224-446]
func TestMuteUntil_AcceptsEveryGeneratedKey(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "due today"}, noticeDay(24))
		noticeTask(t, b, taskRow{title: "due tomorrow"}, noticeDay(25))
		b.proposal(t, proposalRow{payload: titled("old"), created: now.Add(-96 * time.Hour)})
		b.task(t, taskRow{title: "forgotten", status: "pending", assignee: "human", updated: now.Add(-8 * 24 * time.Hour)})
		clock := noticeClock{failed: map[string]time.Time{}}
		for _, job := range today.WatchedJobs {
			clock.failed[job] = now.Add(-time.Hour)
		}
		mutes := &noticeMutes{}
		// The ids cmd/server/today_wiring.go uses.
		svc := noticeService(b, mutes, clock,
			today.SetupItem{ID: "conversation_unconfigured"}, today.SetupItem{ID: "llm_down"},
			today.SetupItem{ID: "discord_degraded"})
		seen := 0
		for n := noticeAt(svc, now); n != nil && seen < 20; n = noticeAt(svc, now) {
			seen++
			for _, mode := range []string{"ack", "tomorrow"} {
				if _, ok := today.MuteUntil(n.Key, mode, now); !ok {
					t.Errorf("MuteUntil(%q, %q) refused", n.Key, mode)
				}
			}
			if _, ok := today.MuteUntil("kind:"+n.Kind, "forever", now); !ok {
				t.Errorf("MuteUntil(kind:%s, forever) refused", n.Kind)
			}
			mutes.old(n.Key)
		}
		// 3 setup + 2 due + 4 jobs + proposals + stale.
		if seen != 11 {
			t.Errorf("saw %d notices, want 11", seen)
		}
	})
}
