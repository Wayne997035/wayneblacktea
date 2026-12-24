package today

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The kinds of notice.
const (
	kindSetup     = "setup"
	kindDue       = "due"
	kindJobFailed = "job_failed"
	kindProposals = "proposals_waiting"
	kindStale     = "tasks_stale"
)

// How long a mute lasts.
const (
	modeAck      = "ack"
	modeTomorrow = "tomorrow"
	modeForever  = "forever"
)

const (
	muteAll    = "all"
	kindPrefix = "kind:"
	ackDays    = 30
	maxKeyLen  = 128
)

// The keys that silence one notice are built here and nowhere else, so that
// singleKey accepts whatever the rules produce. [F1224-446]
func setupKey(id string) string        { return kindSetup + ":" + id }
func dueKey(taskID, day string) string { return kindDue + ":" + taskID + ":" + day }
func jobKey(job, day string) string    { return kindJobFailed + ":" + job + ":" + day }

// weekKey names the ISO week of now in Taipei: the two summary notices come back
// the next week.
func weekKey(kind string, now time.Time) string {
	year, week := now.In(zone).ISOWeek()
	return fmt.Sprintf("%s:%04d-W%02d", kind, year, week)
}

const (
	uuidPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`
	dayPattern  = `[0-9]{4}-[0-9]{2}-[0-9]{2}`
)

var (
	singleKey = regexp.MustCompile(`^(?:` +
		kindSetup + `:[a-z0-9_-]+|` +
		kindDue + `:` + uuidPattern + `:` + dayPattern + `|` +
		kindJobFailed + `:(?:` + strings.Join(WatchedJobs, "|") + `):` + dayPattern + `|` +
		`(?:` + kindProposals + `|` + kindStale + `):[0-9]{4}-W[0-9]{2}` +
		`)$`)
	broadKey = regexp.MustCompile(`^(?:` + muteAll + `|` + kindPrefix + `(?:` +
		strings.Join([]string{kindSetup, kindDue, kindJobFailed, kindProposals, kindStale}, "|") + `))$`)
)

// MuteUntil says when a mute of key ends, given mode "ack" (30 days),
// "tomorrow" (the next midnight in Taipei) or "forever" (nil). ok is false for a
// key or a mode that is not accepted: "forever" takes only "all" and "kind:…",
// the other two only the key of one notice. [F1224-446]
func MuteUntil(key, mode string, now time.Time) (until *time.Time, ok bool) {
	if len(key) > maxKeyLen {
		return nil, false
	}
	var end time.Time
	switch mode {
	case modeForever:
		return nil, broadKey.MatchString(key)
	case modeAck:
		end = now.AddDate(0, 0, ackDays)
	case modeTomorrow:
		year, month, day := now.In(zone).Date()
		end = time.Date(year, month, day+1, 0, 0, 0, 0, zone)
	default:
		return nil, false
	}
	if !singleKey.MatchString(key) {
		return nil, false
	}
	end = end.UTC()
	return &end, true
}
