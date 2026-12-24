package gtd_test

// Postgres coverage for goal deletion and the projects.goal_id writers. The
// schema does not tie the two tables, so every guarantee here is carried by the
// SQL in the store.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const goalRepo = "owner/repo"

type goalFixture struct {
	pool  *pgxpool.Pool
	ws    uuid.UUID
	store *gtd.Store
}

func newGoalFixture(t *testing.T) *goalFixture {
	t.Helper()
	pool := openTestPgPool(t)
	ws := uuid.New()
	return &goalFixture{pool: pool, ws: ws, store: newPgGTDStore(pool, &ws)}
}

func mustGoal(t *testing.T, store *gtd.Store) uuid.UUID {
	t.Helper()
	g, err := store.CreateGoal(context.Background(), gtd.CreateGoalParams{Title: "goal " + uuid.NewString()})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	return g.ID
}

func goalProjectParams(goal *uuid.UUID) gtd.CreateProjectParams {
	name := "goal-project-" + uuid.NewString()
	return gtd.CreateProjectParams{GoalID: goal, Name: name, Title: name}
}

func mustGoalProject(t *testing.T, store *gtd.Store, goal *uuid.UUID) *db.Project {
	t.Helper()
	p, err := store.CreateProject(context.Background(), goalProjectParams(goal))
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func goalRows(t *testing.T, fx *goalFixture, id uuid.UUID) int {
	t.Helper()
	return count(t, fx.pool, `SELECT count(*) FROM goals WHERE id = $1`, id)
}

func goalAuditRows(t *testing.T, fx *goalFixture, id uuid.UUID) int {
	t.Helper()
	return count(t, fx.pool,
		`SELECT count(*) FROM activity_log WHERE action = 'goal_deleted' AND notes = $1`, "goal_id="+id.String())
}

func storedGoalID(t *testing.T, fx *goalFixture, project uuid.UUID) *uuid.UUID {
	t.Helper()
	var id *uuid.UUID
	err := fx.pool.QueryRow(context.Background(), `SELECT goal_id FROM projects WHERE id = $1`, project).Scan(&id)
	if err != nil {
		t.Fatalf("reading goal_id: %v", err)
	}
	return id
}

// [F1224-153] A goal with any project, archived or owned by another workspace,
// stays.
func TestDeleteGoal_BlockedByProjects(t *testing.T) {
	ctx := context.Background()
	t.Run("archived project", func(t *testing.T) {
		fx := newGoalFixture(t)
		goal := mustGoal(t, fx.store)
		p := mustGoalProject(t, fx.store, &goal)
		if _, err := fx.store.UpdateProjectStatus(ctx, p.ID, gtd.ProjectStatusArchived); err != nil {
			t.Fatalf("archive: %v", err)
		}
		err := fx.store.DeleteGoal(ctx, goal, testerActor)
		if !errors.Is(err, gtd.ErrGoalHasProjects) {
			t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
		}
		if goalRows(t, fx, goal) != 1 || goalAuditRows(t, fx, goal) != 0 {
			t.Errorf("goal rows = %d, audit rows = %d, want 1 and 0", goalRows(t, fx, goal), goalAuditRows(t, fx, goal))
		}
	})
	t.Run("project of another workspace", func(t *testing.T) {
		fx := newGoalFixture(t)
		goal := mustGoal(t, fx.store)
		other := uuid.New()
		foreign := mustGoalProject(t, newPgGTDStore(fx.pool, &other), nil)
		if _, err := fx.pool.Exec(ctx, `UPDATE projects SET goal_id = $1 WHERE id = $2`, goal, foreign.ID); err != nil {
			t.Fatalf("point project at goal: %v", err)
		}
		err := fx.store.DeleteGoal(ctx, goal, testerActor)
		if !errors.Is(err, gtd.ErrGoalHasProjects) {
			t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
		}
		if goalRows(t, fx, goal) != 1 {
			t.Error("goal row is gone")
		}
	})
}

// installGoalTrigger runs ddl, which must create a trigger that calls
// f1224_fail, and runs drop when the test ends.
func installGoalTrigger(t *testing.T, pool *pgxpool.Pool, ddl, drop string) {
	t.Helper()
	ctx := context.Background()
	const fn = `CREATE OR REPLACE FUNCTION f1224_fail() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'f1224 injected failure'; END $$`
	for _, q := range []string{fn, ddl} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("install trigger: %v", err)
		}
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, drop); err != nil {
			t.Errorf("%s: %v", drop, err)
		}
	})
}

// [F1224-153] An empty goal goes away with exactly one audit row, and the two
// writes share one transaction.
func TestDeleteGoal_EmptyGoalAudited(t *testing.T) {
	ctx := context.Background()
	t.Run("deleted and audited once", func(t *testing.T) {
		fx := newGoalFixture(t)
		goal := mustGoal(t, fx.store)
		if err := fx.store.DeleteGoal(ctx, goal, testerActor); err != nil {
			t.Fatalf("DeleteGoal: %v", err)
		}
		if goalRows(t, fx, goal) != 0 || goalAuditRows(t, fx, goal) != 1 {
			t.Errorf("goal rows = %d, audit rows = %d, want 0 and 1", goalRows(t, fx, goal), goalAuditRows(t, fx, goal))
		}
		if err := fx.store.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("second DeleteGoal = %v, want ErrNotFound", err)
		}
	})
	t.Run("audit write fails", func(t *testing.T) {
		fx := newGoalFixture(t)
		goal := mustGoal(t, fx.store)
		installGoalTrigger(t, fx.pool,
			`CREATE TRIGGER f1224_audit_fail BEFORE INSERT ON activity_log FOR EACH ROW
			 WHEN (NEW.action = 'goal_deleted') EXECUTE FUNCTION f1224_fail()`,
			`DROP TRIGGER IF EXISTS f1224_audit_fail ON activity_log`)
		if err := fx.store.DeleteGoal(ctx, goal, testerActor); err == nil {
			t.Error("DeleteGoal = nil, want the audit failure")
		}
		if goalRows(t, fx, goal) != 1 {
			t.Error("goal was deleted without its audit row")
		}
	})
	t.Run("commit fails", func(t *testing.T) {
		fx := newGoalFixture(t)
		goal := mustGoal(t, fx.store)
		//nolint:unqueryvet // DDL takes no bind parameters; goal is a generated uuid.
		ddl := `CREATE CONSTRAINT TRIGGER f1224_commit_fail AFTER DELETE ON goals
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
			WHEN (OLD.id = '` + goal.String() + `') EXECUTE FUNCTION f1224_fail()`
		installGoalTrigger(t, fx.pool, ddl, `DROP TRIGGER IF EXISTS f1224_commit_fail ON goals`)
		if err := fx.store.DeleteGoal(ctx, goal, testerActor); err == nil {
			t.Error("DeleteGoal = nil, want the commit failure")
		}
		if goalRows(t, fx, goal) != 1 || goalAuditRows(t, fx, goal) != 0 {
			t.Errorf("goal rows = %d, audit rows = %d, want 1 and 0", goalRows(t, fx, goal), goalAuditRows(t, fx, goal))
		}
	})
}

// [F1224-153] Another workspace can neither read nor delete the goal.
func TestDeleteGoal_OtherWorkspaceRefused(t *testing.T) {
	ctx := context.Background()
	fx := newGoalFixture(t)
	goal := mustGoal(t, fx.store)
	other := uuid.New()
	storeB := newPgGTDStore(fx.pool, &other)

	if g, err := fx.store.GetGoalByID(ctx, goal); err != nil || g.ID != goal {
		t.Fatalf("owner GetGoalByID = (%v, %v)", g, err)
	}
	if _, err := storeB.GetGoalByID(ctx, goal); !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("GetGoalByID = %v, want ErrNotFound", err)
	}
	if err := storeB.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("DeleteGoal = %v, want ErrNotFound", err)
	}
	if goalRows(t, fx, goal) != 1 || goalAuditRows(t, fx, goal) != 0 {
		t.Errorf("goal rows = %d, audit rows = %d, want 1 and 0", goalRows(t, fx, goal), goalAuditRows(t, fx, goal))
	}
}

// pgProjectWriters are the four statements that can set projects.goal_id. Each
// writes to goal and returns the project name it used and the store error.
func pgProjectWriters(t *testing.T, fx *goalFixture, store *gtd.Store, existing *db.Project) map[string]func(uuid.UUID) (string, error) {
	t.Helper()
	ctx := context.Background()
	update := func(goal uuid.UUID, repo *string) (string, error) {
		_, err := store.UpdateProject(ctx, existing.ID, gtd.UpdateProjectParams{
			GoalID: &goal, Title: "changed", Status: gtd.ProjectStatusActive, RepoName: repo,
		})
		return "", err
	}
	repo := goalRepo
	return map[string]func(uuid.UUID) (string, error){
		"create": func(goal uuid.UUID) (string, error) {
			p := goalProjectParams(&goal)
			_, err := store.CreateProject(ctx, p)
			return p.Name, err
		},
		"create in tx": func(goal uuid.UUID) (string, error) {
			p := goalProjectParams(&goal)
			err := pgx.BeginFunc(ctx, fx.pool, func(tx pgx.Tx) error {
				_, err := store.WithTx(tx).CreateProject(ctx, p)
				return err
			})
			return p.Name, err
		},
		"update with repo_name":    func(goal uuid.UUID) (string, error) { return update(goal, &repo) },
		"update without repo_name": func(goal uuid.UUID) (string, error) { return update(goal, nil) },
	}
}

// [F1224-155] No writer accepts a goal that is missing or belongs elsewhere.
func TestProjectWriters_RejectMissingGoal(t *testing.T) {
	ctx := context.Background()
	fx := newGoalFixture(t)
	other := uuid.New()
	foreign := mustGoal(t, newPgGTDStore(fx.pool, &other))
	own := mustGoal(t, fx.store)
	existing := mustGoalProject(t, fx.store, &own)

	for target, goal := range map[string]uuid.UUID{"random id": uuid.New(), "other workspace": foreign} {
		for name, write := range pgProjectWriters(t, fx, fx.store, existing) {
			t.Run(target+"/"+name, func(t *testing.T) {
				project, err := write(goal)
				if !errors.Is(err, gtd.ErrGoalNotFound) {
					t.Errorf("err = %v, want ErrGoalNotFound", err)
				}
				if project != "" && count(t, fx.pool, `SELECT count(*) FROM projects WHERE name = $1`, project) != 0 {
					t.Error("a project row was written")
				}
				got, err := fx.store.GetProjectByID(ctx, existing.ID)
				if err != nil {
					t.Fatalf("GetProjectByID: %v", err)
				}
				if got.GoalID.Bytes != own || got.Title != existing.Title {
					t.Errorf("existing project changed: goal %v title %q", got.GoalID, got.Title)
				}
			})
		}
	}

	t.Run("existing goal is accepted", func(t *testing.T) {
		next := mustGoal(t, fx.store)
		for name, write := range pgProjectWriters(t, fx, fx.store, existing) {
			if _, err := write(next); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		unscoped := newPgGTDStore(fx.pool, nil)
		if _, err := unscoped.CreateProject(ctx, goalProjectParams(&next)); err != nil {
			t.Errorf("unscoped create: %v", err)
		}
	})

	t.Run("update of a missing project stays ErrNotFound", func(t *testing.T) {
		for name, goal := range map[string]*uuid.UUID{"with goal": &own, "without goal": nil} {
			_, err := fx.store.UpdateProject(ctx, uuid.New(), gtd.UpdateProjectParams{
				GoalID: goal, Title: "x", Status: gtd.ProjectStatusActive,
			})
			if !errors.Is(err, gtd.ErrNotFound) {
				t.Errorf("%s: err = %v, want ErrNotFound", name, err)
			}
		}
	})
}

// [F1224-155] A project that already points at a vanished goal can still be
// edited as long as goal_id does not change.
func TestUpdateProject_UnchangedDanglingGoalAllowed(t *testing.T) {
	ctx := context.Background()
	fx := newGoalFixture(t)
	p := mustGoalProject(t, fx.store, nil)
	dangling := uuid.New()
	if _, err := fx.pool.Exec(ctx, `UPDATE projects SET goal_id = $1 WHERE id = $2`, dangling, p.ID); err != nil {
		t.Fatalf("plant dangling goal_id: %v", err)
	}
	repo := goalRepo
	for name, r := range map[string]*string{"with repo_name": &repo, "without repo_name": nil} {
		got, err := fx.store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			GoalID: &dangling, Title: name, Status: gtd.ProjectStatusActive, RepoName: r,
		})
		if err != nil || got.Title != name {
			t.Errorf("%s: (%v, %v), want the new title", name, got, err)
		}
	}
}

// projectColumns spells out every column CreateProject takes a value for.
func projectColumns(p *db.Project) string {
	return fmt.Sprintf("goal=%v/%s name=%q title=%q desc=%v/%q area=%q priority=%d repo=%v/%q status=%q",
		p.GoalID.Valid, uuid.UUID(p.GoalID.Bytes), p.Name, p.Title, p.Description.Valid, p.Description.String,
		p.Area, p.Priority, p.RepoName.Valid, p.RepoName.String, p.Status)
}

// [F1224-155] The guarded INSERT still puts every parameter in its own column.
func TestCreateProject_GoalFieldsRoundTrip(t *testing.T) {
	ctx := context.Background()
	fx := newGoalFixture(t)
	goal := mustGoal(t, fx.store)
	name := "round-trip-" + uuid.NewString()

	for _, tc := range []struct {
		params gtd.CreateProjectParams
		want   db.Project
	}{
		{
			params: gtd.CreateProjectParams{
				GoalID: &goal, Name: name, Title: "the title", Description: "the description",
				Area: "the area", Priority: 4, RepoName: goalRepo,
			},
			want: db.Project{
				GoalID: pgtype.UUID{Bytes: goal, Valid: true}, Name: name, Title: "the title",
				Description: pgtype.Text{String: "the description", Valid: true}, Area: "the area", Priority: 4,
				RepoName: pgtype.Text{String: goalRepo, Valid: true}, Status: "active",
			},
		},
		{
			params: gtd.CreateProjectParams{Name: name + "-bare", Title: "bare"},
			want:   db.Project{Name: name + "-bare", Title: "bare", Area: "projects", Priority: 3, Status: "active"},
		},
	} {
		created, err := fx.store.CreateProject(ctx, tc.params)
		if err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		got, err := fx.store.GetProjectByID(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetProjectByID: %v", err)
		}
		if projectColumns(got) != projectColumns(&tc.want) || got.WorkspaceID.Bytes != fx.ws {
			t.Errorf("round trip = %s, want %s", projectColumns(got), projectColumns(&tc.want))
		}
	}
}

// [F1224-157] Restoring a project drops a goal_id whose goal is gone and keeps
// one that still exists.
func TestRestoreProject_ClearsMissingGoal(t *testing.T) {
	ctx := context.Background()
	for name, deleteGoal := range map[string]bool{"goal deleted": true, "goal kept": false} {
		t.Run(name, func(t *testing.T) {
			fx := newGoalFixture(t)
			goal := mustGoal(t, fx.store)
			p := mustGoalProject(t, fx.store, &goal)
			if _, err := fx.store.DeleteProject(ctx, p.ID, testerActor); err != nil {
				t.Fatalf("DeleteProject: %v", err)
			}
			if deleteGoal {
				if err := fx.store.DeleteGoal(ctx, goal, testerActor); err != nil {
					t.Fatalf("DeleteGoal: %v", err)
				}
			}
			restored, _, err := fx.store.RestoreProject(ctx, p.ID, testerActor)
			if err != nil {
				t.Fatalf("RestoreProject: %v", err)
			}
			stored := storedGoalID(t, fx, p.ID)
			if deleteGoal && (restored.GoalID.Valid || stored != nil) {
				t.Errorf("goal_id = %v / %v, want NULL", restored.GoalID, stored)
			}
			if !deleteGoal && (!restored.GoalID.Valid || stored == nil || *stored != goal) {
				t.Errorf("goal_id = %v / %v, want %s", restored.GoalID, stored, goal)
			}
		})
	}
}

// goalLocker is a transaction on a connection outside the pool that holds the
// lock the operations under test have to queue behind.
type goalLocker struct {
	tx    pgx.Tx
	pid   int32
	probe *pgx.Conn
}

func newGoalLocker(t *testing.T, pool *pgxpool.Pool, stmts ...string) *goalLocker {
	t.Helper()
	ctx := context.Background()
	probe := f202Connect(t, pool)
	tx, err := f202Connect(t, pool).Begin(ctx)
	if err != nil {
		t.Fatalf("probe broken: begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	l := &goalLocker{tx: tx, probe: probe}
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&l.pid); err != nil {
		t.Fatalf("probe broken: pid: %v", err)
	}
	for _, q := range stmts {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("probe broken: %s: %v", q, err)
		}
	}
	return l
}

// deletingGoal locks goal the way a delete does and deletes it, uncommitted.
func deletingGoal(t *testing.T, pool *pgxpool.Pool, goal uuid.UUID) *goalLocker {
	t.Helper()
	l := newGoalLocker(t, pool)
	for _, q := range []string{
		`SELECT id FROM goals WHERE id = $1 FOR UPDATE`,
		`DELETE FROM goals WHERE id = $1`,
	} {
		if _, err := l.tx.Exec(context.Background(), q, goal); err != nil {
			t.Fatalf("probe broken: %s: %v", q, err)
		}
	}
	return l
}

// waitBlockedBy returns the pid of a backend that pid is blocking.
func (l *goalLocker) waitBlockedBy(t *testing.T, pid int32, who string) int32 {
	t.Helper()
	waiter, err := f202WaitFor(l.probe, f202WaitsOnPID, pid)
	if err != nil {
		t.Fatalf("%s never waited on the lock: %v", who, err)
	}
	return waiter
}

func (l *goalLocker) commit(t *testing.T) {
	t.Helper()
	if err := l.tx.Commit(context.Background()); err != nil {
		t.Fatalf("probe broken: commit: %v", err)
	}
}

func goAsync(fn func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

// [F1224-154] A create that overlaps the goal's deletion is refused.
func TestCreateProject_ConcurrentGoalDelete_Refused(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	goal := mustGoal(t, fx.store)
	a := deletingGoal(t, fx.pool, goal)

	params := goalProjectParams(&goal)
	b := goAsync(func() error { _, err := fx.store.CreateProject(ctx, params); return err })
	a.waitBlockedBy(t, a.pid, "CreateProject")
	a.commit(t)

	if err := f202Await(t, b, "CreateProject"); !errors.Is(err, gtd.ErrGoalNotFound) {
		t.Errorf("CreateProject = %v, want ErrGoalNotFound", err)
	}
	if n := count(t, fx.pool, `SELECT count(*) FROM projects WHERE goal_id = $1`, goal); n != 0 {
		t.Errorf("projects pointing at the deleted goal = %d", n)
	}
}

// [F1224-154] A delete that overlaps an uncommitted project insert sees it.
func TestDeleteGoal_WaitsForInflightProjectInsert(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	goal := mustGoal(t, fx.store)
	a := newGoalLocker(t, fx.pool)
	if _, err := fx.store.WithTx(a.tx).CreateProject(ctx, goalProjectParams(&goal)); err != nil {
		t.Fatalf("CreateProject in tx: %v", err)
	}

	del := goAsync(func() error { return fx.store.DeleteGoal(ctx, goal, testerActor) })
	a.waitBlockedBy(t, a.pid, "DeleteGoal")
	a.commit(t)

	if err := f202Await(t, del, "DeleteGoal"); !errors.Is(err, gtd.ErrGoalHasProjects) {
		t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
	}
	if goalRows(t, fx, goal) != 1 {
		t.Error("goal row is gone")
	}
}

// [F1224-154] Moving a project onto a goal being deleted is refused, in both
// UPDATE statements.
func TestUpdateProject_ConcurrentGoalDelete_Refused(t *testing.T) {
	repo := goalRepo
	for name, r := range map[string]*string{"with repo_name": &repo, "without repo_name": nil} {
		t.Run(name, func(t *testing.T) {
			ctx := f202Context(t)
			fx := newGoalFixture(t)
			old := mustGoal(t, fx.store)
			target := mustGoal(t, fx.store)
			p := mustGoalProject(t, fx.store, &old)
			a := deletingGoal(t, fx.pool, target)

			b := goAsync(func() error {
				_, err := fx.store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
					GoalID: &target, Title: p.Title, Status: gtd.ProjectStatusActive, RepoName: r,
				})
				return err
			})
			a.waitBlockedBy(t, a.pid, "UpdateProject")
			a.commit(t)

			if err := f202Await(t, b, "UpdateProject"); !errors.Is(err, gtd.ErrGoalNotFound) {
				t.Errorf("UpdateProject = %v, want ErrGoalNotFound", err)
			}
			if got := storedGoalID(t, fx, p.ID); got == nil || *got != old {
				t.Errorf("goal_id = %v, want the old goal %s", got, old)
			}
		})
	}
}

func deletedProjectUnderGoal(t *testing.T, fx *goalFixture) (uuid.UUID, uuid.UUID) {
	t.Helper()
	goal := mustGoal(t, fx.store)
	p := mustGoalProject(t, fx.store, &goal)
	if _, err := fx.store.DeleteProject(context.Background(), p.ID, testerActor); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	return goal, p.ID
}

// [F1224-154] A restore that overlaps the goal's deletion waits, then clears
// goal_id.
func TestRestoreProject_ConcurrentGoalDelete_ClearsGoal(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	goal, project := deletedProjectUnderGoal(t, fx)
	a := deletingGoal(t, fx.pool, goal)

	b := goAsync(func() error { _, _, err := fx.store.RestoreProject(ctx, project, testerActor); return err })
	a.waitBlockedBy(t, a.pid, "RestoreProject")
	a.commit(t)

	if err := f202Await(t, b, "RestoreProject"); err != nil {
		t.Fatalf("RestoreProject: %v", err)
	}
	if got := storedGoalID(t, fx, project); got != nil {
		t.Errorf("goal_id = %s, want NULL", got)
	}
}

// [F1224-154] DeleteGoal keeps the goal locked from its check to its commit.
func TestDeleteGoal_HoldsGoalLockUntilCommit(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	goal := mustGoal(t, fx.store)
	// SHARE blocks the DELETE but no row lock.
	a := newGoalLocker(t, fx.pool, `LOCK TABLE goals IN SHARE MODE`)

	del := goAsync(func() error { return fx.store.DeleteGoal(ctx, goal, testerActor) })
	delPID := a.waitBlockedBy(t, a.pid, "DeleteGoal")
	params := goalProjectParams(&goal)
	create := goAsync(func() error { _, err := fx.store.CreateProject(ctx, params); return err })
	a.waitBlockedBy(t, delPID, "CreateProject")
	a.commit(t)

	if err := f202Await(t, del, "DeleteGoal"); err != nil {
		t.Errorf("DeleteGoal: %v", err)
	}
	if err := f202Await(t, create, "CreateProject"); !errors.Is(err, gtd.ErrGoalNotFound) {
		t.Errorf("CreateProject = %v, want ErrGoalNotFound", err)
	}
	if n := count(t, fx.pool, `SELECT count(*) FROM projects WHERE name = $1`, params.Name); n != 0 {
		t.Errorf("project rows = %d, want 0", n)
	}
}

// [F1224-154] An uncommitted restore holds off the goal's deletion.
func TestRestoreProject_InflightBlocksGoalDelete(t *testing.T) {
	ctx := f202Context(t)
	fx := newGoalFixture(t)
	goal, project := deletedProjectUnderGoal(t, fx)
	// Parks the restore on its audit row, after the goal check.
	a := newGoalLocker(t, fx.pool, `LOCK TABLE activity_log IN SHARE MODE`)

	restore := goAsync(func() error { _, _, err := fx.store.RestoreProject(ctx, project, testerActor); return err })
	restorePID := a.waitBlockedBy(t, a.pid, "RestoreProject")
	del := goAsync(func() error { return fx.store.DeleteGoal(ctx, goal, testerActor) })
	a.waitBlockedBy(t, restorePID, "DeleteGoal")
	a.commit(t)

	if err := f202Await(t, restore, "RestoreProject"); err != nil {
		t.Errorf("RestoreProject: %v", err)
	}
	if err := f202Await(t, del, "DeleteGoal"); !errors.Is(err, gtd.ErrGoalHasProjects) {
		t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
	}
	if goalRows(t, fx, goal) != 1 {
		t.Error("goal row is gone")
	}
}
