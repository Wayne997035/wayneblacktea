package today_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// noticeLate is 2026-12-24 23:30 in Taipei.
var noticeLate = time.Date(2026, 12, 24, 15, 30, 0, 0, time.UTC)

const noticeDueKey = "due:0b0f6c1e-9a54-4a55-9a53-3f1a2b7c9d10:2026-12-24"

// [F1224-446]
func TestMuteUntil_Modes(t *testing.T) {
	for _, tc := range []struct {
		name, key, mode string
		now, want       time.Time // zero want = no end
	}{
		{"ack_is_thirty_days", noticeDueKey, "ack", noticeLate, noticeLate.AddDate(0, 0, 30)},
		{"tomorrow_is_taipei_midnight", noticeDueKey, "tomorrow", noticeLate, time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)},
		{
			"tomorrow_just_after_midnight", noticeDueKey, "tomorrow",
			time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC), time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC),
		},
		{"forever_all", "all", "forever", noticeLate, time.Time{}},
		{"forever_kind", "kind:tasks_stale", "forever", noticeLate, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			until, ok := today.MuteUntil(tc.key, tc.mode, tc.now)
			if !ok {
				t.Fatalf("MuteUntil(%q, %q) not ok", tc.key, tc.mode)
			}
			switch {
			case tc.want.IsZero():
				if until != nil {
					t.Errorf("until = %v, want none", until)
				}
			case until == nil || !until.Equal(tc.want):
				t.Errorf("until = %v, want %v", until, tc.want)
			}
		})
	}
}

// [F1224-446]
func TestMuteUntil_RejectsBadKeyOrMode(t *testing.T) {
	longest := "setup:" + strings.Repeat("a", 122)
	if _, ok := today.MuteUntil(longest, "ack", noticeLate); !ok || len(longest) != 128 {
		t.Errorf("a %d byte key is refused", len(longest))
	}
	for name, c := range map[string]struct{ key, mode string }{
		"unknown_key":       {"x:y", "ack"},
		"empty_key":         {"", "ack"},
		"too_long":          {longest + "a", "ack"},
		"trailing_newline":  {noticeDueKey + "\n", "ack"},
		"leading_text":      {"x" + noticeDueKey, "ack"},
		"unwatched_job":     {"job_failed:reflection:2026-12-24", "ack"},
		"week_without_w":    {"tasks_stale:2026-52", "ack"},
		"unknown_kind":      {"kind:deploy", "forever"},
		"forever_on_single": {noticeDueKey, "forever"},
		"ack_on_all":        {"all", "ack"},
		"tomorrow_on_kind":  {"kind:due", "tomorrow"},
		"unknown_mode":      {noticeDueKey, "snooze"},
		"empty_mode":        {"all", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if until, ok := today.MuteUntil(c.key, c.mode, noticeLate); ok || until != nil {
				t.Errorf("MuteUntil(%q, %q) = %v, %v, want refused", c.key, c.mode, until, ok)
			}
		})
	}
}
