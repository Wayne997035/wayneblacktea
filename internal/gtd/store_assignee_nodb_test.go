package gtd_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
)

// TestStore_CreateTask_ErrorHasNoTitle_NoDB pins F1213-41: the assignee gate
// in the Postgres Store.CreateTask returns before touching the database, so a
// nil DBTX is enough. The error text must carry the title length only, never
// the title (it is logged by several callers).
func TestStore_CreateTask_ErrorHasNoTitle_NoDB(t *testing.T) {
	t.Parallel()
	const title = "SECRET-TITLE-9"
	cases := []struct {
		name     string
		assignee string
	}{
		{"unrecognized assignee", "gemini"},
		{"unrecognized assignee with spaces", "  nobody  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := gtd.NewStore(nil, nil)
			_, err := s.CreateTask(context.Background(), gtd.CreateTaskParams{Title: title, Assignee: tc.assignee})
			if err == nil {
				t.Fatal("CreateTask with unrecognized assignee must error")
			}
			if !errors.Is(err, gtd.ErrInvalidAssignee) {
				t.Errorf("errors.Is(ErrInvalidAssignee) = false, err: %v", err)
			}
			if strings.Contains(err.Error(), title) {
				t.Errorf("error text leaks the title: %v", err)
			}
			if want := "creating task (title_len=14): "; !strings.Contains(err.Error(), want) {
				t.Errorf("error text %q lacks %q", err.Error(), want)
			}
			if !strings.Contains(err.Error(), "assignee is not a recognized actor") {
				t.Errorf("error text %q lost the reason", err.Error())
			}
		})
	}
}
