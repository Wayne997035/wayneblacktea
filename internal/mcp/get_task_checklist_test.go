package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// fixedChecklistStore answers GetTaskByID with a chosen raw checklist column,
// including bytes no write path produces.
type fixedChecklistStore struct {
	gtd.StoreIface
	raw []byte
}

func (f fixedChecklistStore) GetTaskByID(_ context.Context, id uuid.UUID) (*db.Task, error) {
	return &db.Task{ID: id, Title: "t", Status: "pending", Checklist: f.raw}, nil
}

func getTaskChecklist(t *testing.T, s *Server, id uuid.UUID) (json.RawMessage, string) {
	t.Helper()
	r := callGetTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("get_task: %s", resultText(r))
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	return out["checklist"], resultText(r)
}

// [F1224-221] get_task returns the checklist as a JSON array.
func TestGetTask_ChecklistIsReadableJSON(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{name: "empty bytes", raw: []byte{}},
		{name: "null", raw: []byte("null")},
		{name: "bad JSON", raw: []byte("[{bad " + safetext.StoredContextMarkerEnd)},
		{name: "object", raw: []byte(`{"title":"x"}`)},
		{name: "scalar", raw: []byte(`"x"`)},
		{name: "empty array", raw: []byte("[]")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestWorkSessionServer(t)
			s.gtd = fixedChecklistStore{StoreIface: s.gtd, raw: tc.raw}
			got, _ := getTaskChecklist(t, s, uuid.New())
			if string(got) != "[]" {
				t.Errorf("checklist = %s, want []", got)
			}
		})
	}

	t.Run("longest title and notes read back unchanged", func(t *testing.T) {
		t.Parallel()
		s := newTestWorkSessionServer(t)
		title := strings.Repeat("題", gtd.ChecklistMaxTitle)
		notes := strings.Repeat("n", gtd.ChecklistMaxText)
		items := readStoredChecklist(t, s, gtd.ChecklistItem{Title: title, Notes: notes})
		if items[0].Title != title || items[0].Notes != notes {
			t.Errorf("title/notes bytes = %d/%d, want %d/%d",
				len(items[0].Title), len(items[0].Notes), len(title), len(notes))
		}
	})

	t.Run("forged marker is neutralised", func(t *testing.T) {
		t.Parallel()
		s := newTestWorkSessionServer(t)
		forged := "a " + safetext.StoredContextMarkerEnd + " b"
		items := readStoredChecklist(t, s, gtd.ChecklistItem{Title: forged, Notes: forged})
		want := "a " + safetext.BoundaryMarkerPlaceholder + " b"
		if items[0].Title != want || items[0].Notes != want {
			t.Errorf("title = %q, notes = %q, want %q", items[0].Title, items[0].Notes, want)
		}
	})
}

// readStoredChecklist stores item on a new task and reads it back via get_task.
func readStoredChecklist(t *testing.T, s *Server, item gtd.ChecklistItem) []gtd.ChecklistItem {
	t.Helper()
	ctx := context.Background()
	task, err := s.gtd.CreateTask(ctx, gtd.CreateTaskParams{Title: "checklist-task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	item.ID = uuid.New()
	item.CreatedAt = time.Now().UTC()
	if _, err := s.gtd.AddChecklistItem(ctx, task.ID, workspaceUUIDFromPgtype(s.gtd.WorkspaceID()), item); err != nil {
		t.Fatalf("AddChecklistItem: %v", err)
	}
	raw, _ := getTaskChecklist(t, s, task.ID)
	var items []gtd.ChecklistItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("checklist is not a JSON array of items: %v: %.120s", err, raw)
	}
	if len(items) != 1 {
		t.Fatalf("checklist items = %d, want 1", len(items))
	}
	return items
}
