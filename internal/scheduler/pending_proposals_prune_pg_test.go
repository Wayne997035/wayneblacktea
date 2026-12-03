package scheduler

import (
	"bytes"
	"context"
	"flag"
	"log"
	"log/slog"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// schedulerSkipMigrations are .up.sql files the prune-test runner MUST skip;
// matches the proposal package's batchSkipMigrations.
var schedulerSkipMigrations = map[string]bool{
	"000011_backfill_workspace_id.up.sql": true, // psql `\set` metacommand
}

var testPgPool *pgxpool.Pool

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if testing.Short() {
		return m.Run()
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(
		ctx,
		"pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_sched_test"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres container: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Printf("get connection string: %v", err)
		return 1
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Printf("pgxpool.New: %v", err)
		return 1
	}
	defer pool.Close()

	applyAllUpMigrationsOnce(ctx, pool)

	testPgPool = pool
	return m.Run()
}

func applyAllUpMigrationsOnce(ctx context.Context, pool *pgxpool.Pool) {
	entries, err := migrationfs.FS.ReadDir(".")
	if err != nil {
		log.Fatalf("read embedded migrations dir: %v", err)
	}
	var ups []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		ups = append(ups, name)
	}
	sort.Strings(ups)
	for _, name := range ups {
		if schedulerSkipMigrations[name] {
			continue
		}
		body, err := migrationfs.FS.ReadFile(name)
		if err != nil {
			log.Fatalf("read %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			log.Fatalf("apply %s: %v", name, err)
		}
	}
}

// openSchedulerTestPgPool returns the package-level singleton pool initialised in TestMain.
// Skips with -short.
func openSchedulerTestPgPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	return testPgPool
}

// TestScheduler_DailyPendingProposalsPrune_DeletesOnlyExpiredRows seeds the
// pending_proposals table with a mix of in-window + out-of-window rows then
// runs the prune. Asserts:
//   - resolved (accepted/rejected) rows older than 90 days are deleted
//   - pending decision rows older than 180 days are deleted
//   - pending goal/concept rows older than 180d (and thus also >90d, F184-06's
//     own window) are marked rejected and KEPT — status is asserted, not just
//     row existence, so this test proves pendingProposalsGoalFamilyTTLDryRun's
//     hard-coded value (false) actually marks them, not merely that the row
//     survives (which a status-blind existence check would pass even if the
//     row had been left pending). The mark step runs before the DELETE and
//     sets resolved_at = NOW(), so the 90-day resolved-row DELETE cannot
//     touch them in the same run; they age out on a later run.
//   - in-window rows are KEPT (status untouched)
func TestScheduler_DailyPendingProposalsPrune_DeletesOnlyExpiredRows(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()

	// Seed rows with explicit created_at / resolved_at so we can assert
	// deterministic prune behaviour. Helper builds INSERT for clarity.
	type seed struct {
		id         uuid.UUID
		typ        string
		status     string
		createdAt  time.Time
		resolvedAt *time.Time
		shouldKeep bool
		wantStatus string // asserted only when shouldKeep is true
		label      string
	}
	now := time.Now().UTC()
	resolved100Days := now.AddDate(0, 0, -100)    // outside 90d
	resolved10Days := now.AddDate(0, 0, -10)      // inside 90d
	pendingDecision200 := now.AddDate(0, 0, -200) // outside 180d
	pendingDecision30 := now.AddDate(0, 0, -30)   // inside 180d
	pendingGoal400 := now.AddDate(0, 0, -400)     // outside 180d but type=goal MUST be kept

	rt100 := resolved100Days
	rt10 := resolved10Days

	seeds := []seed{
		{uuid.New(), "decision", "accepted", resolved100Days, &rt100, false, "", "accepted decision >90d"},
		{uuid.New(), "concept", rejectedStatus, resolved100Days, &rt100, false, "", "rejected concept >90d"},
		{uuid.New(), "decision", "accepted", resolved10Days, &rt10, true, "accepted", "accepted decision <90d"},
		{uuid.New(), "decision", pendingStatus, pendingDecision200, nil, false, "", "pending decision >180d"},
		{uuid.New(), "decision", pendingStatus, pendingDecision30, nil, true, pendingStatus, "pending decision <180d"},
		{
			uuid.New(), "goal", pendingStatus, pendingGoal400, nil, true, rejectedStatus,
			"pending goal >180d (F184-06 default: marked rejected, kept)",
		},
		{
			uuid.New(), "concept", pendingStatus, pendingGoal400, nil, true, rejectedStatus,
			"pending concept >180d (F184-06 default: marked rejected, kept)",
		},
	}

	for _, s := range seeds {
		var resolvedArg any
		if s.resolvedAt != nil {
			resolvedArg = *s.resolvedAt
		}
		_, err := pool.Exec(ctx, `INSERT INTO pending_proposals
			(id, type, payload, status, created_at, resolved_at)
			VALUES ($1, $2, '{}'::jsonb, $3, $4, $5)`,
			s.id, s.typ, s.status, s.createdAt, resolvedArg)
		if err != nil {
			t.Fatalf("seed %s: %v", s.label, err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", s.id)
		})
	}

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	// Assert each seed: kept rows still exist (with the expected status),
	// dropped rows are gone.
	for _, s := range seeds {
		var count int
		err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM pending_proposals WHERE id = $1", s.id).Scan(&count)
		if err != nil {
			t.Fatalf("count %s: %v", s.label, err)
		}
		if s.shouldKeep && count != 1 {
			t.Errorf("%s: count = %d, want 1 (should be kept)", s.label, count)
		}
		if !s.shouldKeep && count != 0 {
			t.Errorf("%s: count = %d, want 0 (should be deleted)", s.label, count)
		}
		if s.shouldKeep && count == 1 {
			var gotStatus string
			if err := pool.QueryRow(ctx, "SELECT status FROM pending_proposals WHERE id = $1", s.id).Scan(&gotStatus); err != nil {
				t.Fatalf("status %s: %v", s.label, err)
			}
			if gotStatus != s.wantStatus {
				t.Errorf("%s: status = %q, want %q (kept row must end in the expected status)", s.label, gotStatus, s.wantStatus)
			}
		}
	}
}

// TestRunDailyPendingProposalsPrune_TypeTaskTTL exercises the round-1
// follow-up GTD 947f3f12: pending TypeTask proposals older than 30 days are
// marked status='rejected', reason='ttl-expired-30d', resolved_at=NOW() —
// they are NOT deleted (they age out through the 90d resolved retention so
// the audit trail survives). Fresh TypeTask + already-resolved TypeTask
// rows are left untouched.
func TestRunDailyPendingProposalsPrune_TypeTaskTTL(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()

	now := time.Now().UTC()
	freshCreated := now.AddDate(0, 0, -1)      // 1 day old, inside 30d → keep pending
	staleCreated := now.AddDate(0, 0, -31)     // 31 days old → mark rejected
	staleAccepted := now.AddDate(0, 0, -31)    // already accepted, shouldn't be re-touched
	staleAcceptedRes := now.AddDate(0, 0, -29) // accepted within last 30d (inside 90d resolved retention)

	freshID := uuid.New()
	staleID := uuid.New()
	staleAcceptedID := uuid.New()

	insert := func(id uuid.UUID, status string, createdAt time.Time, resolvedAt *time.Time) {
		t.Helper()
		var resolvedArg any
		if resolvedAt != nil {
			resolvedArg = *resolvedAt
		}
		if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals
			(id, type, payload, status, created_at, resolved_at)
			VALUES ($1, 'task', '{}'::jsonb, $2, $3, $4)`,
			id, status, createdAt, resolvedArg); err != nil {
			t.Fatalf("seed %s status=%s: %v", id, status, err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", id)
		})
	}

	insert(freshID, pendingStatus, freshCreated, nil)
	insert(staleID, pendingStatus, staleCreated, nil)
	rt := staleAcceptedRes
	insert(staleAcceptedID, "accepted", staleAccepted, &rt)

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	// staleID: should now be rejected with reason='ttl-expired-30d'.
	var (
		gotStatus string
		gotReason *string
		gotRes    *time.Time
	)
	err := pool.QueryRow(ctx,
		"SELECT status, reason, resolved_at FROM pending_proposals WHERE id = $1",
		staleID).Scan(&gotStatus, &gotReason, &gotRes)
	if err != nil {
		t.Fatalf("query staleID: %v", err)
	}
	if gotStatus != rejectedStatus {
		t.Errorf("stale TypeTask: status = %q, want %q", gotStatus, rejectedStatus)
	}
	if gotReason == nil || *gotReason != pendingProposalsTaskTTLReason {
		t.Errorf("stale TypeTask: reason = %v, want %q", gotReason, pendingProposalsTaskTTLReason)
	}
	if gotRes == nil {
		t.Errorf("stale TypeTask: resolved_at = nil, want NOW()-ish")
	}

	// freshID: still pending, reason nil.
	var freshStatus string
	var freshReason *string
	if err := pool.QueryRow(ctx,
		"SELECT status, reason FROM pending_proposals WHERE id = $1",
		freshID).Scan(&freshStatus, &freshReason); err != nil {
		t.Fatalf("query freshID: %v", err)
	}
	if freshStatus != pendingStatus {
		t.Errorf("fresh TypeTask: status = %q, want %q", freshStatus, pendingStatus)
	}
	if freshReason != nil {
		t.Errorf("fresh TypeTask: reason = %q, want nil", *freshReason)
	}

	// staleAcceptedID: untouched (was already accepted, still inside 90d).
	var accStatus string
	var accReason *string
	if err := pool.QueryRow(ctx,
		"SELECT status, reason FROM pending_proposals WHERE id = $1",
		staleAcceptedID).Scan(&accStatus, &accReason); err != nil {
		t.Fatalf("query staleAcceptedID: %v", err)
	}
	if accStatus != "accepted" {
		t.Errorf("stale-accepted TypeTask: status = %q, want %q", accStatus, "accepted")
	}
	if accReason != nil {
		t.Errorf("stale-accepted TypeTask: reason = %q, want nil (not re-touched)", *accReason)
	}
}

// TestScheduler_DailyPendingProposalsPrune_RetainsDecisionOutcomeReviewProposals
// is F197-L1's acceptance test: a resolved 'scheduler:decision_outcome_review'
// proposal row older than the 90-day resolved retention MUST survive the
// DELETE — deleting it would let the decision_outcome_review dedup query
// (which treats "a proposal row for this decision has ever existed" as the
// signal) re-propose the same decision. The negative-control row proves the
// exclusion is scoped to this exact proposed_by value, not the whole
// type='task' resolved population: same age, same status, different
// proposed_by, still gets deleted.
func TestScheduler_DailyPendingProposalsPrune_RetainsDecisionOutcomeReviewProposals(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()

	now := time.Now().UTC()
	resolved100Days := now.AddDate(0, 0, -100) // outside 90d

	keptID := uuid.New()
	deletedID := uuid.New()

	seed := func(id uuid.UUID, proposedBy string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals
			(id, type, payload, status, proposed_by, created_at, resolved_at)
			VALUES ($1, 'task', '{}'::jsonb, $2, $3, $4, $4)`,
			id, rejectedStatus, proposedBy, resolved100Days); err != nil {
			t.Fatalf("seed proposed_by=%q: %v", proposedBy, err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", id) })
	}
	seed(keptID, "scheduler:decision_outcome_review")
	seed(deletedID, "api:activity_classifier")

	// F198-R1-01: proposed_by IS NULL, same age/status/type as deletedID —
	// NOT(type = 'task' AND proposed_by = '...') evaluates to NULL (not
	// true) when proposed_by IS NULL, so this row must still be deleted,
	// not permanently exempted alongside the real decision_outcome_review
	// row. nullProposedByID is seeded directly (not via the seed() closure
	// above, which only accepts a string) with an explicit NULL literal.
	nullProposedByID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals
		(id, type, payload, status, proposed_by, created_at, resolved_at)
		VALUES ($1, 'task', '{}'::jsonb, $2, NULL, $3, $3)`,
		nullProposedByID, rejectedStatus, resolved100Days); err != nil {
		t.Fatalf("seed proposed_by=NULL: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", nullProposedByID) })

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	var keptCount, deletedCount int
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM pending_proposals WHERE id = $1", keptID).Scan(&keptCount); err != nil {
		t.Fatalf("count keptID: %v", err)
	}
	if keptCount != 1 {
		t.Errorf("decision_outcome_review proposal: count = %d, want 1 (must survive the 90d resolved-retention delete)", keptCount)
	}
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM pending_proposals WHERE id = $1", deletedID).Scan(&deletedCount); err != nil {
		t.Fatalf("count deletedID: %v", err)
	}
	if deletedCount != 0 {
		t.Errorf("other proposed_by, same age/status: count = %d, want 0 "+
			"(exclusion must not cover the whole type='task' population)", deletedCount)
	}
	var nullProposedByCount int
	nullProposedByRow := pool.QueryRow(ctx, "SELECT COUNT(*) FROM pending_proposals WHERE id = $1", nullProposedByID)
	if err := nullProposedByRow.Scan(&nullProposedByCount); err != nil {
		t.Fatalf("count nullProposedByID: %v", err)
	}
	if nullProposedByCount != 0 {
		t.Errorf("F198-R1-01: proposed_by=NULL, resolved >90d: count = %d, want 0 "+
			"(NULL proposed_by must not be permanently exempted from this DELETE)", nullProposedByCount)
	}
}

// TestScheduler_PendingProposalsPrune_EmptyTableNoPanic verifies the prune
// query is safe to run against an empty table — production may go days with
// no rows to drop.
func TestScheduler_PendingProposalsPrune_EmptyTableNoPanic(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	sc := &Scheduler{disciplinePool: pool}
	// Must not panic on zero-row delete.
	sc.runDailyPendingProposalsPrune()
}

// ---------------------------------------------------------------------------
// F184-06 / F184-07 — goal-family (goal/project/concept/knowledge/playbook)
// 90-day TTL and its dry-run gate.
// ---------------------------------------------------------------------------

// seedPendingProposalAt inserts a pending_proposals row of any type with an
// explicit created_at, so tests can seed deterministic ages. Not scoped to
// goal-family types — also used to seed task/decision rows for the
// cross-contamination test below.
func seedPendingProposalAt(t *testing.T, pool *pgxpool.Pool, typ string, createdAt time.Time) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals
		(id, type, payload, status, created_at, resolved_at)
		VALUES ($1, $2, '{}'::jsonb, 'pending', $3, NULL)`,
		id, typ, createdAt); err != nil {
		t.Fatalf("seed %s proposal: %v", typ, err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", id) })
	return id
}

// queryProposalStatusReason reads back status/reason/resolved_at for id.
func queryProposalStatusReason(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (status string, reason *string, resolvedAt *time.Time) {
	t.Helper()
	if err := pool.QueryRow(
		context.Background(),
		"SELECT status, reason, resolved_at FROM pending_proposals WHERE id = $1", id,
	).Scan(&status, &reason, &resolvedAt); err != nil {
		t.Fatalf("query %s: %v", id, err)
	}
	return status, reason, resolvedAt
}

// TestScheduler_GoalFamilyTTL_Default_MarksStaleRows is the "completely
// unconfigured" acceptance test after the default flip (GTD c0a6c408, decision
// f84ce602): with pendingProposalsGoalFamilyTTLDryRun left completely
// untouched (its hard-coded value, false — no test setup manipulates it),
// running the daily prune against a mix of stale (>90d) and fresh (<90d)
// goal-family rows MUST mark every stale row status='rejected',
// reason='ttl-expired-90d', resolved_at set, and leave every fresh row
// untouched. See TestScheduler_GoalFamilyTTL_DryRunDisabled_MarksStaleRows
// for the explicit-off direction and
// TestScheduler_GoalFamilyTTL_DryRunEnabled_NoWrites for the dry-run
// direction.
func TestScheduler_GoalFamilyTTL_Default_MarksStaleRows(t *testing.T) {
	// [F205-18] default is false: no setup touches the switch, stale rows get marked.
	pool := openSchedulerTestPgPool(t)
	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -95)
	fresh := now.AddDate(0, 0, -10)

	type row struct {
		id        uuid.UUID
		typ       string
		wantStale bool
	}
	var rows []row
	for _, typ := range []string{"goal", "project", "concept", "knowledge", "playbook"} {
		rows = append(
			rows,
			row{seedPendingProposalAt(t, pool, typ, stale), typ, true},
			row{seedPendingProposalAt(t, pool, typ, fresh), typ, false},
		)
	}

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	for _, r := range rows {
		status, reason, resolvedAt := queryProposalStatusReason(t, pool, r.id)
		if r.wantStale {
			if status != rejectedStatus {
				t.Errorf("type=%s id=%s (stale): status = %q, want %q (default must mark)", r.typ, r.id, status, rejectedStatus)
			}
			if reason == nil || *reason != pendingProposalsGoalFamilyTTLReason {
				t.Errorf("type=%s id=%s (stale): reason = %v, want %q", r.typ, r.id, reason, pendingProposalsGoalFamilyTTLReason)
			}
			if resolvedAt == nil {
				t.Errorf("type=%s id=%s (stale): resolved_at = nil, want NOW()-ish", r.typ, r.id)
			}
			continue
		}
		if status != pendingStatus {
			t.Errorf("type=%s id=%s (fresh): status = %q, want %q (must not be touched)", r.typ, r.id, status, pendingStatus)
		}
		if reason != nil {
			t.Errorf("type=%s id=%s (fresh): reason = %q, want nil", r.typ, r.id, *reason)
		}
		if resolvedAt != nil {
			t.Errorf("type=%s id=%s (fresh): resolved_at = %v, want nil", r.typ, r.id, *resolvedAt)
		}
	}
}

// TestScheduler_GoalFamilyTTL_DryRunEnabled_NoWrites is the dry-run direction
// of D-02's "both directions need a case" rule: with
// pendingProposalsGoalFamilyTTLDryRun explicitly set to true, running the
// daily prune against a mix of stale (>90d) and fresh (<90d) goal-family rows
// MUST perform zero UPDATEs and zero DELETEs against any of them. Before the
// default flip this was the default behaviour; now it is the only test that
// guards the dry-run branch of markStaleGoalFamilyProposalsPG.
func TestScheduler_GoalFamilyTTL_DryRunEnabled_NoWrites(t *testing.T) {
	// [F205-19] dry-run explicitly on: stale rows are counted only, nothing is written.
	pool := openSchedulerTestPgPool(t)
	prev := pendingProposalsGoalFamilyTTLDryRun
	pendingProposalsGoalFamilyTTLDryRun = true
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })

	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -95)
	fresh := now.AddDate(0, 0, -10)

	type row struct {
		id  uuid.UUID
		typ string
	}
	var rows []row
	for _, typ := range []string{"goal", "project", "concept", "knowledge", "playbook"} {
		rows = append(
			rows,
			row{seedPendingProposalAt(t, pool, typ, stale), typ},
			row{seedPendingProposalAt(t, pool, typ, fresh), typ},
		)
	}

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	for _, r := range rows {
		status, reason, resolvedAt := queryProposalStatusReason(t, pool, r.id)
		if status != pendingStatus {
			t.Errorf("type=%s id=%s: status = %q, want %q (dry-run must not write)", r.typ, r.id, status, pendingStatus)
		}
		if reason != nil {
			t.Errorf("type=%s id=%s: reason = %q, want nil", r.typ, r.id, *reason)
		}
		if resolvedAt != nil {
			t.Errorf("type=%s id=%s: resolved_at = %v, want nil", r.typ, r.id, *resolvedAt)
		}
	}
}

// TestScheduler_GoalFamilyTTL_DryRunDisabled_MarksStaleRows is F184-06's
// primary acceptance test: the explicit-on direction. With
// pendingProposalsGoalFamilyTTLDryRun explicitly set to false, stale (>90d)
// goal-family rows MUST be marked status='rejected',
// reason='ttl-expired-90d', resolved_at set; fresh (<90d) rows MUST stay
// pending.
func TestScheduler_GoalFamilyTTL_DryRunDisabled_MarksStaleRows(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	prev := pendingProposalsGoalFamilyTTLDryRun
	pendingProposalsGoalFamilyTTLDryRun = false
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })

	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -95)
	fresh := now.AddDate(0, 0, -10)

	type row struct {
		id        uuid.UUID
		typ       string
		wantStale bool
	}
	var rows []row
	for _, typ := range []string{"goal", "project", "concept", "knowledge", "playbook"} {
		rows = append(
			rows,
			row{seedPendingProposalAt(t, pool, typ, stale), typ, true},
			row{seedPendingProposalAt(t, pool, typ, fresh), typ, false},
		)
	}

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	for _, r := range rows {
		status, reason, resolvedAt := queryProposalStatusReason(t, pool, r.id)
		if r.wantStale {
			if status != rejectedStatus {
				t.Errorf("type=%s id=%s (stale): status = %q, want %q", r.typ, r.id, status, rejectedStatus)
			}
			if reason == nil || *reason != pendingProposalsGoalFamilyTTLReason {
				t.Errorf("type=%s id=%s (stale): reason = %v, want %q", r.typ, r.id, reason, pendingProposalsGoalFamilyTTLReason)
			}
			if resolvedAt == nil {
				t.Errorf("type=%s id=%s (stale): resolved_at = nil, want NOW()-ish", r.typ, r.id)
			}
			continue
		}
		if status != pendingStatus {
			t.Errorf("type=%s id=%s (fresh): status = %q, want %q (must not be touched)", r.typ, r.id, status, pendingStatus)
		}
		if reason != nil {
			t.Errorf("type=%s id=%s (fresh): reason = %q, want nil", r.typ, r.id, *reason)
		}
	}
}

// TestScheduler_GoalFamilyTTL_DryRunCount_MatchesActualRows is F184-07's
// count-accuracy test: seeds 3 rows that match the TTL predicate + 2 that
// don't (1 fresh goal-family row, 1 stale but excluded type='task' row),
// calls markStaleGoalFamilyProposalsPG directly first in dry-run mode
// (asserting the reported count is exactly 3, with zero writes), then again
// with dry-run disabled (asserting the actually-marked count is also
// exactly 3). Without this test, F184-07's own claim ("only counts and
// prints a number") has nothing pinning the number itself to be correct —
// printing a constant 0 would pass every other acceptance criterion.
func TestScheduler_GoalFamilyTTL_DryRunCount_MatchesActualRows(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	prev := pendingProposalsGoalFamilyTTLDryRun
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })
	ctx := context.Background()
	now := time.Now().UTC()
	stale := now.AddDate(0, 0, -95)
	fresh := now.AddDate(0, 0, -10)

	// 3 matching: distinct goal-family types, all stale.
	matching := []uuid.UUID{
		seedPendingProposalAt(t, pool, "goal", stale),
		seedPendingProposalAt(t, pool, "concept", stale),
		seedPendingProposalAt(t, pool, "playbook", stale),
	}
	// 2 non-matching: 1 fresh goal-family row, 1 stale but excluded type.
	nonMatching := []uuid.UUID{
		seedPendingProposalAt(t, pool, "project", fresh),
		seedPendingProposalAt(t, pool, "task", stale),
	}

	sc := &Scheduler{disciplinePool: pool}

	// Dry-run (explicitly on): count only, must equal 3, zero writes.
	pendingProposalsGoalFamilyTTLDryRun = true
	gotRows := sc.markStaleGoalFamilyProposalsPG(ctx)
	if gotRows != 3 {
		t.Errorf("dry-run rows = %d, want 3", gotRows)
	}
	for _, id := range matching {
		status, _, _ := queryProposalStatusReason(t, pool, id)
		if status != pendingStatus {
			t.Errorf("matching id=%s: status = %q after dry-run, want %q (dry-run must not write)", id, status, pendingStatus)
		}
	}
	for _, id := range nonMatching {
		status, _, _ := queryProposalStatusReason(t, pool, id)
		if status != pendingStatus {
			t.Errorf("non-matching id=%s: status = %q after dry-run, want %q", id, status, pendingStatus)
		}
	}

	// Explicit off: the same 3 rows must actually get marked; the 2
	// non-matching rows must still be untouched.
	pendingProposalsGoalFamilyTTLDryRun = false
	gotRows = sc.markStaleGoalFamilyProposalsPG(ctx)
	if gotRows != 3 {
		t.Errorf("real-mark rows = %d, want 3", gotRows)
	}
	for _, id := range matching {
		status, _, _ := queryProposalStatusReason(t, pool, id)
		if status != rejectedStatus {
			t.Errorf("matching id=%s: status = %q after real mark, want %q", id, status, rejectedStatus)
		}
	}
	for _, id := range nonMatching {
		status, _, _ := queryProposalStatusReason(t, pool, id)
		if status != pendingStatus {
			t.Errorf("non-matching id=%s: status = %q after real mark, want %q (must never match)", id, status, pendingStatus)
		}
	}
}

// TestScheduler_GoalFamilyTTL_DoesNotTouchTaskOrDecision proves the new
// `type IN (goal,project,concept,knowledge,playbook)` predicate does not
// also match type='task' or type='decision' rows — both already have their
// own narrower TTL (30d, 180d respectively) and must behave identically to
// before this ticket at the 95-day mark (95d > task's 30d cutoff, so task
// is independently marked by the pre-existing branch; 95d < decision's
// 180d cutoff, so decision stays untouched by any branch).
func TestScheduler_GoalFamilyTTL_DoesNotTouchTaskOrDecision(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	prev := pendingProposalsGoalFamilyTTLDryRun
	pendingProposalsGoalFamilyTTLDryRun = false
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })

	now := time.Now().UTC()
	at95Days := now.AddDate(0, 0, -95)
	taskID := seedPendingProposalAt(t, pool, "task", at95Days)
	decisionID := seedPendingProposalAt(t, pool, "decision", at95Days)

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	taskStatus, taskReason, _ := queryProposalStatusReason(t, pool, taskID)
	if taskStatus != rejectedStatus {
		t.Errorf("task@95d: status = %q, want %q (existing 30d branch)", taskStatus, rejectedStatus)
	}
	if taskReason == nil || *taskReason != pendingProposalsTaskTTLReason {
		t.Errorf("task@95d: reason = %v, want %q (must be the 30d branch's reason, not the new 90d one)",
			taskReason, pendingProposalsTaskTTLReason)
	}

	decisionStatus, decisionReason, _ := queryProposalStatusReason(t, pool, decisionID)
	if decisionStatus != pendingStatus {
		t.Errorf("decision@95d: status = %q, want %q (95d < 180d decision cutoff)", decisionStatus, pendingStatus)
	}
	if decisionReason != nil {
		t.Errorf("decision@95d: reason = %q, want nil", *decisionReason)
	}
}

// TestScheduler_GoalFamilyTTL_SQLite_Default_MarksStaleRows is the SQLite-
// backend "completely unconfigured" test after the default flip (GTD
// c0a6c408) — the SQLite twin of
// TestScheduler_GoalFamilyTTL_Default_MarksStaleRows. It lives in this file
// (despite the _pg_test.go name) rather than
// internal/storage/sqlite/proposal_prune_test.go because
// pendingProposalsGoalFamilyTTLDryRun is unexported to that package —
// MarkStaleGoalFamilyProposals's dryRun parameter is always explicitly
// supplied by the caller (see that method's own doc comment), so the only
// way to test "no configuration at all" is through this package's real
// default, dispatched via runDailyPendingProposalsPrune against a real (not
// stubbed) *sqlite.ProposalStore — mirrors the construction pattern in
// cognitive_jobs_sqlite_test.go's openCrossBackendSQLiteDB /
// internal/storage/sqlite/proposal_test.go's openProposalStore.
func TestScheduler_GoalFamilyTTL_SQLite_Default_MarksStaleRows(t *testing.T) {
	ctx := context.Background()
	d, err := sqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := sqlite.NewProposalStore(d)

	now := time.Now().UTC()
	staleID := uuid.New()
	freshID := uuid.New()
	for _, p := range []struct {
		id  uuid.UUID
		age int
	}{{staleID, 95}, {freshID, 10}} {
		if err := store.ImportProposal(ctx, db.PendingProposal{
			ID:        p.id,
			Type:      "goal",
			Payload:   []byte(`{}`),
			Status:    pendingStatus,
			CreatedAt: pgtype.Timestamptz{Time: now.AddDate(0, 0, -p.age), Valid: true},
		}); err != nil {
			t.Fatalf("seed SQLite goal-family proposal (age %dd): %v", p.age, err)
		}
	}

	sc := &Scheduler{pendingProposalsPruneSQLite: store}
	sc.runDailyPendingProposalsPrune()

	got, err := store.Get(ctx, staleID)
	if err != nil {
		t.Fatalf("Get stale: %v", err)
	}
	if got.Status != rejectedStatus {
		t.Errorf("stale status = %q, want %q (default must mark)", got.Status, rejectedStatus)
	}
	if !got.Reason.Valid || got.Reason.String != pendingProposalsGoalFamilyTTLReason {
		t.Errorf("stale reason = %+v, want %q", got.Reason, pendingProposalsGoalFamilyTTLReason)
	}

	fresh, err := store.Get(ctx, freshID)
	if err != nil {
		t.Fatalf("Get fresh: %v", err)
	}
	if fresh.Status != pendingStatus {
		t.Errorf("fresh status = %q, want %q (must not be touched)", fresh.Status, pendingStatus)
	}
	if fresh.Reason.Valid {
		t.Errorf("fresh reason = %q, want invalid/nil", fresh.Reason.String)
	}
}

// TestScheduler_GoalFamilyTTL_SQLite_DryRunEnabled_NoWrites is the SQLite twin
// of TestScheduler_GoalFamilyTTL_DryRunEnabled_NoWrites: with
// pendingProposalsGoalFamilyTTLDryRun explicitly set to true, the SQLite
// dispatch passes dryRun=true to the real *sqlite.ProposalStore and a stale
// goal row stays pending with no reason. It lives in this file for the same
// reason as TestScheduler_GoalFamilyTTL_SQLite_Default_MarksStaleRows (the
// switch is unexported to the sqlite package).
func TestScheduler_GoalFamilyTTL_SQLite_DryRunEnabled_NoWrites(t *testing.T) {
	// Dry-run explicitly on: the SQLite store must receive dryRun=true and write nothing.
	prev := pendingProposalsGoalFamilyTTLDryRun
	pendingProposalsGoalFamilyTTLDryRun = true
	t.Cleanup(func() { pendingProposalsGoalFamilyTTLDryRun = prev })

	ctx := context.Background()
	d, err := sqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := sqlite.NewProposalStore(d)

	now := time.Now().UTC()
	staleID := uuid.New()
	if err := store.ImportProposal(ctx, db.PendingProposal{
		ID:        staleID,
		Type:      "goal",
		Payload:   []byte(`{}`),
		Status:    pendingStatus,
		CreatedAt: pgtype.Timestamptz{Time: now.AddDate(0, 0, -95), Valid: true},
	}); err != nil {
		t.Fatalf("seed SQLite goal-family proposal: %v", err)
	}

	sc := &Scheduler{pendingProposalsPruneSQLite: store}
	sc.runDailyPendingProposalsPrune()

	got, err := store.Get(ctx, staleID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != pendingStatus {
		t.Errorf("status = %q, want %q (dry-run must not write)", got.Status, pendingStatus)
	}
	if got.Reason.Valid {
		t.Errorf("reason = %q, want invalid/nil", got.Reason.String)
	}
}

func TestScheduler_DailyGuardPrune_DeletesExpiredRows(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()
	old := time.Now().UTC().AddDate(0, 0, -45)
	recent := time.Now().UTC().AddDate(0, 0, -5)

	oldEventID := uuid.New()
	recentEventID := uuid.New()
	oldBypassID := uuid.New()
	recentBypassID := uuid.New()

	seedGuardEvent := func(id uuid.UUID, createdAt time.Time) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO guard_events
			(id, session_id, cwd, repo_name, tool_name, tool_input, risk_tier, risk_reason, would_deny, matcher, created_at)
			VALUES ($1, 's', '/repo', 'repo', 'Bash', '{}', 1, 'test', false, 'test', $2)`,
			id, createdAt)
		if err != nil {
			t.Fatalf("seed guard_event %s: %v", id, err)
		}
	}
	seedBypass := func(id uuid.UUID, createdAt time.Time) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO guard_bypasses
			(id, created_at, scope, target, reason, created_by)
			VALUES ($1, $2, 'repo', 'repo', 'test', 'test')`,
			id, createdAt)
		if err != nil {
			t.Fatalf("seed guard_bypass %s: %v", id, err)
		}
	}

	seedGuardEvent(oldEventID, old)
	seedGuardEvent(recentEventID, recent)
	seedBypass(oldBypassID, old)
	seedBypass(recentBypassID, recent)

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyGuardPrune()

	assertGuardEventsCount := func(id uuid.UUID, want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM guard_events WHERE id = $1", id).Scan(&count); err != nil {
			t.Fatalf("count guard_events %s: %v", id, err)
		}
		if count != want {
			t.Fatalf("guard_events id %s count = %d, want %d", id, count, want)
		}
	}
	assertGuardBypassesCount := func(id uuid.UUID, want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM guard_bypasses WHERE id = $1", id).Scan(&count); err != nil {
			t.Fatalf("count guard_bypasses %s: %v", id, err)
		}
		if count != want {
			t.Fatalf("guard_bypasses id %s count = %d, want %d", id, count, want)
		}
	}
	assertGuardEventsCount(oldEventID, 0)
	assertGuardEventsCount(recentEventID, 1)
	assertGuardBypassesCount(oldBypassID, 0)
	assertGuardBypassesCount(recentBypassID, 1)
}

func TestScheduler_DailyGuardPrune_EmptyTableNoPanic(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyGuardPrune()
}

// TestRunDailyPendingProposalsPrune_PartialSuccess_LogsWarn exercises the
// partial-success telemetry path (GTD 0ba91291): when the mark step
// successfully flags ≥1 stale TypeTask row, but the shared ctx deadline
// trips DURING the DELETE step, the function MUST emit a distinct
// warn-level log naming the situation ("mark succeeded but delete timed
// out") so operators have actionable signal — distinct from a generic
// "DELETE failed" warn.
//
// Strategy (chosen): shrink pendingProposalsPruneTimeout to a small window
// + install a between-steps hook that sleeps past the remaining deadline.
// This is deterministic on real Postgres (mark completes in <50 ms on
// near-empty test table; hook sleeps long enough that DELETE always sees
// DeadlineExceeded). The mock-pool alt was not adopted because the
// scheduler holds *pgxpool.Pool directly, and refactoring to an interface
// solely for this test would be a much larger blast radius.
func TestRunDailyPendingProposalsPrune_PartialSuccess_LogsWarn(t *testing.T) {
	pool := openSchedulerTestPgPool(t)
	ctx := context.Background()

	// Seed 1 stale (>30d) pending TypeTask so the mark step has a row to
	// affect → markedRows > 0 → partial-success branch is reachable.
	staleID := uuid.New()
	staleCreated := time.Now().UTC().AddDate(0, 0, -31)
	if _, err := pool.Exec(ctx, `INSERT INTO pending_proposals
		(id, type, payload, status, created_at, resolved_at)
		VALUES ($1, 'task', '{}'::jsonb, 'pending', $2, NULL)`,
		staleID, staleCreated); err != nil {
		t.Fatalf("seed stale TypeTask: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM pending_proposals WHERE id = $1", staleID)
	})

	// Override the timeout so mark fits comfortably (200 ms is >>> mark
	// latency on a near-empty pg16 testcontainer) but the between-steps
	// sleep (300 ms) blows past the remaining deadline before DELETE runs.
	prevTimeout := pendingProposalsPruneTimeout
	pendingProposalsPruneTimeout = 200 * time.Millisecond
	t.Cleanup(func() { pendingProposalsPruneTimeout = prevTimeout })

	prevHook := pendingProposalsPruneBetweenSteps
	pendingProposalsPruneBetweenSteps = func(c context.Context) {
		// Sleep past the remaining deadline. We use the parent test
		// context's done channel as a safety bound so a future timeout
		// tweak can't hang the test forever.
		select {
		case <-time.After(300 * time.Millisecond):
		case <-c.Done():
		}
	}
	t.Cleanup(func() { pendingProposalsPruneBetweenSteps = prevHook })

	// Capture slog at warn level so we can assert the partial-success line.
	prevLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prevLogger) })
	buf := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

	sc := &Scheduler{disciplinePool: pool}
	sc.runDailyPendingProposalsPrune()

	logOut := buf.String()
	if !strings.Contains(logOut, "mark succeeded but delete timed out") {
		t.Errorf("expected partial-success warn, got log:\n%s", logOut)
	}
	if !strings.Contains(logOut, "marked_rows=") {
		t.Errorf("expected marked_rows attribute in warn, got log:\n%s", logOut)
	}
	// Sanity-check we did NOT fall through to the generic "DELETE failed"
	// branch — that would indicate the partial-success condition wasn't
	// recognised (mark failed, markedRows=0, or err wasn't DeadlineExceeded).
	if strings.Contains(logOut, "DELETE failed") {
		t.Errorf("partial-success path should NOT emit generic DELETE-failed warn, got log:\n%s", logOut)
	}

	// And: the stale row MUST actually be marked rejected (proves the mark
	// step really did succeed before the ctx tripped — otherwise the warn
	// would be misleading).
	var status string
	var reason *string
	if err := pool.QueryRow(ctx,
		"SELECT status, reason FROM pending_proposals WHERE id = $1",
		staleID).Scan(&status, &reason); err != nil {
		t.Fatalf("query staleID: %v", err)
	}
	if status != rejectedStatus {
		t.Errorf("stale row: status = %q, want %q (mark step must have succeeded)", status, rejectedStatus)
	}
	if reason == nil || *reason != pendingProposalsTaskTTLReason {
		t.Errorf("stale row: reason = %v, want %q", reason, pendingProposalsTaskTTLReason)
	}
}
