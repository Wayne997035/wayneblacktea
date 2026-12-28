package today

import (
	"context"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
)

const (
	maxMorningTitles     = 5
	maxMorningTitleRunes = 80
)

// Morning is what is worth pushing once a day.
type Morning struct {
	DueToday   []string // titles of tasks due today, at most maxMorningTitles
	MoreDue    int      // tasks due today that are not listed
	FailedJobs []string // watched jobs that failed in the last 24 hours, in WatchedJobs order
}

// Morning collects it as of now. What could be read is returned even when err is
// not nil. It follows the due, failure and mute rules of the notice, so what was
// dismissed there is not repeated. [F1224-680]
func (s *Service) Morning(ctx context.Context, now time.Time) (Morning, error) {
	var m Morning
	if s.mutes == nil {
		return m, nil
	}
	muted, err := s.silenced(ctx, now)
	if err != nil || muted == nil {
		return m, err // [F1224-778] nothing read is a failure, not a quiet day
	}

	tasks, taskErr := s.activeTasks(ctx)
	for _, d := range dueCandidates(tasks, now, muted) {
		switch {
		case d.when != whenToday || handedToAI(d.task):
		case len(m.DueToday) < maxMorningTitles:
			m.DueToday = append(m.DueToday, morningTitle(d.task.Title))
		default:
			m.MoreDue++
		}
	}

	errs := []error{taskErr}
	for _, job := range WatchedJobs {
		_, failed, err := s.jobFailure(ctx, job, now, muted)
		errs = append(errs, err)
		if failed {
			m.FailedJobs = append(m.FailedJobs, job)
		}
	}
	return m, errors.Join(errs...)
}

func handedToAI(t db.Task) bool {
	a := assignee(t)
	return a == "claude" || a == "codex"
}

func morningTitle(title string) string {
	return safetext.ClipSafe(lineBreaks.Replace(title), maxMorningTitleRunes)
}
