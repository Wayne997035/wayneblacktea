package today

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
)

// When a due task is due, counted in days of Taipei.
const (
	whenOverdue  = "overdue"
	whenToday    = "today"
	whenTomorrow = "tomorrow"
)

const (
	dailyCap       = 3
	maxOverdueDays = 7
	failureWindow  = 24 * time.Hour
	proposalAge    = 72 * time.Hour
)

// SetNoticeSources sets where mutes and job failures come from; until then there
// is never a notice. Like SetSetupSource it MUST be called before the server
// starts serving and never after: Build reads the fields without a lock.
func (s *Service) SetNoticeSources(mutes MuteStore, clock ActionClock) {
	s.mutes, s.clock = mutes, clock
}

// silencer says whether the notice with this kind and key is muted.
type silencer func(kind, key string) bool

// notice picks the one thing worth saying now, or nil. The rules run in order of
// importance and the first one with something unmuted wins. [F1224-442]
func (s *Service) notice(ctx context.Context, now time.Time) *Notice {
	if s.mutes == nil {
		return nil
	}
	muted, err := s.silenced(ctx, now)
	if err != nil || muted == nil {
		return nil
	}
	tasks := s.noticeTasks(ctx)
	due := dueCandidates(tasks, now, muted)
	for _, rule := range []func() *Notice{
		func() *Notice { return s.setupNotice(ctx, muted) },
		func() *Notice { return dueNotice(due, whenOverdue, whenToday) },
		func() *Notice { return s.jobNotice(ctx, now, muted) },
		func() *Notice { return dueNotice(due, whenTomorrow) },
		func() *Notice { return s.proposalNotice(ctx, now, muted) },
		func() *Notice { return staleNotice(tasks, now, muted) },
	} {
		if n := rule(); n != nil {
			return n
		}
	}
	return nil
}

// silenced reads the mutes. It returns nil when nothing at all may be said: the
// mutes cannot be read, so anything could be one the user dismissed
// [F1224-445], or three single notices were dismissed today. [F1224-444]
func (s *Service) silenced(ctx context.Context, now time.Time) (silencer, error) {
	rows, err := s.mutes.ListMutes(ctx)
	if err != nil {
		slog.Warn("today: notice mutes unavailable", "error", err)
		return nil, fmt.Errorf("today: read mutes: %w", err)
	}
	today := now.In(zone).Format(time.DateOnly)
	active := map[string]bool{}
	dismissed := 0
	for _, m := range rows {
		if m.Until == nil || m.Until.After(now) {
			active[m.Key] = true
		}
		single := m.Key != muteAll && !strings.HasPrefix(m.Key, kindPrefix)
		if single && m.CreatedAt.In(zone).Format(time.DateOnly) == today {
			dismissed++
		}
	}
	if dismissed >= dailyCap {
		return nil, nil //nolint:nilnil // documented above: silence that is no failure
	}
	return func(kind, key string) bool {
		return active[muteAll] || active[kindPrefix+kind] || active[key]
	}, nil
}

// noticeTasks is the pending and in-progress tasks, nil when unreadable: the
// rules built on them then have nothing to say. [F1224-445]
func (s *Service) noticeTasks(ctx context.Context) []db.Task {
	rows, err := s.activeTasks(ctx)
	if err != nil {
		slog.Warn("today: notice source failed", "rule", "tasks", "error", err)
	}
	return rows
}

// activeTasks is the pending and in-progress tasks.
func (s *Service) activeTasks(ctx context.Context) ([]db.Task, error) {
	rows, full, err := s.queryTasks(ctx, gtd.TaskFilter{Status: "active"})
	if err != nil {
		return nil, err
	}
	if full {
		slog.Warn("today: notice may miss tasks beyond the query limit", "limit", queryLimit)
	}
	return rows, nil
}

func (s *Service) setupNotice(ctx context.Context, muted silencer) *Notice {
	for _, it := range s.setupItems(ctx) {
		if key := setupKey(it.ID); !muted(kindSetup, key) {
			return &Notice{Key: key, Kind: kindSetup, Title: it.Title, Ref: it.ID}
		}
	}
	return nil
}

type dueTask struct {
	task      db.Task
	when, key string
}

// dueWhen places a due instant by its date in Taipei, not by the instant: an
// all-day date is stored as midnight UTC. A task more than seven days late is
// left to the task list, so that old backlog cannot hold the line. [F1224-441]
func dueWhen(now, due time.Time) (string, bool) {
	days := int(taipeiDate(now).Sub(taipeiDate(due)) / (24 * time.Hour))
	switch {
	case days == 0:
		return whenToday, true
	case days > 0 && days <= maxOverdueDays:
		return whenOverdue, true
	case days == -1:
		return whenTomorrow, true
	default:
		return "", false
	}
}

func taipeiDate(t time.Time) time.Time {
	year, month, day := t.In(zone).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, zone)
}

// dueCandidates is the unmuted tasks that are due, earliest first, then by
// priority and id.
func dueCandidates(tasks []db.Task, now time.Time, muted silencer) []dueTask {
	var out []dueTask
	for _, t := range tasks {
		if !t.DueDate.Valid {
			continue
		}
		when, ok := dueWhen(now, t.DueDate.Time)
		if !ok {
			continue
		}
		key := dueKey(t.ID.String(), t.DueDate.Time.In(zone).Format(time.DateOnly))
		if !muted(kindDue, key) {
			out = append(out, dueTask{task: t, when: when, key: key})
		}
	}
	slices.SortFunc(out, func(a, b dueTask) int {
		return cmp.Or(
			a.task.DueDate.Time.Compare(b.task.DueDate.Time),
			cmp.Compare(a.task.Priority, b.task.Priority),
			cmp.Compare(a.task.ID.String(), b.task.ID.String()),
		)
	})
	return out
}

// dueNotice names the first candidate due at one of whens and counts the others
// with the same when.
func dueNotice(due []dueTask, whens ...string) *Notice {
	i := slices.IndexFunc(due, func(d dueTask) bool { return slices.Contains(whens, d.when) })
	if i < 0 {
		return nil
	}
	first := due[i]
	count := 0
	for _, d := range due[i+1:] {
		if d.when == first.when {
			count++
		}
	}
	return &Notice{Key: first.key, Kind: kindDue, When: first.when, Title: clean(first.task.Title), Count: count}
}

// jobNotice reports the most important watched job that failed in the last 24
// hours. [F1224-443]
func (s *Service) jobNotice(ctx context.Context, now time.Time, muted silencer) *Notice {
	for _, job := range WatchedJobs {
		key, failed, err := s.jobFailure(ctx, job, now, muted)
		if err != nil {
			slog.Warn("today: notice source failed", "rule", kindJobFailed, "error", err)
			return nil
		}
		if failed {
			return &Notice{Key: key, Kind: kindJobFailed, Ref: job}
		}
	}
	return nil
}

// jobFailure reports whether job failed in the last 24 hours and that failure is
// not muted; key is the mute key of the failure.
func (s *Service) jobFailure(
	ctx context.Context, job string, now time.Time, muted silencer,
) (key string, failed bool, err error) {
	at, err := s.clock.LatestActionAt(ctx, JobFailedAction+job)
	if err != nil {
		return "", false, fmt.Errorf("today: failure of %s: %w", job, err)
	}
	if at == nil || now.Sub(*at) > failureWindow {
		return "", false, nil
	}
	key = jobKey(job, at.In(zone).Format(time.DateOnly))
	return key, !muted(kindJobFailed, key), nil
}

// proposalNotice sums up the proposals that have waited more than three days,
// leaving out the noise sources.
func (s *Service) proposalNotice(ctx context.Context, now time.Time, muted silencer) *Notice {
	key := weekKey(kindProposals, now)
	if muted(kindProposals, key) {
		return nil
	}
	rows, err := s.pendingProposals(ctx)
	if err != nil {
		slog.Warn("today: notice source failed", "rule", kindProposals, "error", err)
		return nil
	}
	count := 0
	for _, p := range rows {
		if now.Sub(p.CreatedAt.Time) > proposalAge {
			count++
		}
	}
	return summaryNotice(kindProposals, key, count)
}

// staleNotice sums up the user's own tasks that nobody has touched for a week.
func staleNotice(tasks []db.Task, now time.Time, muted silencer) *Notice {
	key := weekKey(kindStale, now)
	if muted(kindStale, key) {
		return nil
	}
	count := 0
	for _, t := range openTasks(tasks, true) {
		if stale(now, t.UpdatedAt.Time) {
			count++
		}
	}
	return summaryNotice(kindStale, key, count)
}

func summaryNotice(kind, key string, count int) *Notice {
	if count == 0 {
		return nil
	}
	return &Notice{Key: key, Kind: kind, Count: count}
}
