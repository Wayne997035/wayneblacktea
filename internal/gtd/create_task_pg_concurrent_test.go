package gtd_test

// Postgres coverage for the task writers against a concurrent project delete;
// the SQLite twin of the guard lives in
// internal/storage/sqlite/gtd_task_project_guard_test.go. Every interleaving is
// proven from pg_stat_activity, never from a sleep.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
)

// writeDuringProjectDelete deletes the empty project and, while the delete
// transaction is parked holding its locks, runs write. It returns what write
// returned after the delete committed.
func writeDuringProjectDelete(t *testing.T, fx *goalFixture, project uuid.UUID, write func() error) error {
	t.Helper()
	ctx := f202Context(t)
	probe := f202Connect(t, fx.pool)

	var written <-chan error
	var waitErr error
	w := &wrapDeleteAdapter{
		DeleteProjectAdapter: gtd.NewPGDeleteProjectAdapterForTest(fx.store, project),
		beforeSnapshot: func() {
			written = goAsync(write)
			_, waitErr = f202WaitFor(probe, f202WaitsOnIdleTx)
		},
	}
	n, err := gtd.DeleteProjectOrchestration(ctx, project, testerActor, time.Now().UTC(), gtd.TaskSetDigest(nil), w)
	if written == nil {
		t.Fatal("probe broken: the writer never started")
	}
	if err != nil || n != 0 {
		t.Fatalf("delete = (%d, %v), want (0, nil)", n, err)
	}
	if waitErr != nil {
		t.Errorf("the writer never waited on the delete's lock: %v", waitErr)
	}
	return f202Await(t, written, "the task writer")
}

// [F1224-175] A task created while its project is being deleted is refused.
func TestCreateTask_ConcurrentProjectDelete_Refused(t *testing.T) {
	fx := newGoalFixture(t)
	project := mustProjectID(t, fx.store, "f1224-175-"+uuid.NewString())

	err := writeDuringProjectDelete(t, fx, project, func() error {
		_, err := fx.store.CreateTask(context.Background(), gtd.CreateTaskParams{ProjectID: &project, Title: "late"})
		return err
	})
	if !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Errorf("CreateTask = %v, want ErrProjectNotFound", err)
	}
	if n := count(t, fx.pool, `SELECT count(*) FROM tasks WHERE project_id = $1`, project); n != 0 {
		t.Errorf("tasks pointing at the deleted project = %d", n)
	}
}

// [F1224-175] A delete that overlaps an uncommitted task insert waits for it
// and then sees the task.
func TestDeleteProject_WaitsForInflightTaskInsert(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	project := mustProjectID(t, fx.store, "f1224-175-inflight-"+uuid.NewString())
	a := newGoalLocker(t, fx.pool)
	task, err := fx.store.WithTx(a.tx).CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &project, Title: "in flight"})
	if err != nil {
		t.Fatalf("CreateTask in tx: %v", err)
	}

	del := goAsync(func() error {
		_, err := fx.store.DeleteProjectExpecting(ctx, project, testerActor, gtd.TaskSetDigest(nil))
		return err
	})
	a.waitBlockedBy(t, a.pid, "DeleteProjectExpecting")
	a.commit(t)

	if err := f202Await(t, del, "DeleteProjectExpecting"); !errors.Is(err, gtd.ErrProjectTasksChanged) {
		t.Errorf("DeleteProjectExpecting = %v, want ErrProjectTasksChanged", err)
	}
	if _, err := fx.store.GetProjectByID(ctx, project); err != nil {
		t.Errorf("project gone: %v", err)
	}
	if got := taskProjectID(t, fx.store, task.ID); got != project {
		t.Errorf("task project = %s, want %s", got, project)
	}
}

// [F1224-176] Moving a task into a project that is being deleted is refused.
func TestUpdateTask_ConcurrentProjectDelete_Refused(t *testing.T) {
	fx := newGoalFixture(t)
	project := mustProjectID(t, fx.store, "f1224-176-"+uuid.NewString())
	other := mustProjectID(t, fx.store, "f1224-176-other-"+uuid.NewString())
	task := mustTaskID(t, fx.store, other, "mover")

	err := writeDuringProjectDelete(t, fx, project, func() error {
		_, err := fx.store.UpdateTask(context.Background(), task,
			gtd.UpdateTaskParams{Project: &gtd.ProjectRef{ID: &project}})
		return err
	})
	if !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Errorf("UpdateTask = %v, want ErrProjectNotFound", err)
	}
	if got := taskProjectID(t, fx.store, task); got != other {
		t.Errorf("task project = %s, want %s (unchanged)", got, other)
	}
}

// pgTaskColumns reads every column a task writer sets, as text, with plain SQL.
var pgTaskColumns = []string{
	"project_id", "title", "description", "status", "priority", "assignee", "due_date", "artifact",
	"importance", "context", "kind", "branch_name", "pr_url", "commit_shas", "workspace_id",
	"vision_item_id", "area", "completed_at",
}

const pgTaskRowSQL = `SELECT project_id::text, title, description, status, priority::text, assignee,
	to_char(due_date AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'), artifact,
	importance::text, context, kind, branch_name, pr_url, commit_shas::text, workspace_id::text,
	vision_item_id::text, area, completed_at::text
	FROM tasks WHERE id = $1`

func assertPGTaskRow(t *testing.T, fx *goalFixture, id uuid.UUID, want map[string]string) {
	t.Helper()
	got := make([]*string, len(pgTaskColumns))
	dst := make([]any, len(got))
	for i := range got {
		dst[i] = &got[i]
	}
	if err := fx.pool.QueryRow(context.Background(), pgTaskRowSQL, id).Scan(dst...); err != nil {
		t.Fatalf("read task row: %v", err)
	}
	for i, col := range pgTaskColumns {
		wantValue, set := want[col]
		switch {
		case !set && got[i] != nil:
			t.Errorf("%s = %q, want NULL", col, *got[i])
		case set && got[i] == nil:
			t.Errorf("%s = NULL, want %q", col, wantValue)
		case set && *got[i] != wantValue:
			t.Errorf("%s = %q, want %q", col, *got[i], wantValue)
		}
	}
}

// [F1224-177] Every parameter of the guarded INSERT lands in its own column.
func TestTaskWriters_AllColumnsRoundTrip(t *testing.T) {
	fx := newGoalFixture(t)
	ctx := context.Background()
	project := mustProjectID(t, fx.store, "f1224-177-"+uuid.NewString())
	due := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	importance := int16(2)
	branch, prURL := "feat/round-trip", "https://github.com/o/r/pull/7"
	vision := uuid.New()
	actor := gtd.CanonicalActors[0]

	full, err := fx.store.CreateTask(ctx, gtd.CreateTaskParams{
		ProjectID: &project, Title: "rt-title", Description: "rt-description", Priority: 1,
		Assignee: actor, DueDate: &due, Importance: &importance, Context: "rt-context",
		Kind: "refactor", BranchName: &branch, PRUrl: &prURL, VisionItemID: &vision, Area: "rt-area",
	})
	if err != nil {
		t.Fatalf("CreateTask full: %v", err)
	}
	assertPGTaskRow(t, fx, full.ID, map[string]string{
		"project_id": project.String(), "title": "rt-title", "description": "rt-description",
		"status": "pending", "priority": "1", "assignee": actor, "due_date": "2031-02-03T04:05:06",
		"importance": "2", "context": "rt-context", "kind": "refactor", "branch_name": branch,
		"pr_url": prURL, "commit_shas": "{}", "workspace_id": fx.ws.String(),
		"vision_item_id": vision.String(), "area": "rt-area",
	})

	bare, err := fx.store.CreateTask(ctx, gtd.CreateTaskParams{Title: "rt-bare"})
	if err != nil {
		t.Fatalf("CreateTask bare: %v", err)
	}
	assertPGTaskRow(t, fx, bare.ID, map[string]string{
		"title": "rt-bare", "status": "pending", "priority": "3", "kind": "general",
		"commit_shas": "{}", "workspace_id": fx.ws.String(), "area": "unsorted",
	})
}
