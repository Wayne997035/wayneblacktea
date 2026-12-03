package gtd_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
)

// testerActor is the deletedBy/actor value every gtd_test package test uses
// (goconst: this literal recurs across delete/restore test files in this
// package — store_postgres_test.go, store_postgres_softdelete_test.go, and
// both orchestration test files — so it is named once here rather than
// repeated as a bare string in each).
const testerActor = "tester"

// fakeDeleteProjectAdapter is a scripted gtd.DeleteProjectAdapter. Unlike the
// delete-task fake it records the call order AND is driven by a name->error
// map, because the thing most worth asserting here is the ORDER of thirteen
// cleanup steps: every one of them filters on "the tasks under this project",
// and any that runs after DeleteTaskRows silently matches nothing.
type fakeDeleteProjectAdapter struct {
	beginTxErr error

	exists      bool
	precheckErr error

	// locked is what LockTaskRows reports as the ids it locked.
	locked  []uuid.UUID
	lockErr error

	// deleted, when non-nil, is what DeleteTaskRows reports as the ids it
	// deleted; nil means it deleted exactly the locked set, as the real
	// adapters do when nothing moves in after the lock.
	deleted []uuid.UUID

	// failOn maps a recorded call name to the error that call returns.
	failOn map[string]error

	commitErr error

	calls        []string
	rollbackDone bool

	// Recorded arguments from the two soft-delete calls (F191-04/F191-06),
	// so tests can assert the deletionID/deletedAt/deletedBy DeleteProject
	// Orchestration generated/threaded through are the SAME values on both,
	// and that the audit's taskCount is the number of locked tasks.
	snapshotDeletionID uuid.UUID
	snapshotDeletedAt  time.Time
	snapshotDeletedBy  string
	auditDeletionID    uuid.UUID
	auditDeletedBy     string
	auditTaskCount     int
}

func (f *fakeDeleteProjectAdapter) record(name string) error {
	f.calls = append(f.calls, name)
	return f.failOn[name]
}

func (f *fakeDeleteProjectAdapter) BeginTx(context.Context) error {
	f.calls = append(f.calls, "BeginTx")
	return f.beginTxErr
}

func (f *fakeDeleteProjectAdapter) WorkspacePrecheck(context.Context) (bool, error) {
	f.calls = append(f.calls, "WorkspacePrecheck")
	if f.precheckErr != nil {
		return false, f.precheckErr
	}
	return f.exists, nil
}

func (f *fakeDeleteProjectAdapter) LockTaskRows(context.Context) ([]uuid.UUID, error) {
	f.calls = append(f.calls, callLockTaskRows)
	if f.lockErr != nil {
		return nil, f.lockErr
	}
	return f.locked, nil
}

// callLockTaskRows is the recorded name of the LockTaskRows step.
const callLockTaskRows = "LockTaskRows"

// newIDs returns n fresh task ids.
func newIDs(n int) []uuid.UUID {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.New()
	}
	return ids
}

func (f *fakeDeleteProjectAdapter) CleanupWorkSessionTasks(context.Context) error {
	return f.record("CleanupWorkSessionTasks")
}

func (f *fakeDeleteProjectAdapter) NullifyWorkSessionsCurrentTask(context.Context) error {
	return f.record("NullifyWorkSessionsCurrentTask")
}

func (f *fakeDeleteProjectAdapter) CleanupCompletionCandidates(context.Context) error {
	return f.record("CleanupCompletionCandidates")
}

func (f *fakeDeleteProjectAdapter) ResetPromotedVisionItems(context.Context) error {
	return f.record("ResetPromotedVisionItems")
}

func (f *fakeDeleteProjectAdapter) NullifyDecisionTaskRefs(context.Context) error {
	return f.record("NullifyDecisionTaskRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyKnowledgeItemTaskRefs(context.Context) error {
	return f.record("NullifyKnowledgeItemTaskRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyActivityLogProjectRefs(context.Context) error {
	return f.record("NullifyActivityLogProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyDecisionProjectRefs(context.Context) error {
	return f.record("NullifyDecisionProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyKnowledgeItemProjectRefs(context.Context) error {
	return f.record("NullifyKnowledgeItemProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifySessionHandoffProjectRefs(context.Context) error {
	return f.record("NullifySessionHandoffProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyWorkSessionProjectRefs(context.Context) error {
	return f.record("NullifyWorkSessionProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyVisionItemProjectRefs(context.Context) error {
	return f.record("NullifyVisionItemProjectRefs")
}

func (f *fakeDeleteProjectAdapter) NullifyProceduralMemoryProjectRefs(context.Context) error {
	return f.record("NullifyProceduralMemoryProjectRefs")
}

// SnapshotProjectAndTasks / WriteDeletionAuditLog are now wired into
// DeleteProjectOrchestration (F191-04/F191-06): SnapshotProjectAndTasks runs
// right after LockTaskRows (before any cleanup), WriteDeletionAuditLog right
// before Commit. The fake also records the deletionID/deletedBy/deletedAt it
// was called with so tests can assert they are the SAME values passed to
// both methods, and that WriteDeletionAuditLog's taskCount is the number of
// locked tasks.
func (f *fakeDeleteProjectAdapter) SnapshotProjectAndTasks(
	_ context.Context, deletionID uuid.UUID, deletedAt time.Time, deletedBy string,
) error {
	f.snapshotDeletionID, f.snapshotDeletedAt, f.snapshotDeletedBy = deletionID, deletedAt, deletedBy
	return f.record("SnapshotProjectAndTasks")
}

func (f *fakeDeleteProjectAdapter) WriteDeletionAuditLog(_ context.Context, deletionID uuid.UUID, deletedBy string, taskCount int) error {
	f.auditDeletionID, f.auditDeletedBy, f.auditTaskCount = deletionID, deletedBy, taskCount
	return f.record("WriteDeletionAuditLog")
}

func (f *fakeDeleteProjectAdapter) DeleteTaskRows(context.Context) ([]uuid.UUID, error) {
	if f.deleted != nil {
		return f.deleted, f.record("DeleteTaskRows")
	}
	return f.locked, f.record("DeleteTaskRows")
}

func (f *fakeDeleteProjectAdapter) DeleteProjectRow(context.Context) error {
	return f.record("DeleteProjectRow")
}

func (f *fakeDeleteProjectAdapter) Commit(context.Context) error {
	f.calls = append(f.calls, callCommit)
	return f.commitErr
}

func (f *fakeDeleteProjectAdapter) Rollback(context.Context) {
	f.calls = append(f.calls, "Rollback")
	f.rollbackDone = true
}

// callCommit is the recorded name of the Commit step, named once so the
// happy-path list and the "was it committed?" checks cannot drift apart.
const callCommit = "Commit"

// happyPathCalls is the exact sequence a successful delete must produce. It
// is written out rather than generated so that reordering a step in the
// production code fails this test instead of silently agreeing with it.
var happyPathCalls = []string{
	"BeginTx",
	"WorkspacePrecheck",
	callLockTaskRows,
	"SnapshotProjectAndTasks",
	"CleanupWorkSessionTasks",
	"NullifyWorkSessionsCurrentTask",
	"CleanupCompletionCandidates",
	"ResetPromotedVisionItems",
	"NullifyDecisionTaskRefs",
	"NullifyKnowledgeItemTaskRefs",
	"NullifyActivityLogProjectRefs",
	"NullifyDecisionProjectRefs",
	"NullifyKnowledgeItemProjectRefs",
	"NullifySessionHandoffProjectRefs",
	"NullifyWorkSessionProjectRefs",
	"NullifyVisionItemProjectRefs",
	"NullifyProceduralMemoryProjectRefs",
	"DeleteTaskRows",
	"DeleteProjectRow",
	"WriteDeletionAuditLog",
	callCommit,
	"Rollback",
}

// TestDeleteProjectOrchestration_HappyPathOrder is the central guard. Red
// line #9 forbids foreign keys, so nothing in the database notices a cleanup
// that runs too late: DeleteTaskRows removes the very rows the task-level
// cleanups select, and a cleanup moved after it matches zero rows while
// still reporting success. That failure is invisible at runtime and shows up
// only as a column pointing at a task that no longer exists.
func TestDeleteProjectOrchestration_HappyPathOrder(t *testing.T) {
	f := &fakeDeleteProjectAdapter{exists: true, locked: newIDs(7)}
	deletedAt := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)

	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, deletedAt, "", f)
	if err != nil {
		t.Fatalf("happy path must not error, got %v", err)
	}
	if n != 7 {
		t.Errorf("returned task count = %d, want 7 (the count read inside the tx)", n)
	}
	if !reflect.DeepEqual(f.calls, happyPathCalls) {
		t.Errorf("call sequence mismatch\n got: %v\nwant: %v", f.calls, happyPathCalls)
	}

	// [F191-04/F191-06, design 1] deletionID/deletedAt/deletedBy must be
	// generated/read ONCE and carried unchanged into both the snapshot and
	// the audit write — a pruner cutoff landing between two different
	// deletedAt values on the same logical group would delete half of it.
	if f.snapshotDeletionID != f.auditDeletionID {
		t.Errorf("snapshot deletionID %s != audit deletionID %s — not the same delete group",
			f.snapshotDeletionID, f.auditDeletionID)
	}
	if !f.snapshotDeletedAt.Equal(deletedAt) {
		t.Errorf("snapshot deletedAt = %v, want the value the caller passed in (%v)", f.snapshotDeletedAt, deletedAt)
	}
	if f.snapshotDeletedBy != testerActor || f.auditDeletedBy != testerActor {
		t.Errorf("deletedBy not threaded through: snapshot=%q audit=%q", f.snapshotDeletedBy, f.auditDeletedBy)
	}
	if f.auditTaskCount != 7 {
		t.Errorf("audit taskCount = %d, want 7 (the number of locked tasks)", f.auditTaskCount)
	}
}

// TestDeleteProjectOrchestration_EveryTaskCleanupPrecedesTheRowDelete states
// the ordering rule above as a property rather than as one fixed list, so it
// keeps biting when a new cleanup is added to the sequence — the fixed list
// would just be updated alongside it.
func TestDeleteProjectOrchestration_EveryTaskCleanupPrecedesTheRowDelete(t *testing.T) {
	f := &fakeDeleteProjectAdapter{exists: true}
	if _, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	idx := func(name string) int {
		for i, c := range f.calls {
			if c == name {
				return i
			}
		}
		t.Fatalf("%s was never called — the orchestration dropped a cleanup step", name)
		return -1
	}

	deleteRows := idx("DeleteTaskRows")
	// Every cleanup whose predicate is "task_id IN (tasks of this project)".
	for _, cleanup := range []string{
		"CleanupWorkSessionTasks",
		"NullifyWorkSessionsCurrentTask",
		"CleanupCompletionCandidates",
		"ResetPromotedVisionItems",
		"NullifyDecisionTaskRefs",
		"NullifyKnowledgeItemTaskRefs",
	} {
		if idx(cleanup) > deleteRows {
			t.Errorf("%s runs AFTER DeleteTaskRows — its rows are already gone, so it silently matches nothing",
				cleanup)
		}
	}
	if idx("DeleteProjectRow") < deleteRows {
		t.Error("DeleteProjectRow runs before DeleteTaskRows; the project row must go last")
	}
}

// TestDeleteProjectOrchestration_MissingProjectIsSilentNoOp pins the contract
// shared with DeleteTaskOrchestration: deleting something already gone is a
// quiet zero, not an error, so a retried delete does not look like a failure.
func TestDeleteProjectOrchestration_MissingProjectIsSilentNoOp(t *testing.T) {
	f := &fakeDeleteProjectAdapter{exists: false, locked: newIDs(99)}

	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
	if err != nil {
		t.Fatalf("a missing project must not error, got %v", err)
	}
	if n != 0 {
		t.Errorf("returned %d, want 0 — nothing was deleted", n)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "Delete") || strings.HasPrefix(c, "Nullify") || strings.HasPrefix(c, "Cleanup") ||
			c == "SnapshotProjectAndTasks" || c == "WriteDeletionAuditLog" {
			t.Fatalf("precheck said the project is not in this workspace, yet %s ran", c)
		}
	}
	if !f.rollbackDone {
		t.Error("the transaction was left open after the no-op")
	}
}

// TestDeleteProjectOrchestration_CountIsReadBeforeAnyDeletion proves the
// returned number counts what was actually removed. Reading it after
// DeleteTaskRows would always return 0 — and 0 is indistinguishable from
// "this project had no tasks", so the bug would read as a valid answer.
func TestDeleteProjectOrchestration_CountIsReadBeforeAnyDeletion(t *testing.T) {
	f := &fakeDeleteProjectAdapter{exists: true, locked: newIDs(3)}
	if _, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	lockAt, deleteAt := -1, -1
	for i, c := range f.calls {
		switch c {
		case callLockTaskRows:
			lockAt = i
		case "DeleteTaskRows":
			deleteAt = i
		}
	}
	if lockAt == -1 || deleteAt == -1 {
		t.Fatalf("probe broken: LockTaskRows=%d DeleteTaskRows=%d in %v", lockAt, deleteAt, f.calls)
	}
	if lockAt > deleteAt {
		t.Error("LockTaskRows runs after DeleteTaskRows — the count would always be 0")
	}
}

// TestDeleteProjectOrchestration_StepFailureStopsAndRollsBack walks every
// step: each one, when it fails, must abort the sequence, name itself in the
// error, and leave nothing committed. A step whose error is swallowed would
// commit a half-cleaned project.
func TestDeleteProjectOrchestration_StepFailureStopsAndRollsBack(t *testing.T) {
	steps := []string{
		"SnapshotProjectAndTasks",
		"CleanupWorkSessionTasks",
		"NullifyWorkSessionsCurrentTask",
		"CleanupCompletionCandidates",
		"ResetPromotedVisionItems",
		"NullifyDecisionTaskRefs",
		"NullifyKnowledgeItemTaskRefs",
		"NullifyActivityLogProjectRefs",
		"NullifyDecisionProjectRefs",
		"NullifyKnowledgeItemProjectRefs",
		"NullifySessionHandoffProjectRefs",
		"NullifyWorkSessionProjectRefs",
		"NullifyVisionItemProjectRefs",
		"NullifyProceduralMemoryProjectRefs",
		"DeleteTaskRows",
		"DeleteProjectRow",
		"WriteDeletionAuditLog",
	}
	for _, step := range steps {
		t.Run(step, func(t *testing.T) {
			boom := fmt.Errorf("%s exploded", step)
			f := &fakeDeleteProjectAdapter{
				exists: true,
				locked: newIDs(5),
				failOn: map[string]error{step: boom},
			}

			n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
			if err == nil {
				t.Fatalf("%s failed but the orchestration reported success", step)
			}
			if !errors.Is(err, boom) {
				t.Errorf("error does not wrap the underlying failure: %v", err)
			}
			if n != 0 {
				t.Errorf("returned %d tasks on a failed delete, want 0", n)
			}
			for _, c := range f.calls {
				if c == callCommit {
					t.Fatalf("%s failed, yet the transaction was committed", step)
				}
			}
			if !f.rollbackDone {
				t.Errorf("%s failed without a rollback", step)
			}
			if last := f.calls[len(f.calls)-2]; last != step {
				t.Errorf("steps kept running after %s failed; sequence was %v", step, f.calls)
			}
		})
	}
}

// TestDeleteProjectOrchestration_BeginAndPrecheckAndCountFailures covers the
// three calls that happen before the step loop.
func TestDeleteProjectOrchestration_BeginAndPrecheckAndCountFailures(t *testing.T) {
	boom := errors.New("boom")

	t.Run("BeginTx", func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{beginTxErr: boom}
		_, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
		if !errors.Is(err, boom) {
			t.Fatalf("want wrapped boom, got %v", err)
		}
		if f.rollbackDone {
			t.Error("rolled back a transaction that never opened")
		}
	})

	t.Run("WorkspacePrecheck", func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{precheckErr: boom}
		_, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
		if !errors.Is(err, boom) {
			t.Fatalf("want wrapped boom, got %v", err)
		}
		if !f.rollbackDone {
			t.Error("precheck failed without a rollback")
		}
	})

	t.Run(callLockTaskRows, func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{exists: true, lockErr: boom}
		_, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
		if !errors.Is(err, boom) {
			t.Fatalf("want wrapped boom, got %v", err)
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "Cleanup") || strings.HasPrefix(c, "Nullify") {
				t.Fatalf("LockTaskRows failed, yet %s ran", c)
			}
		}
	})
}

// TestDeleteProjectOrchestration_CommitFailureIsReported guards the last
// step: a failed commit must not be reported as a successful delete.
func TestDeleteProjectOrchestration_CommitFailureIsReported(t *testing.T) {
	boom := errors.New("commit refused")
	f := &fakeDeleteProjectAdapter{exists: true, locked: newIDs(4), commitErr: boom}

	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
	if !errors.Is(err, boom) {
		t.Fatalf("want wrapped commit error, got %v", err)
	}
	if n != 0 {
		t.Errorf("returned %d tasks after a failed commit, want 0", n)
	}
}

// TestDeleteProjectOrchestration_TaskSetChanged pins the delete_project
// confirm check: the ids DeleteTaskRows actually deleted must be the set the
// step-1 preview digested, or the whole delete rolls back before the project
// row goes. [PR #200 SE-01]
func TestDeleteProjectOrchestration_TaskSetChanged(t *testing.T) {
	previewed := []uuid.UUID{uuid.New()}
	movedIn := uuid.New()
	contains := func(calls []string, name string) bool {
		for _, c := range calls {
			if c == name {
				return true
			}
		}
		return false
	}

	t.Run("different set refused", func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{exists: true, locked: previewed, deleted: append([]uuid.UUID{movedIn}, previewed...)}
		n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), gtd.TaskSetDigest(previewed), f)
		if !errors.Is(err, gtd.ErrProjectTasksChanged) {
			t.Fatalf("err = %v, want ErrProjectTasksChanged", err)
		}
		if n != 0 {
			t.Errorf("n = %d, want 0", n)
		}
		for _, call := range []string{"DeleteProjectRow", "WriteDeletionAuditLog", "Commit"} {
			if contains(f.calls, call) {
				t.Errorf("%s ran after the task set changed; the delete must stop before it", call)
			}
		}
		if !f.rollbackDone {
			t.Error("Rollback did not run")
		}
	})

	t.Run("same set commits", func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{exists: true, locked: previewed}
		digest := gtd.TaskSetDigest(previewed)
		if _, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), digest, f); err != nil {
			t.Fatalf("matching set must delete, got %v", err)
		}
		if !contains(f.calls, "Commit") {
			t.Error("Commit did not run for a matching set")
		}
	})

	// "" skips only the preview check: the locked set here is not the
	// previewed one, and the delete still commits because it deletes exactly
	// what it locked. Deleted-vs-locked is TestDeleteProjectOrchestration_
	// DeletedVsLocked's job. [PR #200 SE-R2-01]
	t.Run("empty expected skips the preview check", func(t *testing.T) {
		f := &fakeDeleteProjectAdapter{exists: true, locked: append([]uuid.UUID{movedIn}, previewed...)}
		if _, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f); err != nil {
			t.Fatalf(`expectedTaskSet "" must skip the preview check, got %v`, err)
		}
		if !contains(f.calls, "Commit") {
			t.Error(`Commit did not run with expectedTaskSet ""`)
		}
	})
}

// A previewed task moved out before the lock leaves the locked set short of
// the preview: the delete is refused before anything is written, not after
// the snapshot and cleanups have run. [PR #200 SE-R2-01]
func TestDeleteProjectOrchestration_LockedSetMismatch(t *testing.T) {
	previewed := newIDs(2)
	f := &fakeDeleteProjectAdapter{exists: true, locked: previewed[:1]}
	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), gtd.TaskSetDigest(previewed), f)
	if !errors.Is(err, gtd.ErrProjectTasksChanged) {
		t.Fatalf("err = %v (n=%d), want ErrProjectTasksChanged", err, n)
	}
	for _, c := range f.calls {
		if c == "SnapshotProjectAndTasks" || c == "DeleteTaskRows" || c == "ResetPromotedVisionItems" ||
			strings.HasPrefix(c, "Cleanup") || strings.HasPrefix(c, "Nullify") {
			t.Errorf("%s ran after the locked set failed the preview check", c)
		}
	}
	if !f.rollbackDone {
		t.Error("Rollback did not run")
	}
}

// With no preview to check (""), deleting a task that was never locked — one
// moved in after the lock, so never snapshotted or cleaned — is still
// refused. [PR #200 SE-R2-01]
func TestDeleteProjectOrchestration_DeletedVsLocked(t *testing.T) {
	locked := newIDs(1)
	f := &fakeDeleteProjectAdapter{exists: true, locked: locked, deleted: append([]uuid.UUID{uuid.New()}, locked...)}
	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), "", f)
	if !errors.Is(err, gtd.ErrProjectTasksChanged) {
		t.Fatalf("err = %v (n=%d), want ErrProjectTasksChanged", err, n)
	}
	if n != 0 {
		t.Errorf("n = %d, want 0", n)
	}
	if slices.Contains(f.calls, callCommit) {
		t.Error("Commit ran although the deleted set differs from the locked set")
	}
	if !f.rollbackDone {
		t.Error("Rollback did not run")
	}
}

// The count returned and written to the audit row is the number of locked
// tasks, which the set check guarantees is the number deleted. [PR #200
// SE-R2-01, DBI-R2-01]
func TestDeleteProjectOrchestration_CountFromLocked(t *testing.T) {
	locked := newIDs(3)
	f := &fakeDeleteProjectAdapter{exists: true, locked: locked}
	n, err := gtd.DeleteProjectOrchestration(context.Background(), uuid.New(), testerActor, time.Now().UTC(), gtd.TaskSetDigest(locked), f)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 3 {
		t.Errorf("returned count = %d, want 3 (the locked tasks)", n)
	}
	if f.auditTaskCount != 3 {
		t.Errorf("audit taskCount = %d, want 3 (the locked tasks)", f.auditTaskCount)
	}
}
