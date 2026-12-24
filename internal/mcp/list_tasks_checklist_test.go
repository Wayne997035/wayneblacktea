package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
)

const (
	bigChecklistItems      = 200
	bigChecklistTitleRunes = 500
)

// seedTaskWithBigChecklist creates one task carrying bigChecklistItems
// checklist items of bigChecklistTitleRunes runes each. [F1224-102]
func seedTaskWithBigChecklist(t *testing.T, s *Server) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	task, err := s.gtd.CreateTask(ctx, gtd.CreateTaskParams{Title: "big-checklist-task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	for i := range bigChecklistItems {
		item := gtd.ChecklistItem{
			ID:        uuid.New(),
			Title:     strings.Repeat("x", bigChecklistTitleRunes),
			CreatedAt: time.Now().UTC(),
		}
		if _, err := s.gtd.AddChecklistItem(ctx, task.ID, wsID, item); err != nil {
			t.Fatalf("AddChecklistItem %d: %v", i, err)
		}
	}
	return task.ID
}

// TestListTasks_FullMode_OmitsChecklist: list_tasks summary=false must not
// carry the unbounded checklist column. [F1224-102]
func TestListTasks_FullMode_OmitsChecklist(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	seedTaskWithBigChecklist(t, s)

	r := callListTasks(t, s, map[string]any{"summary": false})
	if r.IsError {
		t.Fatalf("list_tasks: %s", resultText(r))
	}
	if n := utf8.RuneCountInString(resultText(r)); n >= 20000 {
		t.Errorf("response runes = %d, want < 20000", n)
	}
	var out struct {
		Tasks    []map[string]json.RawMessage `json:"tasks"`
		Returned int                          `json:"returned"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Returned != 1 || len(out.Tasks) != 1 {
		t.Fatalf("returned = %d, rows = %d, want 1 and 1", out.Returned, len(out.Tasks))
	}
	if _, ok := out.Tasks[0]["checklist"]; ok {
		t.Error("summary=false row must not carry a checklist key")
	}
}

// TestGetTask_KeepsFullChecklist: get_task stays the full-content path.
// [F1224-102]
func TestGetTask_KeepsFullChecklist(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithBigChecklist(t, s)

	r := callGetTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("get_task: %s", resultText(r))
	}
	var out struct {
		Checklist []byte `json:"checklist"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	var items []gtd.ChecklistItem
	if err := json.Unmarshal(out.Checklist, &items); err != nil {
		t.Fatalf("unmarshal checklist: %v", err)
	}
	if len(items) != bigChecklistItems {
		t.Errorf("checklist items = %d, want %d", len(items), bigChecklistItems)
	}
}

// TestListTasks_Description_PointsToGetTaskForChecklist: the tool description
// tells the caller where the omitted checklist lives. [F1224-102]
func TestListTasks_Description_PointsToGetTaskForChecklist(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	tool, ok := ms.ListTools()["list_tasks"]
	if !ok {
		t.Fatal("list_tasks is not registered")
	}
	const want = "no checklist; full text: expand_tools gtd, get_task"
	if !strings.Contains(tool.Tool.Description, want) {
		t.Errorf("list_tasks description lacks %q: %s", want, tool.Tool.Description)
	}
}
