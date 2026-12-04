package gtd_test

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/timeline"
	"github.com/google/uuid"
)

// TestPGStore_Timeline_TaskEventsCarryProjectRepoName drives the real Postgres
// store through the timeline Aggregator, proving ProjectsFiltered("all")
// returns repo_name end to end, including for a completed project
// (GTD:850ae3c8).
func TestPGStore_Timeline_TaskEventsCarryProjectRepoName(t *testing.T) {
	// [F1203-60]
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	p, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "tl-p-" + uuid.NewString()[:8], Title: "P", RepoName: "changye-nightmart"})
	if err != nil {
		t.Fatalf("CreateProject P: %v", err)
	}
	n, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "tl-n-" + uuid.NewString()[:8], Title: "N"})
	if err != nil {
		t.Fatalf("CreateProject N: %v", err)
	}
	c, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "tl-c-" + uuid.NewString()[:8], Title: "C", RepoName: "archived-repo"})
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
		pid := pid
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

// TestPGStore_Timeline_EditedCompletedTaskStaysPut is the regression for the
// original bug: editing a completed task used to move its task_completed event
// to the edit time (it was read from updated_at).
func TestPGStore_Timeline_EditedCompletedTaskStaysPut(t *testing.T) {
	// [F1203-79]
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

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
	var c1 time.Time
	if err := pool.QueryRow(ctx, `SELECT completed_at FROM tasks WHERE id = $1`, task.ID).Scan(&c1); err != nil {
		t.Fatalf("read completed_at: %v", err)
	}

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
	if after := completedEvents(c1.Add(500*time.Millisecond), c1.Add(time.Hour)); len(after) != 0 {
		t.Errorf("the edit moved the completion event to %+v; it must stay at %s", after, c1)
	}
}
