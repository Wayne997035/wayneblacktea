package today_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

const (
	jobReminder = "daily-review-reminder"
	jobBriefing = "daily-notion-briefing"
	jobPrune    = "daily-pending-proposals-prune"
	jobReview   = "weekly-ai-concept-review"
)

func morningAt(t *testing.T, svc *today.Service) today.Morning {
	t.Helper()
	m, err := svc.Morning(context.Background(), now)
	if err != nil {
		t.Fatalf("Morning: %v", err)
	}
	return m
}

func wantMorning(t *testing.T, name string, got today.Morning, titles []string, more int, jobs []string) {
	t.Helper()
	if !slices.Equal(got.DueToday, titles) || got.MoreDue != more || !slices.Equal(got.FailedJobs, jobs) {
		t.Errorf("%s: morning = %q +%d %q, want %q +%d %q",
			name, got.DueToday, got.MoreDue, got.FailedJobs, titles, more, jobs)
	}
}

// [F1224-680] Only what is due today and not handed to an AI, in the order of
// the line on the web page.
func TestMorning_DueToday(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		// Inserted so that insertion order is not the answer.
		for _, r := range []taskRow{
			{title: "p3", priority: 3},
			{title: "claude's", priority: 1, assignee: "claude"},
			{title: "p5", priority: 5},
			{title: "p1 human", priority: 1, assignee: "human"},
			{title: "codex's", priority: 1, assignee: "Codex Lead"},
			{title: "p4", priority: 4},
			{title: "p2 running", priority: 2, status: "in_progress"},
		} {
			noticeTask(t, b, r, noticeDay(24))
		}
		noticeTask(t, b, taskRow{title: "yesterday"}, noticeDay(23))
		noticeTask(t, b, taskRow{title: "tomorrow"}, noticeDay(25))
		noticeTask(t, b, taskRow{title: "done", status: "completed"}, noticeDay(24))
		svc := noticeService(b, &noticeMutes{}, noticeClock{})
		want := []string{"p1 human", "p2 running", "p3", "p4", "p5"}
		wantMorning(t, "five", morningAt(t, svc), want, 0, nil)

		noticeTask(t, b, taskRow{title: "sixth"}, noticeDay(24).Add(time.Hour))
		wantMorning(t, "six", morningAt(t, svc), want, 1, nil)
	})
}

// [F1224-680] A title is one line of at most 80 characters.
func TestMorning_DueToday_TitleIsCleaned(t *testing.T) {
	long := strings.Repeat("長", 100)
	for name, tc := range map[string]struct{ title, want string }{
		"line_breaks": {"a\nb\r\u2028c", "a b  c"},
		"too_long":    {long, safetext.ClipSafe(long, 80)},
	} {
		t.Run(name, func(t *testing.T) {
			forBothBackends(t, func(t *testing.T, b backend) {
				noticeTask(t, b, taskRow{title: tc.title}, noticeDay(24))
				got := morningAt(t, noticeService(b, &noticeMutes{}, noticeClock{}))
				wantMorning(t, name, got, []string{tc.want}, 0, nil)
			})
		})
	}
}

// [F1224-680] What was dismissed on the web page is not pushed either.
func TestMorning_RespectsMutes(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		acked := noticeTask(t, b, taskRow{title: "acked", priority: 1}, noticeDay(24))
		noticeTask(t, b, taskRow{title: "kept", priority: 2}, noticeDay(24))
		clock := noticeClock{failed: map[string]time.Time{
			jobBriefing: now.Add(-time.Hour), jobPrune: now.Add(-time.Hour),
		}}
		both := []string{"acked", "kept"}
		jobs := []string{jobBriefing, jobPrune}
		for _, tc := range []struct {
			name, key     string
			titles, jobsW []string
		}{
			{"nothing", "", both, jobs},
			{"one_task", acked, []string{"kept"}, jobs},
			{"kind_due", "kind:due", nil, jobs},
			{"all", "all", nil, nil},
			{"kind_job_failed", "kind:job_failed", both, nil},
			{"one_failure", "job_failed:" + jobBriefing + ":2026-12-24", both, []string{jobPrune}},
		} {
			mutes := &noticeMutes{}
			if tc.key != "" {
				mutes.old(tc.key)
			}
			wantMorning(t, tc.name, morningAt(t, noticeService(b, mutes, clock)), tc.titles, 0, tc.jobsW)
		}

		ended := now.Add(-time.Minute)
		row := today.Mute{Key: "setup:other", Until: &ended, CreatedAt: now}
		capped := &noticeMutes{rows: []today.Mute{row, row, row}}
		wantMorning(t, "three_dismissed_today", morningAt(t, noticeService(b, capped, clock)), nil, 0, nil)

		broken := &noticeMutes{err: errNoticeSource}
		m, err := noticeService(b, broken, clock).Morning(context.Background(), now)
		if !errors.Is(err, errNoticeSource) { // [F1224-778]
			t.Errorf("mutes_unreadable: err = %v, want the read failure", err)
		}
		wantMorning(t, "mutes_unreadable", m, nil, 0, nil)
		wantMorning(t, "no_sources", morningAt(t, today.New(b.tasks, b.proposals)), nil, 0, nil)
	})
}

// [F1224-680] Every watched job that failed, not only the most important one.
func TestMorning_ListsEveryFailedJob(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		clock := noticeClock{failed: map[string]time.Time{
			jobReview:   now.Add(-time.Minute),
			jobPrune:    now.Add(-23 * time.Hour),
			jobBriefing: now.Add(-25 * time.Hour),
			jobReminder: now.Add(-2 * time.Hour),
		}}
		got := morningAt(t, noticeService(b, &noticeMutes{}, clock))
		wantMorning(t, "jobs", got, nil, 0, []string{jobReminder, jobPrune, jobReview})
	})
}

// [F1224-680] One source that cannot be read leaves the other, and is reported.
func TestMorning_OneSourceFails(t *testing.T) {
	forBothBackends(t, func(t *testing.T, b backend) {
		noticeTask(t, b, taskRow{title: "renew"}, noticeDay(24))
		clock := noticeClock{failed: map[string]time.Time{jobBriefing: now.Add(-time.Hour)}}
		for _, tc := range []struct {
			name   string
			tasks  today.TaskSource
			clock  noticeClock
			titles []string
			jobs   []string
		}{
			{"tasks", failingTasks{b.tasks, "active"}, clock, nil, []string{jobBriefing}},
			{"clock", b.tasks, noticeClock{err: errNoticeSource}, []string{"renew"}, nil},
		} {
			svc := today.New(tc.tasks, b.proposals)
			svc.SetNoticeSources(&noticeMutes{}, tc.clock)
			got, err := svc.Morning(context.Background(), now)
			if err == nil {
				t.Errorf("%s: err = nil, want the read failure", tc.name)
			}
			wantMorning(t, tc.name, got, tc.titles, 0, tc.jobs)
		}
	})
}
