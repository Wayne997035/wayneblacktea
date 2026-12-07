package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// GTD:850ae3c8 (decisions 42737ab9, 278cb935, 31afd624): tasks.completed_at is
// written by every completion path, preserved by re-completion and by edits,
// cleared when a task leaves "completed", and read by the weekly counts, the
// recent-completed order and the CompletedSince filter.

const sqliteTSLayout = "2006-01-02T15:04:05.000Z07:00"

type completedAtEnv struct {
	gtd *sqlite.GTDStore
	ws  *sqlite.WorkSessionStore
	d   *sqlite.DB
}

func newCompletedAtEnv(t *testing.T) completedAtEnv {
	t.Helper()
	d, err := sqlite.OpenTemplated(t, context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return completedAtEnv{gtd: sqlite.NewGTDStore(d), ws: sqlite.NewWorkSessionStore(d), d: d}
}

// newTask creates a pending task with an assignee (so in_progress targets are
// legal).
func (e completedAtEnv) newTask(t *testing.T, title string) uuid.UUID {
	t.Helper()
	task, err := e.gtd.CreateTask(context.Background(), gtd.CreateTaskParams{Title: title, Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

func (e completedAtEnv) get(t *testing.T, id uuid.UUID) *db.Task {
	t.Helper()
	got, err := e.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	return got
}

func (e completedAtEnv) setCompletedAt(t *testing.T, id uuid.UUID, when time.Time) {
	t.Helper()
	if err := e.d.ExecContext(context.Background(), "UPDATE tasks SET completed_at = ?1 WHERE id = ?2",
		when.UTC().Format(sqliteTSLayout), id.String()); err != nil {
		t.Fatalf("setCompletedAt: %v", err)
	}
}

// completionPaths maps every SQLite path that can set a task to completed.
func (e completedAtEnv) completionPaths() []struct {
	name string
	run  func(t *testing.T, id uuid.UUID)
} {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("completion path: %v", err)
		}
	}
	return []struct {
		name string
		run  func(t *testing.T, id uuid.UUID)
	}{
		{"complete_task", func(t *testing.T, id uuid.UUID) { _, err := e.gtd.CompleteTask(ctx, id, nil); must(t, err) }},
		{"reconcile", func(t *testing.T, id uuid.UUID) {
			applied, err := e.gtd.BatchCompleteTasksByPRMatch(ctx, []gtd.Match{{
				TaskID: id, Reason: gtd.MatchReasonBranchNameExact,
				PRUrl: "https://github.com/o/r/pull/1", PRHeadRef: "feature/x", MergedAt: time.Now().UTC(),
			}})
			must(t, err)
			if !applied[id] {
				t.Fatalf("reconcile did not apply to task %s", id)
			}
		}},
		{"batch_mark_completed", func(t *testing.T, id uuid.UUID) {
			sess, err := e.ws.Create(ctx, worksession.CreateParams{
				WorkspaceID: uuid.New(), RepoName: "repo", Title: "s", Goal: "g", Source: "manual", TaskIDs: []uuid.UUID{id},
			})
			must(t, err)
			_, _, err = e.ws.Finish(ctx, worksession.FinishParams{
				SessionID: sess.ID, Summary: "done", CompletedTaskIDs: []uuid.UUID{id},
			})
			must(t, err)
		}},
		{"update_task_status", func(t *testing.T, id uuid.UUID) {
			_, err := e.gtd.UpdateTaskStatus(ctx, id, gtd.TaskStatusCompleted)
			must(t, err)
		}},
		{"update_task_status_guarded", func(t *testing.T, id uuid.UUID) {
			cur := e.get(t, id).Status
			_, err := e.gtd.UpdateTaskStatusGuarded(ctx, id, gtd.TaskStatusCompleted, gtd.TaskStatus(cur))
			must(t, err)
		}},
		{"update_task", func(t *testing.T, id uuid.UUID) {
			st := taskStatusCompleted
			_, err := e.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Status: &st})
			must(t, err)
		}},
	}
}

//nolint:gocyclo // table-driven: one subtest per completion path with a shared assertion
func TestSQLiteStore_CompletedAt_SetByEveryCompletionPath(t *testing.T) {
	t.Parallel()
	for _, p := range newCompletedAtEnv(t).completionPaths() {
		t.Run(p.name, func(t *testing.T) {
			// [F1203-76]
			e := newCompletedAtEnv(t)
			var run func(*testing.T, uuid.UUID)
			for _, q := range e.completionPaths() {
				if q.name == p.name {
					run = q.run
				}
			}
			id := e.newTask(t, "path "+p.name)
			before := time.Now().UTC().Truncate(time.Millisecond)
			run(t, id)
			after := time.Now().UTC().Add(time.Millisecond)
			got := e.get(t, id)
			if got.Status != taskStatusCompleted {
				t.Fatalf("status = %q, want completed", got.Status)
			}
			if !got.CompletedAt.Valid {
				t.Fatalf("completed_at is NULL after %s", p.name)
			}
			if got.CompletedAt.Time.Before(before) || got.CompletedAt.Time.After(after) {
				t.Errorf("completed_at = %s, want within [%s, %s]", got.CompletedAt.Time, before, after)
			}
		})
	}

	// re_complete_keeps_original: completing an already completed task (e.g.
	// complete_task to add an artifact) must keep the original completed_at.
	for _, name := range []string{"complete_task", "update_task_status", "update_task_status_guarded", "update_task"} {
		t.Run("re_complete_keeps_original/"+name, func(t *testing.T) {
			// [F1203-76]
			e := newCompletedAtEnv(t)
			var run func(*testing.T, uuid.UUID)
			for _, q := range e.completionPaths() {
				if q.name == name {
					run = q.run
				}
			}
			id := e.newTask(t, "re-complete "+name)
			run(t, id)
			c1 := e.get(t, id).CompletedAt
			if !c1.Valid {
				t.Fatal("first completion left completed_at NULL")
			}
			time.Sleep(1100 * time.Millisecond)
			if name == "complete_task" {
				art := "x"
				if _, err := e.gtd.CompleteTask(context.Background(), id, &art); err != nil {
					t.Fatalf("re-complete: %v", err)
				}
				if got := e.get(t, id); !got.Artifact.Valid || got.Artifact.String != "x" {
					t.Fatalf("artifact = %+v, want x (the re-complete must still apply)", got.Artifact)
				}
			} else {
				run(t, id)
			}
			c2 := e.get(t, id).CompletedAt
			if !c2.Valid || !c2.Time.Equal(c1.Time) {
				t.Errorf("completed_at after re-complete = %v, want original %v", c2, c1)
			}
		})
	}
}

//nolint:gocyclo // one subtest per leave-completed path and target status; splitting detaches checks from their seeded task
func TestSQLiteStore_CompletedAt_ClearedWhenLeavingCompleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type leave func(e completedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error
	paths := map[string]leave{
		"update_task_status": func(e completedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
			_, err := e.gtd.UpdateTaskStatus(ctx, id, target)
			return err
		},
		"update_task_status_guarded": func(e completedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
			_, err := e.gtd.UpdateTaskStatusGuarded(ctx, id, target, from)
			return err
		},
		"update_task": func(e completedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
			st := string(target)
			_, err := e.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Status: &st})
			return err
		},
	}
	targets := []gtd.TaskStatus{gtd.TaskStatusPending, gtd.TaskStatusInProgress, gtd.TaskStatusCancelled}
	for name, fn := range paths {
		for _, target := range targets {
			t.Run(name+"/"+string(target), func(t *testing.T) {
				// [F1203-77]
				e := newCompletedAtEnv(t)
				id := e.newTask(t, "leave "+name)
				if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
					t.Fatalf("CompleteTask: %v", err)
				}
				c1 := e.get(t, id).CompletedAt
				if !c1.Valid {
					t.Fatal("completion left completed_at NULL")
				}
				if err := fn(e, id, gtd.TaskStatusCompleted, target); err != nil {
					t.Fatalf("leave completed -> %s: %v", target, err)
				}
				left := e.get(t, id)
				if left.Status != string(target) {
					t.Fatalf("status = %q, want %q", left.Status, target)
				}
				if left.CompletedAt.Valid {
					t.Errorf("completed_at = %v after leaving completed, want NULL", left.CompletedAt.Time)
				}
				time.Sleep(5 * time.Millisecond)
				if err := fn(e, id, target, gtd.TaskStatusCompleted); err != nil {
					t.Fatalf("complete again: %v", err)
				}
				c2 := e.get(t, id).CompletedAt
				if !c2.Valid || c2.Time.Before(c1.Time) {
					t.Errorf("re-completed completed_at = %v, want a value >= %v", c2, c1)
				}
			})
		}
	}

	t.Run("begin_task", func(t *testing.T) {
		// [F1203-77]
		e := newCompletedAtEnv(t)
		id := e.newTask(t, "begin from completed")
		if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}
		if !e.get(t, id).CompletedAt.Valid {
			t.Fatal("completion left completed_at NULL")
		}
		if _, err := e.gtd.BeginTask(ctx, id); err != nil {
			t.Fatalf("BeginTask: %v", err)
		}
		got := e.get(t, id)
		if got.Status != statusInProgress {
			t.Fatalf("status = %q, want in_progress", got.Status)
		}
		if got.CompletedAt.Valid {
			t.Errorf("completed_at = %v after BeginTask, want NULL", got.CompletedAt.Time)
		}
	})
}

func TestSQLiteStore_UpdateTask_KeepsCompletedAt(t *testing.T) {
	t.Parallel()
	// [F1203-78]
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	id := e.newTask(t, "edit me")
	if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	c1 := e.get(t, id).CompletedAt
	if !c1.Valid {
		t.Fatal("completion left completed_at NULL")
	}
	time.Sleep(1100 * time.Millisecond)
	title := "edited title"
	if _, err := e.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Title: &title}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	got := e.get(t, id)
	if !got.CompletedAt.Valid || !got.CompletedAt.Time.Equal(c1.Time) {
		t.Errorf("completed_at = %v after an edit, want unchanged %v", got.CompletedAt, c1)
	}
	if !got.UpdatedAt.Time.After(c1.Time) {
		t.Errorf("updated_at = %v, want after %v (the edit must really have happened)", got.UpdatedAt.Time, c1.Time)
	}
}

func TestSQLiteImportTask_CopiesCompletedAt(t *testing.T) {
	t.Parallel()
	// [F1203-79]
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	when := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	mk := func(status string, completed pgtype.Timestamptz) uuid.UUID {
		id := uuid.New()
		err := e.gtd.ImportTask(ctx, db.Task{
			ID: id, Title: "imported", Status: status, Priority: 3,
			CreatedAt:   pgtype.Timestamptz{Time: when.Add(-time.Hour), Valid: true},
			UpdatedAt:   pgtype.Timestamptz{Time: when, Valid: true},
			CompletedAt: completed,
		})
		if err != nil {
			t.Fatalf("ImportTask: %v", err)
		}
		return id
	}
	completedAt := pgtype.Timestamptz{Time: when.Add(-30 * time.Minute), Valid: true}
	withID := mk(taskStatusCompleted, completedAt)
	if got := e.get(t, withID).CompletedAt; !got.Valid || !got.Time.Equal(completedAt.Time) {
		t.Errorf("completed_at = %v, want %v", got, completedAt.Time)
	}
	// [DB218-02] a completed row with no completed_at gets updated_at, the
	// 000091 backfill rule; a non-completed row never keeps one.
	withoutID := mk(taskStatusCompleted, pgtype.Timestamptz{})
	if got := e.get(t, withoutID).CompletedAt; !got.Valid || !got.Time.Equal(when) {
		t.Errorf("completed without completed_at: completed_at = %v, want updated_at %v", got, when)
	}
	pendingID := mk("pending", completedAt)
	if got := e.get(t, pendingID).CompletedAt; got.Valid {
		t.Errorf("pending with completed_at: completed_at = %v, want NULL", got.Time)
	}
}

func TestSQLiteStore_WeeklyProgress_EditedCompletedTaskNotCountedThisWeek(t *testing.T) {
	t.Parallel()
	// [F1203-80]
	ctx := context.Background()
	e := newCompletedAtEnv(t)

	a := e.newTask(t, "A completed last week")
	if _, err := e.gtd.CompleteTask(ctx, a, nil); err != nil {
		t.Fatalf("CompleteTask A: %v", err)
	}
	e.setCompletedAt(t, a, time.Now().UTC().Add(-14*24*time.Hour))
	title := "A edited now"
	if _, err := e.gtd.UpdateTask(ctx, a, gtd.UpdateTaskParams{Title: &title}); err != nil {
		t.Fatalf("UpdateTask A: %v", err)
	}
	completed, total, err := e.gtd.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 0 || total != 0 {
		t.Errorf("after editing last week's task: completed=%d total=%d, want 0 and 0", completed, total)
	}

	b := e.newTask(t, "B completed this week")
	if _, err := e.gtd.CompleteTask(ctx, b, nil); err != nil {
		t.Fatalf("CompleteTask B: %v", err)
	}
	completed, total, err = e.gtd.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 1 || total != 1 {
		t.Errorf("with B completed this week: completed=%d total=%d, want 1 and 1", completed, total)
	}
}

func TestSQLiteStore_WeeklyProgress_CompletedAfterWeekEndNotCounted(t *testing.T) {
	t.Parallel()
	// [F1203-80] decision 31afd624: a completion time after next Monday is not
	// "completed this week", and completed must never exceed total.
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	d := e.newTask(t, "D completed in the future")
	if _, err := e.gtd.CompleteTask(ctx, d, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	e.setCompletedAt(t, d, time.Now().UTC().Add(8*24*time.Hour))
	completed, total, err := e.gtd.WeeklyProgress(ctx)
	if err != nil {
		t.Fatalf("WeeklyProgress: %v", err)
	}
	if completed != 0 {
		t.Errorf("completed = %d, want 0 for a completion after next Monday", completed)
	}
	if completed > total {
		t.Errorf("completed=%d exceeds total=%d", completed, total)
	}
}

func TestSQLiteStore_RecentCompletedTasks_OrdersByCompletedAt(t *testing.T) {
	t.Parallel()
	// [F1203-80]
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	proj, err := e.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "recent-proj", Title: "R"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	mk := func(title string) uuid.UUID {
		task, cerr := e.gtd.CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &proj.ID, Title: title, Priority: 3})
		if cerr != nil {
			t.Fatalf("CreateTask: %v", cerr)
		}
		return task.ID
	}
	x, y := mk("X"), mk("Y")
	if _, err := e.gtd.CompleteTask(ctx, x, nil); err != nil {
		t.Fatalf("CompleteTask X: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := e.gtd.CompleteTask(ctx, y, nil); err != nil {
		t.Fatalf("CompleteTask Y: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	title := "X edited"
	if _, err := e.gtd.UpdateTask(ctx, x, gtd.UpdateTaskParams{Title: &title}); err != nil {
		t.Fatalf("UpdateTask X: %v", err)
	}
	got, err := e.gtd.RecentCompletedTasks(ctx, proj.ID, 10)
	if err != nil {
		t.Fatalf("RecentCompletedTasks: %v", err)
	}
	if len(got) != 2 || got[0].ID != y || got[1].ID != x {
		t.Fatalf("order = %v, want [Y, X] (completion order, not edit order)", ids(got))
	}
}

func ids(ts []db.Task) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func TestTasksFiltered_CompletedSince_SQLite(t *testing.T) {
	t.Parallel()
	// [F1203-81]
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	now := time.Now().UTC()
	old, recent := e.newTask(t, "completed 8 days ago"), e.newTask(t, "completed 1 day ago")
	for _, id := range []uuid.UUID{old, recent} {
		if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}
	}
	oldAt, recentAt := now.Add(-8*24*time.Hour), now.Add(-24*time.Hour)
	e.setCompletedAt(t, old, oldAt)
	e.setCompletedAt(t, recent, recentAt)

	cutoff := now.Add(-7 * 24 * time.Hour)
	got, err := e.gtd.TasksFiltered(ctx, gtd.TaskFilter{Status: taskStatusCompleted, Limit: 100, CompletedSince: &cutoff})
	if err != nil {
		t.Fatalf("TasksFiltered: %v", err)
	}
	if len(got) != 1 || got[0].ID != recent {
		t.Fatalf("filtered ids = %v, want only the task completed 1 day ago", ids(got))
	}
	if !got[0].CompletedAt.Valid {
		t.Fatal("returned row has CompletedAt.Valid == false")
	}
	if d := got[0].CompletedAt.Time.Sub(recentAt); d > time.Second || d < -time.Second {
		t.Errorf("CompletedAt = %v, want within 1s of %v", got[0].CompletedAt.Time, recentAt)
	}
}

// TestSQLiteStore_CompletedAt_SurvivesDeleteAndRestore: the soft-delete
// snapshot / restore column lists name every tasks column explicitly, so a
// column missing from either list silently becomes NULL after a restore. A
// completed task must come back with its original completed_at.
func TestSQLiteStore_CompletedAt_SurvivesDeleteAndRestore(t *testing.T) {
	t.Parallel()
	// [F1203-77]
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	proj, err := e.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "restore-proj", Title: "R"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := e.gtd.CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &proj.ID, Title: "done before delete", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := e.gtd.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	c1 := e.get(t, task.ID).CompletedAt
	if !c1.Valid {
		t.Fatal("completion left completed_at NULL")
	}
	if _, err := e.gtd.DeleteProject(ctx, proj.ID, "tester"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, restored, err := e.gtd.RestoreProject(ctx, proj.ID, "tester"); err != nil || restored != 1 {
		t.Fatalf("RestoreProject: restored=%d err=%v, want 1 task and no error", restored, err)
	}
	got := e.get(t, task.ID)
	if got.Status != taskStatusCompleted {
		t.Fatalf("status = %q after restore, want completed", got.Status)
	}
	if !got.CompletedAt.Valid || !got.CompletedAt.Time.Equal(c1.Time) {
		t.Errorf("completed_at after delete+restore = %v, want original %v", got.CompletedAt, c1)
	}
}

// A tombstone written before 000091 has no completed_at key; restoring it
// must still leave the completed row with completed_at set. [DB218-01]
func TestSQLiteStore_CompletedAt_RestoreOfPre91TombstoneBackfills(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newCompletedAtEnv(t)
	proj, err := e.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "pre91-proj", Title: "P"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := e.gtd.CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &proj.ID, Title: "done pre-91", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := e.gtd.CompleteTask(ctx, task.ID, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	if _, err := e.gtd.DeleteProject(ctx, proj.ID, "tester"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if err := e.d.ExecContext(ctx, `UPDATE deletion_tombstones
		SET payload = json_remove(payload, '$.completed_at') WHERE entity_kind = 'task'`); err != nil {
		t.Fatalf("strip completed_at from tombstone: %v", err)
	}
	if _, restored, err := e.gtd.RestoreProject(ctx, proj.ID, "tester"); err != nil || restored != 1 {
		t.Fatalf("RestoreProject: restored=%d err=%v, want 1 task and no error", restored, err)
	}
	got := e.get(t, task.ID)
	if got.Status != taskStatusCompleted {
		t.Fatalf("status = %q after restore, want completed", got.Status)
	}
	if !got.CompletedAt.Valid || !got.CompletedAt.Time.Equal(got.UpdatedAt.Time) {
		t.Errorf("completed_at = %v, want updated_at %v (000091 backfill rule)", got.CompletedAt, got.UpdatedAt)
	}
}
