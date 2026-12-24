package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// insertTxDecision inserts a decisions row directly; a nil workspaceID stores
// SQL NULL.
func insertTxDecision(t *testing.T, d *DB, workspaceID any) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := d.conn.ExecContext(context.Background(),
		`INSERT INTO decisions (id, workspace_id, title, context, decision, rationale)
		 VALUES (?1, ?2, 't', 'c', 'd', 'r')`, id.String(), workspaceID)
	if err != nil {
		t.Fatalf("insert decision: %v", err)
	}
	return id
}

func readDecisionInTx(t *testing.T, d *DB, id uuid.UUID) error {
	t.Helper()
	ctx := context.Background()
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	got, err := NewDecisionStore(d).decisionByIDTx(ctx, tx, id)
	if err == nil && got.ID != id {
		t.Errorf("read back id = %s, want %s", got.ID, id)
	}
	return err
}

// TestDecisionStore_DecisionByIDTx_OtherWorkspaceInvisible: a configured
// store sees neither another workspace's row nor a NULL-workspace row.
// [F1224-105]
func TestDecisionStore_DecisionByIDTx_OtherWorkspaceInvisible(t *testing.T) {
	t.Parallel()
	d, err := openTemplated(t, context.Background(), ":memory:", uuid.NewString())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	for name, workspaceID := range map[string]any{"other workspace": uuid.NewString(), "null workspace": nil} {
		id := insertTxDecision(t, d, workspaceID)
		if err := readDecisionInTx(t, d, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s: err = %v, want sql.ErrNoRows", name, err)
		}
	}
}

// TestDecisionStore_DecisionByIDTx_OwnAndLegacyVisible: a configured store
// reads its own row, and an unconfigured store reads any row. [F1224-105]
func TestDecisionStore_DecisionByIDTx_OwnAndLegacyVisible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := uuid.NewString()
	cases := []struct {
		name        string
		configured  string
		workspaceID any
	}{
		{"own workspace", own, own},
		{"unconfigured reads a workspace row", "", uuid.NewString()},
		{"unconfigured reads a null row", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := openTemplated(t, ctx, ":memory:", tc.configured)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = d.Close() })
			id := insertTxDecision(t, d, tc.workspaceID)
			if err := readDecisionInTx(t, d, id); err != nil {
				t.Errorf("decisionByIDTx: %v", err)
			}
		})
	}
}
