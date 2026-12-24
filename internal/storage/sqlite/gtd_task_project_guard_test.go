package sqlite

// SQLite coverage for the task writers' project guard; the Postgres twin (with
// the concurrency probes) lives in
// internal/gtd/create_task_pg_concurrent_test.go.

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
)

func guardProject(t *testing.T, s *GTDStore) uuid.UUID {
	t.Helper()
	name := "guard-" + uuid.NewString()
	p, err := s.CreateProject(context.Background(), gtd.CreateProjectParams{Name: name, Title: name})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p.ID
}

// guardRows returns how many tasks point at project, and whether task is still
// in own with its original title.
func guardRows(t *testing.T, d *DB, project, task, own uuid.UUID) (pointing int, unchanged bool) {
	t.Helper()
	var kept int
	if err := d.conn.QueryRowContext(context.Background(), `SELECT
		(SELECT count(*) FROM tasks WHERE project_id = ?1),
		(SELECT count(*) FROM tasks WHERE id = ?2 AND project_id = ?3 AND title = 'stays')`,
		project.String(), task.String(), own.String()).Scan(&pointing, &kept); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	return pointing, kept == 1
}

// createInTx runs CreateTaskTx in its own transaction and commits on success.
func createInTx(t *testing.T, s *GTDStore, p gtd.CreateTaskParams) (uuid.UUID, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.db.conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := s.CreateTaskTx(ctx, tx, p)
	if err != nil {
		return uuid.UUID{}, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return id, nil
}

// rawInsert executes an insert statement directly, so no earlier read can do
// the refusing. It returns the number of rows inserted.
func rawInsert(t *testing.T, s *GTDStore, query string, project any) int64 {
	t.Helper()
	//nolint:unqueryvet // query is the production statement constant under test; every value is bound
	res, err := s.db.conn.ExecContext(context.Background(), query,
		uuid.NewString(), s.db.workspaceArg(), project, "raw", nil, 3, nil, nil, nil, nil,
		"general", nil, nil, "[]", nowRFC3339(), "unsorted", nil)
	if err != nil {
		t.Fatalf("raw insert: %v", err)
	}
	return affected(t, res)
}

func rawMove(t *testing.T, s *GTDStore, task uuid.UUID, project any) int64 {
	t.Helper()
	res, err := s.db.conn.ExecContext(context.Background(), updateTaskSQL,
		task.String(), "moved", nil, 3, nil, nil, nil, nil, "pending", "general", nil, nil, nil,
		nowRFC3339(), s.db.workspaceArg(), nil, 1, project)
	if err != nil {
		t.Fatalf("raw update: %v", err)
	}
	return affected(t, res)
}

func affected(t *testing.T, res sql.Result) int64 {
	t.Helper()
	n, err := res.RowsAffected()
	if err != nil {
		t.Fatalf("RowsAffected: %v", err)
	}
	return n
}

// assertWritersRefuse checks each writer's error, then runs its statement
// alone: the error could come from the earlier read.
func assertWritersRefuse(t *testing.T, s *GTDStore, task, project uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	create := gtd.CreateTaskParams{ProjectID: &project, Title: "no"}
	if _, err := s.CreateTask(ctx, create); !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Errorf("CreateTask = %v, want ErrProjectNotFound", err)
	}
	if _, err := createInTx(t, s, create); !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Errorf("CreateTaskTx = %v, want ErrProjectNotFound", err)
	}
	move := gtd.UpdateTaskParams{Project: &gtd.ProjectRef{ID: &project}}
	if _, err := s.UpdateTask(ctx, task, move); !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Errorf("UpdateTask = %v, want ErrProjectNotFound", err)
	}
	if n := rawInsert(t, s, createTaskSQL, project.String()); n != 0 {
		t.Errorf("CreateTask's statement inserted %d rows, want 0", n)
	}
	if n := rawInsert(t, s, createTaskTxSQL, project.String()); n != 0 {
		t.Errorf("CreateTaskTx's statement inserted %d rows, want 0", n)
	}
	if n := rawMove(t, s, task, project.String()); n != 0 {
		t.Errorf("UpdateTask's statement changed %d rows, want 0", n)
	}
}

// [F1224-177] All three task writers refuse a project that is not in their
// workspace, and do so in the statement that writes.
func TestTaskWriters_ProjectGuardInStatement(t *testing.T) {
	ctx := context.Background()
	mine, theirs, d, _ := openGoalWorkspaces(t)
	own := guardProject(t, mine)
	task, err := mine.CreateTask(ctx, gtd.CreateTaskParams{ProjectID: &own, Title: "stays"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	bad := map[string]uuid.UUID{"unknown project": uuid.New(), "other workspace": guardProject(t, theirs)}
	for name, project := range bad {
		t.Run(name, func(t *testing.T) {
			assertWritersRefuse(t, mine, task.ID, project)
			pointing, unchanged := guardRows(t, d, project, task.ID, own)
			if pointing != 0 || !unchanged {
				t.Errorf("tasks pointing at the refused project = %d, existing task unchanged = %v", pointing, unchanged)
			}
		})
	}

	t.Run("no project and clearing still work", func(t *testing.T) {
		if _, err := mine.CreateTask(ctx, gtd.CreateTaskParams{Title: "loose"}); err != nil {
			t.Errorf("CreateTask without a project: %v", err)
		}
		if _, err := createInTx(t, mine, gtd.CreateTaskParams{Title: "loose tx"}); err != nil {
			t.Errorf("CreateTaskTx without a project: %v", err)
		}
		cleared, err := mine.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{Project: &gtd.ProjectRef{}})
		if err != nil {
			t.Fatalf("UpdateTask clearing the project: %v", err)
		}
		if cleared.ProjectID.Valid {
			t.Error("project_id was not cleared")
		}
		// positive control: the raw statements do write when the project is there
		if n := rawInsert(t, mine, createTaskSQL, own.String()); n != 1 {
			t.Errorf("CreateTask's statement with a real project inserted %d rows, want 1", n)
		}
		if n := rawMove(t, mine, task.ID, own.String()); n != 1 {
			t.Errorf("UpdateTask's statement with a real project changed %d rows, want 1", n)
		}
	})
}

// sqliteTaskColumns are the columns the two task inserts set.
var sqliteTaskColumns = []string{
	"workspace_id", "project_id", "title", "description", "status", "priority", "importance", "context",
	"assignee", "due_date", "artifact", "kind", "branch_name", "pr_url", "commit_shas", "area", "completed_at",
	"vision_item_id",
}

const sqliteTaskRowSQL = `SELECT workspace_id, project_id, title, description, status, priority, importance, context,
	assignee, due_date, artifact, kind, branch_name, pr_url, commit_shas, area, completed_at,
	vision_item_id, created_at, updated_at
	FROM tasks WHERE id = ?1`

func assertSQLiteTaskRow(t *testing.T, d *DB, id uuid.UUID, want map[string]string) {
	t.Helper()
	got := make([]sql.NullString, len(sqliteTaskColumns)+2)
	dst := make([]any, len(got))
	for i := range got {
		dst[i] = &got[i]
	}
	if err := d.conn.QueryRowContext(context.Background(), sqliteTaskRowSQL, id.String()).Scan(dst...); err != nil {
		t.Fatalf("read task row: %v", err)
	}
	for i, col := range sqliteTaskColumns {
		wantValue, set := want[col]
		if got[i].Valid != set || got[i].String != wantValue {
			t.Errorf("%s = (%q, set %v), want (%q, set %v)", col, got[i].String, got[i].Valid, wantValue, set)
		}
	}
	created, updated := got[len(got)-2], got[len(got)-1]
	if _, err := time.Parse(time.RFC3339, created.String); err != nil || created != updated {
		t.Errorf("created_at = %q, updated_at = %q, want one timestamp", created.String, updated.String)
	}
}

// [F1224-177] Every parameter of both inserts lands in its own column.
func TestTaskWriters_AllColumnsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _, d, _ := openGoalWorkspaces(t)
	workspace, ok := s.db.workspaceArg().(string)
	if !ok {
		t.Fatalf("probe broken: workspaceArg = %T", s.db.workspaceArg())
	}
	project := guardProject(t, s)
	due := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	dueText, ok := nullTimeArg(&due).(string)
	if !ok {
		t.Fatalf("probe broken: nullTimeArg = %T", nullTimeArg(&due))
	}
	importance := int16(2)
	branch, prURL := "feat/round-trip", "https://github.com/o/r/pull/7"
	vision := uuid.New()
	actor := gtd.CanonicalActors[0]
	full := gtd.CreateTaskParams{
		ProjectID: &project, Title: "rt-title", Description: "rt-description", Priority: 1,
		Assignee: actor, DueDate: &due, Importance: &importance, Context: "rt-context",
		Kind: "refactor", BranchName: &branch, PRUrl: &prURL, VisionItemID: &vision, Area: "rt-area",
	}
	wantFull := map[string]string{
		"workspace_id": workspace, "project_id": project.String(), "title": "rt-title",
		"description": "rt-description", "status": "pending", "priority": "1", "importance": "2",
		"context": "rt-context", "assignee": actor, "due_date": dueText, "kind": "refactor",
		"branch_name": branch, "pr_url": prURL, "commit_shas": "[]", "area": "rt-area",
		"vision_item_id": vision.String(),
	}
	wantBare := map[string]string{
		"workspace_id": workspace, "title": "rt-bare", "status": "pending", "priority": "3",
		"kind": "general", "commit_shas": "[]", "area": "unsorted",
	}

	writers := map[string]func(gtd.CreateTaskParams) (uuid.UUID, error){
		"CreateTask": func(p gtd.CreateTaskParams) (uuid.UUID, error) {
			task, err := s.CreateTask(ctx, p)
			if err != nil {
				return uuid.UUID{}, err
			}
			return task.ID, nil
		},
		"CreateTaskTx": func(p gtd.CreateTaskParams) (uuid.UUID, error) { return createInTx(t, s, p) },
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			id, err := write(full)
			if err != nil {
				t.Fatalf("full: %v", err)
			}
			assertSQLiteTaskRow(t, d, id, wantFull)
			bare, err := write(gtd.CreateTaskParams{Title: "rt-bare"})
			if err != nil {
				t.Fatalf("bare: %v", err)
			}
			assertSQLiteTaskRow(t, d, bare, wantBare)
		})
	}
}
