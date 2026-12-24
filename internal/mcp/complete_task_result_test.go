package mcp

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// resultTestWorkspace is the fixed non-nil workspace the outcome rows written
// by these tests must carry.
var resultTestWorkspace = uuid.MustParse("7f1c2f0e-5b2a-4a53-9d0a-1f2e3d4c5b6a")

// newResultServer is a Server over a real SQLite :memory: database with every
// tool registered through MCPServer().
func newResultServer(t *testing.T) (*Server, *server.MCPServer) {
	t.Helper()
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: ":memory:",
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	srv, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(srv.waitBackground)
	ws := resultTestWorkspace
	srv.workspaceID = &ws
	return srv, srv.MCPServer()
}

// completeViaRPC calls complete_task over the real tools/call entry point.
// resultJSON is the raw JSON value of "result"; "" omits the key.
func completeViaRPC(t *testing.T, ms *server.MCPServer, id uuid.UUID, resultJSON string) (bool, string) {
	t.Helper()
	args := fmt.Sprintf(`{"task_id":%q}`, id.String())
	if resultJSON != "" {
		args = fmt.Sprintf(`{"task_id":%q,"result":%s}`, id.String(), resultJSON)
	}
	return unknownArgsRPCResult(t, ms, context.Background(), "complete_task", args)
}

func outcomesFor(t *testing.T, s *Server, id uuid.UUID) []outcome.Outcome {
	t.Helper()
	all, err := s.outcome.ListRecentOutcomes(context.Background(), nil, "task", 50)
	if err != nil {
		t.Fatalf("ListRecentOutcomes: %v", err)
	}
	var out []outcome.Outcome
	for _, o := range all {
		if o.EntityID == id {
			out = append(out, o)
		}
	}
	return out
}

func assertOneOutcome(t *testing.T, s *Server, id uuid.UUID, wantResult string) outcome.Outcome {
	t.Helper()
	rows := outcomesFor(t, s, id)
	if len(rows) != 1 {
		t.Fatalf("outcome rows = %d, want exactly 1: %+v", len(rows), rows)
	}
	if rows[0].Result != wantResult {
		t.Errorf("result = %q, want %q", rows[0].Result, wantResult)
	}
	return rows[0]
}

func assertResultWorkspace(t *testing.T, o outcome.Outcome) {
	t.Helper()
	if o.WorkspaceID == nil || *o.WorkspaceID != resultTestWorkspace {
		t.Errorf("workspace_id = %v, want %s", o.WorkspaceID, resultTestWorkspace)
	}
}

// [F1224-141] complete_task with result writes the real outcome, one row.
func TestHandleCompleteTask_WithResult_WritesRealOutcome(t *testing.T) {
	t.Parallel()
	for _, result := range []string{"success", "partial", "failure"} {
		t.Run(result, func(t *testing.T) {
			s, ms := newResultServer(t)
			id := seedTaskWithDueDate(t, s, "")

			isErr, text := completeViaRPC(t, ms, id, `"`+result+`"`)
			if isErr {
				t.Fatalf("complete_task: %s", text)
			}
			assertResultWorkspace(t, assertOneOutcome(t, s, id, result))
		})
	}
}

// [F1224-141] a later call carrying result finalizes the draft in place.
func TestHandleCompleteTask_ResultFinalizesDraft(t *testing.T) {
	t.Parallel()
	s, ms := newResultServer(t)
	id := seedTaskWithDueDate(t, s, "")

	if isErr, text := completeViaRPC(t, ms, id, ""); isErr {
		t.Fatalf("first complete_task: %s", text)
	}
	draft := assertOneOutcome(t, s, id, outcomeResultUnknown)

	if isErr, text := completeViaRPC(t, ms, id, `"failure"`); isErr {
		t.Fatalf("second complete_task: %s", text)
	}
	final := assertOneOutcome(t, s, id, "failure")
	if final.ID != draft.ID {
		t.Errorf("finalized row id = %s, want the draft id %s", final.ID, draft.ID)
	}
}

// [F1224-142] omitted or empty result keeps the draft behaviour.
func TestHandleCompleteTask_EmptyResult_SeedsDraft(t *testing.T) {
	t.Parallel()
	s, ms := newResultServer(t)
	id := seedTaskWithDueDate(t, s, "")

	if isErr, text := completeViaRPC(t, ms, id, `""`); isErr {
		t.Fatalf("complete_task: %s", text)
	}
	assertOneOutcome(t, s, id, outcomeResultUnknown)
}

// [F1224-143] a bad result is rejected before anything is written.
func TestHandleCompleteTask_InvalidResult_NothingWritten(t *testing.T) {
	t.Parallel()
	const enumMsg = "result must be one of: success, failure, partial"
	const typeMsg = "result must be a string"
	for _, tc := range []struct{ name, raw, want string }{
		{"not in enum", `"done"`, enumMsg},
		{"number", `1`, typeMsg},
		{"null", `null`, typeMsg},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ms := newResultServer(t)
			id := seedTaskWithDueDate(t, s, "")

			isErr, text := completeViaRPC(t, ms, id, tc.raw)
			if !isErr || text != tc.want {
				t.Errorf("isError=%v text=%q, want error %q", isErr, text, tc.want)
			}
			task, err := s.gtd.GetTaskByID(context.Background(), id)
			if err != nil {
				t.Fatalf("GetTaskByID: %v", err)
			}
			if task.Status != taskStatusPending {
				t.Errorf("task status = %q, want pending", task.Status)
			}
			if rows := outcomesFor(t, s, id); len(rows) != 0 {
				t.Errorf("outcome rows = %d, want 0", len(rows))
			}
		})
	}
}

// failingOutcomeStore rejects every result write.
type failingOutcomeStore struct{ outcome.StoreIface }

func (failingOutcomeStore) CreateOutcome(context.Context, outcome.CreateOutcomeParams) (outcome.Outcome, error) {
	return outcome.Outcome{}, errors.New("disk full")
}

func (failingOutcomeStore) FinalizeDraft(
	context.Context, uuid.UUID, outcome.CreateOutcomeParams,
) (outcome.Outcome, error) {
	return outcome.Outcome{}, errors.New("disk full")
}

// [F1224-144] a failed result write does not fail the completion.
func TestHandleCompleteTask_ResultWriteFailure_TaskStillSucceeds(t *testing.T) {
	t.Parallel()
	s, ms := newResultServer(t)
	id := seedTaskWithDueDate(t, s, "")
	s.outcome = failingOutcomeStore{s.outcome}

	isErr, text := completeViaRPC(t, ms, id, `"success"`)
	if isErr {
		t.Fatalf("complete_task must succeed, got error: %s", text)
	}
	task, err := s.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Status != taskStatusCompleted {
		t.Errorf("task status = %q, want completed", task.Status)
	}
}

// deadlineOutcomeStore records the deadline of the ctx each new row was
// written with.
type deadlineOutcomeStore struct {
	outcome.StoreIface
	remaining []time.Duration
}

func (d *deadlineOutcomeStore) CreateOutcome(
	ctx context.Context, p outcome.CreateOutcomeParams,
) (outcome.Outcome, error) {
	var left time.Duration
	if dl, ok := ctx.Deadline(); ok {
		left = time.Until(dl)
	}
	d.remaining = append(d.remaining, left)
	return d.StoreIface.CreateOutcome(ctx, p)
}

func assertBoundedDeadline(t *testing.T, d *deadlineOutcomeStore) {
	t.Helper()
	if len(d.remaining) == 0 {
		t.Fatal("no outcome write was attempted")
	}
	for _, left := range d.remaining {
		if left <= 0 || left > 10*time.Second {
			t.Errorf("write ctx deadline = %v from now, want within (0, 10s]", left)
		}
	}
}

// cancelAfterApplyStore cancels the caller's ctx the moment a completion has
// been applied.
type cancelAfterApplyStore struct {
	gtd.StoreIface
	cancel context.CancelFunc
}

func (c *cancelAfterApplyStore) CompleteTask(ctx context.Context, id uuid.UUID, artifact *string) (*db.Task, error) {
	task, err := c.StoreIface.CompleteTask(ctx, id, artifact)
	c.cancel()
	return task, err
}

func (c *cancelAfterApplyStore) BatchCompleteTasksByPRMatch(
	ctx context.Context, matches []gtd.Match,
) (map[uuid.UUID]bool, error) {
	applied, err := c.StoreIface.BatchCompleteTasksByPRMatch(ctx, matches)
	c.cancel()
	return applied, err
}

// [F1224-149] the result is still written after the caller disconnects.
func TestHandleCompleteTask_ResultSurvivesCancel(t *testing.T) {
	t.Parallel()
	s, _ := newResultServer(t)
	id := seedTaskWithDueDate(t, s, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spy := &deadlineOutcomeStore{StoreIface: s.outcome}
	realOutcome := s.outcome
	s.outcome = spy
	s.gtd = &cancelAfterApplyStore{StoreIface: s.gtd, cancel: cancel}

	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"task_id": id.String(), "result": "success"}
	res, err := seam(s, "complete_task", s.handleCompleteTask)(ctx, req)
	if err != nil || res.IsError {
		t.Fatalf("complete_task: err=%v res=%+v", err, res)
	}
	if ctx.Err() == nil {
		t.Fatal("caller ctx was not cancelled; the test proves nothing")
	}
	s.outcome = realOutcome
	assertOneOutcome(t, s, id, "success")
	assertBoundedDeadline(t, spy)
}

// [F1224-149] same for the MCP reconcile confirm path.
func TestMCPReconcileConfirm_CallerCancelled(t *testing.T) {
	t.Parallel()
	s, _ := newResultServer(t)
	s.reconcileResolverOverride = gtd.AssumeSameRepo
	branch := "feature/cancelled-caller"
	task := seedBranchedTask(t, s, "cancelled-caller-task", branch)

	preview := extractReconcileToken(t, callReconcile(t, s, map[string]any{
		"merged_prs": []map[string]any{{"url": "https://github.com/o/r/pull/7", "head_ref": branch, "repo": "o/r"}},
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	spy := &deadlineOutcomeStore{StoreIface: s.outcome}
	realOutcome := s.outcome
	s.outcome = spy
	s.gtd = &cancelAfterApplyStore{StoreIface: s.gtd, cancel: cancel}

	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"confirm": true, "reconcile_token": preview.ReconcileToken}
	res, err := s.handleReconcileMergedPRs(ctx, req)
	if err != nil || res.IsError {
		t.Fatalf("confirm: err=%v res=%+v", err, res)
	}
	if ctx.Err() == nil {
		t.Fatal("caller ctx was not cancelled; the test proves nothing")
	}
	s.outcome = realOutcome
	assertOneOutcome(t, s, task.ID, "success")
	assertBoundedDeadline(t, spy)
}
