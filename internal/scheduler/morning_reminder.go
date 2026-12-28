package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// MorningSource collects what the morning message reports; *today.Service
// satisfies it.
type MorningSource interface {
	Morning(ctx context.Context, now time.Time) (today.Morning, error)
}

// SetMorningSource sets where the due tasks and failed jobs come from; without
// one the message only counts the concepts to review. Call it only before Start.
func (s *Scheduler) SetMorningSource(src MorningSource) {
	s.morning = src
}

// sendDailyReviewReminder sends the one message of the day, or none when there
// is nothing to say. What can be read is sent even when something else cannot,
// and one run records one failure at most. The job keeps its old name: mutes and
// failure records are keyed by it. [F1224-681]
func (s *Scheduler) sendDailyReviewReminder() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	failed := false
	reviews, err := s.learning.CountDueReviews(ctx)
	if err != nil {
		slog.Warn("daily review reminder: counting due reviews failed", "err", err)
		reviews, failed = 0, true
	}
	var m today.Morning
	if s.morning != nil {
		if m, err = s.morning.Morning(ctx, time.Now()); err != nil {
			slog.Warn("daily review reminder: reading due tasks and failed jobs failed", "err", err)
			failed = true
		}
	}

	switch msg := morningMessage(m, reviews); {
	case msg == "":
		slog.Info("daily review reminder: nothing to say")
	case s.discord == nil:
		slog.Info("daily review reminder: discord client not configured, skipping notification",
			"due_today", len(m.DueToday)+m.MoreDue, "due_reviews", reviews, "failed_jobs", len(m.FailedJobs))
	default:
		if err := s.discord.Send(ctx, msg); err != nil {
			slog.Warn("daily review reminder: sending discord notification failed", "err", err)
			failed = true
		}
	}
	if failed {
		s.jobFailed(ctx, dailyReviewReminderJobName)
	}
}

// morningJobNames is what the message calls each watched job; an unknown one
// keeps its own name.
var morningJobNames = map[string]string{
	dailyReviewReminderJobName:        "早上的提醒",
	dailyNotionBriefingJobName:        "Notion 早報",
	dailyPendingProposalsPruneJobName: "每日提案清理",
	weeklyAIConceptReviewJobName:      "每週概念複習",
}

// morningMessage lays out the morning message, "" when there is nothing to say.
// The language is fixed: only the user reads the webhook, and the server does
// not know which one they picked on the web page. A title goes into inline code,
// where Discord reads no formatting, link or mention. [F1224-682]
func morningMessage(m today.Morning, reviews int) string {
	var lines []string
	if len(m.DueToday) > 0 {
		lines = append(lines, "今天到期：")
		for _, title := range m.DueToday {
			lines = append(lines, "• `"+strings.ReplaceAll(title, "`", "'")+"`")
		}
	}
	if m.MoreDue > 0 {
		lines = append(lines, fmt.Sprintf("另外還有 %d 件。", m.MoreDue))
	}
	if reviews > 0 {
		lines = append(lines, fmt.Sprintf("有 %d 個概念該複習了。", reviews))
	}
	if len(m.FailedJobs) > 0 {
		names := make([]string, 0, len(m.FailedJobs))
		for _, job := range m.FailedJobs {
			name := morningJobNames[job]
			if name == "" {
				name = job
			}
			names = append(names, name)
		}
		lines = append(lines, "過去 24 小時沒有成功的排程："+strings.Join(names, "、")+"。")
	}
	return strings.Join(lines, "\n")
}
