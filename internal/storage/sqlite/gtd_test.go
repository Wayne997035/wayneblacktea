package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// openMem opens an in-memory SQLite DB and applies the embedded schema.
// Each test gets its own DB so they cannot interfere.
func openMem(t *testing.T, workspaceID string) *sqlite.GTDStore {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", workspaceID) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewGTDStore(d)
}

func TestGTDStore_CreateAndListProjects(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name:  "demo-project",
		Title: "Demo",
		Area:  "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if p.Name != "demo-project" || p.Status != "active" {
		t.Errorf("unexpected project: %+v", p)
	}

	projects, err := s.ListActiveProjects(ctx)
	if err != nil {
		t.Fatalf("ListActiveProjects: %v", err)
	}
	if len(projects) != 1 || projects[0].ID != p.ID {
		t.Errorf("expected freshly-created project to appear, got %+v", projects)
	}
}

func TestGTDStore_DuplicateProjectNameConflict(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	_, err := s.CreateProject(ctx, gtd.CreateProjectParams{Name: "dup", Title: "first", Area: "x"})
	if err != nil {
		t.Fatalf("first CreateProject: %v", err)
	}
	_, err = s.CreateProject(ctx, gtd.CreateProjectParams{Name: "dup", Title: "second", Area: "x"})
	if !errors.Is(err, gtd.ErrConflict) {
		t.Errorf("expected gtd.ErrConflict on duplicate name, got %v", err)
	}
}

func TestGTDStore_CreateTaskWithImportanceAndContext(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	importance := int16(2)
	tc := "Discussed in 4/27 architecture session"
	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title:      "implement gtd sqlite",
		Priority:   2,
		Importance: &importance,
		Context:    tc,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Title != "implement gtd sqlite" {
		t.Errorf("unexpected title: %q", task.Title)
	}
	if !task.Importance.Valid || task.Importance.Int16 != 2 {
		t.Errorf("expected importance=2, got %+v", task.Importance)
	}
	if !task.Context.Valid || task.Context.String != tc {
		t.Errorf("expected context=%q, got %+v", tc, task.Context)
	}
}

func TestGTDStore_CompleteTask(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "x", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	url := "https://example.com/pr/1"
	completed, err := s.CompleteTask(ctx, task.ID, &url)
	if err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	if completed.Status != taskStatusCompleted || !completed.Artifact.Valid || completed.Artifact.String != url {
		t.Errorf("unexpected completed task: %+v", completed)
	}
}

func TestGTDStore_CompleteTaskNotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	_, err := s.CompleteTask(context.Background(), uuid.New(), nil)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected ErrNotFound for missing task, got %v", err)
	}
}

func TestGTDStore_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	scoped := openMem(t, "11111111-1111-4111-8111-111111111111")
	other := openMem(t, "22222222-2222-4222-8222-222222222222") // different DB, different scope

	if _, err := scoped.CreateTask(context.Background(),
		gtd.CreateTaskParams{Title: "scoped task", Priority: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	tasks, err := scoped.Tasks(context.Background(), nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Errorf("expected 1 task in scoped store, got %d", len(tasks))
	}

	tasksOther, err := other.Tasks(context.Background(), nil)
	if err != nil {
		t.Fatalf("Tasks (other): %v", err)
	}
	if len(tasksOther) != 0 {
		t.Errorf("expected 0 tasks in unrelated workspace, got %d", len(tasksOther))
	}
}

func TestGTDStore_WeeklyProgress_Empty(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	completed, total, err := s.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 0 || total != 0 {
		t.Errorf("expected {0, 0}, got {%d, %d}", completed, total)
	}
}

func TestGTDStore_WeeklyProgress_CompletedThisWeek(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	t1, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "task1", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := s.CompleteTask(ctx, t1.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	completed, total, err := s.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 1 || total != 1 {
		t.Errorf("expected {1, 1}, got {%d, %d}", completed, total)
	}
	if completed > total {
		t.Errorf("invariant broken: completed > total")
	}
}

func TestGTDStore_WeeklyProgress_MixedStatuses(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	// Create and complete one
	t1, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "task1", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask task1: %v", err)
	}
	if _, err := s.CompleteTask(ctx, t1.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	// Create a pending one
	if _, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "task2", Priority: 3}); err != nil {
		t.Fatalf("CreateTask task2: %v", err)
	}

	completed, total, err := s.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 1 || total != 2 {
		t.Errorf("expected {1, 2}, got {%d, %d}", completed, total)
	}
	if completed > total {
		t.Errorf("invariant broken: completed > total")
	}
}

func TestGTDStore_WeeklyProgress_FutureViaProperty(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	now := time.Now().UTC()
	weekday := int(now.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	friday := now.Add(time.Duration(5-weekday) * 24 * time.Hour)

	_, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title:    "future_due_task",
		Priority: 3,
		DueDate:  &friday,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	completed, total, err := s.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed > total {
		t.Errorf("invariant broken: completed=%d > total=%d", completed, total)
	}
}

func TestGTDStore_WeeklyProgress_AllStatuses(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	// Pending
	_, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "pending", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask pending: %v", err)
	}

	// In progress (assignee required by the P6.7 domain-layer gate)
	t2, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "in_progress", Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask in_progress: %v", err)
	}
	if _, err := s.UpdateTaskStatus(ctx, t2.ID, "in_progress"); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	// Completed
	t3, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "completed", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask completed: %v", err)
	}
	if _, err := s.CompleteTask(ctx, t3.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	completed, total, err := s.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 1 || total != 3 {
		t.Errorf("expected {1, 3}, got {%d, %d}", completed, total)
	}
	if completed > total {
		t.Errorf("invariant broken: completed > total")
	}
}

func TestGTDStore_DeleteTask(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "doomed", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := s.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	tasks, _ := s.Tasks(ctx, nil)
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still appears: %+v", tk)
		}
	}
}

// TestGTDStore_DeleteTask_CascadesIntoWorkSessions verifies the code-level
// replacement for the FK cascades dropped in migration 000026. After
// migration 000026 the DB no longer enforces:
//
//   - work_session_tasks.task_id ON DELETE CASCADE
//   - work_sessions.current_task_id ON DELETE SET NULL
//
// so GTDStore.DeleteTask MUST clean those rows itself, atomically, in a
// single transaction. The test inserts a task, links it to a work_session
// both as the current_task_id and via a join row, then deletes the task and
// asserts the cleanup happened.
func TestGTDStore_DeleteTask_CascadesIntoWorkSessions(t *testing.T) {
	t.Parallel()                                                            // [F0925-10]
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", "") // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := sqlite.NewGTDStore(d)
	ctx := context.Background()

	// Insert a task via the normal store path.
	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "linked-task", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Insert a work_session whose current_task_id points at this task.
	// Hand-rolled INSERT (not via WorkSessionStore) keeps this test focused
	// on the GTD cascade behaviour without coupling to worksession internals.
	sessionID := uuid.New().String()
	wsID := uuid.New().String()
	if err := d.ExecContext(
		ctx,
		`INSERT INTO work_sessions
			(id, workspace_id, repo_name, project_id, title, goal, status, source,
			 confirmed_plan_id, current_task_id, started_at, created_at, updated_at)
		 VALUES (?1,?2,?3,NULL,?4,?5,'in_progress','manual',NULL,?6,?7,?7,?7)`,
		sessionID, wsID, "demo-repo", "linked-session", "test cascade",
		task.ID.String(), "2026-05-03T00:00:00.000Z",
	); err != nil {
		t.Fatalf("insert work_session: %v", err)
	}

	// Insert a join row.
	if err := d.ExecContext(
		ctx,
		`INSERT INTO work_session_tasks (session_id, task_id, role, created_at)
		 VALUES (?1,?2,'primary','2026-05-03T00:00:00.000Z')`,
		sessionID, task.ID.String(),
	); err != nil {
		t.Fatalf("insert work_session_tasks: %v", err)
	}

	// Sanity check: the link row exists, current_task_id is set.
	var preLinks int
	if err := d.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = ?1`, task.ID.String(),
	).Scan(&preLinks); err != nil {
		t.Fatalf("pre-count: %v", err)
	}
	if preLinks != 1 {
		t.Fatalf("expected 1 link row before delete, got %d", preLinks)
	}

	// Delete the task — should cascade.
	if err := store.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}

	// Assertion 1: link row is gone (was ON DELETE CASCADE).
	var postLinks int
	if err := d.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = ?1`, task.ID.String(),
	).Scan(&postLinks); err != nil {
		t.Fatalf("post-count links: %v", err)
	}
	if postLinks != 0 {
		t.Errorf("expected work_session_tasks rows to be deleted, got %d", postLinks)
	}

	// Assertion 2: current_task_id is now NULL (was ON DELETE SET NULL).
	var currentTaskID *string
	if err := d.QueryRowContext(
		ctx,
		`SELECT current_task_id FROM work_sessions WHERE id = ?1`, sessionID,
	).Scan(&currentTaskID); err != nil {
		t.Fatalf("post-count session: %v", err)
	}
	if currentTaskID != nil {
		t.Errorf("expected current_task_id to be NULL after task delete, got %q", *currentTaskID)
	}

	// Assertion 3: the task itself is gone.
	tasks, _ := store.Tasks(ctx, nil)
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still appears: %+v", tk)
		}
	}
}

// TestGTDStore_DeleteTask_NoLinkedRows ensures DeleteTask still works when
// no work_session_tasks / work_sessions rows reference the task. The cleanup
// statements should be no-ops and the parent DELETE should commit normally.
func TestGTDStore_DeleteTask_NoLinkedRows(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "isolated", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if err := s.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask without linked rows: %v", err)
	}

	tasks, _ := s.Tasks(ctx, nil)
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still appears: %+v", tk)
		}
	}
}

// insertWSAFixture inserts a work_session + work_session_tasks pair belonging
// to workspace A pointing at taskID. Used by the cross-workspace test to
// verify that a workspace-B caller cannot touch these rows.
func insertWSAFixture(t *testing.T, d *sqlite.DB, ctx context.Context, wsA, taskID string) string {
	t.Helper()
	sessionID := uuid.New().String()
	if err := d.ExecContext(
		ctx,
		`INSERT INTO work_sessions
			(id, workspace_id, repo_name, project_id, title, goal, status, source,
			 confirmed_plan_id, current_task_id, started_at, created_at, updated_at)
		 VALUES (?1,?2,?3,NULL,?4,?5,'in_progress','manual',NULL,?6,?7,?7,?7)`,
		sessionID, wsA, "ws-A-repo", "ws-A-session", "test ws-mismatch guard",
		taskID, "2026-05-03T00:00:00.000Z",
	); err != nil {
		t.Fatalf("insert work_session: %v", err)
	}
	if err := d.ExecContext(
		ctx,
		`INSERT INTO work_session_tasks (session_id, task_id, role, created_at)
		 VALUES (?1,?2,'primary','2026-05-03T00:00:00.000Z')`,
		sessionID, taskID,
	); err != nil {
		t.Fatalf("insert work_session_tasks: %v", err)
	}
	return sessionID
}

// assertJoinRowsSurvived asserts a non-zero count of join rows for taskID.
// Used by TestGTDStore_DeleteTask_WorkspaceMismatch to prove the cleanup
// DELETE was guarded by the workspace pre-check.
func assertJoinRowsSurvived(t *testing.T, d *sqlite.DB, ctx context.Context, taskID string, want int) {
	t.Helper()
	var got int
	if err := d.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = ?1`, taskID,
	).Scan(&got); err != nil {
		t.Fatalf("count surviving join rows: %v", err)
	}
	if got != want {
		t.Errorf("expected workspace A's join row to survive cross-workspace delete, got %d remaining (want %d)", got, want)
	}
}

// assertCurrentTaskIDPreserved asserts current_task_id of the named session
// is still set to wantTaskID. Used by TestGTDStore_DeleteTask_WorkspaceMismatch
// to prove the cleanup UPDATE was guarded by the workspace pre-check.
func assertCurrentTaskIDPreserved(t *testing.T, d *sqlite.DB, ctx context.Context, sessionID, wantTaskID string) {
	t.Helper()
	var currentTaskID *string
	if err := d.QueryRowContext(
		ctx,
		`SELECT current_task_id FROM work_sessions WHERE id = ?1`, sessionID,
	).Scan(&currentTaskID); err != nil {
		t.Fatalf("read current_task_id: %v", err)
	}
	if currentTaskID == nil {
		t.Error("workspace A current_task_id was NULL'd by cross-workspace DeleteTask (pre-check missing or broken)")
		return
	}
	if *currentTaskID != wantTaskID {
		t.Errorf("workspace A current_task_id changed unexpectedly: got %q, want %q", *currentTaskID, wantTaskID)
	}
}

// TestGTDStore_DeleteTask_WorkspaceMismatch ensures the workspace filter on
// the parent DELETE is respected AND that the workspace pre-check guards the
// cleanup statements: a task created in workspace A cannot be deleted by a
// store scoped to workspace B, and the join-table / current_task_id pointer
// belonging to workspace A MUST survive the cross-workspace call. Without the
// pre-check the cleanup statements (keyed only by task_id) would silently
// erase neighbouring data even though the parent DELETE 0-rowed.
func TestGTDStore_DeleteTask_WorkspaceMismatch(t *testing.T) {
	t.Parallel() // [F0925-10]
	wsA := uuid.New().String()
	wsB := uuid.New().String()

	// Use a shared file DB so two Open() calls see the same rows. The DB is
	// auto-deleted via t.Cleanup on the temp file.
	dbPath := t.TempDir() + "/wbt-cascade-test.db"

	dA, err := sqlite.OpenTemplated(t, context.Background(), "file:"+dbPath, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open A: %v", err)
	}
	t.Cleanup(func() { _ = dA.Close() })
	storeA := sqlite.NewGTDStore(dA)
	ctx := context.Background()

	task, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-A-task", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask in workspace A: %v", err)
	}

	// Insert workspace-A work_session + join row pointing at the task.
	sessionID := insertWSAFixture(t, dA, ctx, wsA, task.ID.String())

	// Open the same file with workspace B.
	dB, err := sqlite.OpenTemplated(t, context.Background(), "file:"+dbPath, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open B: %v", err)
	}
	t.Cleanup(func() { _ = dB.Close() })
	storeB := sqlite.NewGTDStore(dB)

	if err := storeB.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask cross-workspace: %v", err)
	}

	// Assertion 1: parent task still exists when read from workspace A.
	assertTaskStillVisible(t, storeA, ctx, task.ID)

	// Assertion 2: workspace-A join row MUST still be present (proves the
	// task_id-only cleanup DELETE was guarded by the workspace pre-check).
	assertJoinRowsSurvived(t, dA, ctx, task.ID.String(), 1)

	// Assertion 3: workspace A's work_sessions.current_task_id MUST still
	// point at the original task (proves the task_id-only cleanup UPDATE
	// was guarded by the workspace pre-check).
	assertCurrentTaskIDPreserved(t, dA, ctx, sessionID, task.ID.String())
}

// assertTaskStillVisible fails the test if the named task has disappeared
// from the workspace's Tasks() listing. Used by the cross-workspace delete
// test as a positive assertion that the parent DELETE was correctly 0-rowed.
func assertTaskStillVisible(t *testing.T, store *sqlite.GTDStore, ctx context.Context, taskID uuid.UUID) {
	t.Helper()
	tasks, err := store.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == taskID {
			return
		}
	}
	t.Error("task should NOT have been deleted (workspace mismatch); it disappeared")
}

func TestGTDStore_LogActivityAndUpdateStatus(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	if err := s.LogActivity(ctx, "tester", "smoke", nil, "no project"); err != nil {
		t.Fatalf("LogActivity: %v", err)
	}

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "p", Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	updated, err := s.UpdateTaskStatus(ctx, task.ID, gtd.TaskStatusInProgress)
	if err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	if updated.Status != "in_progress" {
		t.Errorf("expected in_progress, got %s", updated.Status)
	}
}

func TestGTDStore_ActiveGoals(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	if _, err := s.CreateGoal(ctx, gtd.CreateGoalParams{Title: "ship v1", Area: "engineering"}); err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	goals, err := s.ActiveGoals(ctx)
	if err != nil {
		t.Fatalf("ActiveGoals: %v", err)
	}
	if len(goals) != 1 || goals[0].Title != "ship v1" {
		t.Errorf("unexpected goals: %+v", goals)
	}
}

// TestGTDStore_GetProjectByID_WorkspaceIsolation verifies that GetProjectByID
// cannot cross workspace boundaries — workspace B must not read workspace A's data.
func TestGTDStore_GetProjectByID_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	tmp := t.TempDir() + "/iso.db"
	ctx := context.Background()
	const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	storeA := sqlite.NewGTDStore(dbA)

	proj, err := storeA.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "secret", Title: "workspace A secret", Priority: 3,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	storeB := sqlite.NewGTDStore(dbB)

	_, err = storeB.GetProjectByID(ctx, proj.ID)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("cross-workspace read must return ErrNotFound, got: %v", err)
	}

	// Sanity: workspace A can still read its own project.
	got, err := storeA.GetProjectByID(ctx, proj.ID)
	if err != nil {
		t.Fatalf("storeA.GetProjectByID: %v", err)
	}
	if got.ID != proj.ID {
		t.Errorf("storeA got wrong project: %+v", got)
	}
}

// TestGTDStore_GetProjectByID_NotFound ensures ErrNotFound for unknown UUIDs.
func TestGTDStore_GetProjectByID_NotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "11111111-1111-4111-8111-111111111111")
	_, err := s.GetProjectByID(context.Background(), uuid.New())
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

// TestGTDStore_TopPendingTask verifies ordering and nil return for empty set.
func TestGTDStore_TopPendingTask(t *testing.T) {
	t.Parallel() // [F0925-10]
	t.Run("multiple pending tasks → returns lowest priority then importance", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		// Create three pending tasks with different priorities.
		// TopPendingTask should return priority=1 (lowest number = highest priority).
		imp2 := int16(2)
		imp1 := int16(1)
		_, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "low-prio", Priority: 5, Importance: &imp2})
		if err != nil {
			t.Fatalf("CreateTask low-prio: %v", err)
		}
		top, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "top-prio", Priority: 1, Importance: &imp1})
		if err != nil {
			t.Fatalf("CreateTask top-prio: %v", err)
		}
		_, err = s.CreateTask(ctx, gtd.CreateTaskParams{Title: "mid-prio", Priority: 3, Importance: &imp2})
		if err != nil {
			t.Fatalf("CreateTask mid-prio: %v", err)
		}

		got, err := s.TopPendingTask(ctx)
		if err != nil {
			t.Fatalf("TopPendingTask: %v", err)
		}
		if got == nil {
			t.Fatal("expected a task, got nil")
		}
		if got.ID != top.ID {
			t.Errorf("expected task ID %s (priority 1), got %s (title: %q)", top.ID, got.ID, got.Title)
		}
	})

	t.Run("no pending tasks → nil, nil", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		// Create a completed task — should not be returned.
		task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "done", Priority: 1})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if _, err := s.CompleteTask(ctx, task.ID, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}

		got, err := s.TopPendingTask(ctx)
		if err != nil {
			t.Fatalf("TopPendingTask: %v", err)
		}
		if got != nil {
			t.Errorf("expected nil task for empty pending set, got: %+v", got)
		}
	})
}

// TestGTDStore_TasksByProjectAllStatuses_ReturnsPendingAndCompleted pins down
// the new SQLite all-statuses query: completed rows show up, default Tasks
// stays active-only.
func TestGTDStore_TasksByProjectAllStatuses_ReturnsPendingAndCompleted(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	project, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "demo", Title: "Demo", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	open, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "still open", Priority: 3, ProjectID: &project.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask open: %v", err)
	}
	done, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "shipped", Priority: 3, ProjectID: &project.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask done: %v", err)
	}
	if _, err := s.CompleteTask(ctx, done.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	all, err := s.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 tasks, got %d (%+v)", len(all), all)
	}
	statuses := map[string]bool{}
	for _, tk := range all {
		statuses[tk.Status] = true
	}
	if !statuses["pending"] || !statuses["completed"] {
		t.Errorf("expected both pending and completed in result, got %+v", statuses)
	}

	// Default Tasks(...) MUST still be active-only (regression guard).
	active, err := s.Tasks(ctx, &project.ID)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(active) != 1 || active[0].ID != open.ID {
		t.Errorf("Tasks default path leaked completed rows: %+v", active)
	}
}

// TestGTDStore_TasksByProjectAllStatuses_WorkspaceMismatch confirms strict
// per-workspace scope: a request from workspace B for workspace A's
// project_id MUST return 0 rows.
func TestGTDStore_TasksByProjectAllStatuses_WorkspaceMismatch(t *testing.T) {
	t.Parallel() // [F0925-10]
	owner := openMem(t, "11111111-1111-4111-8111-111111111111")
	other := openMem(t, "22222222-2222-4222-8222-222222222222")
	ctx := context.Background()

	project, err := owner.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "owner-proj", Title: "Owner", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject (owner): %v", err)
	}
	if _, err := owner.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "in scope", Priority: 3, ProjectID: &project.ID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Other workspace asks for the same project_id — strict per-workspace
	// scope MUST drop these rows even though project_id matches; the SQLite
	// instance is also a different DB so this pins the cross-DB safety too.
	got, err := other.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses (other workspace): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 tasks in unrelated workspace, got %d", len(got))
	}
}

// TestGTDStore_TasksByProjectAllStatuses_EmptyProject pins the empty-result
// path: a project with no tasks returns an empty slice (not nil error).
func TestGTDStore_TasksByProjectAllStatuses_EmptyProject(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	project, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "empty-proj", Title: "Empty", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := s.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty slice, got %+v", got)
	}
}

// TestGTDStore_CountTasksByProjectAllStatuses_MatchesLenOfFullRowVariant is
// F0929-60's decisive cross-check: the new COUNT-only method must agree
// exactly with len(TasksByProjectAllStatuses(...)) for the same project —
// silent WHERE-clause drift between the two is the actual risk, not "does
// COUNT compile".
func TestGTDStore_CountTasksByProjectAllStatuses_MatchesLenOfFullRowVariant(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	project, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "count-proj", Title: "Count", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := s.CreateTask(ctx, gtd.CreateTaskParams{
			Title: "task " + uuid.NewString(), Priority: 3, ProjectID: &project.ID,
		}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
	}

	full, err := s.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	count, err := s.CountTasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("CountTasksByProjectAllStatuses: %v", err)
	}
	if count != len(full) {
		t.Errorf("CountTasksByProjectAllStatuses = %d, want %d (len of full-row variant)", count, len(full))
	}
	if count != 4 {
		t.Errorf("count = %d, want 4", count)
	}
}

// TestGTDStore_CountTasksByProjectAllStatuses_EmptyProject mirrors
// TestGTDStore_TasksByProjectAllStatuses_EmptyProject above: SELECT COUNT(*)
// on an empty result set must return 0, not an error.
func TestGTDStore_CountTasksByProjectAllStatuses_EmptyProject(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	project, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "count-empty-proj", Title: "Count Empty", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	count, err := s.CountTasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("CountTasksByProjectAllStatuses: %v", err)
	}
	if count != 0 {
		t.Errorf("count = %d, want 0", count)
	}
}

// TestGTDStore_ScanTask_IncludesChecklist is the regression guard for
// F0929-57: tasksSelectCols/scanTask must surface the real checklist column
// instead of the Go zero value, on both GetTaskByID and
// TasksByProjectAllStatuses (both share the same fixed scan code path).
func TestGTDStore_ScanTask_IncludesChecklist(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	project, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "checklist-proj", Title: "Checklist", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "has a checklist", Priority: 3, ProjectID: &project.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// A freshly created task, never touched by any checklist tool, must
	// decode to [] (the column's NOT NULL DEFAULT '[]'), not null.
	fresh, err := s.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID (fresh): %v", err)
	}
	var freshItems []gtd.ChecklistItem
	if err := json.Unmarshal(fresh.Checklist, &freshItems); err != nil {
		t.Fatalf("unmarshal fresh checklist %q: %v", fresh.Checklist, err)
	}
	if len(freshItems) != 0 {
		t.Errorf("fresh task checklist = %q, want a decodable empty array", fresh.Checklist)
	}

	if _, err := s.AddChecklistItem(ctx, task.ID, uuid.UUID{}, gtd.ChecklistItem{
		ID: uuid.New(), Title: "verify the fix",
	}); err != nil {
		t.Fatalf("AddChecklistItem: %v", err)
	}

	// get_task's backing call.
	got, err := s.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	var gotItems []gtd.ChecklistItem
	if err := json.Unmarshal(got.Checklist, &gotItems); err != nil {
		t.Fatalf("unmarshal GetTaskByID checklist %q: %v", got.Checklist, err)
	}
	if len(gotItems) != 1 || gotItems[0].Title != "verify the fix" {
		t.Errorf("GetTaskByID checklist = %+v, want 1 item titled %q", gotItems, "verify the fix")
	}

	// list_tasks(summary=false)'s underlying multi-row path — same
	// tasksSelectCols/scanTask code path, must agree byte-for-byte. Divergence
	// here would mean the fix landed in a query-specific place instead of the
	// shared scan.
	all, err := s.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("expected 1 task, got %d", len(all))
	}
	if string(all[0].Checklist) != string(got.Checklist) {
		t.Errorf("TasksByProjectAllStatuses checklist = %q, want %q (same as GetTaskByID)",
			all[0].Checklist, got.Checklist)
	}
}

func TestGTDStore_RecentCompletedTasks(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, gtd.CreateProjectParams{Name: "rct", Title: "RCT", Area: "engineering"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	t.Run("returns only completed for the project, newest first", func(t *testing.T) {
		// Create 3 tasks: complete two of them; leave one pending.
		t1, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "first", ProjectID: &proj.ID, Priority: 3})
		if err != nil {
			t.Fatalf("CreateTask t1: %v", err)
		}
		t2, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "second", ProjectID: &proj.ID, Priority: 3})
		if err != nil {
			t.Fatalf("CreateTask t2: %v", err)
		}
		_, err = s.CreateTask(ctx, gtd.CreateTaskParams{Title: "still-pending", ProjectID: &proj.ID, Priority: 3})
		if err != nil {
			t.Fatalf("CreateTask t3: %v", err)
		}
		if _, err := s.CompleteTask(ctx, t1.ID, nil); err != nil {
			t.Fatalf("CompleteTask t1: %v", err)
		}
		// Sleep to guarantee t2.updated_at > t1.updated_at at SQLite's
		// millisecond timestamp resolution (otherwise the secondary id-based
		// tiebreaker is non-deterministic for uuid v4).
		time.Sleep(2 * time.Millisecond)
		if _, err := s.CompleteTask(ctx, t2.ID, nil); err != nil {
			t.Fatalf("CompleteTask t2: %v", err)
		}

		got, err := s.RecentCompletedTasks(ctx, proj.ID, 50)
		if err != nil {
			t.Fatalf("RecentCompletedTasks: %v", err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2 completed tasks, got %d", len(got))
		}
		// Most recently completed (t2) should be first.
		if got[0].ID != t2.ID {
			t.Errorf("expected t2 first (newest), got %s (want %s)", got[0].ID, t2.ID)
		}
	})

	t.Run("limit caps result", func(t *testing.T) {
		got, err := s.RecentCompletedTasks(ctx, proj.ID, 1)
		if err != nil {
			t.Fatalf("RecentCompletedTasks: %v", err)
		}
		if len(got) != 1 {
			t.Errorf("expected 1 task, got %d", len(got))
		}
	})

	t.Run("unknown project → empty", func(t *testing.T) {
		got, err := s.RecentCompletedTasks(ctx, uuid.New(), 50)
		if err != nil {
			t.Fatalf("RecentCompletedTasks: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("expected 0 tasks for unknown project, got %d", len(got))
		}
	})
}

func TestGTDStore_RecentActivityByProject(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, gtd.CreateProjectParams{Name: "rabp", Title: "RABP", Area: "engineering"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	t.Run("returns activities for the project newest first", func(t *testing.T) {
		if err := s.LogActivity(ctx, "tester", "log_decision", &proj.ID, "first"); err != nil {
			t.Fatalf("LogActivity 1: %v", err)
		}
		if err := s.LogActivity(ctx, "tester", "complete_task", &proj.ID, "second"); err != nil {
			t.Fatalf("LogActivity 2: %v", err)
		}

		since := time.Now().Add(-1 * time.Hour)
		got, err := s.RecentActivityByProject(ctx, proj.ID, since, 50)
		if err != nil {
			t.Fatalf("RecentActivityByProject: %v", err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2 activity rows, got %d", len(got))
		}
	})

	t.Run("since-window filter excludes older rows", func(t *testing.T) {
		future := time.Now().Add(1 * time.Hour)
		got, err := s.RecentActivityByProject(ctx, proj.ID, future, 50)
		if err != nil {
			t.Fatalf("RecentActivityByProject: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("expected 0 rows for future since, got %d", len(got))
		}
	})

	t.Run("activity for another project is not returned", func(t *testing.T) {
		other, err := s.CreateProject(ctx, gtd.CreateProjectParams{Name: "rabp-other", Title: "Other", Area: "engineering"})
		if err != nil {
			t.Fatalf("CreateProject other: %v", err)
		}
		if err := s.LogActivity(ctx, "tester", "log_decision", &other.ID, "for other"); err != nil {
			t.Fatalf("LogActivity for other: %v", err)
		}
		got, err := s.RecentActivityByProject(ctx, proj.ID, time.Now().Add(-1*time.Hour), 50)
		if err != nil {
			t.Fatalf("RecentActivityByProject: %v", err)
		}
		for _, a := range got {
			if a.ProjectID.Valid && uuid.UUID(a.ProjectID.Bytes) == other.ID {
				t.Errorf("activity for other project should not appear, got: %+v", a)
			}
		}
	})
}

// TestGTDStore_UpdateGoal verifies the SQLite UpdateGoal full-update path.
func TestGTDStore_UpdateGoal(t *testing.T) {
	t.Parallel() // [F0925-10]
	t.Run("updates all mutable fields", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		g, err := s.CreateGoal(ctx, gtd.CreateGoalParams{Title: "original title", Area: "work"})
		if err != nil {
			t.Fatalf("CreateGoal: %v", err)
		}

		due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		updated, err := s.UpdateGoal(ctx, g.ID, gtd.UpdateGoalParams{
			Title:       "new title",
			Description: "desc",
			Area:        "personal",
			Status:      gtd.GoalStatusCompleted,
			DueDate:     &due,
		})
		if err != nil {
			t.Fatalf("UpdateGoal: %v", err)
		}
		if updated.Title != "new title" {
			t.Errorf("title: got %q, want %q", updated.Title, "new title")
		}
		if updated.Status != taskStatusCompleted {
			t.Errorf("status: got %q, want completed", updated.Status)
		}
		if !updated.Area.Valid || updated.Area.String != "personal" {
			t.Errorf("area: got %+v, want personal", updated.Area)
		}
	})

	t.Run("not found → ErrNotFound", func(t *testing.T) {
		s := openMem(t, "")
		_, err := s.UpdateGoal(context.Background(), uuid.New(), gtd.UpdateGoalParams{
			Title:  "x",
			Status: gtd.GoalStatusActive,
		})
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("workspace isolation — cross-workspace update is a no-op", func(t *testing.T) {
		tmp := t.TempDir() + "/goal-ws.db"
		ctx := context.Background()
		const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

		dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
		if err != nil {
			t.Fatalf("Open A: %v", err)
		}
		t.Cleanup(func() { _ = dbA.Close() })
		storeA := sqlite.NewGTDStore(dbA)

		g, err := storeA.CreateGoal(ctx, gtd.CreateGoalParams{Title: "ws-a goal"})
		if err != nil {
			t.Fatalf("CreateGoal: %v", err)
		}

		dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
		if err != nil {
			t.Fatalf("Open B: %v", err)
		}
		t.Cleanup(func() { _ = dbB.Close() })
		storeB := sqlite.NewGTDStore(dbB)

		_, err = storeB.UpdateGoal(ctx, g.ID, gtd.UpdateGoalParams{
			Title:  "hijacked",
			Status: gtd.GoalStatusArchived,
		})
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("cross-workspace update must return ErrNotFound, got %v", err)
		}
	})
}

// TestGTDStore_GoalByID_WorkspaceIsolation verifies that goalByID (called by
// CreateGoal and UpdateGoal) returns ErrNotFound when the goal belongs to a
// different workspace. This mirrors the workspace filter added in PR #102 to
// match the pattern already applied to taskByID, projectByID, etc.
func TestGTDStore_GoalByID_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	tmp := t.TempDir() + "/iso.db"
	ctx := context.Background()
	const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	storeA := sqlite.NewGTDStore(dbA)

	// Create goal in workspace A.
	g, err := storeA.CreateGoal(ctx, gtd.CreateGoalParams{Title: "ws-a only goal"})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}

	// Workspace B must not be able to update (and therefore read via goalByID) the goal.
	dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	storeB := sqlite.NewGTDStore(dbB)

	_, err = storeB.UpdateGoal(ctx, g.ID, gtd.UpdateGoalParams{
		Title:  "cross-workspace hijack attempt",
		Status: gtd.GoalStatusArchived,
	})
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("cross-workspace goalByID must return ErrNotFound, got %v", err)
	}
}

// TestGTDStore_UpdateProject verifies the SQLite UpdateProject full-update path.
func TestGTDStore_UpdateProject(t *testing.T) {
	t.Parallel() // [F0925-10]
	t.Run("updates all mutable fields", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "orig", Title: "Original", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		updated, err := s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:       "Updated Title",
			Description: "new desc",
			Area:        "operations",
			Priority:    2,
			Status:      gtd.ProjectStatusOnHold,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		if updated.Title != "Updated Title" {
			t.Errorf("title: got %q, want %q", updated.Title, "Updated Title")
		}
		if updated.Status != "on_hold" {
			t.Errorf("status: got %q, want on_hold", updated.Status)
		}
		if updated.Priority != 2 {
			t.Errorf("priority: got %d, want 2", updated.Priority)
		}
		if updated.Area != "operations" {
			t.Errorf("area: got %q, want operations", updated.Area)
		}
	})

	t.Run("defaults area to 'projects' when empty", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "def-area", Title: "Def", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		updated, err := s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:  "T",
			Status: gtd.ProjectStatusActive,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		if updated.Area != "projects" {
			t.Errorf("area default: got %q, want projects", updated.Area)
		}
	})

	t.Run("not found → ErrNotFound", func(t *testing.T) {
		s := openMem(t, "")
		_, err := s.UpdateProject(context.Background(), uuid.New(), gtd.UpdateProjectParams{
			Title:  "x",
			Status: gtd.ProjectStatusActive,
		})
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("workspace isolation — cross-workspace update is a no-op", func(t *testing.T) {
		tmp := t.TempDir() + "/proj-ws.db"
		ctx := context.Background()
		const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

		dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
		if err != nil {
			t.Fatalf("Open A: %v", err)
		}
		t.Cleanup(func() { _ = dbA.Close() })
		storeA := sqlite.NewGTDStore(dbA)

		p, err := storeA.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "ws-a-proj", Title: "WS-A", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
		if err != nil {
			t.Fatalf("Open B: %v", err)
		}
		t.Cleanup(func() { _ = dbB.Close() })
		storeB := sqlite.NewGTDStore(dbB)

		_, err = storeB.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:  "hijacked",
			Status: gtd.ProjectStatusCompleted,
		})
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("cross-workspace update must return ErrNotFound, got %v", err)
		}
	})
}

// sqliteSeedRepoName is the fixture value used across the P6-F2 repo_name
// subtests below. Hoisted to a const (rather than repeating the literal) to
// keep goconst quiet on top of the file's other pre-existing "wayneblacktea"
// literals (e.g. TestGTDStore_ProjectsByRepoName).
const sqliteSeedRepoName = "wayneblacktea"

// assertSqliteRepoNameValue checks a pgtype.Text repo_name against an
// expected (valid, value) pair. Extracted so TestGTDStore_UpdateProject_RepoName
// stays under the gocyclo budget — each subtest calls this once instead of
// inlining an `if !x.Valid || x.String != want` branch.
func assertSqliteRepoNameValue(t *testing.T, label string, got pgtype.Text, wantValid bool, wantValue string) {
	t.Helper()
	if got.Valid != wantValid {
		t.Errorf("%s: repo_name.Valid = %v, want %v (got %+v)", label, got.Valid, wantValid, got)
		return
	}
	if wantValid && got.String != wantValue {
		t.Errorf("%s: repo_name = %q, want %q", label, got.String, wantValue)
	}
}

// assertSqliteProjectRepoNameFreshRead re-reads projectID via GetProjectByID
// and asserts its repo_name matches what UpdateProject returned — pins the
// P6-F2 acceptance criterion that the update response shape equals a
// subsequent fresh read (list_projects/get_project).
func assertSqliteProjectRepoNameFreshRead(t *testing.T, ctx context.Context, s *sqlite.GTDStore, projectID uuid.UUID, updated pgtype.Text) {
	t.Helper()
	fresh, err := s.GetProjectByID(ctx, projectID)
	if err != nil {
		t.Fatalf("GetProjectByID: %v", err)
	}
	if fresh.RepoName != updated {
		t.Errorf("UpdateProject response repo_name %+v does not match fresh read %+v", updated, fresh.RepoName)
	}
}

// TestGTDStore_UpdateProject_RepoName pins P6-F2 on SQLite: UpdateProject's
// response (and the shared projectsSelectCols/scanProject read path) MUST
// carry repo_name with the same shape a subsequent fresh read (GetProjectByID)
// returns, for all three RepoName pointer states (nil/non-empty/empty).
// Mirrors TestGTDStore_PG_UpdateProject_RepoName in store_postgres_test.go
// (dual-backend integration parity).
func TestGTDStore_UpdateProject_RepoName(t *testing.T) {
	t.Parallel() // [F0925-10]
	t.Run("repo_name omitted (nil pointer) → preserves existing value", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "repo-preserve", Title: "Original", Area: "engineering", RepoName: sqliteSeedRepoName,
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		updated, err := s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:  "Updated Title",
			Status: gtd.ProjectStatusActive,
			// RepoName intentionally nil (omitted) — must preserve sqliteSeedRepoName.
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertSqliteRepoNameValue(t, "omitted", updated.RepoName, true, sqliteSeedRepoName)
		assertSqliteProjectRepoNameFreshRead(t, ctx, s, p.ID, updated.RepoName)
	})

	t.Run("repo_name explicit non-empty → persists and returns new value", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "repo-set", Title: "Original", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		newRepo := "food-photo-log"
		updated, err := s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:    "Updated Title",
			Status:   gtd.ProjectStatusActive,
			RepoName: &newRepo,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertSqliteRepoNameValue(t, "explicit non-empty", updated.RepoName, true, newRepo)
		assertSqliteProjectRepoNameFreshRead(t, ctx, s, p.ID, updated.RepoName)
	})

	t.Run("repo_name explicit empty string → clears to NULL and returns invalid", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "repo-clear", Title: "Original", Area: "engineering", RepoName: sqliteSeedRepoName,
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		empty := ""
		updated, err := s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:    "Updated Title",
			Status:   gtd.ProjectStatusActive,
			RepoName: &empty,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertSqliteRepoNameValue(t, "explicit empty", updated.RepoName, false, "")
		assertSqliteProjectRepoNameFreshRead(t, ctx, s, p.ID, updated.RepoName)
	})
}

// mustQueryTimeline calls TasksForTimeline and fails the test on error.
func mustQueryTimeline(t *testing.T, s *sqlite.GTDStore, from, to time.Time) []db.Task {
	t.Helper()
	got, err := s.TasksForTimeline(context.Background(), from, to)
	if err != nil {
		t.Fatalf("TasksForTimeline: %v", err)
	}
	return got
}

// sqliteTimelineRange is a now-relative window [now-30d, now+1d] used by all
// TestGTDStore_TasksForTimeline* subtests. It must be relative (not a fixed
// month) so that tasks stamped with time.Now() by CreateTask/CompleteTask
// always fall inside the range regardless of wall-clock date; the April-2026
// back-dates in the AC2/AC4 subtests stay before the window start.
var sqliteTimelineRange = func() [2]time.Time {
	now := time.Now().UTC()
	return [2]time.Time{
		now.AddDate(0, 0, -30),
		now.AddDate(0, 0, 1),
	}
}()

// TestGTDStore_TasksForTimeline_AC1_CreatedAndCompletedInRange verifies
// acceptance criterion §1: task created AND completed inside [from,to] →
// row returned (aggregator emits task_created + task_completed from it).
func TestGTDStore_TasksForTimeline_AC1_CreatedAndCompletedInRange(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "ac1", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := s.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	got := mustQueryTimeline(t, s, may1, may31)
	if len(got) != 1 || got[0].ID != task.ID {
		t.Errorf("want 1 row (ac1), got %d: %+v", len(got), got)
	}
}

// TestGTDStore_TasksForTimeline_AC2_CreatedBeforeCompletedInside verifies
// acceptance criterion §2: task created before [from], completed inside
// [from,to] → row returned via the updated_at branch.
func TestGTDStore_TasksForTimeline_AC2_CreatedBeforeCompletedInside(t *testing.T) {
	t.Parallel()                                                            // [F0925-10]
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", "") // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := sqlite.NewGTDStore(d)
	ctx := context.Background()
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "ac2", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := d.ExecContext(
		ctx,
		`UPDATE tasks SET created_at = ?1 WHERE id = ?2`,
		"2026-04-01T00:00:00Z", task.ID.String(),
	); err != nil {
		t.Fatalf("back-date created_at: %v", err)
	}
	if _, err := s.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	got := mustQueryTimeline(t, s, may1, may31)
	if len(got) != 1 || got[0].ID != task.ID {
		t.Errorf("want 1 row (ac2, via updated_at), got %d: %+v", len(got), got)
	}
}

// TestGTDStore_TasksForTimeline_AC3_PendingCreatedInside verifies acceptance
// criterion §3: pending task created inside [from,to] → row returned.
func TestGTDStore_TasksForTimeline_AC3_PendingCreatedInside(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "ac3-pending", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got := mustQueryTimeline(t, s, may1, may31)
	if len(got) != 1 || got[0].ID != task.ID {
		t.Errorf("want 1 row (ac3-pending), got %d: %+v", len(got), got)
	}
	if got[0].Status != taskStatusPending {
		t.Errorf("expected pending status, got %q", got[0].Status)
	}
}

// TestGTDStore_TasksForTimeline_AC4_PendingCreatedBeforeRange verifies
// acceptance criterion §4: pending task created before [from] → excluded.
func TestGTDStore_TasksForTimeline_AC4_PendingCreatedBeforeRange(t *testing.T) {
	t.Parallel()                                                            // [F0925-10]
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", "") // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := sqlite.NewGTDStore(d)
	ctx := context.Background()
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "ac4-old", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := d.ExecContext(
		ctx,
		`UPDATE tasks SET created_at = ?1, updated_at = ?1 WHERE id = ?2`,
		"2026-04-01T00:00:00Z", task.ID.String(),
	); err != nil {
		t.Fatalf("back-date created_at: %v", err)
	}
	got := mustQueryTimeline(t, s, may1, may31)
	if len(got) != 0 {
		t.Errorf("want 0 rows (outside range), got %d: %+v", len(got), got)
	}
}

// TestGTDStore_TasksForTimeline_WorkspaceIsolation verifies workspace scoping:
// a scoped store must not return another workspace's rows.
func TestGTDStore_TasksForTimeline_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	sA := openMem(t, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	sB := openMem(t, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	ctx := context.Background()
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]

	if _, err := sA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-a-task", Priority: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if got := mustQueryTimeline(t, sA, may1, may31); len(got) != 1 {
		t.Errorf("want 1 row in workspace A, got %d", len(got))
	}
	if got := mustQueryTimeline(t, sB, may1, may31); len(got) != 0 {
		t.Errorf("want 0 rows in workspace B, got %d", len(got))
	}
}

// TestGTDStore_TasksForTimeline_EmptyStore verifies that an empty store
// returns no rows (no panic, no error).
func TestGTDStore_TasksForTimeline_EmptyStore(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	may1, may31 := sqliteTimelineRange[0], sqliteTimelineRange[1]
	got := mustQueryTimeline(t, s, may1, may31)
	if len(got) != 0 {
		t.Errorf("want 0 rows in empty store, got %d", len(got))
	}
}

// mustCreateTask is a tiny helper to keep TasksByDueDateRange subtests free
// of repetitive `if err := ...; err != nil { t.Fatalf(...) }` boilerplate.
// Splitting these out also keeps the outer test under the gocyclo budget.
func mustCreateTask(t *testing.T, s *sqlite.GTDStore, title string, due *time.Time) {
	t.Helper()
	_, err := s.CreateTask(context.Background(), gtd.CreateTaskParams{
		Title: title, Priority: 3, DueDate: due,
	})
	if err != nil {
		t.Fatalf("CreateTask %s: %v", title, err)
	}
}

func mustQueryDueRange(t *testing.T, s *sqlite.GTDStore, from, to time.Time) []db.Task {
	t.Helper()
	got, err := s.TasksByDueDateRange(context.Background(), from, to)
	if err != nil {
		t.Fatalf("TasksByDueDateRange: %v", err)
	}
	return got
}

// TestGTDStore_TasksByDueDateRange covers the calendar-planning query: only
// pending / in_progress tasks whose due_date falls inside [from, to] are
// returned, and only within the configured workspace.
func TestGTDStore_TasksByDueDateRange(t *testing.T) {
	t.Parallel() // [F0925-10]
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	weekEnd := now.Add(7 * 24 * time.Hour)

	t.Run("returns tasks with due_date inside range, ordered ASC", func(t *testing.T) {
		s := openMem(t, "")
		dueLater := now.Add(5 * 24 * time.Hour)
		dueSooner := now.Add(2 * 24 * time.Hour)
		mustCreateTask(t, s, "later", &dueLater)
		mustCreateTask(t, s, "sooner", &dueSooner)

		got := mustQueryDueRange(t, s, now, weekEnd)
		if len(got) != 2 {
			t.Fatalf("want 2, got %d: %+v", len(got), got)
		}
		if got[0].Title != "sooner" || got[1].Title != "later" {
			t.Errorf("want order [sooner, later], got [%s, %s]", got[0].Title, got[1].Title)
		}
	})

	t.Run("excludes due_date outside range", func(t *testing.T) {
		s := openMem(t, "")
		insideDue := now.Add(2 * 24 * time.Hour)
		outsideAfter := now.Add(30 * 24 * time.Hour)
		outsideBefore := now.Add(-10 * 24 * time.Hour)
		mustCreateTask(t, s, "inside", &insideDue)
		mustCreateTask(t, s, "after", &outsideAfter)
		mustCreateTask(t, s, "before", &outsideBefore)

		got := mustQueryDueRange(t, s, now, weekEnd)
		if len(got) != 1 || got[0].Title != "inside" {
			t.Errorf("want [inside], got %+v", got)
		}
	})

	t.Run("excludes tasks with null due_date", func(t *testing.T) {
		s := openMem(t, "")
		mustCreateTask(t, s, "no-due", nil)
		got := mustQueryDueRange(t, s, now, weekEnd)
		if len(got) != 0 {
			t.Errorf("want 0 (null due_date excluded), got %d", len(got))
		}
	})

	t.Run("excludes completed tasks even when due_date is in range", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()
		due := now.Add(2 * 24 * time.Hour)
		task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "to-complete", Priority: 3, DueDate: &due})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if _, err := s.CompleteTask(ctx, task.ID, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}
		got := mustQueryDueRange(t, s, now, weekEnd)
		if len(got) != 0 {
			t.Errorf("want 0 (completed excluded), got %d", len(got))
		}
	})

	t.Run("workspace isolation", func(t *testing.T) {
		wsA := uuid.New().String()
		wsB := uuid.New().String()
		sA := openMem(t, wsA)
		sB := openMem(t, wsB)
		// Each store opens its own in-memory DB; cross-workspace leakage in a
		// shared DB is exercised by the Postgres integration test where the
		// schema lives in one place. Here we verify that scoping is at
		// least applied (the store wires workspaceArg into the query).
		due := now.Add(2 * 24 * time.Hour)
		mustCreateTask(t, sA, "ws-a", &due)

		if got := mustQueryDueRange(t, sA, now, weekEnd); len(got) != 1 {
			t.Errorf("want 1 in workspace A, got %d", len(got))
		}
		if got := mustQueryDueRange(t, sB, now, weekEnd); len(got) != 0 {
			t.Errorf("want 0 in workspace B, got %d", len(got))
		}
	})
}

// assertSQLiteTaskAllFields checks every mutable column of a SQLite-backed task in
// one place, keeping callers below the cyclomatic complexity threshold.
func assertSQLiteTaskAllFields(t *testing.T, updated *db.Task,
	wantTitle, wantDesc string, wantPrio int32, wantImp int16,
	wantAssignee string, wantDue time.Time, wantCtx, wantStatus string,
) {
	t.Helper()
	if updated.Title != wantTitle {
		t.Errorf("title: got %q, want %q", updated.Title, wantTitle)
	}
	if !updated.Description.Valid || updated.Description.String != wantDesc {
		t.Errorf("description: got %+v", updated.Description)
	}
	if updated.Priority != wantPrio {
		t.Errorf("priority: got %d, want %d", updated.Priority, wantPrio)
	}
	if !updated.Importance.Valid || updated.Importance.Int16 != wantImp {
		t.Errorf("importance: got %+v", updated.Importance)
	}
	if !updated.Assignee.Valid || updated.Assignee.String != wantAssignee {
		t.Errorf("assignee: got %+v", updated.Assignee)
	}
	if !updated.DueDate.Valid {
		t.Error("due_date should be set")
	} else if !updated.DueDate.Time.UTC().Truncate(time.Second).Equal(wantDue.UTC().Truncate(time.Second)) {
		// RFC3339Nano round-trip: compare truncated to seconds.
		t.Errorf("due_date: got %v, want %v",
			updated.DueDate.Time.UTC().Truncate(time.Second), wantDue.UTC().Truncate(time.Second))
	}
	if !updated.Context.Valid || updated.Context.String != wantCtx {
		t.Errorf("context: got %+v", updated.Context)
	}
	if updated.Status != wantStatus {
		t.Errorf("status: got %q, want %q", updated.Status, wantStatus)
	}
}

// TestGTDStore_UpdateTask_PartialPatch verifies that unspecified fields are preserved.
func TestGTDStore_UpdateTask_PartialPatch(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "original title", Priority: 2, Description: "original desc",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	newDesc := "updated description"
	updated, err := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Description: &newDesc})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	if updated.Title != "original title" {
		t.Errorf("title should be preserved: got %q", updated.Title)
	}
	if !updated.Description.Valid || updated.Description.String != newDesc {
		t.Errorf("description should be updated: got %+v", updated.Description)
	}
	if updated.Priority != 2 {
		t.Errorf("priority should be preserved: got %d", updated.Priority)
	}
}

// TestGTDStore_UpdateTask_AllFields verifies all mutable fields are written correctly.
// Paired with TestGTDStore_UpdateTask_PG_AllFields (dual-backend integration parity).
func TestGTDStore_UpdateTask_AllFields(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "old title", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	newTitle := "new title"
	newDesc := "new desc"
	newPrio := int32(1)
	newImp := int16(2)
	newAssignee := "human" // must be a canonical actor (gtd.NormalizeActor allowlist)
	due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	newCtx := "discussion context"
	newStatus := string(gtd.TaskStatusInProgress)

	updated, err := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{
		Title: &newTitle, Description: &newDesc, Priority: &newPrio, Importance: &newImp,
		Assignee: &newAssignee, DueDate: &due, Context: &newCtx, Status: &newStatus,
	})
	if err != nil {
		t.Fatalf("UpdateTask all fields: %v", err)
	}
	assertSQLiteTaskAllFields(t, updated, newTitle, newDesc, newPrio, newImp, newAssignee, due, newCtx, newStatus)
}

// TestGTDStore_UpdateTask_CreatedAtImmutable verifies that created_at is not modified.
func TestGTDStore_UpdateTask_CreatedAtImmutable(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "immutable-created-at", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	originalCreatedAt := task.CreatedAt

	newTitle := "changed title"
	updated, err := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Title: &newTitle})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	if !updated.CreatedAt.Valid {
		t.Fatal("updated.CreatedAt not valid")
	}
	if !updated.CreatedAt.Time.Equal(originalCreatedAt.Time) {
		t.Errorf("created_at changed: got %v, want %v", updated.CreatedAt.Time, originalCreatedAt.Time)
	}
}

// TestGTDStore_UpdateTask_NotFound verifies ErrNotFound for unknown IDs.
func TestGTDStore_UpdateTask_NotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	newTitle := "should not matter"
	_, err := s.UpdateTask(ctx, uuid.New(), gtd.UpdateTaskParams{Title: &newTitle})
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

// TestGTDStore_UpdateTask_Kind_AllValidValues verifies that every kind in
// validator.ValidTaskKinds round-trips through UpdateTask on the SQLite
// backend (GTD c282cc04 item #1). Paired with
// TestGTDStore_UpdateTask_PG_Kind_AllValidValues (dual-backend integration parity).
func TestGTDStore_UpdateTask_Kind_AllValidValues(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	for _, k := range []string{"general", "fix-pr", "feature", "refactor", "research", "chore"} {
		t.Run(k, func(t *testing.T) {
			task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "kind-" + k})
			if err != nil {
				t.Fatalf("CreateTask: %v", err)
			}
			kind := k
			updated, err := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Kind: &kind})
			if err != nil {
				t.Fatalf("UpdateTask kind=%q: %v", k, err)
			}
			if updated.Kind != k {
				t.Errorf("kind = %q, want %q", updated.Kind, k)
			}
		})
	}
}

// TestGTDStore_UpdateTask_Kind_OmittedPreservesExisting verifies that
// updating an unrelated field (priority) without touching Kind leaves the
// existing kind value untouched — the "preserve-on-omit" contract shared by
// every other UpdateTaskParams field.
func TestGTDStore_UpdateTask_Kind_OmittedPreservesExisting(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "kind-preserve", Kind: "feature"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Kind != "feature" {
		t.Fatalf("seed kind = %q, want %q", task.Kind, "feature")
	}

	newPrio := int32(1)
	updated, err := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Priority: &newPrio})
	if err != nil {
		t.Fatalf("UpdateTask (priority only): %v", err)
	}
	if updated.Kind != "feature" {
		t.Errorf("kind should be preserved when omitted: got %q, want %q", updated.Kind, "feature")
	}
}

// TestGTDStore_CreateProject_InvalidRepoName verifies the store-layer
// backstop added for GTD c282cc04 item #2: CreateProject rejects a
// non-empty repo_name that fails validator.IsValidRepoName, even when the
// caller bypassed MCP/HTTP-layer validation.
func TestGTDStore_CreateProject_InvalidRepoName(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	_, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "bad-repo-name-proj", Title: "t", Area: "a",
		RepoName: "bad repo name!",
	})
	if !errors.Is(err, gtd.ErrInvalidRepoName) {
		t.Errorf("expected gtd.ErrInvalidRepoName, got: %v", err)
	}
}

// TestGTDStore_UpdateProject_InvalidRepoName pins the SQLite UpdateProject
// backstop that mirrors the Postgres store (internal/gtd/store.go
// UpdateProject). Before [F0925-29] only the PG side checked, so a direct
// store caller could write an invalid repo_name on SQLite.
func TestGTDStore_UpdateProject_InvalidRepoName(t *testing.T) {
	t.Parallel() // [F0925-29]
	s := openMem(t, "")
	ctx := context.Background()

	p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "update-repo-name-proj", Title: "t", Area: "a", RepoName: "Flare-Go/auth",
	})
	if err != nil {
		t.Fatalf("CreateProject with a path-shaped repo_name: %v", err)
	}

	bad := "bad repo name!"
	_, err = s.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
		Title: "t", Status: gtd.ProjectStatusActive, RepoName: &bad,
	})
	if !errors.Is(err, gtd.ErrInvalidRepoName) {
		t.Fatalf("expected gtd.ErrInvalidRepoName, got: %v", err)
	}

	got, err := s.GetProjectByID(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProjectByID: %v", err)
	}
	if got.RepoName.String != "Flare-Go/auth" {
		t.Errorf("rejected update must not change repo_name, got %q", got.RepoName.String)
	}
}

// TestGTDStore_CreateProject_ValidRepoName_StillWorks is the mutation-proof
// counterpart to TestGTDStore_CreateProject_InvalidRepoName: a well-formed
// repo_name must still be accepted after the store-layer validation was
// added, so the new check cannot have accidentally tightened past legal data.
func TestGTDStore_CreateProject_ValidRepoName_StillWorks(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	p, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "good-repo-name-proj", Title: "t", Area: "a",
		RepoName: sqliteSeedRepoName,
	})
	if err != nil {
		t.Fatalf("CreateProject with valid repo_name: %v", err)
	}
	if !p.RepoName.Valid || p.RepoName.String != sqliteSeedRepoName {
		t.Errorf("repo_name = %+v, want valid %q", p.RepoName, sqliteSeedRepoName)
	}
}

// TestGTDStore_UpcomingTasks_WithinWindow verifies that pending tasks within
// the window and all no-due-date pending tasks are returned, while
// beyond-window and completed tasks are excluded.
func TestGTDStore_UpcomingTasks_WithinWindow(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()
	imp1 := int16(1)
	imp2 := int16(2)
	todayDue := now.Add(time.Hour)
	futureDue := now.AddDate(0, 0, 5)
	beyondDue := now.AddDate(0, 0, 30)

	s := openMem(t, uuid.New().String())

	createTask := func(title string, due *time.Time, imp *int16) *db.Task {
		t.Helper()
		task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: title, Priority: 2, DueDate: due, Importance: imp})
		if err != nil {
			t.Fatalf("CreateTask(%q): %v", title, err)
		}
		return task
	}

	createTask("today-task", &todayDue, nil)
	createTask("future-task", &futureDue, nil)
	createTask("beyond-window-task", &beyondDue, nil) // >7d → excluded
	createTask("unscheduled-imp1", nil, &imp1)        // importance=1, no due → included
	createTask("unscheduled-imp2", nil, &imp2)        // importance=2, no due → NOW included

	completedTask := createTask("completed-task", &todayDue, nil)
	_, err := s.CompleteTask(ctx, completedTask.ID, nil)
	if err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	tasks, err := s.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}

	titleSet := make(map[string]bool, len(tasks))
	for _, tk := range tasks {
		titleSet[tk.Title] = true
	}
	// All no-due-date active tasks are included regardless of importance.
	for _, want := range []string{"today-task", "future-task", "unscheduled-imp1", "unscheduled-imp2"} {
		if !titleSet[want] {
			t.Errorf("missing expected task %q; got: %v", want, titleSet)
		}
	}
	for _, notWant := range []string{"beyond-window-task", "completed-task"} {
		if titleSet[notWant] {
			t.Errorf("unexpected task %q in results", notWant)
		}
	}
}

// TestGTDStore_UpcomingTasks_NoDueDateAllImportances verifies that active tasks
// with no due_date appear in UpcomingTasks regardless of their importance value.
// This guards against a regression where only importance=1 no-date tasks were returned.
func TestGTDStore_UpcomingTasks_NoDueDateAllImportances(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()

	s := openMem(t, uuid.New().String())

	for _, imp := range []int16{1, 2, 3} {
		v := imp
		_, err := s.CreateTask(ctx, gtd.CreateTaskParams{
			Title:      fmt.Sprintf("no-due-imp%d", imp),
			Priority:   2,
			Importance: &v,
		})
		if err != nil {
			t.Fatalf("CreateTask(imp=%d): %v", imp, err)
		}
	}

	tasks, err := s.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}

	titleSet := make(map[string]bool, len(tasks))
	for _, tk := range tasks {
		titleSet[tk.Title] = true
	}
	for _, want := range []string{"no-due-imp1", "no-due-imp2", "no-due-imp3"} {
		if !titleSet[want] {
			t.Errorf("missing expected no-due task %q; got: %v", want, titleSet)
		}
	}
}

// TestGTDStore_UpcomingTasks_WorkspaceScoping verifies that SQLite in-memory
// stores are fully isolated — each workspace sees only its own tasks.
func TestGTDStore_UpcomingTasks_WorkspaceScoping(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()
	todayDue := now.Add(time.Hour)

	sA := openMem(t, uuid.New().String())
	sB := openMem(t, uuid.New().String())

	_, err := sA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-a-task", Priority: 2, DueDate: &todayDue})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	_, err = sB.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-b-task", Priority: 2, DueDate: &todayDue})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	// Each in-memory DB is isolated; sA cannot see sB's tasks.
	tasksA, err := sA.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks A: %v", err)
	}
	if len(tasksA) != 1 || tasksA[0].Title != "ws-a-task" {
		titles := make([]string, len(tasksA))
		for i, tk := range tasksA {
			titles[i] = tk.Title
		}
		t.Errorf("sA: expected [ws-a-task], got %v", titles)
	}
}

// TestGTDStore_UpcomingTasks_EmptyWorkspace verifies that a fresh store
// returns an empty slice (not nil or error).
func TestGTDStore_UpcomingTasks_EmptyWorkspace(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()
	s := openMem(t, uuid.New().String())

	tasks, err := s.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks (empty): %v", err)
	}
	if len(tasks) != 0 {
		t.Errorf("expected 0 tasks, got %d", len(tasks))
	}
}

// TestGTDStore_UpcomingTasks_PastDue verifies that a task whose due_date is
// in the past is included in the result set (store does not filter past-due).
func TestGTDStore_UpcomingTasks_PastDue(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()
	s := openMem(t, uuid.New().String())

	pastDue := now.AddDate(0, 0, -3)
	_, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "past-due-task", Priority: 2, DueDate: &pastDue})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	tasks, err := s.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "past-due-task" {
		t.Errorf("expected past-due-task in results, got %v", tasks)
	}
}

// TestGTDStore_UpcomingTasks_InProgressIncluded verifies that tasks with
// status in_progress are included alongside pending tasks.
func TestGTDStore_UpcomingTasks_InProgressIncluded(t *testing.T) {
	t.Parallel() // [F0925-10]
	ctx := context.Background()
	now := time.Now().UTC()
	todayDue := now.Add(time.Hour)
	s := openMem(t, uuid.New().String())

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "in-progress-task", Priority: 2, DueDate: &todayDue, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_, err = s.UpdateTaskStatus(ctx, task.ID, gtd.TaskStatusInProgress)
	if err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}
	tasks, err := s.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Errorf("expected in_progress task in results, got %d", len(tasks))
	}
}

// TestGTDStore_UpdateTaskStatus_WorkspaceIsolation verifies that UpdateTaskStatus
// returns ErrNotFound when the task belongs to a different workspace.
func TestGTDStore_UpdateTaskStatus_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	tmp := t.TempDir() + "/iso_task_status.db"
	ctx := context.Background()
	const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	storeA := sqlite.NewGTDStore(dbA)

	task, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-a task", Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	storeB := sqlite.NewGTDStore(dbB)

	_, err = storeB.UpdateTaskStatus(ctx, task.ID, gtd.TaskStatusInProgress)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("cross-workspace UpdateTaskStatus must return ErrNotFound, got %v", err)
	}

	// Sanity: workspace A can still update its own task.
	if _, err = storeA.UpdateTaskStatus(ctx, task.ID, gtd.TaskStatusInProgress); err != nil {
		t.Errorf("owner workspace UpdateTaskStatus must succeed, got %v", err)
	}
}

// TestGTDStore_UpdateTaskStatusGuarded_HappyPath is F0929-58's happy-path
// acceptance row: no concurrent writer, the guard matches, the write applies
// exactly like the unguarded UpdateTaskStatus.
func TestGTDStore_UpdateTaskStatusGuarded_HappyPath(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "guarded happy path", Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	updated, err := s.UpdateTaskStatusGuarded(ctx, task.ID, gtd.TaskStatusInProgress, gtd.TaskStatusPending)
	if err != nil {
		t.Fatalf("UpdateTaskStatusGuarded: %v", err)
	}
	if updated.Status != string(gtd.TaskStatusInProgress) {
		t.Errorf("status = %q, want in_progress", updated.Status)
	}
}

// TestGTDStore_UpdateTaskStatusGuarded_StaleReadRejected is F0929-58's
// conflict acceptance row: the guard clause must actually be in the SQL —
// a caller whose expectedCurrentStatus no longer matches the DB row's real
// status must be rejected with ErrConflict, and the DB row must be
// unchanged (still whatever it really was), not silently overwritten.
func TestGTDStore_UpdateTaskStatusGuarded_StaleReadRejected(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "guarded stale read", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// Real status is "pending"; simulate a stale read by asserting the
	// caller (wrongly) believes it is "cancelled". newStatus is "completed",
	// not "in_progress", so this isolates the guard from the unrelated P6.7
	// assignee gate (which only applies to in_progress transitions).
	_, err = s.UpdateTaskStatusGuarded(ctx, task.ID, gtd.TaskStatusCompleted, gtd.TaskStatusCancelled)
	if !errors.Is(err, gtd.ErrConflict) {
		t.Fatalf("expected gtd.ErrConflict on stale read, got %v", err)
	}

	got, err := s.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != string(gtd.TaskStatusPending) {
		t.Errorf("status = %q, want unchanged %q — the guard must not have flipped it", got.Status, gtd.TaskStatusPending)
	}
}

// TestGTDStore_UpdateTaskStatusGuarded_NotFound is F0929-58's not-found
// acceptance row: a task_id that does not exist must return ErrNotFound,
// distinguishable from ErrConflict — callers need the distinction to write
// correct retry logic.
func TestGTDStore_UpdateTaskStatusGuarded_NotFound(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	_, err := s.UpdateTaskStatusGuarded(ctx, uuid.New(), gtd.TaskStatusInProgress, gtd.TaskStatusPending)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected gtd.ErrNotFound for a missing task_id, got %v", err)
	}
}

// TestUpdateTaskStatusGuarded_StaleStatusBlankAssignee_ReturnsConflict is
// [F0930-07]'s regression row: a status conflict (real status has already
// moved away from expectedCurrentStatus) must be reported as ErrConflict,
// never misreported as ErrAssigneeRequiredForInProgress just because the row
// also happens to have a blank assignee. Before the fix, the reread branch
// checked assignee before status and returned the wrong sentinel for this
// exact combination.
//
// The task starts with a non-blank assignee ("claude") so the unrelated,
// out-of-scope pre-read fast-fail (same file, above) does not itself reject
// the call before the guarded UPDATE even runs — the pre-read only sees the
// assignee AS OF the read, and it is non-blank at that point. The
// WithUpdateTaskStatusGuardedTestHook hook then simulates a concurrent
// writer landing strictly between that pre-read and the guarded UPDATE: it
// both moves the row's status away from expectedCurrentStatus AND clears
// the assignee, in one CompleteTask call — the exact "stale status + blank
// assignee" combination the reread branch must resolve. This is the only
// deterministic way to construct that combination: by the time a purely
// synchronous test could observe a blank assignee at reread time, the
// pre-read (checking the identical thing, moments earlier, with no
// intervening write) would already have rejected the call with the
// identical wrapped error — a real goroutine race would be flaky instead.
func TestUpdateTaskStatusGuarded_StaleStatusBlankAssignee_ReturnsConflict(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "stale status blank assignee", Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	hookCtx := sqlite.WithUpdateTaskStatusGuardedTestHook(ctx, func() {
		// UpdateTask (not CompleteTask, which never touches assignee) both
		// moves status away from expectedCurrentStatus AND clears assignee
		// in one write, simulating the concurrent writer that exposes the
		// bug: CompleteTask alone would leave assignee non-blank, and the
		// reread branch's assignee check would pass regardless of ordering
		// — a false pass that would not actually distinguish buggy from
		// fixed code.
		completedStatus := string(gtd.TaskStatusCompleted)
		empty := ""
		if _, uerr := s.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Status: &completedStatus, Assignee: &empty}); uerr != nil {
			t.Fatalf("UpdateTask (simulated concurrent writer): %v", uerr)
		}
	})

	// Caller believes the row is still "pending" (stale read) and wants to
	// move it to "in_progress"; by the time the guarded UPDATE runs, status
	// has drifted to "completed" AND assignee has been cleared.
	_, err = s.UpdateTaskStatusGuarded(hookCtx, task.ID, gtd.TaskStatusInProgress, gtd.TaskStatusPending)
	if !errors.Is(err, gtd.ErrConflict) {
		t.Fatalf("UpdateTaskStatusGuarded err = %v, want gtd.ErrConflict (status drift is dispositive, regardless of assignee)", err)
	}
	if errors.Is(err, gtd.ErrAssigneeRequiredForInProgress) {
		t.Fatalf("UpdateTaskStatusGuarded must not report the assignee error when status has already drifted, got %v", err)
	}

	got, err := s.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != string(gtd.TaskStatusCompleted) {
		t.Errorf("status = %q, want unchanged %q", got.Status, gtd.TaskStatusCompleted)
	}
}

// TestGTDStore_UpdateProjectStatus_WorkspaceIsolation verifies that UpdateProjectStatus
// returns ErrNotFound when the project belongs to a different workspace.
func TestGTDStore_UpdateProjectStatus_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	tmp := t.TempDir() + "/iso_proj_status.db"
	ctx := context.Background()
	const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	storeA := sqlite.NewGTDStore(dbA)

	proj, err := storeA.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "ws-a-proj", Title: "WS-A Project", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	storeB := sqlite.NewGTDStore(dbB)

	_, err = storeB.UpdateProjectStatus(ctx, proj.ID, gtd.ProjectStatusActive)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("cross-workspace UpdateProjectStatus must return ErrNotFound, got %v", err)
	}

	// Sanity: workspace A can still update its own project.
	if _, err = storeA.UpdateProjectStatus(ctx, proj.ID, gtd.ProjectStatusOnHold); err != nil {
		t.Errorf("owner workspace UpdateProjectStatus must succeed, got %v", err)
	}
}

// TestGTDStore_ProjectsByRepoName_EmptyInput verifies the fast-path: empty
// repoName returns nil immediately without a DB round-trip.
func TestGTDStore_ProjectsByRepoName_EmptyInput(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	// Insert a project so we'd notice if the fast-path is broken.
	if _, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "any", Title: "Any", Area: "engineering", RepoName: "some-repo",
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := s.ProjectsByRepoName(ctx, "")
	if err != nil {
		t.Fatalf("ProjectsByRepoName (empty): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected nil/empty for empty repoName, got %d rows", len(got))
	}
}

// TestGTDStore_ProjectsByRepoName_Match verifies that a project linked to the
// queried repo slug is returned with correct fields, while projects linked to
// other repos are excluded.
func TestGTDStore_ProjectsByRepoName_Match(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	want, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "wbt", Title: "wayneblacktea", Area: "engineering", RepoName: "wayneblacktea",
	})
	if err != nil {
		t.Fatalf("CreateProject wbt: %v", err)
	}
	if _, err = s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "other", Title: "Other", Area: "engineering", RepoName: "other-repo",
	}); err != nil {
		t.Fatalf("CreateProject other: %v", err)
	}

	got, err := s.ProjectsByRepoName(ctx, "wayneblacktea")
	if err != nil {
		t.Fatalf("ProjectsByRepoName: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 project, got %d", len(got))
	}
	if got[0].ID != want.ID {
		t.Errorf("got project ID %s, want %s", got[0].ID, want.ID)
	}
	if got[0].Name != "wbt" {
		t.Errorf("got project name %q, want wbt", got[0].Name)
	}
}

// TestGTDStore_ProjectsByRepoName_NoMatch verifies that a non-matching repo
// slug returns an empty slice (not an error).
func TestGTDStore_ProjectsByRepoName_NoMatch(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	if _, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "p1", Title: "P1", Area: "engineering", RepoName: "my-repo",
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := s.ProjectsByRepoName(ctx, "does-not-exist")
	if err != nil {
		t.Fatalf("ProjectsByRepoName: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 projects for unmatched repo, got %d", len(got))
	}
}

// TestGTDStore_ProjectsByRepoName_WorkspaceIsolation verifies that workspace B
// cannot see workspace A's projects even when the repo_name matches.
func TestGTDStore_ProjectsByRepoName_WorkspaceIsolation(t *testing.T) {
	t.Parallel() // [F0925-10]
	tmp := t.TempDir() + "/repo-name-ws.db"
	ctx := context.Background()
	const wsA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const wsB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	dbA, err := sqlite.OpenTemplated(t, ctx, tmp, wsA) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	storeA := sqlite.NewGTDStore(dbA)

	if _, err = storeA.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "ws-a-proj", Title: "WS-A Project", Area: "engineering", RepoName: "shared-repo",
	}); err != nil {
		t.Fatalf("CreateProject A: %v", err)
	}

	dbB, err := sqlite.OpenTemplated(t, ctx, tmp, wsB) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	storeB := sqlite.NewGTDStore(dbB)

	got, err := storeB.ProjectsByRepoName(ctx, "shared-repo")
	if err != nil {
		t.Fatalf("ProjectsByRepoName B: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("workspace B must not see workspace A's project, got %d rows", len(got))
	}

	// Sanity: workspace A can see its own project.
	gotA, err := storeA.ProjectsByRepoName(ctx, "shared-repo")
	if err != nil {
		t.Fatalf("ProjectsByRepoName A: %v", err)
	}
	if len(gotA) != 1 {
		t.Errorf("workspace A should see 1 project, got %d", len(gotA))
	}
}

// TestGTDStore_GetTaskByID exercises the three key behaviours of GetTaskByID:
// found, not found, and wrong workspace (isolation).
func TestGTDStore_GetTaskByID(t *testing.T) {
	t.Parallel() // [F0925-10]
	t.Run("found", func(t *testing.T) {
		s := openMem(t, "")
		ctx := context.Background()

		created, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "fetch me", Priority: 2})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}

		got, err := s.GetTaskByID(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetTaskByID: %v", err)
		}
		if got.ID != created.ID {
			t.Errorf("ID mismatch: got %s, want %s", got.ID, created.ID)
		}
		if got.Title != "fetch me" {
			t.Errorf("Title mismatch: got %q, want %q", got.Title, "fetch me")
		}
	})

	t.Run("not found returns ErrNotFound", func(t *testing.T) {
		s := openMem(t, "")
		_, err := s.GetTaskByID(context.Background(), uuid.New())
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected gtd.ErrNotFound for unknown ID, got %v", err)
		}
	})

	t.Run("wrong workspace returns ErrNotFound", func(t *testing.T) {
		// Create a task in workspace A. Looking it up from workspace B (different
		// store, different scope) must return ErrNotFound — not the row from A.
		wsA := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		wsB := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		storeA := openMem(t, wsA)
		storeB := openMem(t, wsB) // separate :memory: DB, separate scope

		ctx := context.Background()
		created, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "workspace-a task", Priority: 3})
		if err != nil {
			t.Fatalf("CreateTask in workspace A: %v", err)
		}

		// storeB operates on a completely separate in-memory DB, so the ID
		// simply will not exist — this is the expected isolation guarantee.
		_, err = storeB.GetTaskByID(ctx, created.ID)
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected gtd.ErrNotFound when looking up a task from a different workspace, got %v", err)
		}
	})
}

// TestCreateTaskTx_UnknownProject_ReturnsErrProjectNotFoundWithoutDeadlock
// [F1203-66]: CreateTaskTx inside a real transaction refuses a project that does
// not exist with ErrProjectNotFound (not ErrNotFound) and without wedging. The
// pool has one connection (db.go SetMaxOpenConns(1)) and the caller's tx holds
// it, so a lookup through the shared connection would block until the context
// deadline; the 5 s timeout turns that hang into a failure of this test instead
// of a stuck test binary. The same tx must stay usable: a valid project in it
// creates a task, and rolling back leaves nothing committed.
func TestCreateTaskTx_UnknownProject_ReturnsErrProjectNotFoundWithoutDeadlock(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, gtd.CreateProjectParams{Name: "tx-guard-proj", Title: "tx guard"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	tx, err := s.DB().BeginTx(ctx)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	rolledBack := false
	defer func() {
		if !rolledBack {
			_ = tx.Rollback()
		}
	}()

	missing := uuid.New()
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := s.CreateTaskTx(callCtx, tx, gtd.CreateTaskParams{Title: "tx-guard-rejected", ProjectID: &missing})
	if !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Fatalf("CreateTaskTx(unknown project): err = %v, want errors.Is(err, gtd.ErrProjectNotFound)", err)
	}
	if errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("CreateTaskTx(unknown project): err = %v, must not be errors.Is(err, gtd.ErrNotFound)", err)
	}
	if id != uuid.Nil {
		t.Errorf("CreateTaskTx(unknown project) returned id %s, want the zero UUID", id)
	}

	okID, err := s.CreateTaskTx(callCtx, tx, gtd.CreateTaskParams{Title: "tx-guard-accepted", ProjectID: &proj.ID})
	if err != nil {
		t.Fatalf("CreateTaskTx(valid project) in the same tx: %v", err)
	}
	if okID == uuid.Nil {
		t.Error("CreateTaskTx(valid project) returned the zero UUID")
	}

	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	rolledBack = true
	tasks, err := s.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Errorf("tasks after rollback = %d, want 0 (nothing committed)", len(tasks))
	}
}
