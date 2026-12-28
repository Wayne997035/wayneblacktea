package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
	"github.com/google/uuid"
)

// Names of the watched jobs, as listed in today.WatchedJobs. The fourth one is
// dailyPendingProposalsPruneJobName.
const (
	dailyReviewReminderJobName   = "daily-review-reminder"
	dailyNotionBriefingJobName   = "daily-notion-briefing"
	weeklyAIConceptReviewJobName = "weekly-ai-concept-review"
)

// jobFailureRecordTimeout bounds the write of one failure record.
const jobFailureRecordTimeout = 5 * time.Second

// FailureRecorder is the write side of the activity log; the GTD stores
// satisfy it.
type FailureRecorder interface {
	LogActivity(ctx context.Context, actor, action string, projectID *uuid.UUID, notes string) error
}

// SetFailureRecorder sets where failed runs of the watched jobs are recorded.
// Call it only before Start. [F1224-452]
func (s *Scheduler) SetFailureRecorder(r FailureRecorder) {
	s.failures = r
}

// jobFailed records that one run of job failed. Only the job name is stored:
// error text can carry URLs with credentials. ctx is the job's own context: it
// may already have expired, so the record gets its own time limit. A record that
// cannot be written never affects the job. [F1224-452] [F1224-453]
func (s *Scheduler) jobFailed(ctx context.Context, job string) {
	if s.failures == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobFailureRecordTimeout)
	defer cancel()
	if err := s.failures.LogActivity(ctx, "scheduler", today.JobFailedAction+job, nil, ""); err != nil {
		slog.Warn("scheduler: recording a job failure failed", "job", job, "err", err)
	}
}
