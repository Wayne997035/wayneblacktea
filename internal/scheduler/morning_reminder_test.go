package scheduler

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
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
