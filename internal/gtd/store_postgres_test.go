package gtd_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// timeAgoHours returns now - h hours; negative h returns a future time.
// Used by integration tests to build since-window arguments.
func timeAgoHours(h float64) time.Time {
	return time.Now().Add(-time.Duration(h * float64(time.Hour)))
}

// openTestPgPool returns the package-level singleton pool initialised in TestMain.
// Skip with -short flag: testcontainers requires Docker and adds ~5-10 s.
func openTestPgPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	return testPgPool
}

// newPgGTDStore returns a Postgres-backed gtd.Store scoped to wsID. nil
// workspaceID = unscoped (single-tenant) mode.
func newPgGTDStore(pool *pgxpool.Pool, wsID *uuid.UUID) *gtd.Store {
	return gtd.NewStore(pool, wsID)
}

// TestStore_DeleteTask verifies the basic happy path on Postgres: create →
// delete → no longer listed.
func TestStore_DeleteTask(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "doomed", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if err := store.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}

	tasks, err := store.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still listed: %+v", tk)
		}
	}
}

// TestStore_DeleteTask_CascadesIntoWorkSessions verifies the code-level
// replacement for the FK cascades dropped in migration 000026 on Postgres:
//
//   - work_session_tasks.task_id (was ON DELETE CASCADE) → row removed
//   - work_sessions.current_task_id (was ON DELETE SET NULL) → column NULL'd
//
// Mirrors the SQLite-side TestGTDStore_DeleteTask_CascadesIntoWorkSessions.
func TestStore_DeleteTask_CascadesIntoWorkSessions(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "linked-task", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Insert a work_session whose current_task_id points at this task, plus
	// a work_session_tasks join row. Hand-rolled INSERT to keep this test
	// focused on the GTD cascade behaviour (and to avoid coupling to the
	// worksession.Store API which has its own tests).
	sessionID := uuid.New()
	if _, err := pool.Exec(
		ctx, `
		INSERT INTO work_sessions (
		    id, workspace_id, repo_name, project_id, title, goal, status, source,
		    confirmed_plan_id, current_task_id, started_at, created_at, updated_at
		) VALUES (
		    $1, $2, $3, NULL, $4, $5, 'in_progress', 'manual',
		    NULL, $6, NOW(), NOW(), NOW()
		)`,
		sessionID, wsID, "demo-repo", "linked-session", "test cascade", task.ID,
	); err != nil {
		t.Fatalf("insert work_session: %v", err)
	}
	if _, err := pool.Exec(
		ctx, `
		INSERT INTO work_session_tasks (session_id, task_id, role, created_at)
		VALUES ($1, $2, 'primary', NOW())`,
		sessionID, task.ID,
	); err != nil {
		t.Fatalf("insert work_session_tasks: %v", err)
	}

	// Sanity check: link row exists, current_task_id is set.
	var preLinks int
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = $1`, task.ID,
	).Scan(&preLinks); err != nil {
		t.Fatalf("pre-count: %v", err)
	}
	if preLinks != 1 {
		t.Fatalf("expected 1 link row before delete, got %d", preLinks)
	}

	// Delete — should cascade into work_session_tasks and NULL current_task_id.
	if err := store.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}

	// Assertion 1: link row is gone (was ON DELETE CASCADE).
	var postLinks int
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = $1`, task.ID,
	).Scan(&postLinks); err != nil {
		t.Fatalf("post-count links: %v", err)
	}
	if postLinks != 0 {
		t.Errorf("expected work_session_tasks rows to be deleted, got %d", postLinks)
	}

	// Assertion 2: current_task_id is now NULL (was ON DELETE SET NULL).
	var currentTaskID *uuid.UUID
	if err := pool.QueryRow(
		ctx,
		`SELECT current_task_id FROM work_sessions WHERE id = $1`, sessionID,
	).Scan(&currentTaskID); err != nil {
		t.Fatalf("post-read session: %v", err)
	}
	if currentTaskID != nil {
		t.Errorf("expected current_task_id to be NULL after task delete, got %s", currentTaskID)
	}

	// Assertion 3: the task itself is gone.
	tasks, err := store.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still listed: %+v", tk)
		}
	}
}

// TestStore_DeleteTask_NoLinkedRows verifies DeleteTask works when no
// work_session_tasks / work_sessions rows reference the task. The cleanup
// statements should be no-ops.
func TestStore_DeleteTask_NoLinkedRows(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "isolated", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if err := store.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask without linked rows: %v", err)
	}

	tasks, err := store.Tasks(ctx, nil)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == task.ID {
			t.Errorf("task should be deleted, still listed: %+v", tk)
		}
	}
}

// TestStore_DeleteTask_WorkspaceMismatch verifies the workspace pre-check
// inside DeleteTask: a workspace-B caller MUST NOT delete a workspace-A task
// AND MUST NOT touch workspace A's join rows / current_task_id pointer.
// Without the pre-check the cleanup statements (keyed only by task_id) would
// silently erase neighbouring data even though the parent DELETE 0-rowed.
func TestStore_DeleteTask_WorkspaceMismatch(t *testing.T) {
	pool := openTestPgPool(t)
	wsA := uuid.New()
	wsB := uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)
	ctx := context.Background()

	// Create the task in workspace A.
	task, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-A-task", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask in workspace A: %v", err)
	}

	// Workspace-A work_session whose current_task_id points at the task,
	// plus a workspace-A join row. These belong to workspace A and a
	// workspace-B caller must not touch them.
	sessionID := uuid.New()
	if _, err := pool.Exec(
		ctx, `
		INSERT INTO work_sessions (
		    id, workspace_id, repo_name, project_id, title, goal, status, source,
		    confirmed_plan_id, current_task_id, started_at, created_at, updated_at
		) VALUES (
		    $1, $2, $3, NULL, $4, $5, 'in_progress', 'manual',
		    NULL, $6, NOW(), NOW(), NOW()
		)`,
		sessionID, wsA, "ws-A-repo", "ws-A-session", "test ws-mismatch guard", task.ID,
	); err != nil {
		t.Fatalf("insert work_session: %v", err)
	}
	if _, err := pool.Exec(
		ctx, `
		INSERT INTO work_session_tasks (session_id, task_id, role, created_at)
		VALUES ($1, $2, 'primary', NOW())`,
		sessionID, task.ID,
	); err != nil {
		t.Fatalf("insert work_session_tasks: %v", err)
	}

	// Cross-workspace delete must be a silent no-op (matching the pre-fix
	// "0 rows affected" behaviour).
	if err := storeB.DeleteTask(ctx, task.ID, "tester"); err != nil {
		t.Fatalf("DeleteTask cross-workspace must be silent no-op, got: %v", err)
	}

	// Assertion 1: the parent task still exists when read from workspace A.
	var taskCount int
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM tasks WHERE id = $1`, task.ID,
	).Scan(&taskCount); err != nil {
		t.Fatalf("count task: %v", err)
	}
	if taskCount != 1 {
		t.Errorf("expected task to survive cross-workspace delete, got count=%d", taskCount)
	}

	// Assertion 2: the workspace-A join-table row MUST still be present.
	// Without the pre-check the task_id-only cleanup DELETE would erase it.
	var linksRemaining int
	if err := pool.QueryRow(
		ctx,
		`SELECT COUNT(*) FROM work_session_tasks WHERE task_id = $1`, task.ID,
	).Scan(&linksRemaining); err != nil {
		t.Fatalf("count surviving join rows: %v", err)
	}
	if linksRemaining != 1 {
		t.Errorf("expected workspace A's join row to survive cross-workspace delete, got %d remaining", linksRemaining)
	}

	// Assertion 3: workspace A's work_sessions.current_task_id MUST still
	// point at the original task. Without the pre-check the task_id-only
	// UPDATE would NULL it.
	var currentTaskID *uuid.UUID
	if err := pool.QueryRow(
		ctx,
		`SELECT current_task_id FROM work_sessions WHERE id = $1`, sessionID,
	).Scan(&currentTaskID); err != nil {
		t.Fatalf("read current_task_id: %v", err)
	}
	if currentTaskID == nil {
		t.Error("workspace A current_task_id was NULL'd by cross-workspace DeleteTask (pre-check missing or broken)")
	} else if *currentTaskID != task.ID {
		t.Errorf("workspace A current_task_id changed unexpectedly: got %s, want %s", currentTaskID, task.ID)
	}
}

// TestStore_DeleteTask_NonExistentID asserts ErrNotFound semantics: deleting
// a UUID that does not exist anywhere is treated as a silent no-op (matching
// the SQLite precedent and the pre-fix Postgres behaviour where the parent
// DELETE simply affected 0 rows).
func TestStore_DeleteTask_NonExistentID(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	err := store.DeleteTask(context.Background(), uuid.New(), "tester")
	if err != nil && !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected nil or ErrNotFound for unknown task, got: %v", err)
	}
}

// TestStore_TopPendingTask verifies ordering and nil return on Postgres.
func TestStore_TopPendingTask(t *testing.T) {
	t.Run("multiple pending tasks → returns lowest priority then importance", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		imp2 := int16(2)
		imp1 := int16(1)
		_, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "low-prio", Priority: 5, Importance: &imp2})
		if err != nil {
			t.Fatalf("CreateTask low-prio: %v", err)
		}
		top, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "top-prio", Priority: 1, Importance: &imp1})
		if err != nil {
			t.Fatalf("CreateTask top-prio: %v", err)
		}
		_, err = store.CreateTask(ctx, gtd.CreateTaskParams{Title: "mid-prio", Priority: 3, Importance: &imp2})
		if err != nil {
			t.Fatalf("CreateTask mid-prio: %v", err)
		}

		got, err := store.TopPendingTask(ctx)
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
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		// Create a task and complete it — pending set should be empty.
		task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "done", Priority: 1})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if _, err := store.CompleteTask(ctx, task.ID, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}

		got, err := store.TopPendingTask(ctx)
		if err != nil {
			t.Fatalf("TopPendingTask: %v", err)
		}
		if got != nil {
			t.Errorf("expected nil for empty pending set, got: %+v", got)
		}
	})
}

// TestStore_TasksByProjectAllStatuses_ReturnsPendingAndCompleted exercises
// the new all-statuses query against real Postgres so the SQL parses, the
// COALESCE ordering is honoured by the Postgres planner, and the default
// Tasks path stays active-only. Counterpart to the SQLite test — dual-backend
// integration parity requires both.
// TestStore_CreateProject_DuplicateName_ErrConflict proves CreateProject maps
// projects_name_key's UNIQUE violation (pg 23505) to gtd.ErrConflict. This is
// a regression test for a bug found while fixing round-2 security review
// Minor 3 (internal/handler/proposal_handler.go mapping gtd.ErrConflict to
// HTTP 409): pgx's Query() does not wait for the server's response, so a
// constraint violation on this INSERT...RETURNING statement surfaces via
// rows.Err() (after rows.Next() returns false), NOT via the err returned by
// Query() itself — the original pgErr.Code=="23505" check only guarded the
// latter and was therefore unreachable for this statement.
func TestStore_CreateProject_DuplicateName_ErrConflict(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	name := "dup-project-" + uuid.NewString()
	if _, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: name, Title: "First", Area: "engineering",
	}); err != nil {
		t.Fatalf("CreateProject first: %v", err)
	}

	_, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: name, Title: "Second", Area: "engineering",
	})
	if !errors.Is(err, gtd.ErrConflict) {
		t.Fatalf("CreateProject duplicate: err = %v, want gtd.ErrConflict", err)
	}
}

func TestStore_TasksByProjectAllStatuses_ReturnsPendingAndCompleted(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "demo-pg", Title: "Demo PG", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	open, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "still open", Priority: 3, ProjectID: &project.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask open: %v", err)
	}
	done, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "shipped", Priority: 3, ProjectID: &project.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask done: %v", err)
	}
	if _, err := store.CompleteTask(ctx, done.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	all, err := store.TasksByProjectAllStatuses(ctx, project.ID)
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

	// Default Tasks(...) MUST still be active-only — same regression guard as
	// the SQLite test, but pinned for the Postgres planner / driver path.
	active, err := store.Tasks(ctx, &project.ID)
	if err != nil {
		t.Fatalf("Tasks: %v", err)
	}
	if len(active) != 1 || active[0].ID != open.ID {
		t.Errorf("Tasks default path leaked completed rows: %+v", active)
	}
}

// TestStore_TasksByProjectAllStatuses_WorkspaceMismatch confirms strict
// per-workspace scope on Postgres: a request from workspace B for workspace
// A's project_id MUST return 0 rows.
func TestStore_TasksByProjectAllStatuses_WorkspaceMismatch(t *testing.T) {
	pool := openTestPgPool(t)
	wsA := uuid.New()
	wsB := uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)
	ctx := context.Background()

	project, err := storeA.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "ws-a-proj-" + wsA.String()[:8], Title: "WS A", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "in scope", Priority: 3, ProjectID: &project.ID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	got, err := storeB.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses (ws B): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 tasks for cross-workspace read, got %d", len(got))
	}
}

// TestStore_TasksByProjectAllStatuses_EmptyProject pins the empty-result path
// on Postgres: a project with no tasks returns an empty slice (not an error).
func TestStore_TasksByProjectAllStatuses_EmptyProject(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "empty-pg", Title: "Empty PG", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := store.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected empty slice, got %+v", got)
	}
}

// TestStore_CountTasksByProjectAllStatuses_PG_MatchesLenOfFullRowVariant is
// F0929-60's PG decisive cross-check: the new COUNT-only method must agree
// exactly with len(TasksByProjectAllStatuses(...)) for the same project —
// silent WHERE-clause drift between the two is the actual risk, not "does
// COUNT compile".
func TestStore_CountTasksByProjectAllStatuses_PG_MatchesLenOfFullRowVariant(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "count-pg", Title: "Count PG", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := store.CreateTask(ctx, gtd.CreateTaskParams{
			Title: "task " + uuid.NewString(), Priority: 3, ProjectID: &project.ID,
		}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
	}

	full, err := store.TasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("TasksByProjectAllStatuses: %v", err)
	}
	count, err := store.CountTasksByProjectAllStatuses(ctx, project.ID)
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

// TestStore_CountTasksByProjectAllStatuses_PG_EmptyProject mirrors
// TestStore_TasksByProjectAllStatuses_EmptyProject above: SELECT COUNT(*) on
// an empty result set must return 0, not an error.
func TestStore_CountTasksByProjectAllStatuses_PG_EmptyProject(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "count-empty-pg", Title: "Count Empty PG", Area: "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	count, err := store.CountTasksByProjectAllStatuses(ctx, project.ID)
	if err != nil {
		t.Fatalf("CountTasksByProjectAllStatuses: %v", err)
	}
	if count != 0 {
		t.Errorf("count = %d, want 0", count)
	}
}

// TestStore_RecentCompletedTasks_PG verifies recently-completed task ordering
// + workspace scoping on the actual Postgres backend (testcontainers, no mock).
// Dual-backend stores require BOTH the
// SQLite test (in storage/sqlite/gtd_test.go) AND this PG testcontainers test.
func TestStore_RecentCompletedTasks_PG(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	proj, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "rct-pg", Title: "RCT PG", Area: "engineering"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	t1, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "t1", ProjectID: &proj.ID, Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}
	t2, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "t2", ProjectID: &proj.ID, Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	if _, err := store.CompleteTask(ctx, t1.ID, nil); err != nil {
		t.Fatalf("CompleteTask t1: %v", err)
	}
	if _, err := store.CompleteTask(ctx, t2.ID, nil); err != nil {
		t.Fatalf("CompleteTask t2: %v", err)
	}

	got, err := store.RecentCompletedTasks(ctx, proj.ID, 50)
	if err != nil {
		t.Fatalf("RecentCompletedTasks: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("expected 2 completed tasks, got %d", len(got))
	}

	// Cross-workspace caller must see zero rows.
	otherWS := uuid.New()
	otherStore := newPgGTDStore(pool, &otherWS)
	otherGot, err := otherStore.RecentCompletedTasks(ctx, proj.ID, 50)
	if err != nil {
		t.Fatalf("RecentCompletedTasks (other workspace): %v", err)
	}
	if len(otherGot) != 0 {
		t.Errorf("expected 0 tasks for other workspace, got %d", len(otherGot))
	}

	// Limit caps result.
	limited, err := store.RecentCompletedTasks(ctx, proj.ID, 1)
	if err != nil {
		t.Fatalf("RecentCompletedTasks limit=1: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("expected 1 task with limit=1, got %d", len(limited))
	}
}

// TestStore_RecentActivityByProject_PG verifies project + since-window
// filtering and workspace scoping on Postgres.
func TestStore_RecentActivityByProject_PG(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	proj, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "rabp-pg", Title: "RABP PG", Area: "engineering"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	if err := store.LogActivity(ctx, "tester", "log_decision", &proj.ID, "first"); err != nil {
		t.Fatalf("LogActivity 1: %v", err)
	}
	if err := store.LogActivity(ctx, "tester", "complete_task", &proj.ID, "second"); err != nil {
		t.Fatalf("LogActivity 2: %v", err)
	}

	since := timeAgoHours(1)
	got, err := store.RecentActivityByProject(ctx, proj.ID, since, 50)
	if err != nil {
		t.Fatalf("RecentActivityByProject: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("expected 2 activity rows, got %d", len(got))
	}

	// Future since → 0 rows.
	future := timeAgoHours(-1)
	gotFuture, err := store.RecentActivityByProject(ctx, proj.ID, future, 50)
	if err != nil {
		t.Fatalf("RecentActivityByProject future: %v", err)
	}
	if len(gotFuture) != 0 {
		t.Errorf("expected 0 rows for future since, got %d", len(gotFuture))
	}

	// Cross-workspace caller must see zero rows.
	otherWS := uuid.New()
	otherStore := newPgGTDStore(pool, &otherWS)
	otherGot, err := otherStore.RecentActivityByProject(ctx, proj.ID, since, 50)
	if err != nil {
		t.Fatalf("RecentActivityByProject other workspace: %v", err)
	}
	if len(otherGot) != 0 {
		t.Errorf("expected 0 rows for other workspace, got %d", len(otherGot))
	}
}

// pgMustCreateTask is a tiny helper that keeps the TasksByDueDateRange
// subtests focused on assertions and lets the outer function fit under the
// gocyclo budget.
func pgMustCreateTask(t *testing.T, store *gtd.Store, title string, due *time.Time) {
	t.Helper()
	_, err := store.CreateTask(context.Background(), gtd.CreateTaskParams{
		Title: title, Priority: 3, DueDate: due,
	})
	if err != nil {
		t.Fatalf("CreateTask %s: %v", title, err)
	}
}

func pgMustQueryDueRange(t *testing.T, store *gtd.Store, from, to time.Time) []db.Task {
	t.Helper()
	got, err := store.TasksByDueDateRange(context.Background(), from, to)
	if err != nil {
		t.Fatalf("TasksByDueDateRange: %v", err)
	}
	return got
}

// TestStore_TasksByDueDateRange exercises the calendar-planning query on
// real Postgres (testcontainers). Mirrors the SQLite-side
// TestGTDStore_TasksByDueDateRange — keeping both in sync (dual-backend
// integration parity).
func TestStore_TasksByDueDateRange(t *testing.T) {
	pool := openTestPgPool(t)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	weekEnd := now.Add(7 * 24 * time.Hour)

	t.Run("returns pending tasks with due_date inside range, ordered by due_date ASC", func(t *testing.T) {
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		dueLater := now.Add(5 * 24 * time.Hour)
		dueSooner := now.Add(2 * 24 * time.Hour)
		pgMustCreateTask(t, store, "later", &dueLater)
		pgMustCreateTask(t, store, "sooner", &dueSooner)

		got := pgMustQueryDueRange(t, store, now, weekEnd)
		if len(got) != 2 {
			t.Fatalf("want 2, got %d: %+v", len(got), got)
		}
		if got[0].Title != "sooner" || got[1].Title != "later" {
			t.Errorf("want order [sooner, later], got [%s, %s]", got[0].Title, got[1].Title)
		}
	})

	t.Run("excludes due_date outside range and tasks with NULL due_date", func(t *testing.T) {
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		insideDue := now.Add(2 * 24 * time.Hour)
		outsideAfter := now.Add(30 * 24 * time.Hour)
		pgMustCreateTask(t, store, "inside", &insideDue)
		pgMustCreateTask(t, store, "after", &outsideAfter)
		pgMustCreateTask(t, store, "no-due", nil)

		got := pgMustQueryDueRange(t, store, now, weekEnd)
		if len(got) != 1 || got[0].Title != "inside" {
			t.Errorf("want [inside], got %+v", got)
		}
	})

	t.Run("excludes completed tasks even when due_date is in range", func(t *testing.T) {
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()
		due := now.Add(2 * 24 * time.Hour)
		task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "to-complete", Priority: 3, DueDate: &due})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		if _, err := store.CompleteTask(ctx, task.ID, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}
		got := pgMustQueryDueRange(t, store, now, weekEnd)
		if len(got) != 0 {
			t.Errorf("want 0 (completed excluded), got %d", len(got))
		}
	})

	t.Run("workspace isolation in shared DB", func(t *testing.T) {
		// Both stores share the SAME pgxpool / DB schema (real cross-tenant
		// scenario), so workspace scoping is the ONLY thing keeping them
		// apart. SQLite tests use separate :memory: DBs and so cannot exercise
		// this code path the same way.
		wsA := uuid.New()
		wsB := uuid.New()
		storeA := newPgGTDStore(pool, &wsA)
		storeB := newPgGTDStore(pool, &wsB)
		due := now.Add(2 * 24 * time.Hour)
		pgMustCreateTask(t, storeA, "isolated-A", &due)

		gotA := pgMustQueryDueRange(t, storeA, now, weekEnd)
		// May contain tasks from earlier subtests in this PG session; just
		// verify "isolated-A" is in there.
		found := false
		for _, tk := range gotA {
			if tk.Title == "isolated-A" {
				found = true
			}
		}
		if !found {
			t.Errorf("want 'isolated-A' in workspace A results, got %+v", gotA)
		}

		gotB := pgMustQueryDueRange(t, storeB, now, weekEnd)
		for _, tk := range gotB {
			if tk.Title == "isolated-A" {
				t.Errorf("workspace B leaked task from workspace A: %+v", tk)
			}
		}
	})
}

// TestStore_ProjectsByRepoName_PG pins the new repo↔project lookup against
// real Postgres (testcontainers). Any new dialect-specific store query
// MUST have a PG testcontainers test
// in addition to the handler-level fake-store test in
// workspace_overview_handler_test.go. Sprint #92 (PR #92) added this query
// without a PG test; this case closes the gap.
func TestStore_ProjectsByRepoName_PG(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	// Empty input → nil fast-path (early-return guard).
	got, err := store.ProjectsByRepoName(ctx, "")
	if err != nil {
		t.Fatalf("ProjectsByRepoName empty: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil for empty repo name, got %+v", got)
	}

	// Two projects bound to the same repo, distinct priorities. repo_name
	// is set via raw UPDATE because CreateProjectParams does not yet
	// expose the field — matches migration 000037 comment ("populated by
	// hand-rolled UPDATE post-migration").
	p1, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "alpha", Title: "Alpha", Priority: 2,
	})
	if err != nil {
		t.Fatalf("CreateProject p1: %v", err)
	}
	p2, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "beta", Title: "Beta", Priority: 1,
	})
	if err != nil {
		t.Fatalf("CreateProject p2: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`UPDATE projects SET repo_name = $1 WHERE id IN ($2, $3)`,
		"wayneblacktea", p1.ID, p2.ID,
	); err != nil {
		t.Fatalf("UPDATE repo_name: %v", err)
	}

	got, err = store.ProjectsByRepoName(ctx, "wayneblacktea")
	if err != nil {
		t.Fatalf("ProjectsByRepoName matched: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 projects, got %d (%+v)", len(got), got)
	}
	// ORDER BY priority ASC — beta (1) before alpha (2).
	if got[0].ID != p2.ID || got[1].ID != p1.ID {
		t.Errorf("ordering wrong: got [%s, %s], want [%s, %s]",
			got[0].ID, got[1].ID, p2.ID, p1.ID)
	}

	// Unmatched repo → empty slice, no error.
	got, err = store.ProjectsByRepoName(ctx, "no-such-repo")
	if err != nil {
		t.Fatalf("ProjectsByRepoName unmatched: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 for unmatched repo, got %d", len(got))
	}
}

// TestStore_ProjectsByRepoName_WorkspaceMismatch_PG confirms the disjoint
// `($2::uuid IS NULL OR workspace_id = $2)` clause enforces strict
// per-workspace scoping on Postgres: workspace B asking for a repo bound
// to workspace A's project MUST receive 0 rows. Mirrors the
// TasksByProjectAllStatuses_WorkspaceMismatch pattern.
func TestStore_ProjectsByRepoName_WorkspaceMismatch_PG(t *testing.T) {
	pool := openTestPgPool(t)
	wsA := uuid.New()
	wsB := uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)
	ctx := context.Background()

	pA, err := storeA.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "ws-a-proj-" + wsA.String()[:8], Title: "WS A",
	})
	if err != nil {
		t.Fatalf("CreateProject pA: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`UPDATE projects SET repo_name = $1 WHERE id = $2`,
		"shared-repo", pA.ID,
	); err != nil {
		t.Fatalf("UPDATE repo_name: %v", err)
	}

	gotA, err := storeA.ProjectsByRepoName(ctx, "shared-repo")
	if err != nil || len(gotA) != 1 {
		t.Fatalf("storeA ProjectsByRepoName: got %d projects, err %v", len(gotA), err)
	}

	gotB, err := storeB.ProjectsByRepoName(ctx, "shared-repo")
	if err != nil {
		t.Fatalf("storeB ProjectsByRepoName: %v", err)
	}
	if len(gotB) != 0 {
		t.Errorf("workspace B leaked workspace A projects: %+v", gotB)
	}
}

// readRepoName fetches projects.repo_name for id; t.Fatal on query error.
// Returns nil pointer when the column is NULL.
func readRepoName(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, label string) *string {
	t.Helper()
	var repoName *string
	if err := pool.QueryRow(
		ctx,
		`SELECT repo_name FROM projects WHERE id = $1`, id,
	).Scan(&repoName); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	return repoName
}

// execMigrationFile reads name from the embedded migrations FS and runs it
// against pool. Wraps both the read and the exec in t.Fatal for brevity.
func execMigrationFile(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name string) {
	t.Helper()
	body, err := migrationfs.FS.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

// TestMigration000039_BackfillProjectsRepoName_PG verifies migration 000039
// (backfill projects.repo_name = 'wayneblacktea' WHERE name = 'wbt-core-mvp')
// behaves as the production single-tenant deploy needs:
//
//   - happy path: a wbt-core-mvp project gets repo_name='wayneblacktea' bound
//     after re-running the migration, even though the migration was already
//     applied against an empty table during openTestPgPool's full-stack apply
//   - idempotency: re-running it a second time leaves the value unchanged
//     (UPDATE ... = same value is a safe no-op)
//   - scoping: other projects (different name) are untouched and remain NULL,
//     so the workspace_overview_handler.go fallback to ProjectByName still
//     applies for non-wbt-core-mvp projects
//
// applyAllUpMigrations has already executed 000039 against the freshly-built
// container before this test starts, so we re-execute the same .up.sql body
// via raw pool.Exec to assert the behaviour against seeded data. This is
// safe because the migration is documented (and proven below) to be idempotent.
func TestMigration000039_BackfillProjectsRepoName_PG(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	// Seed the canonical project mirroring production's row plus one unrelated
	// project to assert scoping (must remain NULL repo_name).
	canonical, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "wbt-core-mvp", Title: "Wayneblacktea Core MVP", Priority: 1,
	})
	if err != nil {
		t.Fatalf("CreateProject wbt-core-mvp: %v", err)
	}
	other, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "unrelated-project", Title: "Unrelated", Priority: 3,
	})
	if err != nil {
		t.Fatalf("CreateProject unrelated: %v", err)
	}

	// Pre-condition: both projects start with NULL repo_name. CreateProject
	// does not set the column so this should always hold; if it doesn't, the
	// test below is meaningless.
	for _, id := range []uuid.UUID{canonical.ID, other.ID} {
		if got := readRepoName(t, ctx, pool, id, "pre-check"); got != nil {
			t.Fatalf("pre-check: project %s already has repo_name=%q, expected NULL", id, *got)
		}
	}

	// Apply 000039 from the embedded FS verbatim so the test asserts on the
	// real migration source, not a paraphrase. Then verify post-conditions.
	execMigrationFile(t, ctx, pool, "000039_backfill_projects_repo_name.up.sql")

	// Assertion 1: canonical project bound to 'wayneblacktea'.
	if got := readRepoName(t, ctx, pool, canonical.ID, "post-check canonical"); got == nil || *got != "wayneblacktea" {
		t.Errorf("canonical repo_name = %v, want \"wayneblacktea\"", got)
	}

	// Assertion 2: unrelated project untouched (still NULL).
	if got := readRepoName(t, ctx, pool, other.ID, "post-check other"); got != nil {
		t.Errorf("unrelated project repo_name = %q, want NULL", *got)
	}

	// Assertion 3: idempotency — second apply leaves the value unchanged.
	execMigrationFile(t, ctx, pool, "000039_backfill_projects_repo_name.up.sql")
	if got := readRepoName(t, ctx, pool, canonical.ID, "idempotency post-check"); got == nil || *got != "wayneblacktea" {
		t.Errorf("after re-apply canonical repo_name = %v, want \"wayneblacktea\"", got)
	}

	// Assertion 4: down-migration restores NULL only for the bound row.
	execMigrationFile(t, ctx, pool, "000039_backfill_projects_repo_name.down.sql")
	if got := readRepoName(t, ctx, pool, canonical.ID, "post-down-check"); got != nil {
		t.Errorf("after down migration canonical repo_name = %q, want NULL", *got)
	}
}

// assertContainsTask asserts that taskID appears in got; used by
// TestStore_TasksForTimeline subtests to keep each case under the gocyclo limit.
func assertContainsTask(t *testing.T, got []db.Task, taskID uuid.UUID, label string) {
	t.Helper()
	for _, tk := range got {
		if tk.ID == taskID {
			return
		}
	}
	t.Errorf("%s: task %s not found among %d rows", label, taskID, len(got))
}

// assertNotContainsTask asserts that taskID does NOT appear in got.
func assertNotContainsTask(t *testing.T, got []db.Task, taskID uuid.UUID, label string) {
	t.Helper()
	for _, tk := range got {
		if tk.ID == taskID {
			t.Errorf("%s: task %s should be excluded but was found", label, taskID)
			return
		}
	}
}

// pgTimelineRange is a now-relative window [now-30d, now+1d] used by all
// TestStore_TasksForTimeline* subtests. It must be relative (not a fixed
// month) so tasks stamped with time.Now() by CreateTask/CompleteTask always
// fall inside the range regardless of wall-clock date; the april2026 back-date
// stays before the window start.
var pgTimelineRange = func() [2]time.Time {
	now := time.Now().UTC()
	return [2]time.Time{
		now.AddDate(0, 0, -30),
		now.AddDate(0, 0, 1),
	}
}()

// april2026 is a back-date outside the May range used by AC §2 and §4.
var april2026 = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

// TestStore_TasksForTimeline_AC1_CreatedAndCompletedInRange verifies acceptance
// criterion §1: task created AND completed inside [from,to] → row returned
// (aggregator emits task_created + task_completed from it).
func TestStore_TasksForTimeline_AC1_CreatedAndCompletedInRange(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()
	may1, may31 := pgTimelineRange[0], pgTimelineRange[1]

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-ac1", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := store.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	got, err := store.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline: %v", err)
	}
	assertContainsTask(t, got, task.ID, "AC1")
}

// TestStore_TasksForTimeline_AC2_CreatedBeforeCompletedInside verifies acceptance
// criterion §2: task created before [from], completed inside [from,to] → row
// returned via the updated_at branch.
func TestStore_TasksForTimeline_AC2_CreatedBeforeCompletedInside(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()
	may1, may31 := pgTimelineRange[0], pgTimelineRange[1]

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-ac2", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`UPDATE tasks SET created_at = $1 WHERE id = $2`, april2026, task.ID,
	); err != nil {
		t.Fatalf("back-date created_at: %v", err)
	}
	if _, err := store.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	got, err := store.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline: %v", err)
	}
	assertContainsTask(t, got, task.ID, "AC2 (completed inside range via updated_at)")
}

// TestStore_TasksForTimeline_AC3_PendingCreatedInside verifies acceptance
// criterion §3: pending task created inside [from,to] → row returned.
func TestStore_TasksForTimeline_AC3_PendingCreatedInside(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()
	may1, may31 := pgTimelineRange[0], pgTimelineRange[1]

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-ac3-pending", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got, err := store.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline: %v", err)
	}
	if len(got) != 1 || got[0].ID != task.ID {
		t.Errorf("want 1 pending task %s, got %d rows: %+v", task.ID, len(got), got)
	}
}

// TestStore_TasksForTimeline_AC4_PendingCreatedBeforeRange verifies acceptance
// criterion §4: pending task created before [from] → excluded.
func TestStore_TasksForTimeline_AC4_PendingCreatedBeforeRange(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()
	may1, may31 := pgTimelineRange[0], pgTimelineRange[1]

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-ac4-old-pending", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`UPDATE tasks SET created_at = $1, updated_at = $1 WHERE id = $2`, april2026, task.ID,
	); err != nil {
		t.Fatalf("back-date: %v", err)
	}
	got, err := store.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline: %v", err)
	}
	assertNotContainsTask(t, got, task.ID, "AC4 (old pending should be excluded)")
}

// assertPgTaskAllFields checks every mutable column of a PG-backed task in one
// place, keeping callers below the cyclomatic complexity threshold.
func assertPgTaskAllFields(t *testing.T, updated *db.Task,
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
	if !updated.DueDate.Valid || !updated.DueDate.Time.Equal(wantDue) {
		t.Errorf("due_date: got %+v, want %v", updated.DueDate, wantDue)
	}
	if !updated.Context.Valid || updated.Context.String != wantCtx {
		t.Errorf("context: got %+v", updated.Context)
	}
	if updated.Status != wantStatus {
		t.Errorf("status: got %q, want %q", updated.Status, wantStatus)
	}
}

// TestGTDStore_UpdateTask_PG_PartialPatch verifies that unspecified fields are preserved
// when only one field is patched.
func TestGTDStore_UpdateTask_PG_PartialPatch(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "original title", Priority: 2, Description: "original desc",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	newDesc := "updated description"
	updated, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Description: &newDesc})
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

// TestGTDStore_UpdateTask_PG_AllFields verifies all mutable fields are written
// correctly in a single UpdateTask call.
func TestGTDStore_UpdateTask_PG_AllFields(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "old title", Priority: 3})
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

	updated, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{
		Title: &newTitle, Description: &newDesc, Priority: &newPrio, Importance: &newImp,
		Assignee: &newAssignee, DueDate: &due, Context: &newCtx, Status: &newStatus,
	})
	if err != nil {
		t.Fatalf("UpdateTask all fields: %v", err)
	}
	assertPgTaskAllFields(t, updated, newTitle, newDesc, newPrio, newImp, newAssignee, due, newCtx, newStatus)
}

// TestGTDStore_UpdateTask_PG_CreatedAtImmutable verifies that created_at is not
// modified by UpdateTask.
func TestGTDStore_UpdateTask_PG_CreatedAtImmutable(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "immutable-created-at", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	originalCreatedAt := task.CreatedAt

	newTitle := "changed title"
	updated, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Title: &newTitle})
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

// TestGTDStore_UpdateTask_PG_NotFound verifies ErrNotFound is returned for unknown IDs.
func TestGTDStore_UpdateTask_PG_NotFound(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	newTitle := "should not matter"
	_, err := store.UpdateTask(ctx, uuid.New(), gtd.UpdateTaskParams{Title: &newTitle})
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

// TestStore_UpdateTaskStatusGuarded_PG_HappyPath is F0929-58's PG happy-path
// acceptance row: no concurrent writer, the guard matches, the write applies
// exactly like the unguarded UpdateTaskStatus.
func TestStore_UpdateTaskStatusGuarded_PG_HappyPath(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "guarded happy path", Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	updated, err := store.UpdateTaskStatusGuarded(ctx, task.ID, gtd.TaskStatusInProgress, gtd.TaskStatusPending)
	if err != nil {
		t.Fatalf("UpdateTaskStatusGuarded: %v", err)
	}
	if updated.Status != string(gtd.TaskStatusInProgress) {
		t.Errorf("status = %q, want in_progress", updated.Status)
	}
}

// TestStore_UpdateTaskStatusGuarded_PG_StaleReadRejected is F0929-58's PG
// conflict acceptance row: the guard clause must actually be in the SQL — a
// caller whose expectedCurrentStatus no longer matches the DB row's real
// status must be rejected with ErrConflict, and the DB row must be
// unchanged, not silently overwritten.
func TestStore_UpdateTaskStatusGuarded_PG_StaleReadRejected(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "guarded stale read", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// Real status is "pending"; simulate a stale read by asserting the
	// caller (wrongly) believes it is "cancelled". newStatus is "completed",
	// not "in_progress", so this isolates the guard from the unrelated P6.7
	// assignee gate (which only applies to in_progress transitions).
	_, err = store.UpdateTaskStatusGuarded(ctx, task.ID, gtd.TaskStatusCompleted, gtd.TaskStatusCancelled)
	if !errors.Is(err, gtd.ErrConflict) {
		t.Fatalf("expected gtd.ErrConflict on stale read, got %v", err)
	}

	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != string(gtd.TaskStatusPending) {
		t.Errorf("status = %q, want unchanged %q — the guard must not have flipped it", got.Status, gtd.TaskStatusPending)
	}
}

// TestStore_UpdateTaskStatusGuarded_PG_NotFound is F0929-58's PG not-found
// acceptance row: a task_id that does not exist must return ErrNotFound,
// distinguishable from ErrConflict.
func TestStore_UpdateTaskStatusGuarded_PG_NotFound(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	_, err := store.UpdateTaskStatusGuarded(ctx, uuid.New(), gtd.TaskStatusInProgress, gtd.TaskStatusPending)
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
// out-of-scope pre-read fast-fail (store.go, above UpdateTaskStatusGuarded)
// does not itself reject the call before the guarded UPDATE even runs — the
// pre-read only sees the assignee AS OF the read, and it is non-blank at
// that point. The gtd.WithUpdateTaskStatusGuardedTestHook hook then
// simulates a concurrent writer landing strictly between that pre-read and
// the guarded UPDATE: it both moves the row's status away from
// expectedCurrentStatus AND clears the assignee, in one UpdateTask call —
// the exact "stale status + blank assignee" combination the reread branch
// must resolve. This is the only deterministic way to construct that
// combination: by the time a purely synchronous test could observe a blank
// assignee at reread time, the pre-read (checking the identical thing,
// moments earlier, with no intervening write) would already have rejected
// the call with the identical wrapped error — a real goroutine race would
// be flaky instead.
func TestUpdateTaskStatusGuarded_StaleStatusBlankAssignee_ReturnsConflict(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "stale status blank assignee", Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	hookCtx := gtd.WithUpdateTaskStatusGuardedTestHook(ctx, func() {
		// UpdateTask (not CompleteTask, which never touches assignee) both
		// moves status away from expectedCurrentStatus AND clears assignee
		// in one write — CompleteTask alone would leave assignee
		// non-blank, and the reread branch's assignee check would pass
		// regardless of ordering, a false pass that would not actually
		// distinguish buggy from fixed code.
		completedStatus := string(gtd.TaskStatusCompleted)
		empty := ""
		if _, uerr := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Status: &completedStatus, Assignee: &empty}); uerr != nil {
			t.Fatalf("UpdateTask (simulated concurrent writer): %v", uerr)
		}
	})

	// Caller believes the row is still "pending" (stale read) and wants to
	// move it to "in_progress"; by the time the guarded UPDATE runs, status
	// has drifted to "completed" AND assignee has been cleared.
	_, err = store.UpdateTaskStatusGuarded(hookCtx, task.ID, gtd.TaskStatusInProgress, gtd.TaskStatusPending)
	if !errors.Is(err, gtd.ErrConflict) {
		t.Fatalf("UpdateTaskStatusGuarded err = %v, want gtd.ErrConflict (status drift is dispositive, regardless of assignee)", err)
	}
	if errors.Is(err, gtd.ErrAssigneeRequiredForInProgress) {
		t.Fatalf("UpdateTaskStatusGuarded must not report the assignee error when status has already drifted, got %v", err)
	}

	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != string(gtd.TaskStatusCompleted) {
		t.Errorf("status = %q, want unchanged %q", got.Status, gtd.TaskStatusCompleted)
	}
}

// TestGTDStore_UpdateTask_PG_Kind_AllValidValues verifies that every kind in
// validator.ValidTaskKinds round-trips through UpdateTask on the Postgres
// backend (GTD c282cc04 item #1). Paired with
// TestGTDStore_UpdateTask_Kind_AllValidValues (dual-backend integration parity).
func TestGTDStore_UpdateTask_PG_Kind_AllValidValues(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	for _, k := range []string{"general", "fix-pr", "feature", "refactor", "research", "chore"} {
		t.Run(k, func(t *testing.T) {
			task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-kind-" + k})
			if err != nil {
				t.Fatalf("CreateTask: %v", err)
			}
			kind := k
			updated, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Kind: &kind})
			if err != nil {
				t.Fatalf("UpdateTask kind=%q: %v", k, err)
			}
			if updated.Kind != k {
				t.Errorf("kind = %q, want %q", updated.Kind, k)
			}
		})
	}
}

// TestGTDStore_UpdateTask_PG_Kind_OmittedPreservesExisting verifies that
// updating an unrelated field (priority) without touching Kind leaves the
// existing kind value untouched on the Postgres backend.
func TestGTDStore_UpdateTask_PG_Kind_OmittedPreservesExisting(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-kind-preserve", Kind: "feature"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Kind != "feature" {
		t.Fatalf("seed kind = %q, want %q", task.Kind, "feature")
	}

	newPrio := int32(1)
	updated, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Priority: &newPrio})
	if err != nil {
		t.Fatalf("UpdateTask (priority only): %v", err)
	}
	if updated.Kind != "feature" {
		t.Errorf("kind should be preserved when omitted: got %q, want %q", updated.Kind, "feature")
	}
}

// TestGTDStore_CreateProject_PG_InvalidRepoName verifies the store-layer
// backstop added for GTD c282cc04 item #2: CreateProject rejects a
// non-empty repo_name that fails validator.IsValidRepoName, even when the
// caller bypassed MCP/HTTP-layer validation.
func TestGTDStore_CreateProject_PG_InvalidRepoName(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	_, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "pg-bad-repo-" + wsID.String()[:8], Title: "t", Area: "a",
		RepoName: "bad repo name!",
	})
	if !errors.Is(err, gtd.ErrInvalidRepoName) {
		t.Errorf("expected gtd.ErrInvalidRepoName, got: %v", err)
	}
}

// TestGTDStore_UpdateProject_PG_InvalidRepoName is the UpdateProject
// counterpart to TestGTDStore_CreateProject_PG_InvalidRepoName.
func TestGTDStore_UpdateProject_PG_InvalidRepoName(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "pg-bad-repo-update-" + wsID.String()[:8], Title: "t", Area: "a",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	bad := "bad repo name!"
	_, err = store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
		Title: "Updated Title", Status: gtd.ProjectStatusActive, RepoName: &bad,
	})
	if !errors.Is(err, gtd.ErrInvalidRepoName) {
		t.Errorf("expected gtd.ErrInvalidRepoName, got: %v", err)
	}
}

// TestStore_TasksForTimeline_WorkspaceIsolation verifies workspace B cannot
// see workspace A's rows.
func TestStore_TasksForTimeline_WorkspaceIsolation(t *testing.T) {
	pool := openTestPgPool(t)
	wsA := uuid.New()
	wsB := uuid.New()
	sA := newPgGTDStore(pool, &wsA)
	sB := newPgGTDStore(pool, &wsB)
	ctx := context.Background()
	may1, may31 := pgTimelineRange[0], pgTimelineRange[1]

	if _, err := sA.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-ws-isolation", Priority: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	gotA, err := sA.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline (A): %v", err)
	}
	if len(gotA) != 1 {
		t.Errorf("want 1 row in workspace A, got %d", len(gotA))
	}
	gotB, err := sB.TasksForTimeline(ctx, may1, may31)
	if err != nil {
		t.Fatalf("TasksForTimeline (B): %v", err)
	}
	if len(gotB) != 0 {
		t.Errorf("want 0 rows in workspace B, got %d", len(gotB))
	}
}

// pgUpcomingCreateTask is a test helper used by TestGTDStore_UpcomingTasks_* functions.
func pgUpcomingCreateTask(
	t *testing.T, ctx context.Context, store *gtd.Store,
	title string, due *time.Time, importance *int16, status gtd.TaskStatus,
) *db.Task {
	t.Helper()
	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title:      title,
		Priority:   2,
		DueDate:    due,
		Importance: importance,
		// Assignee always set: some callers transition to in_progress below,
		// which requires an owner (P6.7 domain-layer gate); pending/completed/
		// cancelled callers are unaffected by the extra field.
		Assignee: "claude",
	})
	if err != nil {
		t.Fatalf("CreateTask(%q): %v", title, err)
	}
	if status != "" && status != gtd.TaskStatusPending {
		task, err = store.UpdateTaskStatus(ctx, task.ID, status)
		if err != nil {
			t.Fatalf("UpdateTaskStatus(%q → %s): %v", title, status, err)
		}
	}
	return task
}

// TestGTDStore_UpcomingTasks_WithinWindow verifies that pending tasks inside
// the window and all no-due-date pending tasks are returned, while
// beyond-window and completed tasks are excluded.
func TestGTDStore_UpcomingTasks_WithinWindow(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()

	imp1 := int16(1)
	imp2 := int16(2)
	todayDue := now.Add(time.Hour)
	futureDue := now.AddDate(0, 0, 5)
	beyondDue := now.AddDate(0, 0, 30)

	wsA := uuid.New()
	wsB := uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)

	pgUpcomingCreateTask(t, ctx, storeA, "today-task", &todayDue, nil, "")
	pgUpcomingCreateTask(t, ctx, storeA, "future-task", &futureDue, nil, "")
	pgUpcomingCreateTask(t, ctx, storeA, "beyond-window-task", &beyondDue, nil, "")                 // >7d → excluded
	pgUpcomingCreateTask(t, ctx, storeA, "unscheduled-imp1", nil, &imp1, "")                        // importance=1, no due → included
	pgUpcomingCreateTask(t, ctx, storeA, "unscheduled-imp2", nil, &imp2, "")                        // importance=2, no due → NOW included
	pgUpcomingCreateTask(t, ctx, storeA, "completed-task", &todayDue, nil, gtd.TaskStatusCompleted) // excluded
	pgUpcomingCreateTask(t, ctx, storeB, "ws-b-task", &todayDue, nil, "")                           // other workspace → excluded

	tasks, err := storeA.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}

	titleSet := make(map[string]bool, len(tasks))
	for _, tk := range tasks {
		titleSet[tk.Title] = true
	}
	// All no-due-date active tasks are now included regardless of importance.
	for _, want := range []string{"today-task", "future-task", "unscheduled-imp1", "unscheduled-imp2"} {
		if !titleSet[want] {
			t.Errorf("missing expected task %q; got titles: %v", want, titleSet)
		}
	}
	for _, notWant := range []string{"beyond-window-task", "completed-task", "ws-b-task"} {
		if titleSet[notWant] {
			t.Errorf("unexpected task %q in results", notWant)
		}
	}
}

// TestGTDStore_UpcomingTasks_NoDueDateAllImportances verifies that active tasks
// with NULL due_date are included in UpcomingTasks regardless of their importance
// value (the fix for the divergence between /dashboard upcoming and /gtd list).
func TestGTDStore_UpcomingTasks_NoDueDateAllImportances(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()

	ws := uuid.New()
	store := newPgGTDStore(pool, &ws)

	for _, imp := range []int16{1, 2, 3} {
		v := imp
		pgUpcomingCreateTask(t, ctx, store, fmt.Sprintf("no-due-imp%d", imp), nil, &v, "")
	}

	tasks, err := store.UpcomingTasks(ctx, now, 7, 50)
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

// TestGTDStore_UpcomingTasks_WorkspaceScoping verifies that each store
// only sees tasks belonging to its own workspace.
func TestGTDStore_UpcomingTasks_WorkspaceScoping(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()
	todayDue := now.Add(time.Hour)

	wsA := uuid.New()
	wsB := uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)

	pgUpcomingCreateTask(t, ctx, storeA, "ws-a-task", &todayDue, nil, "")
	pgUpcomingCreateTask(t, ctx, storeB, "ws-b-task", &todayDue, nil, "")

	tasksB, err := storeB.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks (B): %v", err)
	}
	if len(tasksB) != 1 || tasksB[0].Title != "ws-b-task" {
		titles := make([]string, len(tasksB))
		for i, tk := range tasksB {
			titles[i] = tk.Title
		}
		t.Errorf("want [ws-b-task], got %v", titles)
	}
}

// TestGTDStore_UpcomingTasks_EmptyWorkspace verifies that a fresh workspace
// with no tasks returns an empty slice (not nil or error).
func TestGTDStore_UpcomingTasks_EmptyWorkspace(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()

	wsEmpty := uuid.New()
	storeEmpty := newPgGTDStore(pool, &wsEmpty)

	tasks, err := storeEmpty.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks (empty): %v", err)
	}
	if len(tasks) != 0 {
		t.Errorf("expected 0 tasks in empty workspace, got %d", len(tasks))
	}
}

// TestGTDStore_UpcomingTasks_PastDue verifies that a past-due task is included
// in the result set and placed into the "today" bucket by GroupUpcomingTasks.
func TestGTDStore_UpcomingTasks_PastDue(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()

	wsPast := uuid.New()
	storePast := newPgGTDStore(pool, &wsPast)
	pastDue := now.AddDate(0, 0, -3)
	pgUpcomingCreateTask(t, ctx, storePast, "past-due-task", &pastDue, nil, "")

	tasks, err := storePast.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks (past): %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "past-due-task" {
		t.Errorf("expected past-due-task in results, got %v", tasks)
	}
	// Verify grouping places it in today bucket.
	groups := gtd.GroupUpcomingTasks(tasks, now, time.UTC, 7, 50)
	if len(groups.Today) != 1 {
		t.Errorf("expected past-due task in today bucket, got today=%d", len(groups.Today))
	}
}

// TestGTDStore_UpcomingTasks_InProgressIncluded verifies that in_progress tasks
// with a due date within the window are included in results alongside pending ones.
// Completed and cancelled tasks must remain excluded.
func TestGTDStore_UpcomingTasks_InProgressIncluded(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	now := time.Now().UTC()

	ws := uuid.New()
	store := newPgGTDStore(pool, &ws)
	dueSoon := now.Add(2 * 24 * time.Hour)

	pgUpcomingCreateTask(t, ctx, store, "pending-task", &dueSoon, nil, "")
	pgUpcomingCreateTask(t, ctx, store, "in-progress-task", &dueSoon, nil, gtd.TaskStatusInProgress)
	pgUpcomingCreateTask(t, ctx, store, "completed-task", &dueSoon, nil, gtd.TaskStatusCompleted)
	pgUpcomingCreateTask(t, ctx, store, "cancelled-task", &dueSoon, nil, gtd.TaskStatusCancelled)

	tasks, err := store.UpcomingTasks(ctx, now, 7, 50)
	if err != nil {
		t.Fatalf("UpcomingTasks: %v", err)
	}

	titleSet := make(map[string]bool, len(tasks))
	for _, tk := range tasks {
		titleSet[tk.Title] = true
	}
	for _, want := range []string{"pending-task", "in-progress-task"} {
		if !titleSet[want] {
			t.Errorf("expected %q in upcoming results; got %v", want, titleSet)
		}
	}
	for _, notWant := range []string{"completed-task", "cancelled-task"} {
		if titleSet[notWant] {
			t.Errorf("unexpected %q in upcoming results", notWant)
		}
	}
}

// TestStore_BeginTask_HappyPath verifies the PG-side happy path:
// pending → in_progress + activity_log row written.
func TestStore_BeginTask_HappyPath(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg begin task test", Priority: 2, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	result, err := store.BeginTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("BeginTask: %v", err)
	}
	if result.Status != statusInProgress {
		t.Errorf("expected status in_progress, got %q", result.Status)
	}

	// Verify activity_log entry.
	logs, err := store.ListActivityLogsSince(ctx, task.CreatedAt.Time, 10)
	if err != nil {
		t.Fatalf("ListActivityLogsSince: %v", err)
	}
	var found bool
	for _, l := range logs {
		if l.Action == "work_session_started" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected work_session_started activity_log entry")
	}
}

// TestStore_BeginTask_Idempotent verifies that calling BeginTask on an already
// in_progress task returns the task without error and without a duplicate
// activity_log entry.
func TestStore_BeginTask_Idempotent(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "idempotent pg task", Priority: 1, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if _, err := store.BeginTask(ctx, task.ID); err != nil {
		t.Fatalf("BeginTask first: %v", err)
	}
	logsBefore, err := store.ListActivityLogsSince(ctx, task.CreatedAt.Time, 100)
	if err != nil {
		t.Fatalf("ListActivityLogsSince before: %v", err)
	}
	countBefore := countAction(logsBefore, "work_session_started")

	if _, err := store.BeginTask(ctx, task.ID); err != nil {
		t.Fatalf("BeginTask second (idempotent): %v", err)
	}
	logsAfter, err := store.ListActivityLogsSince(ctx, task.CreatedAt.Time, 100)
	if err != nil {
		t.Fatalf("ListActivityLogsSince after: %v", err)
	}
	countAfter := countAction(logsAfter, "work_session_started")

	if countAfter != countBefore {
		t.Errorf("expected no duplicate log entry: before=%d after=%d", countBefore, countAfter)
	}
}

// TestStore_BeginTask_NotFound verifies ErrNotFound for a non-existent ID.
func TestStore_BeginTask_NotFound(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	_, err := store.BeginTask(ctx, uuid.New())
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected gtd.ErrNotFound, got %v", err)
	}
}

// TestStore_BeginTask_WorkspaceIsolation verifies that a task in workspace A
// cannot be begun by a store scoped to workspace B.
func TestStore_BeginTask_WorkspaceIsolation(t *testing.T) {
	pool := openTestPgPool(t)
	wsA, wsB := uuid.New(), uuid.New()
	storeA := newPgGTDStore(pool, &wsA)
	storeB := newPgGTDStore(pool, &wsB)
	ctx := context.Background()

	task, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws isolation task", Priority: 1})
	if err != nil {
		t.Fatalf("CreateTask in wsA: %v", err)
	}

	_, err = storeB.BeginTask(ctx, task.ID)
	if !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("expected ErrNotFound for cross-workspace begin, got %v", err)
	}
}

// TestStore_BeginTask_ActivityLogUsesTxFreshTitle is a regression test for a
// title-source bug: PG's BeginTask logged the pre-transaction (ReadExisting)
// title into activity_log instead of the transaction-fresh title from
// GuardedUpdate's RETURNING clause. A concurrent title edit that commits
// after ReadExisting but before the guarded UPDATE would otherwise leave a
// stale title in the audit note.
//
// The race is made deterministic — not timing-luck-based — by holding a
// row-level write lock on the task via a second, uncommitted transaction's
// title UPDATE. Store.BeginTask's ReadExisting is a plain SELECT (no row
// lock), so it reads the pre-edit title while the lock is held; its own
// GuardedUpdate is itself an UPDATE against the same row, so Postgres blocks
// it on that lock until the lock-holder commits, after which its RETURNING
// clause reflects the freshly committed title. The 100ms sleep before
// committing only needs to outlast ReadExisting+BeginTx (a local SELECT plus
// opening a tx, both non-blocking) — it does not need to reach GuardedUpdate,
// which is guaranteed (not timing-dependent) to observe the post-commit row
// because it physically cannot proceed until the lock is released.
func TestStore_BeginTask_ActivityLogUsesTxFreshTitle(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	const staleTitle = "pre-race title"
	const freshTitle = "concurrently-edited title"

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: staleTitle, Priority: 2, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	lockTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	defer func() { _ = lockTx.Rollback(ctx) }()
	if _, err := lockTx.Exec(ctx, `UPDATE tasks SET title = $1 WHERE id = $2`, freshTitle, task.ID); err != nil {
		t.Fatalf("lock tx title update: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := store.BeginTask(ctx, task.ID)
		done <- err
	}()

	time.Sleep(100 * time.Millisecond)
	if err := lockTx.Commit(ctx); err != nil {
		t.Fatalf("commit lock tx: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("BeginTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("BeginTask did not return within 10s — GuardedUpdate likely stuck on the lock tx")
	}

	logs, err := store.ListActivityLogsSince(ctx, task.CreatedAt.Time, 10)
	if err != nil {
		t.Fatalf("ListActivityLogsSince: %v", err)
	}
	var notes string
	var found bool
	for _, l := range logs {
		if l.Action == "work_session_started" {
			found = true
			notes = l.Notes.String
			break
		}
	}
	if !found {
		t.Fatalf("expected a work_session_started activity_log entry")
	}
	if !strings.Contains(notes, freshTitle) {
		t.Errorf("expected activity_log Notes to contain the tx-fresh title %q, got %q", freshTitle, notes)
	}
	if strings.Contains(notes, staleTitle) {
		t.Errorf("activity_log Notes contains the stale pre-tx title %q (regression), got %q", staleTitle, notes)
	}
}

// countAction counts activity log entries with the given action string.
func countAction(logs []db.ActivityLog, action string) int {
	var n int
	for _, l := range logs {
		if l.Action == action {
			n++
		}
	}
	return n
}

// backdatePgActivityLog rewrites created_at for all activity_log rows with
// the given action, bypassing LogActivity (which always stamps NOW()).
func backdatePgActivityLog(t *testing.T, pool *pgxpool.Pool, action string, createdAt time.Time) {
	t.Helper()
	if _, err := pool.Exec(
		context.Background(),
		`UPDATE activity_log SET created_at = $1 WHERE action = $2`, createdAt, action,
	); err != nil {
		t.Fatalf("backdate activity_log: %v", err)
	}
}

func countPgActivityLogRows(t *testing.T, pool *pgxpool.Pool, action string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM activity_log WHERE action = $1`, action).Scan(&n); err != nil {
		t.Fatalf("count activity_log: %v", err)
	}
	return n
}

// TestStore_PruneOlderThan_ActivityLog_Expired verifies that an activity_log
// row older than the cutoff is deleted on Postgres.
func TestStore_PruneOlderThan_ActivityLog_Expired(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	if err := store.LogActivity(ctx, "actor", "pg_expired_action", nil, ""); err != nil {
		t.Fatalf("LogActivity: %v", err)
	}
	backdatePgActivityLog(t, pool, "pg_expired_action", time.Now().Add(-400*24*time.Hour))

	cutoff := time.Now().Add(-365 * 24 * time.Hour)
	n, err := store.PruneOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if n < 1 {
		t.Errorf("rows deleted = %d, want >= 1", n)
	}
	if got := countPgActivityLogRows(t, pool, "pg_expired_action"); got != 0 {
		t.Errorf("expired row survived: count = %d, want 0", got)
	}
}

// TestStore_PruneOlderThan_ActivityLog_NotExpired verifies that a fresh
// activity_log row is NOT deleted on Postgres.
func TestStore_PruneOlderThan_ActivityLog_NotExpired(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	if err := store.LogActivity(ctx, "actor", "pg_fresh_action", nil, ""); err != nil {
		t.Fatalf("LogActivity: %v", err)
	}
	backdatePgActivityLog(t, pool, "pg_fresh_action", time.Now().Add(-10*24*time.Hour))

	cutoff := time.Now().Add(-365 * 24 * time.Hour)
	if _, err := store.PruneOlderThan(ctx, cutoff); err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if got := countPgActivityLogRows(t, pool, "pg_fresh_action"); got != 1 {
		t.Errorf("fresh row was pruned: count = %d, want 1", got)
	}
}

// TestStore_PruneOlderThan_ActivityLog_Boundary verifies the cutoff
// comparison is strict-less-than on Postgres: a row exactly at the cutoff
// survives, a row 1 second before the cutoff is deleted.
func TestStore_PruneOlderThan_ActivityLog_Boundary(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	cutoff := time.Now().Add(-365 * 24 * time.Hour)

	if err := store.LogActivity(ctx, "actor", "pg_at_cutoff", nil, ""); err != nil {
		t.Fatalf("LogActivity (pg_at_cutoff): %v", err)
	}
	backdatePgActivityLog(t, pool, "pg_at_cutoff", cutoff)

	if err := store.LogActivity(ctx, "actor", "pg_just_before_cutoff", nil, ""); err != nil {
		t.Fatalf("LogActivity (pg_just_before_cutoff): %v", err)
	}
	backdatePgActivityLog(t, pool, "pg_just_before_cutoff", cutoff.Add(-1*time.Second))

	if _, err := store.PruneOlderThan(ctx, cutoff); err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if got := countPgActivityLogRows(t, pool, "pg_at_cutoff"); got != 1 {
		t.Errorf("row exactly at cutoff was pruned: count = %d, want 1 (survive)", got)
	}
	if got := countPgActivityLogRows(t, pool, "pg_just_before_cutoff"); got != 0 {
		t.Errorf("row just before cutoff survived: count = %d, want 0 (pruned)", got)
	}
}

// TestGTDStore_PG_GetTaskByID exercises GetTaskByID on Postgres:
// found, not found (ErrNotFound), and wrong workspace (ErrNotFound).
// Uses testcontainers (Docker required); skipped with -short.
func TestGTDStore_PG_GetTaskByID(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		created, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "pg fetch me", Priority: 2})
		if err != nil {
			t.Fatalf("CreateTask: %v", err)
		}

		got, err := store.GetTaskByID(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetTaskByID: %v", err)
		}
		if got.ID != created.ID {
			t.Errorf("ID mismatch: got %s, want %s", got.ID, created.ID)
		}
		if got.Title != "pg fetch me" {
			t.Errorf("Title mismatch: got %q, want %q", got.Title, "pg fetch me")
		}
	})

	t.Run("not found returns ErrNotFound", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)

		_, err := store.GetTaskByID(context.Background(), uuid.New())
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected gtd.ErrNotFound for unknown ID, got %v", err)
		}
	})

	t.Run("wrong workspace returns ErrNotFound", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsA := uuid.New()
		wsB := uuid.New()
		storeA := newPgGTDStore(pool, &wsA)
		storeB := newPgGTDStore(pool, &wsB)
		ctx := context.Background()

		created, err := storeA.CreateTask(ctx, gtd.CreateTaskParams{Title: "ws-a task", Priority: 3})
		if err != nil {
			t.Fatalf("CreateTask in workspace A: %v", err)
		}

		// Workspace B must not see workspace A's task.
		_, err = storeB.GetTaskByID(ctx, created.ID)
		if !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("expected gtd.ErrNotFound from wrong workspace, got %v", err)
		}
	})
}

// pgSeedRepoName is the fixture value used across the P6-F2 repo_name
// subtests below. Hoisted to a const (rather than repeating the literal) to
// keep goconst quiet on top of the file's pre-existing "wayneblacktea"
// literals from TestStore_ProjectsByRepoName_PG / TestMigration000039.
const pgSeedRepoName = "wayneblacktea"

// TestGTDStore_PG_CreateProject_RepoName pins the review-round-2 finding:
// CreateProject's own RETURNING/Scan must carry repo_name, not just a
// subsequent re-read (GetProjectByID / ProjectsByRepoName). The MCP
// handle_create_project response serializes CreateProject's return value
// directly (internal/mcp/tools_gtd.go handleCreateProject → jsonText), so a
// gap here means callers see repo_name:null immediately after creation even
// though the column persisted correctly.
func TestGTDStore_PG_CreateProject_RepoName(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	t.Run("repo_name provided → CreateProject's own return value carries it", func(t *testing.T) {
		p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "pg-create-repo-" + wsID.String()[:8], Title: "Original", Area: "engineering",
			RepoName: pgSeedRepoName,
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		assertRepoNameValue(t, "CreateProject direct return", p.RepoName, true, pgSeedRepoName)
	})

	t.Run("repo_name omitted → CreateProject's own return value is NULL, not error", func(t *testing.T) {
		p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "pg-create-norepo-" + wsID.String()[:8], Title: "Original", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		assertRepoNameValue(t, "CreateProject direct return (no repo)", p.RepoName, false, "")
	})
}

// TestGTDStore_PG_ProjectsByRepoName_ScanIncludesRepoName pins the sibling
// review-round-2 finding: ProjectsByRepoName's SELECT/Scan must carry
// repo_name on the returned rows themselves (this query filters BY
// repo_name, so every returned row must echo it back consistently with
// CreateProject / UpdateProject / GetProjectByID).
func TestGTDStore_PG_ProjectsByRepoName_ScanIncludesRepoName(t *testing.T) {
	pool := openTestPgPool(t)
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)
	ctx := context.Background()

	repoName := "pg-scan-repo-" + wsID.String()[:8]
	p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "pg-scan-project-" + wsID.String()[:8], Title: "Original", Area: "engineering",
		RepoName: repoName,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := store.ProjectsByRepoName(ctx, repoName)
	if err != nil {
		t.Fatalf("ProjectsByRepoName: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 project, got %d (%+v)", len(got), got)
	}
	if got[0].ID != p.ID {
		t.Fatalf("expected project %s, got %s", p.ID, got[0].ID)
	}
	assertRepoNameValue(t, "ProjectsByRepoName scan", got[0].RepoName, true, repoName)
}

// assertRepoNameValue checks a pgtype.Text repo_name against an expected
// (valid, value) pair. Extracted so the P6-F2 subtests below stay under the
// gocyclo budget — each subtest calls this once instead of inlining an
// `if !x.Valid || x.String != want` branch.
func assertRepoNameValue(t *testing.T, label string, got pgtype.Text, wantValid bool, wantValue string) {
	t.Helper()
	if got.Valid != wantValid {
		t.Errorf("%s: repo_name.Valid = %v, want %v (got %+v)", label, got.Valid, wantValid, got)
		return
	}
	if wantValid && got.String != wantValue {
		t.Errorf("%s: repo_name = %q, want %q", label, got.String, wantValue)
	}
}

// assertPgProjectRepoNameFreshRead re-reads projectID via GetProjectByID and
// asserts its repo_name matches what UpdateProject returned — pins the P6-F2
// acceptance criterion that the update response shape equals a subsequent
// fresh read (list_projects/get_project).
func assertPgProjectRepoNameFreshRead(t *testing.T, ctx context.Context, store *gtd.Store, projectID uuid.UUID, updated pgtype.Text) {
	t.Helper()
	fresh, err := store.GetProjectByID(ctx, projectID)
	if err != nil {
		t.Fatalf("GetProjectByID: %v", err)
	}
	if fresh.RepoName != updated {
		t.Errorf("UpdateProject response repo_name %+v does not match fresh read %+v", updated, fresh.RepoName)
	}
}

// TestGTDStore_PG_UpdateProject_RepoName pins P6-F2 on real Postgres
// (testcontainers): UpdateProject's RETURNING/Scan branches MUST carry
// repo_name so the MCP response shape matches a subsequent fresh read
// (GetProjectByID / list_projects), for all three RepoName pointer states.
// Mirrors TestGTDStore_UpdateProject's repo_name subtests in
// storage/sqlite/gtd_test.go (dual-backend integration parity).
func TestGTDStore_PG_UpdateProject_RepoName(t *testing.T) {
	t.Run("repo_name omitted (nil pointer) → preserves existing value", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "pg-repo-preserve-" + wsID.String()[:8], Title: "Original", Area: "engineering",
			RepoName: pgSeedRepoName,
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		updated, err := store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:  "Updated Title",
			Status: gtd.ProjectStatusActive,
			// RepoName intentionally nil (omitted) — must preserve pgSeedRepoName.
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertRepoNameValue(t, "omitted", updated.RepoName, true, pgSeedRepoName)
		assertPgProjectRepoNameFreshRead(t, ctx, store, p.ID, updated.RepoName)
	})

	t.Run("repo_name explicit non-empty → persists and returns new value", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "pg-repo-set-" + wsID.String()[:8], Title: "Original", Area: "engineering",
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		newRepo := "food-photo-log"
		updated, err := store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:    "Updated Title",
			Status:   gtd.ProjectStatusActive,
			RepoName: &newRepo,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertRepoNameValue(t, "explicit non-empty", updated.RepoName, true, newRepo)
		assertPgProjectRepoNameFreshRead(t, ctx, store, p.ID, updated.RepoName)
	})

	t.Run("repo_name explicit empty string → clears to NULL and returns invalid", func(t *testing.T) {
		pool := openTestPgPool(t)
		wsID := uuid.New()
		store := newPgGTDStore(pool, &wsID)
		ctx := context.Background()

		p, err := store.CreateProject(ctx, gtd.CreateProjectParams{
			Name: "pg-repo-clear-" + wsID.String()[:8], Title: "Original", Area: "engineering",
			RepoName: pgSeedRepoName,
		})
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}

		empty := ""
		updated, err := store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			Title:    "Updated Title",
			Status:   gtd.ProjectStatusActive,
			RepoName: &empty,
		})
		if err != nil {
			t.Fatalf("UpdateProject: %v", err)
		}
		assertRepoNameValue(t, "explicit empty", updated.RepoName, false, "")
		assertPgProjectRepoNameFreshRead(t, ctx, store, p.ID, updated.RepoName)
	})
}
