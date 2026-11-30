package gtd_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	statusCompleted = "completed"
	statusPending   = "pending"
)

// TestReconcileMergedPRs_ExactMatch_PG_AutoApplies covers the happy path on
// the Postgres backend: seed a task with branch_name="feature/x", call match
// with HeadRef="feature/x" → match returned + BatchCompleteTasksByPRMatch
// actually flips the row.
func TestReconcileMergedPRs_ExactMatch_PG_AutoApplies(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "do the thing", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	branch := "feature/x"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{BranchName: &branch}); err != nil {
		t.Fatalf("UpdateTask seed branch: %v", err)
	}

	prURL := "https://github.com/owner/repo/pull/1"
	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:      prURL,
		HeadRef:  branch,
		MergedAt: time.Now().UTC(),
		Title:    "feat: x",
		Body:     "closes the task",
		Repo:     "owner/repo",
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(result.Matches))
	}
	m := result.Matches[0]
	if m.TaskID != task.ID {
		t.Errorf("matched task = %s, want %s", m.TaskID, task.ID)
	}
	if m.Reason != gtd.MatchReasonBranchNameExact {
		t.Errorf("reason = %q, want branch_name_exact", m.Reason)
	}
	if m.PRUrl != prURL {
		t.Errorf("PRUrl = %q, want %q", m.PRUrl, prURL)
	}

	applied, err := store.BatchCompleteTasksByPRMatch(ctx, result.Matches)
	if err != nil {
		t.Fatalf("BatchComplete: %v", err)
	}
	if len(applied) != 1 {
		t.Errorf("applied = %d, want 1", len(applied))
	}
	if !applied[task.ID] {
		t.Errorf("applied map missing task %s", task.ID)
	}

	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != statusCompleted {
		t.Errorf("status = %q, want completed", got.Status)
	}
	if !got.PRUrl.Valid || got.PRUrl.String != prURL {
		t.Errorf("pr_url = %+v, want %q", got.PRUrl, prURL)
	}
}

// TestReconcileMergedPRs_PG_Idempotent: 2nd identical call returns 0 changes.
func TestReconcileMergedPRs_PG_Idempotent(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "do once", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	branch := "feature/idem"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{BranchName: &branch}); err != nil {
		t.Fatalf("seed branch: %v", err)
	}

	prURL := "https://github.com/owner/repo/pull/2"
	prs := []gtd.MergedPR{{URL: prURL, HeadRef: branch, MergedAt: time.Now().UTC()}}

	// First call.
	r1, err := gtd.MatchMergedPRs(ctx, store, prs, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("first MatchMergedPRs: %v", err)
	}
	applied1, err := store.BatchCompleteTasksByPRMatch(ctx, r1.Matches)
	if err != nil {
		t.Fatalf("first batch: %v", err)
	}
	if len(applied1) != 1 {
		t.Fatalf("first applied = %d, want 1", len(applied1))
	}

	// Second call with same payload — task already 'completed', matcher should
	// skip it (filtered out of pending/in_progress in matchSingle).
	r2, err := gtd.MatchMergedPRs(ctx, store, prs, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("second MatchMergedPRs: %v", err)
	}
	if len(r2.Matches) != 0 {
		t.Errorf("second match count = %d, want 0 (matcher should skip completed)", len(r2.Matches))
	}
	applied2, err := store.BatchCompleteTasksByPRMatch(ctx, r2.Matches)
	if err != nil {
		t.Fatalf("second batch: %v", err)
	}
	if len(applied2) != 0 {
		t.Errorf("second applied = %d, want 0", len(applied2))
	}
}

// TestReconcileMergedPRs_PG_NoMatch: task w/ branch_name="feature/y" not
// touched by PR head_ref="feature/x".
func TestReconcileMergedPRs_PG_NoMatch(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "untouched", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	branch := "feature/y"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{BranchName: &branch}); err != nil {
		t.Fatalf("seed branch: %v", err)
	}

	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:     "https://github.com/owner/repo/pull/3",
		HeadRef: "feature/x", // different
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 0 {
		t.Errorf("matches = %d, want 0", len(result.Matches))
	}
	if result.NoMatch != 1 {
		t.Errorf("no_match count = %d, want 1", result.NoMatch)
	}

	// Confirm the task is still pending.
	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != statusPending {
		t.Errorf("status changed despite no match: got %q", got.Status)
	}
}

// TestReconcileMergedPRs_PG_MultipleSameBranch_PicksMostRecent: 2 pending
// tasks with branch_name="feature/x" → reconcile picks the most-recent
// (highest updated_at), the other surfaces as ambiguous.
func TestReconcileMergedPRs_PG_MultipleSameBranch_PicksMostRecent(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	branch := "feature/dup"

	older, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "older", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask older: %v", err)
	}
	if _, err := store.UpdateTask(ctx, older.ID, gtd.UpdateTaskParams{BranchName: &branch}); err != nil {
		t.Fatalf("seed older branch: %v", err)
	}

	// Ensure a clock gap so updated_at differs.
	time.Sleep(20 * time.Millisecond)
	newer, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "newer", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask newer: %v", err)
	}
	if _, err := store.UpdateTask(ctx, newer.ID, gtd.UpdateTaskParams{BranchName: &branch}); err != nil {
		t.Fatalf("seed newer branch: %v", err)
	}

	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:     "https://github.com/owner/repo/pull/4",
		HeadRef: branch,
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(result.Matches))
	}
	if result.Matches[0].TaskID != newer.ID {
		t.Errorf("picked = %s, want newer = %s", result.Matches[0].TaskID, newer.ID)
	}
	if len(result.Ambiguous) != 1 {
		t.Fatalf("ambiguous count = %d, want 1", len(result.Ambiguous))
	}
	if result.Ambiguous[0].TaskID != older.ID {
		t.Errorf("ambiguous = %s, want older = %s", result.Ambiguous[0].TaskID, older.ID)
	}
}

// TestReconcileMergedPRs_PG_PRURLMatch: task w/ pr_url already set, reconcile
// w/ same URL auto-closes.
func TestReconcileMergedPRs_PG_PRURLMatch(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "url-linked", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	prURL := "https://github.com/owner/repo/pull/5"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{PRUrl: &prURL}); err != nil {
		t.Fatalf("seed pr_url: %v", err)
	}

	// Note: pass HeadRef as something that does NOT match any branch — proves
	// the match came from pr_url, not branch.
	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:     prURL,
		HeadRef: "no-such-branch",
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(result.Matches))
	}
	if result.Matches[0].Reason != gtd.MatchReasonPRURLExact {
		t.Errorf("reason = %q, want pr_url_exact", result.Matches[0].Reason)
	}

	if _, err := store.BatchCompleteTasksByPRMatch(ctx, result.Matches); err != nil {
		t.Fatalf("BatchComplete: %v", err)
	}
	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != statusCompleted {
		t.Errorf("status = %q, want completed", got.Status)
	}
}

// TestReconcileMergedPRs_PG_CaseInsensitivePRURL: PR URL match is
// case-insensitive (GitHub allows mixed case in the path segments).
func TestReconcileMergedPRs_PG_CaseInsensitivePRURL(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "case-test", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	stored := "https://github.com/Wayne997035/wayneblacktea/pull/7"
	if _, err := store.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{PRUrl: &stored}); err != nil {
		t.Fatalf("seed pr_url: %v", err)
	}

	// Different case in the org segment.
	supplied := "https://github.com/wayne997035/wayneblacktea/pull/7"
	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL: supplied, HeadRef: "irrelevant",
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1 (case-insensitive)", len(result.Matches))
	}
}

// TestMatchMergedPRs_FixPRIgnoresPRURL is the regression test for GTD
// 7261e78b (F981-03): a kind="fix-pr" task's pr_url conventionally points at
// the PR that EXPOSED the bug, not the one fixing it. Reproduces the exact
// 2026-08-01 false positive (task 8d5fc94c, PR #149): a fix-pr task with
// pr_url set to the exposing PR's URL and no branch_name yet must NOT
// auto-close when that PR merges.
//
// Mutation self-proof (manually verified during development, not re-run
// automatically): reverting the kind=="fix-pr" filter in matchSinglePR's
// pr_url_exact block makes this test fail — the task reappears in
// result.Matches with Reason=pr_url_exact.
//
// [F1124-11] Also guards validator.KindFixPR: the filter now compares
// against that constant, so changing its value turns this test red.
func TestMatchMergedPRs_FixPRIgnoresPRURL(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	prURL := "https://github.com/owner/repo/pull/149"
	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title:    "review-debt: fix modeof race",
		Priority: 3,
		Kind:     "fix-pr",
		PRUrl:    &prURL,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// Payload mirrors the 2026-08-01 repro: only the exposing PR (#149) is in
	// the merged-PR list; the task has no branch_name yet (fix not started).
	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:      prURL,
		HeadRef:  "",
		MergedAt: time.Now().UTC(),
		Title:    "fix: mcp capability refactor",
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	for _, m := range result.Matches {
		if m.TaskID == task.ID {
			t.Fatalf("fix-pr task %s matched via %s — pr_url_exact must be skipped for kind=fix-pr", task.ID, m.Reason)
		}
	}
	if len(result.Matches) != 0 {
		t.Errorf("matches = %d, want 0 (only the fix-pr task exists in this test)", len(result.Matches))
	}
	if result.NoMatch != 1 {
		t.Errorf("no_match count = %d, want 1", result.NoMatch)
	}

	got, err := store.GetTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if got.Status != statusPending {
		t.Errorf("status = %q, want pending (must not auto-close on pr_url_exact for fix-pr)", got.Status)
	}
}

// TestMatchMergedPRs_FixPRStillMatchesViaBranchName verifies the fallback the
// F981-03 fix relies on: a fix-pr task CAN still auto-close, but only via
// branch_name_exact — the fix narrows the match condition, it does not
// exclude fix-pr tasks from matching altogether.
func TestMatchMergedPRs_FixPRStillMatchesViaBranchName(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	branch := "fix/modeof-race"
	task, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title:      "review-debt: fix modeof race",
		Priority:   3,
		Kind:       "fix-pr",
		BranchName: &branch,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL:      "https://github.com/owner/repo/pull/150",
		HeadRef:  branch,
		MergedAt: time.Now().UTC(),
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(result.Matches))
	}
	if result.Matches[0].TaskID != task.ID {
		t.Errorf("matched task = %s, want %s", result.Matches[0].TaskID, task.ID)
	}
	if result.Matches[0].Reason != gtd.MatchReasonBranchNameExact {
		t.Errorf("reason = %q, want branch_name_exact", result.Matches[0].Reason)
	}
}

// TestMatchMergedPRs_SharedPRURL_NonFixPRStillMatches: if a pr_url happens to
// be shared by a fix-pr task and a non-fix-pr task (unusual but possible),
// only the fix-pr task is excluded from pr_url_exact candidacy — the
// non-fix-pr task can still match. Pins the F981-03 implementation point:
// the filter operates on matchSinglePR's local candidate list, not by
// dropping the PR from consideration entirely.
func TestMatchMergedPRs_SharedPRURL_NonFixPRStillMatches(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	prURL := "https://github.com/owner/repo/pull/151"
	fixPRTask, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "review-debt", Priority: 3, Kind: "fix-pr", PRUrl: &prURL,
	})
	if err != nil {
		t.Fatalf("CreateTask fixPRTask: %v", err)
	}
	featureTask, err := store.CreateTask(ctx, gtd.CreateTaskParams{
		Title: "feature work", Priority: 3, Kind: "feature", PRUrl: &prURL,
	})
	if err != nil {
		t.Fatalf("CreateTask featureTask: %v", err)
	}

	result, err := gtd.MatchMergedPRs(ctx, store, []gtd.MergedPR{{
		URL: prURL, HeadRef: "irrelevant", MergedAt: time.Now().UTC(),
	}}, gtd.AssumeSameRepo)
	if err != nil {
		t.Fatalf("MatchMergedPRs: %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d, want 1", len(result.Matches))
	}
	if result.Matches[0].TaskID != featureTask.ID {
		t.Errorf("matched task = %s, want feature task %s (fix-pr task %s must be excluded)",
			result.Matches[0].TaskID, featureTask.ID, fixPRTask.ID)
	}
	if result.Matches[0].Reason != gtd.MatchReasonPRURLExact {
		t.Errorf("reason = %q, want pr_url_exact", result.Matches[0].Reason)
	}
}

const (
	// f203FailMarker is the activity_log notes fragment that arms the failure
	// trigger installed by installActivityLogFailureTrigger. Only the match
	// whose PRHeadRef carries it makes the activity_log INSERT fail.
	f203FailMarker = "F203FAILMARKER"
	// f203InjectedMsg is the message the trigger raises; assertion [F1124-81/1]
	// looks for it to prove the failure came from the injected trigger.
	f203InjectedMsg = "f203 injected activity_log failure"
)

// installActivityLogFailureTrigger installs a BEFORE INSERT trigger on
// activity_log that raises f203InjectedMsg for any row whose notes contain
// f203FailMarker, and drops it again on cleanup. The function/trigger names
// carry a random suffix because the pool (and database) is shared by the whole
// package. [F1124-81]
func installActivityLogFailureTrigger(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	fn := "f203_fail_fn_" + suffix
	trg := "f203_fail_trg_" + suffix

	createFn := fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF NEW.notes LIKE '%%%s%%' THEN
		RAISE EXCEPTION '%s';
	END IF;
	RETURN NEW;
END;
$$`, fn, f203FailMarker, f203InjectedMsg)
	if _, err := pool.Exec(ctx, createFn); err != nil {
		t.Fatalf("create trigger function %s: %v", fn, err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON activity_log`, trg)); err != nil {
			t.Errorf("drop trigger %s: %v", trg, err)
		}
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn)); err != nil {
			t.Errorf("drop function %s: %v", fn, err)
		}
	})

	createTrg := fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON activity_log FOR EACH ROW EXECUTE FUNCTION %s()`, trg, fn)
	if _, err := pool.Exec(ctx, createTrg); err != nil {
		t.Fatalf("create trigger %s: %v", trg, err)
	}
}

// TestBatchCompleteTasksByPRMatch_PG_ActivityLogFailureRollsBackTaskUpdate pins
// [F1124-80]: marking a task completed and writing its pr_auto_close audit row
// are one unit. A batch of two matches where the second match's activity_log
// INSERT fails (injected by trigger) MUST roll the first match's "mark
// completed" back too, instead of leaving task A completed with no audit row.
// [F1124-81]
func TestBatchCompleteTasksByPRMatch_PG_ActivityLogFailureRollsBackTaskUpdate(t *testing.T) {
	pool := openTestPgPool(t)
	store := newPgGTDStore(pool, nil)
	ctx := context.Background()

	installActivityLogFailureTrigger(t, pool)

	taskA, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "f203 task A", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := store.CreateTask(ctx, gtd.CreateTaskParams{Title: "f203 task B", Priority: 3})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}

	// PR numbers are random so the activity_log count below cannot be polluted
	// by rows an earlier run left behind in the shared database.
	prURLA := fmt.Sprintf("https://github.com/o/r/pull/%d", uuid.New().ID())
	prURLB := fmt.Sprintf("https://github.com/o/r/pull/%d", uuid.New().ID())
	mergedAt := time.Now().UTC()
	matches := []gtd.Match{
		{TaskID: taskA.ID, Reason: gtd.MatchReasonBranchNameExact, PRUrl: prURLA, PRHeadRef: "feature/f203-a", MergedAt: mergedAt},
		{TaskID: taskB.ID, Reason: gtd.MatchReasonBranchNameExact, PRUrl: prURLB, PRHeadRef: "feature/" + f203FailMarker, MergedAt: mergedAt},
	}

	_, batchErr := store.BatchCompleteTasksByPRMatch(ctx, matches)

	// [F1124-81/1] the batch fails, and it fails because of the injected trigger.
	if batchErr == nil {
		t.Errorf("[F1124-81/1] BatchCompleteTasksByPRMatch error = nil, want the injected failure %q", f203InjectedMsg)
	} else if !strings.Contains(batchErr.Error(), f203InjectedMsg) {
		t.Errorf("[F1124-81/1] BatchCompleteTasksByPRMatch error = %v, want it to contain %q", batchErr, f203InjectedMsg)
	}

	// [F1124-81/2] task A (whose own audit row was fine) is not left completed.
	gotA, err := store.GetTaskByID(ctx, taskA.ID)
	if err != nil {
		t.Fatalf("GetTaskByID A: %v", err)
	}
	if gotA.Status != statusPending {
		t.Errorf("[F1124-81/2] task A status = %q, want %q (its completion must roll back with the failed batch)", gotA.Status, statusPending)
	}
	if gotA.PRUrl.Valid {
		t.Errorf("[F1124-81/2] task A pr_url = %q, want unset after rollback", gotA.PRUrl.String)
	}

	// [F1124-81/3] task B (whose audit row failed) is not left completed either.
	gotB, err := store.GetTaskByID(ctx, taskB.ID)
	if err != nil {
		t.Fatalf("GetTaskByID B: %v", err)
	}
	if gotB.Status != statusPending {
		t.Errorf("[F1124-81/3] task B status = %q, want %q (its completion must roll back with the failed batch)", gotB.Status, statusPending)
	}

	// [F1124-81/4] no pr_auto_close audit row for A survived. A Scan error is
	// fatal: swallowing it into a zero count would make this check vacuously green.
	var auditRows int64
	if err := pool.QueryRow(
		ctx,
		`SELECT count(*) FROM activity_log WHERE action = 'pr_auto_close' AND strpos(notes, $1) > 0`,
		prURLA,
	).Scan(&auditRows); err != nil {
		t.Fatalf("[F1124-81/4] count activity_log rows for task A: %v", err)
	}
	if auditRows != 0 {
		t.Errorf("[F1124-81/4] activity_log pr_auto_close rows for task A = %d, want 0 (audit row must roll back with the batch)", auditRows)
	}
}

// TestBatchCompleteTasksByPRMatch_PG_OppositeOrderBatchesDoNotDeadlock is the
// [F1124-83] guard: two reconcile batches that touch the same two tasks in
// opposite order run concurrently, and neither may fail. A trigger keeps each
// batch's first UPDATE in flight for 500ms so both take their first row lock
// before either reaches its second; without TaskID ordering PostgreSQL aborts
// one batch with a deadlock (40P01).
func TestBatchCompleteTasksByPRMatch_PG_OppositeOrderBatchesDoNotDeadlock(t *testing.T) {
	pool := openTestPgPool(t)
	ctx := context.Background()
	ws := uuid.New()
	s := newPgGTDStore(pool, &ws)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	fn, trg, marker := "f112483_sleep_fn_"+suffix, "f112483_sleep_trg_"+suffix, "f112483"+suffix[:10]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF NEW.pr_url LIKE '%%%s%%' THEN
		PERFORM pg_sleep(0.5);
	END IF;
	RETURN NULL;
END;
$$`, fn, marker)); err != nil {
		t.Fatalf("create sleep function: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON tasks`, trg))
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
	})
	createTrigger := fmt.Sprintf(`CREATE TRIGGER %s AFTER UPDATE ON tasks FOR EACH ROW EXECUTE FUNCTION %s()`, trg, fn)
	if _, err := pool.Exec(ctx, createTrigger); err != nil {
		t.Fatalf("create sleep trigger: %v", err)
	}

	a, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "f1124-83 A", Priority: 3})
	if err != nil {
		t.Fatalf("create task A: %v", err)
	}
	b, err := s.CreateTask(ctx, gtd.CreateTaskParams{Title: "f1124-83 B", Priority: 3})
	if err != nil {
		t.Fatalf("create task B: %v", err)
	}
	match := func(id uuid.UUID, tag string) gtd.Match {
		return gtd.Match{
			TaskID: id, Reason: gtd.MatchReasonBranchNameExact,
			PRUrl: fmt.Sprintf("https://github.com/o/%s/pull/%d-%s", marker, uuid.New().ID(), tag), PRHeadRef: "feature/f1124-83-" + tag,
		}
	}
	batches := [2][]gtd.Match{
		{match(a.ID, "1a"), match(b.ID, "1b")},
		{match(b.ID, "2b"), match(a.ID, "2a")},
	}
	var wg sync.WaitGroup
	var errs [2]error
	start := make(chan struct{})
	for i := range batches {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = s.BatchCompleteTasksByPRMatch(ctx, batches[i])
		}(i)
	}
	close(start)
	wg.Wait()

	for i, e := range errs {
		if e == nil {
			continue
		}
		var pgErr *pgconn.PgError
		if errors.As(e, &pgErr) && pgErr.Code == "40P01" {
			t.Errorf("[F1124-83/1] batch %d deadlocked: %v", i+1, e)
		} else {
			t.Errorf("[F1124-83/2] batch %d failed: %v", i+1, e)
		}
	}
}
