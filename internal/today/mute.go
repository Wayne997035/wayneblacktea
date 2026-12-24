package today

import (
	"context"
	"time"
)

// Mute silences one notice, one kind of notice, or all of them. [F1224-440]
type Mute struct {
	Key       string     `json:"key"`
	Until     *time.Time `json:"until,omitempty"` // nil = forever
	CreatedAt time.Time  `json:"created_at"`
}

// MuteStore keeps the mutes of the workspace.
type MuteStore interface {
	// ListMutes returns every row, expired ones included.
	ListMutes(ctx context.Context) ([]Mute, error)
	// PutMute adds or replaces the mute of key; created_at becomes now.
	PutMute(ctx context.Context, key string, until *time.Time, now time.Time) error
	// DeleteMute removes the mute of key; an unknown key is not an error.
	DeleteMute(ctx context.Context, key string) error
	// PruneOlderThan deletes mutes that ended before cutoff, never one without
	// an end.
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// ActionClock says when an action was last logged; the GTD stores satisfy it.
type ActionClock interface {
	LatestActionAt(ctx context.Context, action string) (*time.Time, error)
}

// JobFailedAction, followed by the job name, is the activity_log action of a
// failed scheduler job.
const JobFailedAction = "job_failed:"

// WatchedJobs are the scheduler jobs whose failure is worth a notice, most
// important first.
var WatchedJobs = []string{
	"daily-review-reminder",
	"daily-notion-briefing",
	"daily-pending-proposals-prune",
	"weekly-ai-concept-review",
}

// Notice is the one line shown above the daily summary.
type Notice struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	When  string `json:"when,omitempty"`  // overdue, today or tomorrow
	Title string `json:"title,omitempty"` // of the task or the setup item
	Ref   string `json:"ref,omitempty"`   // setup id or job name
	Count int    `json:"count"`
}
