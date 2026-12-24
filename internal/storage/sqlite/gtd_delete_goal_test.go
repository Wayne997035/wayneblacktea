package sqlite

// SQLite coverage for goal deletion and the projects.goal_id writers; the
// Postgres twins live in internal/gtd/delete_goal_pg_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

const goalRepo = "owner/repo"

// openGoalWorkspaces returns two stores on one database file, scoped to
// different workspaces, plus the first one's DB.
func openGoalWorkspaces(t *testing.T) (*GTDStore, *GTDStore, *DB, string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "goals.db")
	open := func(ws string) *DB {
		d, err := Open(ctx, path, ws)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	a := open(uuid.NewString())
	b := open(uuid.NewString())
	return NewGTDStore(a), NewGTDStore(b), a, path
}

func sqliteGoal(t *testing.T, s *GTDStore) uuid.UUID {
	t.Helper()
	g, err := s.CreateGoal(context.Background(), gtd.CreateGoalParams{Title: "goal " + uuid.NewString()})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	return g.ID
}

func sqliteGoalParams(goal *uuid.UUID) gtd.CreateProjectParams {
	name := "goal-project-" + uuid.NewString()
	return gtd.CreateProjectParams{GoalID: goal, Name: name, Title: name}
}

func sqliteGoalProject(t *testing.T, s *GTDStore, goal *uuid.UUID) *db.Project {
	t.Helper()
	p, err := s.CreateProject(context.Background(), sqliteGoalParams(goal))
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p
}

// sqliteCount scans the single count row the caller queried.
func sqliteCount(t *testing.T, row *sql.Row) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func sqliteGoalRows(t *testing.T, d *DB, id uuid.UUID) int {
	t.Helper()
	return sqliteCount(t, d.QueryRowContext(context.Background(),
		`SELECT count(*) FROM goals WHERE id = ?1`, id.String()))
}

func sqliteGoalAuditRows(t *testing.T, d *DB, id uuid.UUID) int {
	t.Helper()
	return sqliteCount(t, d.QueryRowContext(context.Background(),
		`SELECT count(*) FROM activity_log WHERE action = 'goal_deleted' AND notes = ?1`, "goal_id="+id.String()))
}

// [F1224-153] A goal with any project, archived or owned by another workspace,
// stays.
func TestDeleteGoal_BlockedByProjects(t *testing.T) {
	ctx := context.Background()
	t.Run("archived project", func(t *testing.T) {
		store, _, d, _ := openGoalWorkspaces(t)
		goal := sqliteGoal(t, store)
		p := sqliteGoalProject(t, store, &goal)
		if _, err := store.UpdateProjectStatus(ctx, p.ID, gtd.ProjectStatusArchived); err != nil {
			t.Fatalf("archive: %v", err)
		}
		if err := store.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrGoalHasProjects) {
			t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
		}
		if sqliteGoalRows(t, d, goal) != 1 || sqliteGoalAuditRows(t, d, goal) != 0 {
			t.Error("want the goal kept and no audit row")
		}
	})
	t.Run("project of another workspace", func(t *testing.T) {
		store, storeB, d, _ := openGoalWorkspaces(t)
		goal := sqliteGoal(t, store)
		foreign := sqliteGoalProject(t, storeB, nil)
		if err := d.ExecContext(ctx, `UPDATE projects SET goal_id = ?1 WHERE id = ?2`,
			goal.String(), foreign.ID.String()); err != nil {
			t.Fatalf("point project at goal: %v", err)
		}
		if err := store.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrGoalHasProjects) {
			t.Errorf("DeleteGoal = %v, want ErrGoalHasProjects", err)
		}
		if sqliteGoalRows(t, d, goal) != 1 {
			t.Error("goal row is gone")
		}
	})
}

// [F1224-153] An empty goal goes away with exactly one audit row, and the two
// writes share one transaction.
func TestDeleteGoal_EmptyGoalAudited(t *testing.T) {
	ctx := context.Background()
	t.Run("deleted and audited once", func(t *testing.T) {
		store, _, d, _ := openGoalWorkspaces(t)
		goal := sqliteGoal(t, store)
		if err := store.DeleteGoal(ctx, goal, testerActor); err != nil {
			t.Fatalf("DeleteGoal: %v", err)
		}
		if sqliteGoalRows(t, d, goal) != 0 || sqliteGoalAuditRows(t, d, goal) != 1 {
			t.Errorf("goal rows = %d, audit rows = %d, want 0 and 1",
				sqliteGoalRows(t, d, goal), sqliteGoalAuditRows(t, d, goal))
		}
		if err := store.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrNotFound) {
			t.Errorf("second DeleteGoal = %v, want ErrNotFound", err)
		}
	})
	t.Run("audit write fails", func(t *testing.T) {
		store, _, d, _ := openGoalWorkspaces(t)
		goal := sqliteGoal(t, store)
		if err := d.ExecContext(ctx, `CREATE TRIGGER f1224_audit_fail BEFORE INSERT ON activity_log
			WHEN NEW.action = 'goal_deleted' BEGIN SELECT RAISE(ABORT, 'f1224 injected failure'); END`); err != nil {
			t.Fatalf("install trigger: %v", err)
		}
		if err := store.DeleteGoal(ctx, goal, testerActor); err == nil {
			t.Error("DeleteGoal = nil, want the audit failure")
		}
		if sqliteGoalRows(t, d, goal) != 1 {
			t.Error("goal was deleted without its audit row")
		}
	})
}

// [F1224-153] Another workspace can neither read nor delete the goal.
func TestDeleteGoal_OtherWorkspaceRefused(t *testing.T) {
	ctx := context.Background()
	store, storeB, d, _ := openGoalWorkspaces(t)
	goal := sqliteGoal(t, store)

	if g, err := store.GetGoalByID(ctx, goal); err != nil || g.ID != goal {
		t.Fatalf("owner GetGoalByID = (%v, %v)", g, err)
	}
	if _, err := storeB.GetGoalByID(ctx, goal); !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("GetGoalByID = %v, want ErrNotFound", err)
	}
	if err := storeB.DeleteGoal(ctx, goal, testerActor); !errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("DeleteGoal = %v, want ErrNotFound", err)
	}
	if sqliteGoalRows(t, d, goal) != 1 || sqliteGoalAuditRows(t, d, goal) != 0 {
		t.Error("want the goal kept and no audit row")
	}
}

// sqliteProjectWriters are the four statements that can set projects.goal_id.
// Each writes to goal and returns the project name it used and the store error.
func sqliteProjectWriters(t *testing.T, store *GTDStore, existing *db.Project) map[string]func(uuid.UUID) (string, error) {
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
			p := sqliteGoalParams(&goal)
			_, err := store.CreateProject(ctx, p)
			return p.Name, err
		},
		"create in tx": func(goal uuid.UUID) (string, error) {
			p := sqliteGoalParams(&goal)
			tx, err := store.db.BeginTx(ctx)
			if err != nil {
				return p.Name, err
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := store.CreateProjectTx(ctx, tx, p); err != nil {
				return p.Name, err
			}
			return p.Name, tx.Commit()
		},
		"update with repo_name":    func(goal uuid.UUID) (string, error) { return update(goal, &repo) },
		"update without repo_name": func(goal uuid.UUID) (string, error) { return update(goal, nil) },
	}
}

// [F1224-155] No writer accepts a goal that is missing or belongs elsewhere.
func TestProjectWriters_RejectMissingGoal(t *testing.T) {
	ctx := context.Background()
	store, storeB, d, _ := openGoalWorkspaces(t)
	foreign := sqliteGoal(t, storeB)
	own := sqliteGoal(t, store)
	existing := sqliteGoalProject(t, store, &own)

	for target, goal := range map[string]uuid.UUID{"random id": uuid.New(), "other workspace": foreign} {
		for name, write := range sqliteProjectWriters(t, store, existing) {
			t.Run(target+"/"+name, func(t *testing.T) {
				project, err := write(goal)
				if !errors.Is(err, gtd.ErrGoalNotFound) {
					t.Errorf("err = %v, want ErrGoalNotFound", err)
				}
				if project != "" && sqliteCount(t, d.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE name = ?1`, project)) != 0 {
					t.Error("a project row was written")
				}
				got, err := store.GetProjectByID(ctx, existing.ID)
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
		next := sqliteGoal(t, store)
		for name, write := range sqliteProjectWriters(t, store, existing) {
			if _, err := write(next); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		unscoped := NewGTDStore(openSoftDeleteTestDB(t))
		goal := sqliteGoal(t, unscoped)
		if _, err := unscoped.CreateProject(ctx, sqliteGoalParams(&goal)); err != nil {
			t.Errorf("unscoped create: %v", err)
		}
	})

	t.Run("update of a missing project stays ErrNotFound", func(t *testing.T) {
		for name, goal := range map[string]*uuid.UUID{"with goal": &own, "without goal": nil} {
			_, err := store.UpdateProject(ctx, uuid.New(), gtd.UpdateProjectParams{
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
	store, _, d, _ := openGoalWorkspaces(t)
	p := sqliteGoalProject(t, store, nil)
	dangling := uuid.New()
	if err := d.ExecContext(ctx, `UPDATE projects SET goal_id = ?1 WHERE id = ?2`,
		dangling.String(), p.ID.String()); err != nil {
		t.Fatalf("plant dangling goal_id: %v", err)
	}
	repo := goalRepo
	for name, r := range map[string]*string{"with repo_name": &repo, "without repo_name": nil} {
		got, err := store.UpdateProject(ctx, p.ID, gtd.UpdateProjectParams{
			GoalID: &dangling, Title: name, Status: gtd.ProjectStatusActive, RepoName: r,
		})
		if err != nil || got.Title != name {
			t.Errorf("%s: (%v, %v), want the new title", name, got, err)
		}
	}
}

// sqliteProjectCreators are the two INSERT paths, each returning the new id.
func sqliteProjectCreators(store *GTDStore) map[string]func(gtd.CreateProjectParams) (uuid.UUID, error) {
	ctx := context.Background()
	return map[string]func(gtd.CreateProjectParams) (uuid.UUID, error){
		"CreateProject": func(p gtd.CreateProjectParams) (uuid.UUID, error) {
			row, err := store.CreateProject(ctx, p)
			if err != nil {
				return uuid.Nil, err
			}
			return row.ID, nil
		},
		"CreateProjectTx": func(p gtd.CreateProjectParams) (uuid.UUID, error) {
			tx, err := store.db.BeginTx(ctx)
			if err != nil {
				return uuid.Nil, err
			}
			defer func() { _ = tx.Rollback() }()
			id, err := store.CreateProjectTx(ctx, tx, p)
			if err != nil {
				return uuid.Nil, err
			}
			return id, tx.Commit()
		},
	}
}

// sqliteProjectColumns spells out every column a create takes a value for.
func sqliteProjectColumns(p *db.Project) string {
	return fmt.Sprintf("goal=%v/%s name=%q title=%q desc=%v/%q area=%q priority=%d repo=%v/%q status=%q",
		p.GoalID.Valid, uuid.UUID(p.GoalID.Bytes), p.Name, p.Title, p.Description.Valid, p.Description.String,
		p.Area, p.Priority, p.RepoName.Valid, p.RepoName.String, p.Status)
}

// [F1224-155] Both guarded INSERTs still put every parameter in its own column.
func TestCreateProject_GoalFieldsRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, _, _, _ := openGoalWorkspaces(t)
	goal := sqliteGoal(t, store)

	for name, create := range sqliteProjectCreators(store) {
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
				want: db.Project{
					Name: name + "-bare", Title: "bare", Area: defaultProjectArea, Priority: 3, Status: "active",
				},
			},
		} {
			id, err := create(tc.params)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got, err := store.GetProjectByID(ctx, id)
			if err != nil {
				t.Fatalf("GetProjectByID: %v", err)
			}
			if sqliteProjectColumns(got) != sqliteProjectColumns(&tc.want) || !got.WorkspaceID.Valid {
				t.Errorf("%s round trip = %s, want %s", name, sqliteProjectColumns(got), sqliteProjectColumns(&tc.want))
			}
		}
	}
}

// [F1224-157] Restoring a project drops a goal_id whose goal is gone and keeps
// one that still exists.
func TestRestoreProject_ClearsMissingGoal(t *testing.T) {
	ctx := context.Background()
	for name, deleteGoal := range map[string]bool{"goal deleted": true, "goal kept": false} {
		t.Run(name, func(t *testing.T) {
			store, _, _, _ := openGoalWorkspaces(t)
			goal := sqliteGoal(t, store)
			p := sqliteGoalProject(t, store, &goal)
			if _, err := store.DeleteProject(ctx, p.ID, testerActor); err != nil {
				t.Fatalf("DeleteProject: %v", err)
			}
			if deleteGoal {
				if err := store.DeleteGoal(ctx, goal, testerActor); err != nil {
					t.Fatalf("DeleteGoal: %v", err)
				}
			}
			restored, _, err := store.RestoreProject(ctx, p.ID, testerActor)
			if err != nil {
				t.Fatalf("RestoreProject: %v", err)
			}
			got, err := store.GetProjectByID(ctx, p.ID)
			if err != nil {
				t.Fatalf("GetProjectByID: %v", err)
			}
			if deleteGoal && (restored.GoalID.Valid || got.GoalID.Valid) {
				t.Errorf("goal_id = %v / %v, want NULL", restored.GoalID, got.GoalID)
			}
			if !deleteGoal && (restored.GoalID.Bytes != goal || got.GoalID.Bytes != goal) {
				t.Errorf("goal_id = %v / %v, want %s", restored.GoalID, got.GoalID, goal)
			}
		})
	}
}
