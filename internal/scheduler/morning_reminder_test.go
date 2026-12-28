package scheduler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// [F1224-682] The message, word for word.
func TestMorningMessage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		m       today.Morning
		reviews int
		want    string
	}{
		{
			"everything",
			today.Morning{
				DueToday:   []string{"標題一", "標題二"},
				MoreDue:    3,
				FailedJobs: []string{"daily-notion-briefing", "daily-pending-proposals-prune"},
			},
			4,
			"今天到期：\n• `標題一`\n• `標題二`\n另外還有 3 件。\n有 4 個概念該複習了。\n" +
				"過去 24 小時沒有成功的排程：Notion 早報、每日提案清理。",
		},
		{"only_concepts", today.Morning{}, 4, "有 4 個概念該複習了。"},
		{
			"only_failures",
			today.Morning{FailedJobs: []string{"daily-review-reminder", "weekly-ai-concept-review", "new-job"}},
			0,
			"過去 24 小時沒有成功的排程：早上的提醒、每週概念複習、new-job。",
		},
		{"only_tasks", today.Morning{DueToday: []string{"renew"}}, 0, "今天到期：\n• `renew`"},
		{"nothing", today.Morning{}, 0, ""},
		{
			"hostile_title",
			today.Morning{DueToday: []string{"a`b @everyone [x](https://e.com)"}},
			0,
			"今天到期：\n• `a'b @everyone [x](https://e.com)`",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := morningMessage(tc.m, tc.reviews); got != tc.want {
				t.Errorf("message = %q, want %q", got, tc.want)
			}
		})
	}
}

// [F1224-682] The longest message still fits one Discord message.
func TestMorningMessage_FitsDiscord(t *testing.T) {
	title := strings.Repeat("長", 80)
	m := today.Morning{
		DueToday:   []string{title, title, title, title, title},
		MoreDue:    1000,
		FailedJobs: today.WatchedJobs,
	}
	if n := utf8.RuneCountInString(morningMessage(m, 1000)); n > 2000 {
		t.Errorf("message is %d characters, want at most 2000", n)
	}
}

// [F1224-682] Every watched job has a name the user can read.
func TestMorningMessage_NamesEveryWatchedJob(t *testing.T) {
	for _, job := range today.WatchedJobs {
		got := morningMessage(today.Morning{FailedJobs: []string{job}}, 0)
		if strings.Contains(got, job) {
			t.Errorf("%s has no Chinese name: %q", job, got)
		}
	}
}

type fakeMorning struct {
	m   today.Morning
	err error
}

func (f fakeMorning) Morning(context.Context, time.Time) (today.Morning, error) { return f.m, f.err }

// [F1224-681] One message a day at most, none when there is nothing to say, and
// one failure record however many things went wrong.
func TestSendDailyReviewReminder_Morning(t *testing.T) {
	const title = "renew the domain"
	due := today.Morning{DueToday: []string{title}}
	const dueText = "今天到期：\n• `" + title + "`"
	for _, tc := range []struct {
		name     string
		store    stubLearningStore
		morning  fakeMorning
		sendErr  error
		sent     []string
		failures int
	}{
		{
			"content",
			stubLearningStore{dueCount: 2},
			fakeMorning{m: due},
			nil,
			[]string{dueText + "\n有 2 個概念該複習了。"},
			0,
		},
		{"nothing", stubLearningStore{}, fakeMorning{}, nil, nil, 0},
		{
			"count_fails",
			stubLearningStore{dueCount: 2, dueCountErr: errStoreFailure},
			fakeMorning{m: due},
			nil,
			[]string{dueText},
			1,
		},
		{
			"morning_partly_fails",
			stubLearningStore{},
			fakeMorning{m: due, err: errStoreFailure},
			nil,
			[]string{dueText},
			1,
		},
		{
			"everything_fails",
			stubLearningStore{dueCountErr: errStoreFailure},
			fakeMorning{m: due, err: errStoreFailure},
			errSecret,
			[]string{dueText},
			1,
		},
		{"send_fails", stubLearningStore{}, fakeMorning{m: due}, errSecret, []string{dueText}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []string
			dc := &stubDiscordSender{sendErr: tc.sendErr}
			dc.onSendFn = func() { sent = append(sent, dc.message) }
			rec := &fakeRecorder{}
			s := &Scheduler{learning: &tc.store, discord: dc}
			s.SetMorningSource(tc.morning)
			s.SetFailureRecorder(rec)

			s.sendDailyReviewReminder()

			if !slices.Equal(sent, tc.sent) {
				t.Errorf("sent = %q, want %q", sent, tc.sent)
			}
			want := slices.Repeat([]string{"job_failed:daily-review-reminder"}, tc.failures)
			if !slices.Equal(rec.actions(), want) {
				t.Errorf("records = %q, want %q", rec.actions(), want)
			}
		})
	}
	t.Run("no_discord", func(t *testing.T) {
		buf := captureSlog(t)
		rec := &fakeRecorder{}
		s := &Scheduler{learning: &stubLearningStore{dueCount: 2}}
		s.SetMorningSource(fakeMorning{m: due})
		s.SetFailureRecorder(rec)

		s.sendDailyReviewReminder()

		if log := buf.String(); strings.Contains(log, title) || !strings.Contains(log, "due_today=1") {
			t.Errorf("log must carry counts and no title:\n%s", log)
		}
		if len(rec.got) != 0 {
			t.Errorf("records = %q, want none", rec.actions())
		}
	})
}

// [F1224-681] The reminder is one job, at nine in Taipei.
func TestDailyReviewReminder_RunsAtNine(t *testing.T) {
	sc, err := New(&stubLearningStore{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sc.Start()
	defer sc.Stop()
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	found := 0
	for _, job := range sc.s.Jobs() {
		if job.Name() != "daily-review-reminder" {
			continue
		}
		found++
		next, err := job.NextRun()
		if err != nil {
			t.Fatalf("NextRun: %v", err)
		}
		if h, m, _ := next.In(loc).Clock(); h != 9 || m != 0 {
			t.Errorf("next run = %s, want 09:00 in Taipei", next.In(loc))
		}
	}
	if found != 1 {
		t.Errorf("jobs named daily-review-reminder = %d, want 1", found)
	}
}
