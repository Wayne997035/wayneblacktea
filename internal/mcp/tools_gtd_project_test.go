package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// countTasksTitled returns how many task rows carry title, read straight from
// the database so a handler that reports an error but still wrote is caught.
func countTasksTitled(t *testing.T, s *Server, title string) int {
	t.Helper()
	tasks, err := s.gtd.Tasks(context.Background(), nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	n := 0
	for i := range tasks {
		if tasks[i].Title == title {
			n++
		}
	}
	return n
}

// TestHandleAddTask_UnknownProject_ReturnsProjectNotFound: add_task with a
// project_id that names no project of this workspace answers the same static
// "project not found" update_task gives, never echoes the UUID, and writes no
// row; a real project and an omitted project_id still create the task.
func TestHandleAddTask_UnknownProject_ReturnsProjectNotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	existing := probeProject(t, s)
	missing := uuid.New().String()

	tests := []struct {
		name      string
		projectID string // "" = omit the argument
		wantErr   bool
	}{
		{name: "unknown project", projectID: missing, wantErr: true},
		{name: "nil uuid project", projectID: uuid.Nil.String(), wantErr: true},
		{name: "existing project", projectID: existing.String(), wantErr: false},
		{name: "project omitted", projectID: "", wantErr: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			title := "add-task-project-" + strings.ReplaceAll(tc.name, " ", "-")
			args := map[string]any{"title": title, "due_date": "2026-12-31T00:00:00Z"}
			if tc.projectID != "" {
				args["project_id"] = tc.projectID // [F1203-67]
			}
			res := callAddTask(t, s, args)
			text := resultText(res)
			if res.IsError != tc.wantErr {
				t.Fatalf("IsError = %v, want %v; text: %s", res.IsError, tc.wantErr, text)
			}
			if !tc.wantErr {
				if n := countTasksTitled(t, s, title); n != 1 {
					t.Errorf("tasks titled %q = %d, want 1", title, n)
				}
				return
			}
			if text != projectNotFoundText {
				t.Errorf("text = %q, want exactly %q", text, projectNotFoundText)
			}
			if strings.Contains(text, tc.projectID) {
				t.Errorf("text %q echoes the caller's project_id", text)
			}
			if n := countTasksTitled(t, s, title); n != 0 {
				t.Errorf("tasks titled %q after rejected add_task = %d, want 0", title, n)
			}
		})
	}
}
