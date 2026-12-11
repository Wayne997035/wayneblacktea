package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
)

// clipShortContext is a context value well under the 500-rune list clip.
const clipShortContext = "short"

// listClipRow is the list_tasks / get_task JSON subset these tests read.
// Flags are pointers so an absent key differs from false.
type listClipRow struct {
	ID                   string `json:"id"`
	Description          string `json:"description"`
	Context              string `json:"context"`
	DescriptionTruncated *bool  `json:"description_truncated"`
	ContextTruncated     *bool  `json:"context_truncated"`
}

func seedClipTask(t *testing.T, s *Server, desc, ctxText string) string {
	t.Helper()
	task, err := s.gtd.CreateTask(context.Background(), gtd.CreateTaskParams{
		Title: "clip task", Description: desc, Context: ctxText, Assignee: "claude",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID.String()
}

func listClipFull(t *testing.T, s *Server, id string) listClipRow {
	t.Helper()
	r := callListTasks(t, s, map[string]any{"summary": false, "limit": float64(100)})
	if r.IsError {
		t.Fatalf("list_tasks error: %s", resultText(r))
	}
	var out struct {
		Tasks []listClipRow `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v (%.200s)", err, resultText(r))
	}
	for _, row := range out.Tasks {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("task %s missing from list_tasks response", id)
	return listClipRow{}
}

// [F1210-05]
func TestListTasks_SummaryFalse_ClipsDescriptionAndContext(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedClipTask(t, s, strings.Repeat("測", 1000), strings.Repeat("測", 800))
	row := listClipFull(t, s, id)
	// Literal 501: the requirement is 500 runes + 1 clip marker.
	if n := utf8.RuneCountInString(row.Description); n > 501 {
		t.Errorf("description = %d runes, want <= 501", n)
	}
	if n := utf8.RuneCountInString(row.Context); n > 501 {
		t.Errorf("context = %d runes, want <= 501", n)
	}
	if row.DescriptionTruncated == nil || !*row.DescriptionTruncated {
		t.Error("description_truncated must be true")
	}
	if row.ContextTruncated == nil || !*row.ContextTruncated {
		t.Error("context_truncated must be true")
	}
}

// [F1210-05]
func TestListTasks_SummaryFalse_ShortFieldsNoFlag(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	desc := strings.Repeat("測", 500)
	id := seedClipTask(t, s, desc, clipShortContext)
	row := listClipFull(t, s, id)
	if row.Description != desc {
		t.Errorf("a 500-rune description must come back byte-for-byte, got %d runes", utf8.RuneCountInString(row.Description))
	}
	if row.Context != clipShortContext {
		t.Errorf("context = %q, want %q", row.Context, clipShortContext)
	}
	if row.DescriptionTruncated != nil || row.ContextTruncated != nil {
		t.Error("both *_truncated keys must be ABSENT when nothing was clipped")
	}
}

// [F1210-05]
func TestListTasks_SummaryFalse_FlagsAreIndependent(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedClipTask(t, s, strings.Repeat("測", 600), strings.Repeat("測", 100))
	row := listClipFull(t, s, id)
	if row.DescriptionTruncated == nil || !*row.DescriptionTruncated {
		t.Error("description_truncated must be true for a 600-rune description")
	}
	if row.ContextTruncated != nil {
		t.Error("context_truncated must be absent for a 100-rune context")
	}
}

// [F1210-05]
func TestGetTask_FullDescriptionAfterListClip(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedClipTask(t, s, strings.Repeat("測", 1000), "ctx")
	r := callGetTask(t, s, map[string]any{"task_id": id})
	if r.IsError {
		t.Fatalf("get_task error: %s", resultText(r))
	}
	var row listClipRow
	if err := json.Unmarshal([]byte(resultText(r)), &row); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if n := utf8.RuneCountInString(row.Description); n != 1000 {
		t.Errorf("get_task description = %d runes, want the full 1000", n)
	}
	if row.DescriptionTruncated != nil || row.ContextTruncated != nil {
		t.Error("get_task must not carry *_truncated keys")
	}
}

// [F1210-05]
func TestListTasksDescription_ForbidsTruncatedWriteBack(t *testing.T) {
	t.Parallel()
	desc, _ := registeredToolDescription(t, "list_tasks")
	for _, want := range []string{"description_truncated", "get_task", "NEVER", "update_task"} {
		if !strings.Contains(desc, want) {
			t.Errorf("list_tasks description missing %q: %s", want, desc)
		}
	}
}

// [F1210-05]
func TestUpdateTaskDescriptionParams_WarnTruncated(t *testing.T) {
	t.Parallel()
	_, props := registeredToolDescription(t, "update_task")
	for _, field := range []string{"description", "context"} {
		d, _ := props[field].(string)
		if !strings.Contains(strings.ToLower(d), "truncated") {
			t.Errorf("update_task %s param must warn about truncated list text, got %q", field, d)
		}
	}
}
