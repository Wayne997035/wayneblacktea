package gtd_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
)

// TestStore_WithTx_CreateTask_UnknownProject_ReturnsErrProjectNotFound: the
// project guard on CreateTask holds inside a transaction (the shape confirm_plan
// and the proposal accept use): an unknown project is ErrProjectNotFound (never
// ErrNotFound), nothing is inserted, and the same tx stays usable, so a task
// under a real project is created in it and rolling back leaves no row.
// [F1203-65]
func TestStore_WithTx_CreateTask_UnknownProject_ReturnsErrProjectNotFound(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	wsID := uuid.New()
	store := newPgGTDStore(pool, &wsID)

	proj, err := store.CreateProject(ctx, gtd.CreateProjectParams{
		Name: "pg-tx-create-task-" + wsID.String()[:8], Title: "t", Area: "a",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	missing := uuid.New()
	task, err := store.WithTx(tx).CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-tx-rejected", ProjectID: &missing})
	if !errors.Is(err, gtd.ErrProjectNotFound) {
		t.Fatalf("CreateTask(unknown project) in tx: err = %v, want errors.Is(err, gtd.ErrProjectNotFound)", err)
	}
	if errors.Is(err, gtd.ErrNotFound) {
		t.Errorf("err = %v, must not be errors.Is(err, gtd.ErrNotFound)", err)
	}
	if task != nil {
		t.Errorf("CreateTask(unknown project) returned task %v, want nil", task.ID)
	}

	if _, err := store.WithTx(tx).CreateTask(ctx, gtd.CreateTaskParams{Title: "pg-tx-accepted", ProjectID: &proj.ID}); err != nil {
		t.Fatalf("CreateTask(valid project) in the same tx after the rejection: %v", err)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE workspace_id = $1`, wsID).Scan(&n); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	if n != 0 {
		t.Errorf("tasks after rollback = %d, want 0", n)
	}
}
