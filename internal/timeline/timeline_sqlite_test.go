package timeline_test

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/timeline"
	"github.com/google/uuid"
)

// TestTimeline_SQLiteStore_TaskEventsCarryProjectRepoName drives the real
// SQLite store through the Aggregator, so the check does not depend on a fake
// that could drift from ProjectsFiltered (GTD:850ae3c8).
//
//nolint:gocyclo // one seeded real store, then a flat run of per-kind repo_name assertions
func TestTimeline_SQLiteStore_TaskEventsCarryProjectRepoName(t *testing.T) {
	// [F1203-60]
	ctx := context.Background()
	d, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := wbtsqlite.NewGTDStore(d)

	p, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "proj-p", Title: "P", RepoName: "changye-nightmart"})
	if err != nil {
		t.Fatalf("CreateProject P: %v", err)
	}
	n, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "proj-n", Title: "N"})
	if err != nil {
		t.Fatalf("CreateProject N: %v", err)
	}
	c, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "proj-c", Title: "C", RepoName: "archived-repo"})
	if err != nil {
		t.Fatalf("CreateProject C: %v", err)
	}
	if _, err := store.UpdateProjectStatus(ctx, c.ID, gtd.ProjectStatusCompleted); err != nil {
		t.Fatalf("UpdateProjectStatus C: %v", err)
	}

	now := time.Now().UTC()
	due := now.Add(24 * time.Hour)
	want := map[uuid.UUID]string{p.ID: "changye-nightmart", n.ID: "", c.ID: "archived-repo"}
	for pid := range want {
		if _, err := store.CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &pid, Title: "task of " + pid.String(), DueDate: &due}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
	}

	agg := &timeline.Aggregator{Tasks: store, Projects: store}
	events, err := agg.Aggregate(ctx, now.Add(-time.Hour), now.Add(48*time.Hour))
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	got := map[string]map[timeline.Kind]string{}
	for _, e := range events {
		if got[e.ProjectID] == nil {
			got[e.ProjectID] = map[timeline.Kind]string{}
		}
		got[e.ProjectID][e.Kind] = e.RepoName
	}
	for pid, repo := range want {
		kinds, ok := got[pid.String()]
		if !ok {
			t.Fatalf("no events for project %s", pid)
		}
		for _, k := range []timeline.Kind{timeline.KindTaskCreated, timeline.KindTaskDue} {
			r, present := kinds[k]
			if !present {
				t.Errorf("project %s: missing %s event", pid, k)
				continue
			}
			if r != repo {
				t.Errorf("project %s: %s RepoName = %q, want %q", pid, k, r, repo)
			}
		}
	}
}

// TestTimeline_SQLiteStore_EditedCompletedTaskStaysPut is the regression for
// the original bug: editing a completed task used to move its task_completed
// event to the edit time (it was read from updated_at).
func TestTimeline_SQLiteStore_EditedCompletedTaskStaysPut(t *testing.T) {
	// [F1203-79]
	ctx := context.Background()
	d, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := wbtsqlite.NewGTDStore(d)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "finish me", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// created_at must fall outside the windows queried below, otherwise the
	// created_at clause of TasksForTimeline would return the row on its own
	// and hide a completion-time filter that reads the wrong column.
	time.Sleep(1100 * time.Millisecond)
	if _, err := store.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	done, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if !done.CompletedAt.Valid {
		t.Fatal("completion left completed_at NULL")
	}
	c1 := done.CompletedAt.Time

	time.Sleep(1100 * time.Millisecond)
	title := "finish me (edited)"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Title: &title}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	agg := &timeline.Aggregator{Tasks: store}
	completedEvents := func(from, to time.Time) []timeline.Event {
		t.Helper()
		events, aerr := agg.Aggregate(ctx, from, to)
		if aerr != nil {
			t.Fatalf("Aggregate: %v", aerr)
		}
		var out []timeline.Event
		for _, e := range events {
			if e.Kind == timeline.KindTaskCompleted && e.RefID == task.ID.String() {
				out = append(out, e)
			}
		}
		return out
	}

	atC1 := completedEvents(c1.Add(-500*time.Millisecond), c1.Add(500*time.Millisecond))
	if len(atC1) != 1 || !atC1[0].OccurredAt.Equal(c1) {
		t.Fatalf("task_completed events around the original completion = %+v, want one at %s", atC1, c1)
	}
	if after := completedEvents(c1.Add(500*time.Millisecond), time.Now().Add(time.Hour)); len(after) != 0 {
		t.Errorf("the edit moved the completion event to %+v; it must stay at %s", after, c1)
	}
}
