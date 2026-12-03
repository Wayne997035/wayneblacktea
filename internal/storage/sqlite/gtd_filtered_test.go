package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// openFileStore opens a GTDStore backed by an on-disk SQLite file (as opposed
// to openMem's isolated :memory: instance) so multiple workspace-scoped
// stores can share one physical database. This is required to prove the
// workspace_id predicate in gtd.go's TasksFiltered actually filters rows —
// two separate :memory: DBs would still appear isolated even if the
// predicate were deleted, since the physical separation alone would mask a
// missing/broken workspace filter.
func openFileStore(t *testing.T, path, workspaceID string) *sqlite.GTDStore {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, context.Background(), path, workspaceID) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewGTDStore(d)
}

// seedSQLiteTask creates a task in the GTDStore with an optional due_date and
// status. status "" is treated as "pending" (the default).
func seedSQLiteTask(t *testing.T, s *sqlite.GTDStore, due *time.Time, status string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	task, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title:   "sqlite-task-" + uuid.NewString()[:8],
		DueDate: due,
		// Assignee always set: some callers transition to in_progress below,
		// which requires an owner (P6.7 domain-layer gate).
		Assignee: "claude",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if status != "" && status != taskStatusPending {
		if _, err := s.UpdateTaskStatus(ctx, task.ID, gtd.TaskStatus(status)); err != nil {
			t.Fatalf("UpdateTaskStatus %q: %v", status, err)
		}
	}
	return task.ID
}

// TestSQLiteStore_TasksFiltered_ActiveDefault verifies that empty status ("") and
// "active" both return pending + in_progress tasks and omit completed/cancelled.
func TestSQLiteStore_TasksFiltered_ActiveDefault(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	pendingID := seedSQLiteTask(t, s, &due, "pending")
	inProgID := seedSQLiteTask(t, s, &due, "in_progress")
	_ = seedSQLiteTask(t, s, &due, "completed")
	_ = seedSQLiteTask(t, s, &due, "cancelled")

	for _, status := range []string{"", "active"} {
		t.Run("status="+status, func(t *testing.T) {
			tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: status, Limit: 50})
			if err != nil {
				t.Fatalf("TasksFiltered: %v", err)
			}
			found := make(map[uuid.UUID]bool)
			for _, tk := range tasks {
				found[tk.ID] = true
				if tk.Status != taskStatusPending && tk.Status != "in_progress" {
					t.Errorf("active filter returned task with status %q", tk.Status)
				}
			}
			if !found[pendingID] {
				t.Errorf("pending task %s not returned", pendingID)
			}
			if !found[inProgID] {
				t.Errorf("in_progress task %s not returned", inProgID)
			}
		})
	}
}

// TestSQLiteStore_TasksFiltered_StatusCompleted returns only completed tasks.
func TestSQLiteStore_TasksFiltered_StatusCompleted(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	completedID := seedSQLiteTask(t, s, &due, "completed")
	_ = seedSQLiteTask(t, s, &due, "") // pending — must not appear

	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: "completed", Limit: 50})
	if err != nil {
		t.Fatalf("TasksFiltered(completed): %v", err)
	}
	found := false
	for _, tk := range tasks {
		if tk.Status != taskStatusCompleted {
			t.Errorf("status=completed returned task with status %q", tk.Status)
		}
		if tk.ID == completedID {
			found = true
		}
	}
	if !found {
		t.Errorf("completed task %s not returned", completedID)
	}
}

// TestSQLiteStore_TasksFiltered_StatusCancelled returns only cancelled tasks.
func TestSQLiteStore_TasksFiltered_StatusCancelled(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	cancelledID := seedSQLiteTask(t, s, &due, "cancelled")
	_ = seedSQLiteTask(t, s, &due, "")

	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: "cancelled", Limit: 50})
	if err != nil {
		t.Fatalf("TasksFiltered(cancelled): %v", err)
	}
	found := false
	for _, tk := range tasks {
		if tk.Status != "cancelled" {
			t.Errorf("status=cancelled returned task with status %q", tk.Status)
		}
		if tk.ID == cancelledID {
			found = true
		}
	}
	if !found {
		t.Errorf("cancelled task %s not returned", cancelledID)
	}
}

// TestSQLiteStore_TasksFiltered_StatusAll returns open and terminal tasks.
func TestSQLiteStore_TasksFiltered_StatusAll(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	pendingID := seedSQLiteTask(t, s, &due, "")
	completedID := seedSQLiteTask(t, s, &due, "completed")
	cancelledID := seedSQLiteTask(t, s, &due, "cancelled")

	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: "all", Limit: 50})
	if err != nil {
		t.Fatalf("TasksFiltered(all): %v", err)
	}
	found := make(map[uuid.UUID]bool)
	for _, tk := range tasks {
		found[tk.ID] = true
	}
	for _, id := range []uuid.UUID{pendingID, completedID, cancelledID} {
		if !found[id] {
			t.Errorf("status=all did not return task %s", id)
		}
	}
}

// TestSQLiteStore_TasksFiltered_Pagination verifies Limit and Offset work.
func TestSQLiteStore_TasksFiltered_Pagination(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	for i := 0; i < 5; i++ {
		seedSQLiteTask(t, s, &due, "")
	}

	page1, err := s.TasksFiltered(ctx, gtd.TaskFilter{Limit: 3, Offset: 0})
	if err != nil {
		t.Fatalf("TasksFiltered page1: %v", err)
	}
	if len(page1) != 3 {
		t.Errorf("page1: got %d rows, want 3", len(page1))
	}

	page2, err := s.TasksFiltered(ctx, gtd.TaskFilter{Limit: 3, Offset: 3})
	if err != nil {
		t.Fatalf("TasksFiltered page2: %v", err)
	}
	if len(page2) != 2 {
		t.Errorf("page2: got %d rows, want 2", len(page2))
	}

	page3, err := s.TasksFiltered(ctx, gtd.TaskFilter{Limit: 3, Offset: 100})
	if err != nil {
		t.Fatalf("TasksFiltered page3 (past end): %v", err)
	}
	if len(page3) != 0 {
		t.Errorf("page3 past end: got %d rows, want 0", len(page3))
	}
}

// TestSQLiteStore_TasksFiltered_ProjectIDFilter verifies project-scoped queries.
func TestSQLiteStore_TasksFiltered_ProjectIDFilter(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, gtd.CreateProjectParams{
		Name:  "proj-" + uuid.NewString()[:8],
		Title: "Filter Test Project",
		Area:  "eng",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	due := time.Now().Add(24 * time.Hour)
	projTask, err := s.CreateTask(ctx, gtd.CreateTaskParams{
		Title:     "project task",
		ProjectID: &proj.ID,
		DueDate:   &due,
	})
	if err != nil {
		t.Fatalf("CreateTask (project): %v", err)
	}
	_ = seedSQLiteTask(t, s, &due, "") // unscoped task — must not appear

	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{ProjectID: &proj.ID, Limit: 50})
	if err != nil {
		t.Fatalf("TasksFiltered(project_id): %v", err)
	}
	if len(tasks) != 1 {
		t.Errorf("expected 1 task for project, got %d", len(tasks))
	}
	if len(tasks) > 0 && tasks[0].ID != projTask.ID {
		t.Errorf("wrong task: got %s, want %s", tasks[0].ID, projTask.ID)
	}
}

// TestSQLiteStore_TasksFiltered_WorkspaceScoping verifies that tasks from a
// different workspace are not returned, using ONE shared on-disk SQLite file
// opened by two workspace-scoped stores. This is a real regression guard: if
// the workspace_id predicate in gtd.go's TasksFiltered were deleted, both
// stores would read from the same physical rows and this test would start
// failing (unlike a two-separate-:memory:-DBs setup, which would still pass
// vacuously because the DBs never share any rows regardless of the
// predicate).
func TestSQLiteStore_TasksFiltered_WorkspaceScoping(t *testing.T) {
	t.Parallel() // [F0925-10]
	wsA := uuid.NewString()
	wsB := uuid.NewString()
	sharedPath := filepath.Join(t.TempDir(), "shared.db")
	storeA := openFileStore(t, sharedPath, wsA)
	storeB := openFileStore(t, sharedPath, wsB)
	ctx := context.Background()

	due := time.Now().Add(24 * time.Hour)
	wsBTaskID := seedSQLiteTask(t, storeB, &due, "")

	tasks, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered (wsA): %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == wsBTaskID {
			t.Errorf("workspace-A store returned workspace-B task %s", wsBTaskID)
		}
	}

	// Own-workspace visibility regression guard: a task seeded via storeA on
	// the same shared physical file MUST still be returned when queried via
	// storeA — proves the predicate is a real "not other workspace" filter,
	// not an over-broad exclusion that hides everything.
	wsATaskID := seedSQLiteTask(t, storeA, &due, "")
	tasksA, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered (wsA, own task): %v", err)
	}
	found := false
	for _, tk := range tasksA {
		if tk.ID == wsATaskID {
			found = true
		}
	}
	if !found {
		t.Errorf("workspace-A store did not return its own task %s", wsATaskID)
	}
}

// TestSQLiteStore_TasksFiltered_WorkspaceScoping_StatusAll verifies the
// "all" branch of TasksFiltered (gtd.go's own separate workspace_id
// predicate for Status: "all") also enforces workspace isolation. This
// exercises a different SQL branch than
// TestSQLiteStore_TasksFiltered_WorkspaceScoping, which only queries with the
// zero-value filter (Status: "") and therefore only proves the ""/"active"
// branch's predicate — a mutation to the "all" branch's predicate would not
// be caught by that test alone.
func TestSQLiteStore_TasksFiltered_WorkspaceScoping_StatusAll(t *testing.T) {
	t.Parallel() // [F0925-10]
	wsA := uuid.NewString()
	wsB := uuid.NewString()
	sharedPath := filepath.Join(t.TempDir(), "shared-all.db")
	storeA := openFileStore(t, sharedPath, wsA)
	storeB := openFileStore(t, sharedPath, wsB)
	ctx := context.Background()

	due := time.Now().Add(24 * time.Hour)
	wsBTaskID := seedSQLiteTask(t, storeB, &due, taskStatusCompleted)

	tasks, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Status: "all", Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered(all, wsA): %v", err)
	}
	for _, tk := range tasks {
		if tk.ID == wsBTaskID {
			t.Errorf("workspace-A store with status=all returned workspace-B task %s", wsBTaskID)
		}
	}

	// Own-workspace visibility regression guard: a task seeded via storeA on
	// the same shared physical file MUST still be returned for status=all —
	// proves the predicate filters by workspace, not by hiding everything.
	wsATaskID := seedSQLiteTask(t, storeA, &due, "")
	tasksA, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Status: "all", Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered(all, wsA, own task): %v", err)
	}
	found := false
	for _, tk := range tasksA {
		if tk.ID == wsATaskID {
			found = true
		}
	}
	if !found {
		t.Errorf("workspace-A store with status=all did not return its own task %s", wsATaskID)
	}
}

// TestSQLiteStore_TasksFiltered_WorkspaceScoping_CustomStatus verifies the
// default/exact-match branch of TasksFiltered (any Status value other than
// ""/"active"/"all", e.g. "completed") also enforces workspace isolation.
// This exercises the third SQL branch in gtd.go's TasksFiltered, which has
// its own separate workspace_id predicate not covered by the other two
// workspace-scoping tests.
func TestSQLiteStore_TasksFiltered_WorkspaceScoping_CustomStatus(t *testing.T) {
	t.Parallel() // [F0925-10]
	wsA := uuid.NewString()
	wsB := uuid.NewString()
	sharedPath := filepath.Join(t.TempDir(), "shared-custom.db")
	storeA := openFileStore(t, sharedPath, wsA)
	storeB := openFileStore(t, sharedPath, wsB)
	ctx := context.Background()

	due := time.Now().Add(24 * time.Hour)
	const customStatus = taskStatusCompleted
	wsBTaskID := seedSQLiteTask(t, storeB, &due, customStatus)

	tasks, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Status: customStatus, Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered(%s, wsA): %v", customStatus, err)
	}
	for _, tk := range tasks {
		if tk.ID == wsBTaskID {
			t.Errorf("workspace-A store with status=%s returned workspace-B task %s", customStatus, wsBTaskID)
		}
	}

	// Own-workspace visibility regression guard: a task seeded via storeA
	// with the same custom status on the shared file MUST still be returned.
	wsATaskID := seedSQLiteTask(t, storeA, &due, customStatus)
	tasksA, err := storeA.TasksFiltered(ctx, gtd.TaskFilter{Status: customStatus, Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered(%s, wsA, own task): %v", customStatus, err)
	}
	found := false
	for _, tk := range tasksA {
		if tk.ID == wsATaskID {
			found = true
		}
	}
	if !found {
		t.Errorf("workspace-A store with status=%s did not return its own task %s", customStatus, wsATaskID)
	}
}

// TestSQLiteStore_TasksFiltered_EmptyDB_NoError verifies that querying an empty
// database returns an empty result (not nil error, not panic).
func TestSQLiteStore_TasksFiltered_EmptyDB_NoError(t *testing.T) {
	t.Parallel() // [F0925-10]
	s := openMem(t, "")
	ctx := context.Background()

	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Limit: 50})
	if err != nil {
		t.Fatalf("TasksFiltered on empty DB: %v", err)
	}
	// nil or empty slice are both acceptable.
	if len(tasks) != 0 {
		t.Errorf("empty DB should return 0 tasks, got %d", len(tasks))
	}
}

// openMemWithDB is like openMem but also returns the raw *sqlite.DB handle so
// tests can rewrite updated_at directly (bypassing the store API, which has
// no "set completion time" method).
func openMemWithDB(t *testing.T, workspaceID string) (*sqlite.GTDStore, *sqlite.DB) {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", workspaceID) // [F0925-09] semantics-preserving template helper
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return sqlite.NewGTDStore(d), d
}

// setSQLiteTaskUpdatedAt directly rewrites a task's updated_at column,
// matching the RFC3339 TEXT layout internal/storage/sqlite/gtd.go stores
// timestamps in.
func setSQLiteTaskUpdatedAt(t *testing.T, d *sqlite.DB, id uuid.UUID, when time.Time) {
	t.Helper()
	ts := when.UTC().Format("2006-01-02T15:04:05.000Z07:00")
	if err := d.ExecContext(context.Background(), "UPDATE tasks SET updated_at = ? WHERE id = ?", ts, id.String()); err != nil {
		t.Fatalf("setSQLiteTaskUpdatedAt: %v", err)
	}
}

// TestSQLiteStore_TasksFiltered_UpdatedSince verifies the UpdatedSince filter
// excludes rows updated before the cutoff and includes rows updated at/after
// it. Regression coverage for wbt-2.0 review round2 F2.
func TestSQLiteStore_TasksFiltered_UpdatedSince(t *testing.T) {
	t.Parallel() // [F0925-10]
	s, d := openMemWithDB(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	oldID := seedSQLiteTask(t, s, &due, "completed")
	recentID := seedSQLiteTask(t, s, &due, "completed")
	setSQLiteTaskUpdatedAt(t, d, oldID, time.Now().Add(-30*24*time.Hour))
	setSQLiteTaskUpdatedAt(t, d, recentID, time.Now().Add(-2*24*time.Hour))

	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: "completed", Limit: 50, UpdatedSince: &cutoff})
	if err != nil {
		t.Fatalf("TasksFiltered: %v", err)
	}
	found := make(map[uuid.UUID]bool)
	for _, tk := range tasks {
		found[tk.ID] = true
	}
	if found[oldID] {
		t.Errorf("task updated 30 days ago must be excluded by UpdatedSince cutoff, but was returned")
	}
	if !found[recentID] {
		t.Errorf("task updated 2 days ago must be included (inside the cutoff window), was not returned")
	}
}

// TestSQLiteStore_TasksFiltered_UpdatedSince_SurvivesLimitCap is the direct
// regression test for wbt-2.0 review round2 F2: seed more completed tasks
// than Limit, all updated before the cutoff except one updated after it.
// Without UpdatedSince pushed into the WHERE clause, ORDER BY priority ASC,
// created_at ASC would surface the old tasks first and the LIMIT would cut
// off before ever reaching the one recently-updated task.
func TestSQLiteStore_TasksFiltered_UpdatedSince_SurvivesLimitCap(t *testing.T) {
	t.Parallel() // [F0925-10]
	s, d := openMemWithDB(t, "")
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)

	const limit = 5
	for range limit + 2 {
		id := seedSQLiteTask(t, s, &due, "completed")
		setSQLiteTaskUpdatedAt(t, d, id, time.Now().Add(-30*24*time.Hour))
	}
	recentID := seedSQLiteTask(t, s, &due, "completed")
	setSQLiteTaskUpdatedAt(t, d, recentID, time.Now().Add(-2*24*time.Hour))

	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	tasks, err := s.TasksFiltered(ctx, gtd.TaskFilter{Status: "completed", Limit: limit, UpdatedSince: &cutoff})
	if err != nil {
		t.Fatalf("TasksFiltered: %v", err)
	}
	found := false
	for _, tk := range tasks {
		if tk.ID == recentID {
			found = true
		}
	}
	if !found {
		t.Errorf("recently-updated task %s must survive the Limit cap once UpdatedSince filters at the DB level; got %d tasks",
			recentID, len(tasks))
	}
}
