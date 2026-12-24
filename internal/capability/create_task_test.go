package capability_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// taipeiNoon is 2026-12-24 12:00 in Taipei.
var taipeiNoon = time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)

func fixedClock(t time.Time) func() time.Time { return func() time.Time { return t } }

// taskArgs encodes a create_task argument object the way a model would send it.
func taskArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func normalizeAt(now time.Time, raw string) (json.RawMessage, error) {
	return capability.NewCreateTask(fixedClock(now)).Normalize(json.RawMessage(raw))
}

// keptAsSent fails unless raw is accepted and its title survives unchanged.
func keptAsSent(t *testing.T, title string) {
	t.Helper()
	got, err := normalizeAt(taipeiNoon, taskArgs(t, map[string]any{"title": title}))
	if err != nil {
		t.Fatalf("Normalize(%+q): %v", title, err)
	}
	var back struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(got, &back); err != nil || back.Title != title {
		t.Errorf("title = %+q, %v, want %+q", back.Title, err, title)
	}
}

// [F1224-299]
func TestNormalizeCreateTask(t *testing.T) {
	rejected := map[string]string{
		"rtl_override": "a\u202eb", "arabic_letter_mark": "a\u061cb", "word_joiner": "a\u2060b",
		"soft_hyphen": "a\u00adb", "mongolian_separator": "a\u180eb", "tag": "a\U000E0041",
		"line_separator": "a\u2028b", "private_use": "a\ue000", "double_vs16": "⚠\ufe0f\ufe0f",
		"leading_zwj": "\u200da", "vs1": "a\ufe00", "trailing_zwj": "a\u200d", "leading_vs16": "\ufe0fa",
		"zwj_before_space": "a\u200d b", "vs16_after_space": "a \ufe0f", "tab": "a\tb",
		"flag_tags": "\U0001F3F4\U000E0067\U000E007F",
	}
	for name, text := range rejected {
		t.Run("title_"+name, func(t *testing.T) {
			if got, err := normalizeAt(taipeiNoon, taskArgs(t, map[string]any{"title": text})); err == nil {
				t.Errorf("accepted %+q as %s", text, got)
			}
		})
		t.Run("description_"+name, func(t *testing.T) {
			args := taskArgs(t, map[string]any{"title": "ok", "description": text})
			if got, err := normalizeAt(taipeiNoon, args); err == nil {
				t.Errorf("accepted %+q as %s", text, got)
			}
		})
	}
	for name, raw := range map[string]string{
		"title_newline":    `{"title":"a\nb"}`,
		"title_201":        `{"title":"` + strings.Repeat("字", 201) + `"}`,
		"description_2001": `{"title":"a","description":"` + strings.Repeat("字", 2001) + `"}`,
		"title_blank":      `{"title":" \u3000 "}`,
		"title_missing":    `{}`,
		"title_null":       `{"title":null}`,
		"title_number":     `{"title":1}`,
		"extra_key":        `{"title":"a","area":"work"}`,
		"wrong_case_key":   `{"Title":"a"}`,
		"boundary_marker":  `{"title":"` + safetext.StoredContextMarkerEnd + `"}`,
		"invalid_utf8":     "{\"title\":\"a\xffb\"}",
		"not_an_object":    `["a"]`,
		"two_values":       `{"title":"a"} {}`,
		"empty":            ``,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := normalizeAt(taipeiNoon, raw); err == nil {
				t.Errorf("accepted %+q as %s", raw, got)
			}
		})
	}
	for name, tc := range map[string]struct{ in, want string }{
		"spaces_kept": {`{"title":" a\u3000b "}`, `{"title":" a` + "\u3000" + `b "}`},
		"sorted_keys": {
			`{"title":"t","due_date":"2026-12-25","description":"l1\nl2"}`,
			`{"description":"l1\nl2","due_date":"2026-12-25","title":"t"}`,
		},
		"empty_description_omitted": {`{"title":"t","description":""}`, `{"title":"t"}`},
		"title_200": {
			`{"title":"` + strings.Repeat("字", 200) + `"}`, `{"title":"` + strings.Repeat("字", 200) + `"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := normalizeAt(taipeiNoon, tc.in)
			if err != nil || string(got) != tc.want {
				t.Errorf("Normalize = %s, %v, want %s", got, err, tc.want)
			}
		})
	}
}

// [F1224-299]
func TestNormalizeCreateTask_AllowsZWJ(t *testing.T) {
	keptAsSent(t, "家庭 👨\u200d👩\u200d👧")
}

// [F1224-299]
func TestNormalizeCreateTask_AllowsVariationSelectors(t *testing.T) {
	for _, title := range []string{"警告 ⚠\ufe0f", "🏳\ufe0f\u200d🌈", "✔\ufe0e"} {
		keptAsSent(t, title)
	}
}

// Today is the Taipei day, not the UTC one. [F1224-300]
func TestCreateTask_DueDate_TaipeiBoundary(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 30, 0, 0, time.UTC) // Taipei 12-25 00:30
	for due, ok := range map[string]bool{"2026-12-24": false, "2026-12-25": true} {
		_, err := normalizeAt(now, `{"title":"a","due_date":"`+due+`"}`)
		if (err == nil) != ok {
			t.Errorf("due %s: err = %v, accepted want %v", due, err, ok)
		}
	}
}

// [F1224-300]
func TestCreateTask_DueDate_PastRejected(t *testing.T) {
	const past = `{"title":"a","due_date":"2026-12-23"}`
	if got, err := normalizeAt(taipeiNoon, past); err == nil {
		t.Errorf("accepted as %s", got)
	}
	// Approval re-checks the form only, never the clock.
	approvable, ok := capability.NewCreateTask(fixedClock(taipeiNoon)).Capability.(capability.Approvable)
	if !ok {
		t.Fatal("create_task is not Approvable")
	}
	if _, err := approvable.Canonical(json.RawMessage(`{"due_date":"2026-12-23","title":"a"}`)); err != nil {
		t.Errorf("Canonical looked at the clock: %v", err)
	}
}

// [F1224-300]
func TestCreateTask_DueDate_Format(t *testing.T) {
	for _, due := range []string{
		`"週五"`, `"2026/12/25"`, `"2026-2-5"`, `"2026-02-30"`, `"2026-12-25T00:00:00Z"`, `20261225`, `" 2026-12-25"`,
	} {
		if got, err := normalizeAt(taipeiNoon, `{"title":"a","due_date":`+due+`}`); err == nil {
			t.Errorf("due %s accepted as %s", due, got)
		}
	}
	for _, raw := range []string{`{"title":"a","due_date":null}`, `{"title":"a","due_date":""}`, `{"title":"a"}`} {
		if got, err := normalizeAt(taipeiNoon, raw); err != nil || string(got) != `{"title":"a"}` {
			t.Errorf("Normalize(%s) = %s, %v, want no due_date", raw, got, err)
		}
	}
}
