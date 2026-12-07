package gtd_test

import (
	"context"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GTD:850ae3c8 (decisions 42737ab9, 278cb935, 31afd624, 599d654f): Postgres
// half of tasks.completed_at coverage. The SQLite twin is
// internal/storage/sqlite/gtd_completed_at_test.go.

type pgCompletedAtEnv struct {
	pool *pgxpool.Pool
	wsID uuid.UUID
	gtd  *gtd.Store
	ws   *worksession.Store
}

func newPGCompletedAtEnv(t *testing.T) pgCompletedAtEnv {
	t.Helper()
	pool := openTestPgPool(t)
	wsID := uuid.New()
	return pgCompletedAtEnv{pool: pool, wsID: wsID, gtd: newPgGTDStore(pool, &wsID), ws: worksession.NewStore(pool, &wsID)}
}

func (e pgCompletedAtEnv) newTask(t *testing.T, title string) uuid.UUID {
	t.Helper()
	task, err := e.gtd.CreateTask(context.Background(), gtd.CreateTaskParams{Title: title, Priority: 3, Assignee: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

// row reads status / completed_at / updated_at straight from the table:
// gtd.Store.GetTaskByID does not select completed_at.
func (e pgCompletedAtEnv) row(t *testing.T, id uuid.UUID) (status string, completed, updated pgtype.Timestamptz) {
	t.Helper()
	err := e.pool.QueryRow(context.Background(),
		`SELECT status, completed_at, updated_at FROM tasks WHERE id = $1`, id).Scan(&status, &completed, &updated)
	if err != nil {
		t.Fatalf("read task row: %v", err)
	}
	return status, completed, updated
}

func (e pgCompletedAtEnv) setCompletedAt(t *testing.T, id uuid.UUID, offset time.Duration) {
	t.Helper()
	secs := offset.Seconds()
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE tasks SET completed_at = NOW() + ($1 * interval '1 second') WHERE id = $2`, secs, id); err != nil {
		t.Fatalf("setCompletedAt: %v", err)
	}
}

type pgCompletionPath struct {
	name string
	run  func(t *testing.T, id uuid.UUID)
}

func (e pgCompletedAtEnv) completionPaths() []pgCompletionPath {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("completion path: %v", err)
		}
	}
	return []pgCompletionPath{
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
				WorkspaceID: e.wsID, RepoName: "repo", Title: "s", Goal: "g", Source: "manual", TaskIDs: []uuid.UUID{id},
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
			cur, _, _ := e.row(t, id)
			_, err := e.gtd.UpdateTaskStatusGuarded(ctx, id, gtd.TaskStatusCompleted, gtd.TaskStatus(cur))
			must(t, err)
		}},
		{"update_task", func(t *testing.T, id uuid.UUID) {
			st := statusCompleted
			_, err := e.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Status: &st})
			must(t, err)
		}},
	}
}

func (e pgCompletedAtEnv) pathNamed(t *testing.T, name string) func(*testing.T, uuid.UUID) {
	t.Helper()
	for _, p := range e.completionPaths() {
		if p.name == name {
			return p.run
		}
	}
	t.Fatalf("unknown completion path %q", name)
	return nil
}

func TestPGStore_CompletedAt_SetByEveryCompletionPath(t *testing.T) {
	e0 := newPGCompletedAtEnv(t)
	for _, p := range e0.completionPaths() {
		t.Run(p.name, func(t *testing.T) {
			// [F1203-76]
			e := newPGCompletedAtEnv(t)
			run := e.pathNamed(t, p.name)
			id := e.newTask(t, "path "+p.name)
			// completed_at comes from the database's NOW(); the container
			// clock can differ slightly from this process, hence the slack.
			const slack = 5 * time.Second
			before := time.Now().Add(-slack)
			run(t, id)
			after := time.Now().Add(slack)
			status, completed, _ := e.row(t, id)
			if status != statusCompleted {
				t.Fatalf("status = %q, want completed", status)
			}
			if !completed.Valid {
				t.Fatalf("completed_at is NULL after %s", p.name)
			}
			if completed.Time.Before(before) || completed.Time.After(after) {
				t.Errorf("completed_at = %s, want within [%s, %s]", completed.Time, before, after)
			}
		})
	}

	for _, name := range []string{"complete_task", "update_task_status", "update_task_status_guarded", "update_task"} {
		t.Run("re_complete_keeps_original/"+name, func(t *testing.T) {
			// [F1203-76]
			e := newPGCompletedAtEnv(t)
			run := e.pathNamed(t, name)
			id := e.newTask(t, "re-complete "+name)
			run(t, id)
			_, c1, _ := e.row(t, id)
			if !c1.Valid {
				t.Fatal("first completion left completed_at NULL")
			}
			time.Sleep(1100 * time.Millisecond)
			if name == "complete_task" {
				art := "x"
				if _, err := e.gtd.CompleteTask(context.Background(), id, &art); err != nil {
					t.Fatalf("re-complete: %v", err)
				}
				var got *string
				if err := e.pool.QueryRow(context.Background(), `SELECT artifact FROM tasks WHERE id = $1`, id).Scan(&got); err != nil {
					t.Fatalf("read artifact: %v", err)
				}
				if got == nil || *got != "x" {
					t.Fatalf("artifact = %v, want x (the re-complete must still apply)", got)
				}
			} else {
				run(t, id)
			}
			_, c2, _ := e.row(t, id)
			if !c2.Valid || !c2.Time.Equal(c1.Time) {
				t.Errorf("completed_at after re-complete = %v, want original %v", c2, c1)
			}
		})
	}
}

//nolint:gocyclo // one subtest per leave-completed path and target status; splitting detaches checks from their seeded task
func TestPGStore_CompletedAt_ClearedWhenLeavingCompleted(t *testing.T) {
	ctx := context.Background()
	type leave func(e pgCompletedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error
	paths := map[string]leave{
		"update_task_status": func(e pgCompletedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
			_, err := e.gtd.UpdateTaskStatus(ctx, id, target)
			return err
		},
		"update_task_status_guarded": func(e pgCompletedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
			_, err := e.gtd.UpdateTaskStatusGuarded(ctx, id, target, from)
			return err
		},
		"update_task": func(e pgCompletedAtEnv, id uuid.UUID, from, target gtd.TaskStatus) error {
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
				e := newPGCompletedAtEnv(t)
				id := e.newTask(t, "leave "+name)
				if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
					t.Fatalf("CompleteTask: %v", err)
				}
				_, c1, _ := e.row(t, id)
				if !c1.Valid {
					t.Fatal("completion left completed_at NULL")
				}
				if err := fn(e, id, gtd.TaskStatusCompleted, target); err != nil {
					t.Fatalf("leave completed -> %s: %v", target, err)
				}
				status, left, _ := e.row(t, id)
				if status != string(target) {
					t.Fatalf("status = %q, want %q", status, target)
				}
				if left.Valid {
					t.Errorf("completed_at = %v after leaving completed, want NULL", left.Time)
				}
				time.Sleep(5 * time.Millisecond)
				if err := fn(e, id, target, gtd.TaskStatusCompleted); err != nil {
					t.Fatalf("complete again: %v", err)
				}
				_, c2, _ := e.row(t, id)
				if !c2.Valid || c2.Time.Before(c1.Time) {
					t.Errorf("re-completed completed_at = %v, want a value >= %v", c2, c1)
				}
			})
		}
	}

	t.Run("begin_task", func(t *testing.T) {
		// [F1203-77]
		e := newPGCompletedAtEnv(t)
		id := e.newTask(t, "begin from completed")
		if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
			t.Fatalf("CompleteTask: %v", err)
		}
		if _, c, _ := e.row(t, id); !c.Valid {
			t.Fatal("completion left completed_at NULL")
		}
		if _, err := e.gtd.BeginTask(ctx, id); err != nil {
			t.Fatalf("BeginTask: %v", err)
		}
		status, c, _ := e.row(t, id)
		if status != "in_progress" {
			t.Fatalf("status = %q, want in_progress", status)
		}
		if c.Valid {
			t.Errorf("completed_at = %v after BeginTask, want NULL", c.Time)
		}
	})
}

func TestPGStore_UpdateTask_KeepsCompletedAt(t *testing.T) {
	// [F1203-78]
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	id := e.newTask(t, "edit me")
	if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	_, c1, _ := e.row(t, id)
	if !c1.Valid {
		t.Fatal("completion left completed_at NULL")
	}
	time.Sleep(1100 * time.Millisecond)
	title := "edited title"
	if _, err := e.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Title: &title}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	_, c2, updated := e.row(t, id)
	if !c2.Valid || !c2.Time.Equal(c1.Time) {
		t.Errorf("completed_at = %v after an edit, want unchanged %v", c2, c1)
	}
	if !updated.Time.After(c1.Time) {
		t.Errorf("updated_at = %v, want after %v (the edit must really have happened)", updated.Time, c1.Time)
	}
}

func TestPGStore_WeeklyProgress_EditedCompletedTaskNotCountedThisWeek(t *testing.T) {
	// [F1203-80]
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	a := e.newTask(t, "A completed last week")
	if _, err := e.gtd.CompleteTask(ctx, a, nil); err != nil {
		t.Fatalf("CompleteTask A: %v", err)
	}
	e.setCompletedAt(t, a, -14*24*time.Hour)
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

func TestPGStore_WeeklyProgress_CompletedAfterWeekEndNotCounted(t *testing.T) {
	// [F1203-80] decision 31afd624: pins that rewriting CountCompletedTasksThisWeek
	// onto completed_at kept the upper bound.
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	d := e.newTask(t, "D completed in the future")
	if _, err := e.gtd.CompleteTask(ctx, d, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	e.setCompletedAt(t, d, 8*24*time.Hour)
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

func TestPGStore_RecentCompletedTasks_OrdersByCompletedAt(t *testing.T) {
	// [F1203-80]
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	proj, err := e.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "recent-" + uuid.NewString()[:8], Title: "R"})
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
		t.Fatalf("order = %v, want [Y, X] (completion order, not edit order)", pgTaskIDs(got))
	}
	for _, task := range got { // [R1-J1] the overview reads this field
		if !task.CompletedAt.Valid {
			t.Errorf("RecentCompletedTasks %s: CompletedAt not returned", task.ID)
		}
	}
}

// A tombstone written before 000091 has no completed_at key; restoring it
// must still leave the completed row with completed_at set. [DB218-01]
func TestPGStore_CompletedAt_RestoreOfPre91TombstoneBackfills(t *testing.T) {
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	proj, err := e.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "pre91-" + uuid.NewString()[:8], Title: "P"})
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
	if _, err := e.pool.Exec(ctx, `UPDATE deletion_tombstones SET payload = payload - 'completed_at'
		WHERE entity_kind = 'task' AND entity_id = $1`, task.ID); err != nil {
		t.Fatalf("strip completed_at from tombstone: %v", err)
	}
	if _, restored, err := e.gtd.RestoreProject(ctx, proj.ID, "tester"); err != nil || restored != 1 {
		t.Fatalf("RestoreProject: restored=%d err=%v, want 1 task and no error", restored, err)
	}
	status, completed, updated := e.row(t, task.ID)
	if status != statusCompleted {
		t.Fatalf("status = %q after restore, want completed", status)
	}
	if !completed.Valid || !completed.Time.Equal(updated.Time) {
		t.Errorf("completed_at = %v, want updated_at %v (000091 backfill rule)", completed, updated)
	}
}

func pgTaskIDs(ts []db.Task) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func TestTasksFiltered_CompletedSince_PG(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{statusCompleted, "all"} {
		t.Run(status, func(t *testing.T) {
			// [F1203-81]
			e := newPGCompletedAtEnv(t)
			old, recent := e.newTask(t, "completed 8 days ago"), e.newTask(t, "completed 1 day ago")
			for _, id := range []uuid.UUID{old, recent} {
				if _, err := e.gtd.CompleteTask(ctx, id, nil); err != nil {
					t.Fatalf("CompleteTask: %v", err)
				}
			}
			e.setCompletedAt(t, old, -8*24*time.Hour)
			e.setCompletedAt(t, recent, -24*time.Hour)

			cutoff := time.Now().Add(-7 * 24 * time.Hour)
			got, err := e.gtd.TasksFiltered(ctx, gtd.TaskFilter{Status: status, Limit: 100, CompletedSince: &cutoff})
			if err != nil {
				t.Fatalf("TasksFiltered: %v", err)
			}
			if len(got) != 1 || got[0].ID != recent {
				t.Fatalf("filtered ids = %v, want only the task completed 1 day ago", pgTaskIDs(got))
			}
			if !got[0].CompletedAt.Valid {
				t.Fatal("returned row has CompletedAt.Valid == false (selectCols / Scan missing completed_at)")
			}
			want := time.Now().Add(-24 * time.Hour)
			if d := got[0].CompletedAt.Time.Sub(want); d > 10*time.Second || d < -10*time.Second {
				t.Errorf("CompletedAt = %v, want about %v", got[0].CompletedAt.Time, want)
			}
		})
	}
}

// TestTasksFiltered_CompletedSince_PG_ActiveBranch exercises the third SQL
// branch (Status "" / "active"): its completed_at predicate must bind and
// execute, and an open task (completed_at NULL) never satisfies it.
func TestTasksFiltered_CompletedSince_PG_ActiveBranch(t *testing.T) {
	// [F1203-81]
	ctx := context.Background()
	e := newPGCompletedAtEnv(t)
	open := e.newTask(t, "open task")
	cutoff := time.Now().Add(-7 * 24 * time.Hour)

	got, err := e.gtd.TasksFiltered(ctx, gtd.TaskFilter{Limit: 100, CompletedSince: &cutoff})
	if err != nil {
		t.Fatalf("TasksFiltered(active, CompletedSince): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("open task %s matched a completed_at filter: %v", open, pgTaskIDs(got))
	}
	all, err := e.gtd.TasksFiltered(ctx, gtd.TaskFilter{Limit: 100})
	if err != nil {
		t.Fatalf("TasksFiltered(active): %v", err)
	}
	if len(all) != 1 || all[0].ID != open {
		t.Fatalf("control without CompletedSince = %v, want the open task", pgTaskIDs(all))
	}
}
