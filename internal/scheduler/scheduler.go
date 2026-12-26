package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decay"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/notion"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGOnlyJob is a code-level (not merely a comment) capability-contract
// record for a scheduler job whose only backend implementation is Postgres.
// Queried via IsPGOnlyJob so operators/tests can assert that an SQLite skip
// is an intentional design boundary, not a silently-broken dependency.
type PGOnlyJob struct {
	// Name is the gocron job name, e.g. "daily-discipline-prune".
	Name string
	// Reason documents why this job has no SQLite implementation.
	Reason string
}

// pgOnlyJobs is the closed set of scheduler jobs with no SQLite
// implementation, per GTD decision G4 (6ea0b014): a job stays Postgres-only
// when its only externally observable effect is disk growth on an
// observability table that has NO user-facing listing surface on either
// backend — a maintainer has no way to observe discipline_events or
// guard_events/guard_bypasses except direct DB access, so leaving their
// retention job Postgres-only is genuinely invisible, not merely
// inconvenient to implement, and SQLite is dev-local single-tenant with no
// growth concern regardless.
//
// Contrast with the 3 cognitive jobs in cognitive_jobs.go
// (stuck_task_detection, knowledge_to_skill_candidate,
// proposal_cleanup) AND daily-pending-proposals-prune (this file): all 4
// produce or prune pending_proposals rows, which ARE user-observable — via
// proposal.StoreIface on both backends AND via the proposal-review HTTP
// surface (internal/handler/proposal_handler.go:199 ListPendingProposals,
// `GET /api/proposals/pending`) — so all 4 DO have SQLite parity (the first
// 3 via CognitiveSQLiteStore; daily-pending-proposals-prune via
// PendingProposalsPruneStore, below).
var pgOnlyJobs = []PGOnlyJob{
	{
		Name: "daily-discipline-prune",
		Reason: "discipline_events retention is disk-growth-only, not user-observable; " +
			"SQLite is dev-local single-tenant with no growth concern",
	},
	{
		Name: "daily-guard-prune",
		Reason: "guard_events/guard_bypasses retention is disk-growth-only, not user-observable; " +
			"SQLite is dev-local single-tenant with no growth concern",
	},
}

// IsPGOnlyJob reports whether name is a documented Postgres-only scheduler
// job and returns its design reason. ok=false means name is either a
// dual-backend job or not a recognised job name at all.
func IsPGOnlyJob(name string) (reason string, ok bool) {
	for _, j := range pgOnlyJobs {
		if j.Name == name {
			return j.Reason, true
		}
	}
	return "", false
}

// disciplinePruneTimeout caps the daily discipline_events DELETE. The query
// is index-supported (idx_discipline_events_observed_at) and finishes well
// under 5 s on personal-OS scale; the 60 s ceiling leaves room for a
// momentarily slow Aiven Postgres without wedging the scheduler goroutine.
const disciplinePruneTimeout = 60 * time.Second

// disciplinePruneAge is the retention window enforced by the daily prune job.
// 30 days mirrors `task discipline-prune` (build/Taskfile.yml) and
// guard_events; this is the mandatory TTL for observability tables.
const disciplinePruneAge = "30 days"

const (
	guardPruneTimeout = 60 * time.Second
	guardPruneAge     = "30 days"
)

// pendingProposalsPruneTimeout caps the daily pending_proposals DELETE. The
// query touches resolved_at + created_at (both indexed) and finishes well
// under a second on personal-OS scale; 60 s leaves room for a momentarily
// slow Aiven Postgres without wedging the scheduler goroutine.
//
// `var` (not `const`) so the partial-success telemetry test can shrink the
// timeout to deterministically force a context.DeadlineExceeded on the
// DELETE step after the mark step has already succeeded. Production
// callers MUST NOT mutate this — it is effectively a constant outside of
// internal/scheduler tests.
var pendingProposalsPruneTimeout = 60 * time.Second

// pendingProposalsPruneBetweenSteps is a test-only hook invoked between the
// mark step and the DELETE step of runDailyPendingProposalsPrune. Production
// code leaves this nil. The partial-success telemetry test sets it to a
// sleep long enough to exhaust the (test-shortened) context deadline,
// guaranteeing the DELETE step observes context.DeadlineExceeded after
// mark has already affected rows.
var pendingProposalsPruneBetweenSteps func(ctx context.Context)

// pendingProposalsGoalFamilyTTLDryRun gates F184-07 (D-02's dry-run gate on
// the goal-family TTL step). The hard-coded, checked-in default is false
// (flipped from true per decision f84ce602): the F184-06 goal-family TTL
// step (see markStaleGoalFamilyProposalsPG /
// markStaleGoalFamilyProposalsSQLite) marks pending goal/project/concept/
// knowledge/playbook rows older than
// pendingProposalsPendingGoalFamilyTTLRetention as rejected. Only tests set
// this to true, to exercise the dry-run branch, which just COUNTS those rows
// and logs the count with ZERO UPDATE against pending_proposals. `var` (not
// `const`), matching pendingProposalsPruneTimeout's pattern above, purely so
// tests have a deterministic in-process hook for the dry-run direction. This
// is NOT an env var and MUST NEVER be sourced from one — D-02: "預設值就寫
// 在碼裡,NEVER 靠環境變數預設為開" (an unset/misconfigured env var must
// never silently turn production writes on or off). Production callers MUST
// NOT mutate this outside of internal/scheduler tests.
var pendingProposalsGoalFamilyTTLDryRun = false // [F205-18] GTD:c0a6c408 flipped off per decision:f84ce602

// pendingProposalsResolvedRetention / pendingProposalsPendingDecisionRetention
// / pendingProposalsPendingTaskRetention document the per-status TTL on
// pending_proposals — observability tables MUST have a working retention
// policy in the same PR that introduces them.
//
//   - 90 days for resolved (accepted / rejected) rows: the user has already
//     acted on them; we keep ~1 quarter for retrospective audit + then drop.
//     Exception (F197-L1): rows proposed by 'scheduler:decision_outcome_review'
//     are retained permanently regardless of resolution. The scheduler job that
//     produced them has been removed; the existing rows are deliberately kept
//     forever. See runDailyPendingProposalsPrunePG's DELETE below for the
//     actual exclusion clause.
//
//   - 180 days for pending rows of type='decision': the auto-decision
//     proposer is opt-out enabled by default and can fill the queue; old
//     pending decisions are usually obsolete (the user moved on without
//     accepting).
//
//   - 30 days for pending rows of type='task': the auto-task proposer (via
//     /api/activity classifier) emits high-frequency low-signal task
//     candidates; the user typically accepts within a day or two and stale
//     ones older than a month are noise. Marked as rejected (status, reason)
//     rather than deleted so the audit trail survives the 90-day resolved
//     retention. GTD 947f3f12.
//
//   - 90 days for pending rows of the remaining types (goal, project,
//     concept, knowledge, playbook) — F184-06/F184-07: these used to be
//     exempt from any TTL ("still require manual review and are NOT
//     touched"), but that left the table unboundedly growable for exactly
//     these 5 types (GTD c0a6c408). Same two-hop mark pattern as type='task'
//     above (status='rejected', reason='ttl-expired-90d', ages out via the
//     90-day resolved retention). Gated by pendingProposalsGoalFamilyTTLDryRun
//     (F184-07, D-02): its checked-in default is false, so this branch marks
//     matching rows; only tests set it to true to run the dry-run branch,
//     which just counts matching rows and performs zero writes — see that
//     var's doc comment for why the default lives in code, not an env var.
const (
	pendingProposalsResolvedRetention             = "90 days"
	pendingProposalsPendingDecisionRetention      = "180 days"
	pendingProposalsPendingTaskRetention          = "30 days"
	pendingProposalsPendingGoalFamilyTTLRetention = "90 days"
)

// pendingProposalsPruneKeepReviewTasks is the clause that keeps
// 'scheduler:decision_outcome_review' task rows out of the resolved-row DELETE
// (F197-L1; the job that produced them has been removed and the existing rows
// are deliberately kept forever) and is the single source for that exclusion: the manual
// `pending-proposals-prune` target in build/Taskfile.yml and the SQLite prune in
// internal/storage/sqlite/proposal.go each carry a literal copy that Go cannot
// reference, and TestPendingProposalsPruneExclusion_MatchesTaskfileAndSQLite
// fails when either copy drifts from this text. The leading AND is part of the
// constant on purpose: a copy that says OR NOT (...) is a different, far more
// destructive DELETE. [F204-05]
const (
	pendingProposalsPruneKeepReviewTasks = "AND NOT (type = 'task' AND COALESCE(proposed_by, '') = 'scheduler:decision_outcome_review')"
)

// pendingProposalsPruneDeleteSQL is the scheduled prune's DELETE. The manual
// `pending-proposals-prune` target in build/Taskfile.yml carries a literal copy;
// TestPendingProposalsPruneDelete_MatchesTaskfile fails when the two differ
// beyond layout. [F1224-108]
//
// Both interval literals are code constants — parameter binding is
// unnecessary and would also confuse pg's planner about the predicate.
// The OR keeps it a single statement so we don't pay round-trip latency
// twice. resolved_at is NULL on still-pending rows, so the first arm
// can never match a pending row even if the WHERE were re-ordered.
// F197-L1: the first arm excludes 'scheduler:decision_outcome_review'
// proposals — see pendingProposalsResolvedRetention's doc comment above
// for why those must survive this DELETE indefinitely. F198-R1-01:
// proposed_by is COALESCEd to the empty string because it is nullable and a NOT(...)
// wrapped around a plain equality is NULL (not true) when proposed_by IS
// NULL, which would make the whole first arm never match a NULL-proposed_by
// row — permanently exempting it from this DELETE instead of just this one.
const pendingProposalsPruneDeleteSQL = `DELETE FROM pending_proposals
WHERE (status IN ('accepted', 'rejected') AND resolved_at < NOW() - INTERVAL '` + pendingProposalsResolvedRetention + `'
       ` + pendingProposalsPruneKeepReviewTasks + `)
   OR (status = 'pending' AND created_at < NOW() - INTERVAL '` + pendingProposalsPendingDecisionRetention + `' AND type = 'decision')`

// pendingProposalsResolvedRetentionDuration / *DecisionRetentionDuration /
// *TaskRetentionDuration are time.Duration equivalents of the 3 PG
// interval-literal constants above, used by the SQLite adapter path (SQLite
// has no `NOW() - INTERVAL` syntax — cutoffs are computed in Go and bound as
// query parameters instead). Kept in sync with the PG string constants
// manually, matching the existing stuckTaskLookback-style pattern in
// cognitive_jobs.go; a drift here would only affect the SQLite backend's
// cutoff window and is caught by TestPendingProposalsPrune_SQLite_*.
const (
	pendingProposalsResolvedRetentionDuration             = 90 * 24 * time.Hour
	pendingProposalsPendingDecisionRetentionDuration      = 180 * 24 * time.Hour
	pendingProposalsPendingTaskRetentionDuration          = 30 * 24 * time.Hour
	pendingProposalsPendingGoalFamilyTTLRetentionDuration = 90 * 24 * time.Hour
)

// dailyPendingProposalsPruneJobName is the gocron job name shared by BOTH
// backend registrations of this job (registerDailyJobs's Postgres branch and
// WithPendingProposalsPruneSQLite's SQLite branch) — the two are mutually
// exclusive at runtime (see WithPendingProposalsPruneSQLite's doc comment),
// but must still resolve to the identical name so operator tooling /
// dashboards that key off gocron job names see one logical job regardless of
// backend.
const dailyPendingProposalsPruneJobName = "daily-pending-proposals-prune"

// pendingProposalsTaskTTLReason is the audit `reason` value written to a
// pending TypeTask proposal's row when the mark step rejects it for TTL
// staleness (mirrors the literal embedded in runDailyPendingProposalsPrunePG's
// markStaleTaskProposals SQL constant). Named here so the SQLite call site
// (runDailyPendingProposalsPruneSQLite) and its tests share one value instead
// of independently-drifting literals (goconst min-occurrences 3).
const pendingProposalsTaskTTLReason = "ttl-expired-30d"

// pendingProposalsGoalFamilyTTLReason is F184-06's audit `reason` value,
// parallel to pendingProposalsTaskTTLReason ("ttl-expired-30d") but for the
// new 90-day goal/project/concept/knowledge/playbook TTL branch.
const pendingProposalsGoalFamilyTTLReason = "ttl-expired-90d"

// PendingProposalsPruneStore is the narrow SQLite-only query surface backing
// the daily-pending-proposals-prune job when the scheduler is wired against
// a SQLite backend. nil under Postgres (disciplinePool covers that path
// instead). Deliberately NOT part of proposal.StoreIface — mirrors
// CognitiveSQLiteStore's domain-ownership rationale documented in
// cognitive_jobs.go: this one method is
// scheduler-local plumbing, not a cross-domain proposal operation every
// other StoreIface implementer would have to grow a matching method for.
//
// Exported (capitalised) for the same typed-nil-in-interface reason
// CognitiveSQLiteStore is exported — see its doc comment in
// cognitive_jobs.go. cmd/server/main.go declares a correctly-nil-typed local
// variable of this interface type when wiring.
type PendingProposalsPruneStore interface {
	// MarkAndDeleteStaleProposals mirrors runDailyPendingProposalsPrunePG's
	// two-step logic in SQLite dialect. See
	// storage/sqlite.ProposalStore.MarkAndDeleteStaleProposals's doc comment
	// for the full semantics.
	MarkAndDeleteStaleProposals(
		ctx context.Context, taskRetention, decisionRetention, resolvedRetention time.Duration, markReason string,
	) (markedRows, deletedRows int64, err error)
}

// PendingProposalsGoalFamilyTTLStore is the optional capability interface for
// F184-06/F184-07's goal-family TTL step (pending goal/project/concept/
// knowledge/playbook rows older than
// pendingProposalsPendingGoalFamilyTTLRetention). Deliberately a SEPARATE
// interface from PendingProposalsPruneStore, not a new method appended to
// it: PendingProposalsPruneStore already has a pre-existing test double
// (stubPendingProposalsPruneStore in pending_proposals_prune_sqlite_test.go)
// that predates this ticket, and appending a method to
// PendingProposalsPruneStore would force that stub to grow a matching method
// it has no reason to know about. runDailyPendingProposalsPruneSQLite type-
// asserts pendingProposalsPruneSQLite against this interface and treats
// "doesn't implement it" as a soft skip (warn-logged), not an error — in
// production the wired store is always the real storage/sqlite.ProposalStore
// (see its MarkStaleGoalFamilyProposals method), which implements both.
type PendingProposalsGoalFamilyTTLStore interface {
	// MarkStaleGoalFamilyProposals mirrors markStaleGoalFamilyProposalsPG's
	// logic in SQLite dialect. See storage/sqlite.ProposalStore.
	// MarkStaleGoalFamilyProposals's doc comment for the full semantics,
	// including the dryRun contract.
	MarkStaleGoalFamilyProposals(
		ctx context.Context, retention time.Duration, markReason string, dryRun bool,
	) (rows int64, err error)
}

// dailyBriefingTimeout caps each Notion morning briefing run. The aggregate
// query + Notion upsert finishes well under 10 s in practice; we pick 60 s
// to leave room for occasional Notion API slowness without letting a stuck
// HTTP call wedge the scheduler goroutine.
const dailyBriefingTimeout = 60 * time.Second

// weeklyAIReviewTimeout caps the weekly AI concept review job. Claude API
// latency plus DB updates for up to 50 concepts fits comfortably within 5 min.
const weeklyAIReviewTimeout = 5 * time.Minute

// aiReviewMinReviewCount is the minimum number of completed reviews a concept
// must have before it is eligible for AI evaluation.
const aiReviewMinReviewCount = 5

// notionPageWriter is what the morning briefing job needs from the Notion
// client.
type notionPageWriter interface {
	UpsertDailyPage(ctx context.Context, b *notion.DailyBriefing) error
}

// Scheduler wraps gocron and coordinates scheduled background jobs.
type Scheduler struct {
	s                     gocron.Scheduler
	learning              learning.StoreIface
	discord               DiscordSender
	notion                notionPageWriter
	briefingStores        notion.BriefingStores
	reviewer              ai.ConceptReviewerIface
	proposals             proposal.StoreIface // where the concept review raises its proposals
	failures              FailureRecorder     // nil: failures are only logged
	reflectionDeps        *reflectionDeps
	consolidDeps          *consolidationDeps
	knowledgeConsolidDeps *knowledgeConsolidationDeps
	atomConsolidDeps      *atomConsolidDeps
	atomBridgeDeps        *atomBridgeDeps
	statusDeps            *statusSnapshotDeps
	pruner                *decay.Pruner
	playbookDeps          *playbookDeps
	// disciplinePool is the pgxpool used by the daily discipline_events
	// prune job. nil when running under SQLite (or when no pool is wired
	// in by the caller) — the prune job is skipped in that case because
	// SQLite is dev-local single-tenant and has no growth concern.
	disciplinePool *pgxpool.Pool
	// governanceDeps bundles the behavior governance weekly job dependencies.
	// Set via WithBehaviorGovernance after New(); nil skips the job.
	governanceDeps *governanceDeps
	// cognitiveDeps bundles the 5 Memory-7 cognitive job dependencies.
	// Set via WithCognitiveDeps after New(); nil skips all 5 cognitive jobs.
	cognitiveDeps *cognitiveDeps
	// pendingProposalsPruneSQLite is the SQLite counterpart to disciplinePool
	// for the daily-pending-proposals-prune job. nil under Postgres
	// (disciplinePool covers that path) and nil under SQLite only if the
	// caller failed to wire it via WithPendingProposalsPruneSQLite — in that
	// case runDailyPendingProposalsPrune's "no backend configured" default
	// branch fires rather than silently doing nothing.
	pendingProposalsPruneSQLite PendingProposalsPruneStore
}

// DiscordSender is the small Discord webhook surface used by scheduled jobs.
type DiscordSender interface {
	Send(ctx context.Context, message string) error
}

// candidateRetentionStore is the narrow prune interface used by the daily
// completion-candidate cleanup job. completioncandidate.Store satisfies it.
// PruneResolved takes a retention duration rather than a cutoff time, so
// candidatePrunerAdapter bridges it to the unified PrunerStore contract.
type candidateRetentionStore interface {
	PruneResolved(ctx context.Context, olderThan time.Duration) (int64, error)
}

// mergedPRsRetentionStore is the narrow prune interface used by the daily
// merged_prs_observed cleanup job. mergedprs.Store satisfies it. Like
// candidateRetentionStore, PruneOlderThan here takes a duration rather than
// a cutoff time; mergedPRsPrunerAdapter bridges it to PrunerStore.
type mergedPRsRetentionStore interface {
	PruneOlderThan(ctx context.Context, olderThan time.Duration) (int64, error)
}

// PrunerStore is the unified narrow interface every daily TTL-prune job
// registered via WithPruner satisfies: delete rows older than cutoff and
// report the number of rows removed.
type PrunerStore interface {
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// PrunerSpec describes one daily TTL-prune job. Adding a new observability
// table's retention job is a single PrunerSpec value passed to WithPruner —
// no new interface, With*Pruner method, or exec block required.
type PrunerSpec struct {
	// Name identifies the table/job in gocron job names ("daily-<Name>-prune")
	// and log messages.
	Name string
	// Store performs the delete. Use one of the New*PrunerAdapter helpers
	// below to wrap a store whose native method doesn't already match
	// PrunerStore's cutoff-time signature.
	Store PrunerStore
	// Retention is the TTL window; rows with a timestamp older than
	// time.Now().Add(-Retention) are eligible for deletion.
	Retention time.Duration
	// Hour, Minute are the Asia/Taipei time-of-day the job fires daily.
	// uint (not int) matches gocron.NewAtTime's signature so no runtime
	// conversion — and no gosec G115 overflow finding — is needed.
	Hour, Minute uint
}

// prunerJobTimeout caps every registry-driven daily prune job's DELETE.
// 60 s budget — uniform across all prior individually-timed prune jobs,
// which all used this same value under different constant names.
const prunerJobTimeout = 60 * time.Second

// WithPruner registers a daily TTL-prune job driven by spec. Must be called
// before Start(). Callers are responsible for the nil-store skip check
// (mirrors the pre-refactor "if store != nil { sched.WithXxxPruner(store) }"
// pattern in cmd/server/main.go) — WithPruner itself assumes spec.Store is
// non-nil.
func (sc *Scheduler) WithPruner(spec PrunerSpec) error {
	_, err := sc.s.NewJob(
		gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(spec.Hour, spec.Minute, 0))),
		gocron.NewTask(func() { runPrune(spec) }),
		gocron.WithName(fmt.Sprintf("daily-%s-prune", spec.Name)),
		// LimitModeReschedule: drop a run if the previous one is still
		// executing rather than piling up goroutines.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering daily %s prune job: %w", spec.Name, err)
	}
	slog.Info(
		"scheduler: daily prune job scheduled",
		"table", spec.Name,
		"hour", spec.Hour,
		"minute", spec.Minute,
		"retention_days", int(spec.Retention.Hours()/24),
	)
	return nil
}

// runPrune executes spec's PruneOlderThan against a fresh timeout-bounded
// context and logs the outcome. A free function (not a Scheduler method) so
// it's directly unit-testable without constructing a full Scheduler. Errors
// are logged at warn level — the scheduler MUST keep running other jobs
// regardless of a single table's DB hiccup.
func runPrune(spec PrunerSpec) {
	ctx, cancel := context.WithTimeout(context.Background(), prunerJobTimeout)
	defer cancel()

	cutoff := time.Now().Add(-spec.Retention)
	n, err := spec.Store.PruneOlderThan(ctx, cutoff)
	if err != nil {
		slog.Warn(fmt.Sprintf("daily %s prune: PruneOlderThan failed", spec.Name), "err", err)
		return
	}
	slog.Info(
		fmt.Sprintf("daily %s prune: completed", spec.Name),
		"rows_deleted", n,
		"retention_days", int(spec.Retention.Hours()/24),
	)
}

// candidatePrunerAdapter adapts candidateRetentionStore's
// PruneResolved(ctx, olderThan time.Duration) to the PrunerStore contract.
// cutoff was computed by runPrune as time.Now().Add(-spec.Retention)
// immediately before this call, so time.Since(cutoff) recovers that same
// retention duration (sub-millisecond of computation drift, immaterial for a
// day-granularity TTL).
type candidatePrunerAdapter struct{ store candidateRetentionStore }

func (a candidatePrunerAdapter) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := a.store.PruneResolved(ctx, time.Since(cutoff))
	if err != nil {
		return 0, fmt.Errorf("candidate PruneResolved: %w", err)
	}
	return n, nil
}

// NewCandidatePrunerAdapter wraps a completion-candidate store (whose
// PruneResolved takes a retention duration) so it satisfies PrunerStore for
// use in a PrunerSpec.
func NewCandidatePrunerAdapter(store candidateRetentionStore) PrunerStore {
	return candidatePrunerAdapter{store: store}
}

// mergedPRsPrunerAdapter adapts mergedPRsRetentionStore's
// PruneOlderThan(ctx, olderThan time.Duration) to the PrunerStore contract.
// Same cutoff-to-duration derivation rationale as candidatePrunerAdapter.
type mergedPRsPrunerAdapter struct{ store mergedPRsRetentionStore }

func (a mergedPRsPrunerAdapter) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := a.store.PruneOlderThan(ctx, time.Since(cutoff))
	if err != nil {
		return 0, fmt.Errorf("merged_prs_observed PruneOlderThan: %w", err)
	}
	return n, nil
}

// NewMergedPRsPrunerAdapter wraps a merged_prs_observed store (whose
// PruneOlderThan takes a retention duration, not a cutoff) so it satisfies
// PrunerStore for use in a PrunerSpec.
func NewMergedPRsPrunerAdapter(store mergedPRsRetentionStore) PrunerStore {
	return mergedPRsPrunerAdapter{store: store}
}

// deletionTombstoneRetentionStore is the narrow prune interface used by the
// daily deletion_tombstones cleanup job [F191-08] (decision 17a1086b —
// 30-day retention). gtd.StoreIface satisfies it.
type deletionTombstoneRetentionStore interface {
	PruneDeletionTombstones(ctx context.Context, cutoff time.Time) (int64, error)
}

// deletionTombstonePrunerAdapter adapts deletionTombstoneRetentionStore's
// PruneDeletionTombstones to the PrunerStore contract's PruneOlderThan
// method name. Unlike candidatePrunerAdapter/mergedPRsPrunerAdapter above,
// no duration<->cutoff conversion is needed here — PruneDeletionTombstones
// already takes a cutoff time.Time, the same signature PrunerStore expects;
// only the method name differs, so cutoff is forwarded unchanged.
type deletionTombstonePrunerAdapter struct {
	store deletionTombstoneRetentionStore
}

func (a deletionTombstonePrunerAdapter) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := a.store.PruneDeletionTombstones(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("deletion_tombstones PruneDeletionTombstones: %w", err)
	}
	return n, nil
}

// NewDeletionTombstonePrunerAdapter wraps a gtd store (whose method is named
// PruneDeletionTombstones, not PruneOlderThan) so it satisfies PrunerStore
// for use in a PrunerSpec.
func NewDeletionTombstonePrunerAdapter(store deletionTombstoneRetentionStore) PrunerStore {
	return deletionTombstonePrunerAdapter{store: store}
}

// aiCostLedgerPrunerAdapter adapts a raw *pgxpool.Pool to the PrunerStore
// contract for ai_cost_ledger, which has no dedicated Store type. Uses a
// parameterized cutoff instead of the pre-refactor `NOW() - INTERVAL '30
// days'` literal — same 30-day retention, computed from the app server's
// clock like every other registry-driven prune job instead of Postgres's.
type aiCostLedgerPrunerAdapter struct{ pool *pgxpool.Pool }

func (a aiCostLedgerPrunerAdapter) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := a.pool.Exec(ctx, `DELETE FROM ai_cost_ledger WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("ai_cost_ledger DELETE: %w", err)
	}
	return tag.RowsAffected(), nil
}

// NewAICostLedgerPrunerAdapter wraps a Postgres pool so it satisfies
// PrunerStore for use in a PrunerSpec.
func NewAICostLedgerPrunerAdapter(pool *pgxpool.Pool) PrunerStore {
	return aiCostLedgerPrunerAdapter{pool: pool}
}

// statusSnapshotDeps bundles the dependencies needed by the Saturday status
// snapshot cron job. All fields are required when sDeps is non-nil.
type statusSnapshotDeps struct {
	gtd         gtd.StoreIface
	decision    decision.StoreIface
	store       snapshot.StoreIface
	generator   snapshot.GeneratorIface
	workspaceID *uuid.UUID
}

// buildKnowledgeConsolidDeps initialises the knowledge consolidation dep bundle.
// Extracted from buildSchedulerDeps to keep its cyclomatic complexity below
// the gocyclo threshold of 15.
func buildKnowledgeConsolidDeps(
	reflector ai.ReflectorIface,
	propStore proposal.StoreIface,
	knowledgeStore knowledge.StoreIface,
) *knowledgeConsolidationDeps {
	if reflector == nil || propStore == nil || knowledgeStore == nil {
		return nil
	}
	return &knowledgeConsolidationDeps{
		knowledge: knowledgeStore,
		proposal:  propStore,
		reflector: reflector,
	}
}

// buildSchedulerDeps initialises all optional dep bundles from the flat
// parameter list passed to New. Extracted to keep New's cyclomatic complexity
// below the gocyclo threshold of 15.
func buildSchedulerDeps(
	reflector ai.ReflectorIface,
	gtdStore gtd.StoreIface,
	decStore decision.StoreIface,
	propStore proposal.StoreIface,
	pbStore playbook.StoreIface,
	snapStore snapshot.StoreIface,
	snapGen snapshot.GeneratorIface,
	knowledgeStore knowledge.StoreIface,
	workspaceID *uuid.UUID,
) (rDeps *reflectionDeps, cDeps *consolidationDeps, kcDeps *knowledgeConsolidationDeps, pbDeps *playbookDeps, sDeps *statusSnapshotDeps) {
	if reflector != nil && gtdStore != nil && decStore != nil && propStore != nil {
		rDeps = &reflectionDeps{
			gtd:       gtdStore,
			decision:  decStore,
			proposal:  propStore,
			reflector: reflector,
		}
		cDeps = &consolidationDeps{
			gtd:       gtdStore,
			proposal:  propStore,
			reflector: reflector,
		}
	}
	kcDeps = buildKnowledgeConsolidDeps(reflector, propStore, knowledgeStore)
	if reflector != nil && decStore != nil && propStore != nil && pbStore != nil {
		pbDeps = &playbookDeps{
			decision:  decStore,
			playbook:  pbStore,
			proposal:  propStore,
			reflector: reflector,
		}
	}
	if snapStore != nil && snapGen != nil && gtdStore != nil && decStore != nil {
		sDeps = &statusSnapshotDeps{
			gtd:         gtdStore,
			decision:    decStore,
			store:       snapStore,
			generator:   snapGen,
			workspaceID: workspaceID,
		}
	}
	return rDeps, cDeps, kcDeps, pbDeps, sDeps
}

// New creates and configures the Scheduler with all registered jobs.
//
// notionClient and briefingStores are optional: when notionClient is nil
// (NOTION_INTEGRATION_SECRET unset) we skip registering the morning briefing
// job entirely and log a single info-level skip message at startup. This
// preserves the "no Notion configured = legacy single-user mode" behavior
// without surprising the operator with retried 401s every morning.
//
// reviewer is optional: when nil the weekly AI concept review job is skipped
// and a single info-level message is logged at startup.
//
// reflector, gtdStore, decStore, propStore are optional together: when any of
// them is nil the reflection + consolidation Saturday jobs are skipped.
//
// snapStore, snapGen are optional: when either is nil the Saturday status
// snapshot job is skipped. Both are set when CLAUDE_API_KEY is configured.
//
// pruner is optional: when nil the daily decay soft-prune job is skipped.
//
// pbStore is optional: when nil (or when reflector/decStore/propStore is also
// nil) the Sunday playbook promoter job is skipped.
//
// knowledgeStore is optional: when nil (or when reflector/propStore is nil)
// the Sunday knowledge consolidation job is skipped.
func New(
	ls learning.StoreIface,
	dc DiscordSender,
	notionClient *notion.Client,
	briefingStores notion.BriefingStores,
	reviewer ai.ConceptReviewerIface,
	gtdStore gtd.StoreIface,
	decStore decision.StoreIface,
	propStore proposal.StoreIface,
	reflector ai.ReflectorIface,
	snapStore snapshot.StoreIface,
	snapGen snapshot.GeneratorIface,
	workspaceID *uuid.UUID,
	pruner *decay.Pruner,
	pbStore playbook.StoreIface,
	disciplinePool *pgxpool.Pool,
	knowledgeStore knowledge.StoreIface,
) (*Scheduler, error) {
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		return nil, fmt.Errorf("loading Asia/Taipei timezone: %w", err)
	}

	s, err := gocron.NewScheduler(gocron.WithLocation(loc))
	if err != nil {
		return nil, fmt.Errorf("creating gocron scheduler: %w", err)
	}

	rDeps, cDeps, kcDeps, pbDeps, sDeps := buildSchedulerDeps(
		reflector, gtdStore, decStore, propStore, pbStore,
		snapStore, snapGen, knowledgeStore, workspaceID,
	)

	sc := &Scheduler{
		s:                     s,
		learning:              ls,
		discord:               dc,
		briefingStores:        briefingStores,
		reviewer:              reviewer,
		proposals:             propStore,
		reflectionDeps:        rDeps,
		consolidDeps:          cDeps,
		knowledgeConsolidDeps: kcDeps,
		statusDeps:            sDeps,
		pruner:                pruner,
		playbookDeps:          pbDeps,
		disciplinePool:        disciplinePool,
	}

	// A nil *notion.Client stored in the interface would compare non-nil.
	if notionClient != nil {
		sc.notion = notionClient
	}

	if err := sc.registerDailyJobs(s); err != nil {
		return nil, err
	}
	if err := sc.registerWeeklyJobs(s); err != nil {
		return nil, err
	}

	return sc, nil
}

// registerDailyJobs adds the daily scheduled tasks (08:00 and 23:00).
func (sc *Scheduler) registerDailyJobs(s gocron.Scheduler) error {
	_, err := s.NewJob(
		gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(8, 0, 0))),
		gocron.NewTask(sc.sendDailyReviewReminder),
		gocron.WithName(dailyReviewReminderJobName),
	)
	if err != nil {
		return fmt.Errorf("registering daily review job: %w", err)
	}

	if sc.notion != nil && sc.briefingStores != nil {
		_, err = s.NewJob(
			gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(8, 0, 0))),
			gocron.NewTask(sc.sendDailyNotionBriefing),
			gocron.WithName(dailyNotionBriefingJobName),
			// LimitModeReschedule drops a run if the previous one is still
			// executing (e.g. Notion API slow). Prevents goroutine pile-up.
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering daily Notion briefing job: %w", err)
		}
		slog.Info("scheduler: DailyNotionBriefing scheduled at 08:00 Asia/Taipei")
	} else {
		slog.Info("scheduler: DailyNotionBriefing skipped (Notion client not configured)")
	}

	if sc.pruner != nil {
		_, err = s.NewJob(
			gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(23, 0, 0))),
			gocron.NewTask(sc.runDailyDecayPrune),
			gocron.WithName("daily-decay-prune"),
			// LimitModeReschedule: drop a run if the previous one is still
			// executing. DB scan may be slow on large workspaces.
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering daily decay prune job: %w", err)
		}
		slog.Info("scheduler: DailyDecayPrune scheduled at 23:00 Asia/Taipei")
	} else {
		slog.Info("scheduler: DailyDecayPrune skipped (pruner not configured)")
	}

	if sc.disciplinePool != nil {
		_, err = s.NewJob(
			gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(23, 0, 0))),
			gocron.NewTask(sc.runDailyDisciplinePrune),
			gocron.WithName("daily-discipline-prune"),
			// LimitModeReschedule: a stuck DELETE shouldn't pile up nightly
			// triggers. Same singleton policy as decay-prune.
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering daily discipline prune job: %w", err)
		}
		slog.Info("scheduler: DailyDisciplinePrune scheduled at 23:00 Asia/Taipei")
	} else {
		slog.Info("scheduler: DailyDisciplinePrune skipped (postgres pool not configured; SQLite has no growth concern)")
	}

	if sc.disciplinePool != nil {
		_, err = s.NewJob(
			gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(23, 30, 0))),
			gocron.NewTask(sc.runDailyGuardPrune),
			gocron.WithName("daily-guard-prune"),
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering daily guard prune job: %w", err)
		}
		slog.Info("scheduler: DailyGuardPrune scheduled at 23:30 Asia/Taipei")
	} else {
		slog.Info("scheduler: DailyGuardPrune skipped (postgres pool not configured; SQLite has no growth concern)")
	}

	if sc.disciplinePool != nil {
		// Offset from the 23:00 cluster (decay + discipline prune) so the
		// pgxpool isn't slammed with three near-simultaneous DELETEs against
		// large tables. 03:00 also avoids the 02:00 Sunday AI concept review
		// and the 03:00 Sunday playbook promoter (those are weekly, not
		// daily, so the calendar overlap is at most one day per week).
		_, err = s.NewJob(
			gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(3, 0, 0))),
			gocron.NewTask(sc.runDailyPendingProposalsPrune),
			gocron.WithName(dailyPendingProposalsPruneJobName),
			// LimitModeReschedule: a stuck DELETE shouldn't pile up nightly
			// triggers. Same singleton policy as decay/discipline prune.
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering daily pending proposals prune job: %w", err)
		}
		slog.Info("scheduler: DailyPendingProposalsPrune scheduled at 03:00 Asia/Taipei")
	} else {
		// NOT "SQLite has no growth concern" — this PR is what gave SQLite
		// the growth problem (pending_proposals accumulates on every
		// backend). The SQLite registration happens separately via
		// WithPendingProposalsPruneSQLite (called after New(), see its own
		// doc comment), which logs its own "scheduled at 03:00" line — an
		// operator grepping for "skipped" here must not conclude no prune
		// runs at all; only the Postgres registration was skipped.
		slog.Info("scheduler: DailyPendingProposalsPrune Postgres registration skipped " +
			"(postgres pool not configured); SQLite registration handled separately by WithPendingProposalsPruneSQLite")
	}

	return nil
}

// registerWeeklyJobs adds the weekly Sunday AI review and Saturday reflection jobs.
func (sc *Scheduler) registerWeeklyJobs(s gocron.Scheduler) error {
	if sc.reviewer != nil {
		_, err := s.NewJob(
			gocron.WeeklyJob(1, gocron.NewWeekdays(time.Sunday), gocron.NewAtTimes(gocron.NewAtTime(2, 0, 0))),
			gocron.NewTask(sc.weeklyAIConceptReview),
			gocron.WithName(weeklyAIConceptReviewJobName),
			// LimitModeReschedule prevents goroutine pile-up if Claude is slow.
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering weekly AI concept review job: %w", err)
		}
		slog.Info("scheduler: WeeklyAIConceptReview scheduled at Sunday 02:00 Asia/Taipei")
	} else {
		slog.Info("scheduler: WeeklyAIConceptReview skipped (Claude API key not configured)")
	}

	if err := sc.registerSundayPlaybookPromoter(s); err != nil {
		return err
	}
	if err := sc.registerSundayKnowledgeConsolidation(s); err != nil {
		return err
	}

	if sc.reflectionDeps == nil {
		slog.Info("scheduler: SaturdayReflection + SaturdayConsolidation + SaturdayStatusSnapshot skipped (reflector or stores not configured)")
		return nil
	}
	return sc.registerSaturdayJobs(s)
}

// registerSaturdayJobs adds the Saturday 23:00 reflection + consolidation pair,
// and optionally the status snapshot job when snapDeps is configured.
func (sc *Scheduler) registerSaturdayJobs(s gocron.Scheduler) error {
	sat := gocron.WeeklyJob(1, gocron.NewWeekdays(time.Saturday), gocron.NewAtTimes(gocron.NewAtTime(23, 0, 0)))

	_, err := s.NewJob(
		sat,
		gocron.NewTask(sc.saturdayReflection),
		gocron.WithName("saturday-reflection"),
		// LimitModeReschedule: if a previous run is still executing (Haiku slow),
		// drop the new trigger instead of piling up goroutines.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering Saturday reflection job: %w", err)
	}

	_, err = s.NewJob(
		// Same Saturday 23:00 window; gocron orders by registration within the tick.
		sat,
		gocron.NewTask(sc.saturdayConsolidation),
		gocron.WithName("saturday-consolidation"),
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering Saturday consolidation job: %w", err)
	}
	slog.Info("scheduler: SaturdayReflection + SaturdayConsolidation scheduled at Saturday 23:00 Asia/Taipei")

	if sc.statusDeps != nil {
		_, err = s.NewJob(
			// Runs after reflection + consolidation; gocron executes same-tick
			// jobs in registration order.
			sat,
			gocron.NewTask(sc.saturdayStatusSnapshot),
			gocron.WithName("saturday-status-snapshot"),
			gocron.WithSingletonMode(gocron.LimitModeReschedule),
		)
		if err != nil {
			return fmt.Errorf("registering Saturday status snapshot job: %w", err)
		}
		slog.Info("scheduler: SaturdayStatusSnapshot scheduled at Saturday 23:00 Asia/Taipei")
	} else {
		slog.Info("scheduler: SaturdayStatusSnapshot skipped (CLAUDE_API_KEY or Postgres pool not configured)")
	}

	return nil
}

// registerSundayPlaybookPromoter adds the Sunday 03:00 playbook promoter job.
func (sc *Scheduler) registerSundayPlaybookPromoter(s gocron.Scheduler) error {
	if sc.playbookDeps == nil {
		slog.Info("scheduler: SundayPlaybookPromoter skipped (reflector, decision, proposal or playbook store not configured)")
		return nil
	}
	_, err := s.NewJob(
		gocron.WeeklyJob(1, gocron.NewWeekdays(time.Sunday), gocron.NewAtTimes(gocron.NewAtTime(3, 0, 0))),
		gocron.NewTask(sc.sundayPlaybookPromoter),
		gocron.WithName("sunday-playbook-promoter"),
		// LimitModeReschedule: drop a run if the previous one is still executing.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering Sunday playbook promoter job: %w", err)
	}
	slog.Info("scheduler: SundayPlaybookPromoter scheduled at Sunday 03:00 Asia/Taipei")
	return nil
}

// sundayPlaybookPromoter wraps runPlaybookPromoter for the scheduler method signature.
func (s *Scheduler) sundayPlaybookPromoter() {
	if s.playbookDeps == nil {
		return
	}
	runPlaybookPromoter(*s.playbookDeps)
}

// registerSundayKnowledgeConsolidation adds the Sunday 01:00 knowledge consolidation job.
func (sc *Scheduler) registerSundayKnowledgeConsolidation(s gocron.Scheduler) error {
	if sc.knowledgeConsolidDeps == nil {
		slog.Info("scheduler: SundayKnowledgeConsolidation skipped (reflector, proposal or knowledge store not configured)")
		return nil
	}
	_, err := s.NewJob(
		gocron.WeeklyJob(1, gocron.NewWeekdays(time.Sunday), gocron.NewAtTimes(gocron.NewAtTime(1, 0, 0))),
		gocron.NewTask(sc.sundayKnowledgeConsolidation),
		gocron.WithName("sunday-knowledge-consolidation"),
		// LimitModeReschedule: drop a run if the previous one is still executing.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering Sunday knowledge consolidation job: %w", err)
	}
	slog.Info("scheduler: SundayKnowledgeConsolidation scheduled at Sunday 01:00 Asia/Taipei")
	return nil
}

// sundayKnowledgeConsolidation wraps runKnowledgeConsolidation for the scheduler method signature.
func (s *Scheduler) sundayKnowledgeConsolidation() {
	if s.knowledgeConsolidDeps == nil {
		return
	}
	runKnowledgeConsolidation(*s.knowledgeConsolidDeps)
}

// Start begins executing scheduled jobs (non-blocking).
func (s *Scheduler) Start() {
	s.s.Start()
}

// Stop gracefully shuts down the scheduler.
func (s *Scheduler) Stop() {
	if err := s.s.Shutdown(); err != nil {
		slog.Warn("scheduler shutdown error", "err", err)
	}
}

func (s *Scheduler) sendDailyReviewReminder() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	count, err := s.learning.CountDueReviews(ctx)
	if err != nil {
		slog.Warn("daily review reminder: counting due reviews failed", "err", err)
		s.jobFailed(ctx, dailyReviewReminderJobName)
		return
	}

	if s.discord == nil {
		slog.Info("daily review reminder: discord client not configured, skipping notification",
			"due_count", count)
		return
	}

	msg := fmt.Sprintf("You have %d concepts due for review today", count)
	if err := s.discord.Send(ctx, msg); err != nil {
		slog.Warn("daily review reminder: sending discord notification failed", "err", err)
		s.jobFailed(ctx, dailyReviewReminderJobName)
	}
}

// sendDailyNotionBriefing builds the morning briefing snapshot and upserts
// it to Notion using the day's ISO date as the idempotency key. Failure is
// logged at warn level only — the scheduler MUST keep running other jobs
// regardless of Notion availability (per task acceptance criterion).
func (s *Scheduler) sendDailyNotionBriefing() {
	ctx, cancel := context.WithTimeout(context.Background(), dailyBriefingTimeout)
	defer cancel()

	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		// LoadLocation fails only if the IANA tzdata is missing; the server
		// embeds time/tzdata in cmd/server/main.go so this is effectively
		// unreachable, but we still log a warn and bail rather than panic.
		slog.Warn("daily notion briefing: loading Asia/Taipei timezone failed", "err", err)
		s.jobFailed(ctx, dailyNotionBriefingJobName)
		return
	}
	now := time.Now().In(loc)

	briefing, err := notion.BuildDailyBriefing(ctx, s.briefingStores, now)
	if err != nil {
		slog.Warn("daily notion briefing: building briefing failed", "err", err, "date", now.Format("2006-01-02"))
		s.jobFailed(ctx, dailyNotionBriefingJobName)
		return
	}

	if err := s.notion.UpsertDailyPage(ctx, briefing); err != nil {
		slog.Warn(
			"daily notion briefing: upserting page failed",
			"err", err,
			"date", now.Format("2006-01-02"),
			"in_progress_count", len(briefing.InProgressTasks),
			"recent_decision_count", len(briefing.RecentDecisions),
		)
		s.jobFailed(ctx, dailyNotionBriefingJobName)
		return
	}

	slog.Info(
		"daily notion briefing: upsert succeeded",
		"date", now.Format("2006-01-02"),
		"in_progress_count", len(briefing.InProgressTasks),
		"recent_decision_count", len(briefing.RecentDecisions),
		"pending_proposals", len(briefing.PendingProposals),
		"due_reviews", len(briefing.DueReviews),
		"stuck_tasks", briefing.SystemHealth.StuckTaskCount,
	)
}

// saturdayReflection wraps runReflection for the scheduler method signature.
func (s *Scheduler) saturdayReflection() {
	if s.reflectionDeps == nil {
		return
	}
	runReflection(*s.reflectionDeps)
}

// saturdayConsolidation wraps runConsolidation for the scheduler method signature.
func (s *Scheduler) saturdayConsolidation() {
	if s.consolidDeps == nil {
		return
	}
	runConsolidation(*s.consolidDeps)
}

// saturdayStatusSnapshot generates a fresh status snapshot for all known slugs.
func (s *Scheduler) saturdayStatusSnapshot() {
	if s.statusDeps == nil {
		return
	}
	runStatusSnapshot(*s.statusDeps)
}

// runDailyDecayPrune delegates to the Pruner.Run which applies the Ebbinghaus
// soft-delete policy across knowledge_items and concepts. Decisions are never
// touched. Runs at 23:00 Asia/Taipei.
func (s *Scheduler) runDailyDecayPrune() {
	if s.pruner == nil {
		return
	}
	s.pruner.Run()
}

// runDailyDisciplinePrune deletes discipline_events rows older than 30 days. Mirrors the existing
// `task discipline-prune` Taskfile target so operators don't need to wire a
// separate cron in production. Runs at 23:00 Asia/Taipei alongside the decay
// prune. Errors are logged at warn level — the scheduler MUST keep running
// other jobs regardless of a single DB hiccup.
func (s *Scheduler) runDailyDisciplinePrune() {
	if s.disciplinePool == nil {
		reason, _ := IsPGOnlyJob("daily-discipline-prune")
		slog.Info("daily discipline prune: unsupported on this backend (by design)", "reason", reason)
		return
	}
	// Independent timeout — MUST NOT inherit any request context (none
	// available here anyway, but explicit is safer than relying on caller).
	ctx, cancel := context.WithTimeout(context.Background(), disciplinePruneTimeout)
	defer cancel()

	// 30-day TTL. Parameter binding is unnecessary because the interval
	// literal is a code constant, not user input.
	const q = `DELETE FROM discipline_events WHERE observed_at < NOW() - INTERVAL '` + disciplinePruneAge + `'`
	tag, err := s.disciplinePool.Exec(ctx, q)
	if err != nil {
		slog.Warn("daily discipline prune: DELETE failed", "err", err)
		return
	}
	slog.Info(
		"daily discipline prune: completed",
		"rows_deleted", tag.RowsAffected(),
		"retention", disciplinePruneAge,
	)
}

func (s *Scheduler) runDailyGuardPrune() {
	if s.disciplinePool == nil {
		reason, _ := IsPGOnlyJob("daily-guard-prune")
		slog.Info("daily guard prune: unsupported on this backend (by design)", "reason", reason)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), guardPruneTimeout)
	defer cancel()

	const q = `
DELETE FROM guard_events WHERE created_at < NOW() - INTERVAL '` + guardPruneAge + `';
DELETE FROM guard_bypasses WHERE created_at < NOW() - INTERVAL '` + guardPruneAge + `';`
	tag, err := s.disciplinePool.Exec(ctx, q)
	if err != nil {
		slog.Warn("daily guard prune: DELETE failed", "err", err)
		return
	}
	slog.Info(
		"daily guard prune: completed",
		"rows_deleted", tag.RowsAffected(),
		"retention", guardPruneAge,
	)
}

// WithPendingProposalsPruneSQLite wires the SQLite-only counterpart to the
// daily-pending-proposals-prune job and registers its cron entry. Call after
// New() (so disciplinePool has already been resolved) and before Start().
//
// A no-op when disciplinePool is already set: registerDailyJobs already owns
// that job's Postgres registration (New() calls it before any With* method
// runs), and a Scheduler is only ever backed by ONE storage backend at a
// time (storage.ResolveFromEnv) — this guard exists purely as a caller-bug
// safety net, not an expected runtime path.
func (sc *Scheduler) WithPendingProposalsPruneSQLite(store PendingProposalsPruneStore) error {
	if store == nil {
		slog.Info("scheduler: DailyPendingProposalsPrune (SQLite) skipped (store not configured)")
		return nil
	}
	if sc.disciplinePool != nil {
		return nil
	}
	sc.pendingProposalsPruneSQLite = store
	_, err := sc.s.NewJob(
		gocron.DailyJob(1, gocron.NewAtTimes(gocron.NewAtTime(3, 0, 0))),
		gocron.NewTask(sc.runDailyPendingProposalsPrune),
		gocron.WithName(dailyPendingProposalsPruneJobName),
		// LimitModeReschedule: a stuck DELETE shouldn't pile up nightly
		// triggers. Same singleton policy as the Postgres registration.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("registering daily pending proposals prune job (SQLite): %w", err)
	}
	slog.Info("scheduler: DailyPendingProposalsPrune (SQLite) scheduled at 03:00 Asia/Taipei")
	return nil
}

// runDailyPendingProposalsPrune dispatches to the Postgres or SQLite
// implementation depending on which backend is wired, or logs a skip when
// neither is configured. See runDailyPendingProposalsPrunePG and
// runDailyPendingProposalsPruneSQLite for the per-backend retention logic —
// both apply the identical per-status policy documented on the PG function.
func (s *Scheduler) runDailyPendingProposalsPrune() {
	switch {
	case s.disciplinePool != nil:
		ctx, cancel := context.WithTimeout(context.Background(), pendingProposalsPruneTimeout)
		defer cancel()
		s.runDailyPendingProposalsPrunePG(ctx)
	case s.pendingProposalsPruneSQLite != nil:
		ctx, cancel := context.WithTimeout(context.Background(), pendingProposalsPruneTimeout)
		defer cancel()
		s.runDailyPendingProposalsPruneSQLite(ctx)
	default:
		slog.Info("daily pending_proposals prune: skipped (no backend configured)")
	}
}

// runDailyPendingProposalsPrunePG marks stale TypeTask pending proposals as
// rejected (with reason='ttl-expired-30d'), then deletes long-resolved rows
// according to the per-status retention policy:
//
//   - mark step: pending TypeTask older than 30 days → status='rejected',
//     reason='ttl-expired-30d'. Stays in the table until it ages out via
//     the 90-day resolved retention so the audit trail survives.
//   - delete: resolved (status IN ('accepted','rejected')) older than 90
//     days: user has acted on them; keep ~1 quarter for retrospective audit.
//   - delete: pending decision proposals (type='decision') older than 180
//     days: auto-decision proposer can fill the queue and stale ones are
//     noise.
//   - mark step (F184-06/F184-07): pending goal/project/concept/knowledge/
//     playbook older than 90 days → status='rejected',
//     reason='ttl-expired-90d', via markStaleGoalFamilyProposalsPG. Unlike
//     the other 3 steps above, this one is gated by
//     pendingProposalsGoalFamilyTTLDryRun (checked-in default: false) — it
//     marks matching rows unless a test sets the var to true, in which case
//     it only counts them and performs zero writes. These types used to be
//     permanently exempt from any TTL ("still require manual review and are
//     NOT touched"); GTD c0a6c408 found that left the table unboundedly
//     growable for exactly these 5 types, so the exemption was first
//     dry-run-gated and is now lifted by the false default.
//
// A working retention policy is mandatory in the same PR that introduces
// the auto-proposer (which can write unbounded pending rows); this job is
// that policy. Runs at 03:00 Asia/Taipei,
// offset from the 23:00 decay/discipline cluster to spread DB load.
//
// Errors are logged at warn level — the scheduler MUST keep running other
// jobs regardless of a single DB hiccup. The mark step's outcome does NOT
// gate the delete step: a transient mark failure shouldn't block the 90-day
// resolved-row cleanup.
func (s *Scheduler) runDailyPendingProposalsPrunePG(ctx context.Context) {
	// Mark stale TypeTask pending proposals as rejected with an audit
	// reason. Run BEFORE the DELETE so newly-marked rows enter the resolved
	// retention window (90d) instead of being silently dropped.
	const markStaleTaskProposals = `UPDATE pending_proposals
SET status = 'rejected', resolved_at = NOW(), reason = 'ttl-expired-30d'
WHERE status = 'pending' AND type = 'task'
  AND created_at < NOW() - INTERVAL '` + pendingProposalsPendingTaskRetention + `'`
	markTag, markErr := s.disciplinePool.Exec(ctx, markStaleTaskProposals)
	markedRows := int64(0)
	if markErr != nil {
		slog.Warn("daily pending_proposals prune: mark TTL-stale task proposals failed", "err", markErr)
		s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
	} else {
		markedRows = markTag.RowsAffected()
		slog.Info(
			"daily pending_proposals prune: marked TTL-stale task proposals",
			"rows_updated", markedRows,
			"pending_task_retention", pendingProposalsPendingTaskRetention,
		)
	}

	// F184-06/F184-07: goal-family TTL step. Deliberately placed here — same
	// "mark phase" as the TypeTask mark step above and BEFORE the
	// between-steps test hook — so the hook's documented "runs between mark
	// and delete" contract still holds with this branch included.
	s.markStaleGoalFamilyProposalsPG(ctx)

	// Test-only hook between mark and delete (nil in prod). Used by the
	// partial-success telemetry test to deterministically blow the ctx
	// deadline after mark has already affected rows.
	if pendingProposalsPruneBetweenSteps != nil {
		pendingProposalsPruneBetweenSteps(ctx)
	}

	tag, err := s.disciplinePool.Exec(ctx, pendingProposalsPruneDeleteSQL)
	if err != nil {
		// Partial-success telemetry: if mark succeeded with rows-affected
		// but the ctx deadline tripped DURING the DELETE, the table is in
		// a consistent intermediate state (rows marked rejected but not
		// yet purged). Functionally fine — the 90 d resolved retention
		// will pick them up on the next run — but operators need a
		// distinct warn-level signal so they can monitor for chronic
		// deadline pressure (which would mean the timeout needs tuning
		// or the table needs more aggressive indexing). GTD 0ba91291.
		if errors.Is(err, context.DeadlineExceeded) && markErr == nil && markedRows > 0 {
			slog.Warn(
				"daily pending_proposals prune: mark succeeded but delete timed out — will retry next run",
				"marked_rows", markedRows,
				"task_retention", pendingProposalsPendingTaskRetention,
				"decision_retention", pendingProposalsPendingDecisionRetention,
				"resolved_retention", pendingProposalsResolvedRetention,
			)
			s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
			return
		}
		slog.Warn("daily pending_proposals prune: DELETE failed", "err", err)
		s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
		return
	}
	slog.Info(
		"daily pending_proposals prune: completed",
		"rows_deleted", tag.RowsAffected(),
		"resolved_retention", pendingProposalsResolvedRetention,
		"pending_decision_retention", pendingProposalsPendingDecisionRetention,
		"pending_task_retention", pendingProposalsPendingTaskRetention,
	)
}

// markStaleGoalFamilyProposalsPG implements F184-06 (the 90-day goal/
// project/concept/knowledge/playbook TTL) and F184-07 (its dry-run gate) for
// the Postgres backend. Returns the number of rows that matched the TTL
// predicate. With pendingProposalsGoalFamilyTTLDryRun at its default of false
// the count is rows actually UPDATEd to status='rejected'; when a test sets
// it to true the count is rows COUNTED only (zero writes performed). A
// query/exec failure is logged at warn level and swallowed HERE (returns 0),
// matching every other step in runDailyPendingProposalsPrunePG (the TypeTask
// mark step and the DELETE step both consume their own errors locally the
// same way) and its own SQLite dispatch counterpart
// markStaleGoalFamilyProposalsSQLite, which is void for the same reason — a
// single failed step must not take down the
// rest of the nightly prune job, and the caller (the daily scheduler job)
// has no different action available on error than this function already
// takes. rows is still returned (not swallowed) so tests can assert the
// exact count directly instead of scraping slog output.
func (s *Scheduler) markStaleGoalFamilyProposalsPG(ctx context.Context) (rows int64) {
	if pendingProposalsGoalFamilyTTLDryRun { // [F205-19]
		const countQ = `SELECT COUNT(*) FROM pending_proposals
WHERE status = 'pending' AND type IN ('goal', 'project', 'concept', 'knowledge', 'playbook')
  AND created_at < NOW() - INTERVAL '` + pendingProposalsPendingGoalFamilyTTLRetention + `'`
		if err := s.disciplinePool.QueryRow(ctx, countQ).Scan(&rows); err != nil {
			slog.Warn("daily pending_proposals prune: goal-family TTL dry-run count failed", "err", err)
			s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
			return 0
		}
		slog.Info(
			"daily pending_proposals prune: goal-family TTL dry-run (F184-07, no write performed)",
			"rows_would_mark", rows,
			"goal_family_retention", pendingProposalsPendingGoalFamilyTTLRetention,
			"dry_run", true,
		)
		return rows
	}

	const markQ = `UPDATE pending_proposals
SET status = 'rejected', resolved_at = NOW(), reason = '` + pendingProposalsGoalFamilyTTLReason + `'
WHERE status = 'pending' AND type IN ('goal', 'project', 'concept', 'knowledge', 'playbook')
  AND created_at < NOW() - INTERVAL '` + pendingProposalsPendingGoalFamilyTTLRetention + `'`
	tag, err := s.disciplinePool.Exec(ctx, markQ)
	if err != nil {
		slog.Warn("daily pending_proposals prune: goal-family TTL mark failed", "err", err)
		s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
		return 0
	}
	rows = tag.RowsAffected()
	slog.Info(
		"daily pending_proposals prune: marked TTL-stale goal-family proposals (F184-06)",
		"rows_updated", rows,
		"goal_family_retention", pendingProposalsPendingGoalFamilyTTLRetention,
	)
	return rows
}

// runDailyPendingProposalsPruneSQLite is the SQLite-native counterpart to
// runDailyPendingProposalsPrunePG — a genuine reimplementation of the same
// mark+delete retention policy in SQLite dialect (GTD decision G4,
// 6ea0b014), NOT a call-through to the Postgres code path. See
// PendingProposalsPruneStore and storage/sqlite.ProposalStore.
// MarkAndDeleteStaleProposals for why the cutoffs are Go-computed durations
// instead of PG interval literals.
//
// No partial-success ctx-deadline telemetry here (contrast with the PG
// function's DeadlineExceeded branch): SQLite is a local single-connection
// file/:memory: DB with no network round-trip, so the mark+delete pair
// finishes in low single-digit milliseconds even at personal-OS scale —
// there is no realistic timeout-pressure scenario for this branch to detect.
func (s *Scheduler) runDailyPendingProposalsPruneSQLite(ctx context.Context) {
	// F184-06/F184-07: goal-family TTL step, run first so it isn't gated by
	// the task/decision mark+delete outcome below — mirrors the PG function's
	// "no single step gates another" contract (see its own doc comment).
	s.markStaleGoalFamilyProposalsSQLite(ctx)

	markedRows, deletedRows, err := s.pendingProposalsPruneSQLite.MarkAndDeleteStaleProposals(
		ctx,
		pendingProposalsPendingTaskRetentionDuration,
		pendingProposalsPendingDecisionRetentionDuration,
		pendingProposalsResolvedRetentionDuration,
		pendingProposalsTaskTTLReason,
	)
	if err != nil {
		// rows_deleted included even on error: MarkAndDeleteStaleProposals
		// runs the DELETE step regardless of whether the mark step failed
		// (see its own doc comment — a mark failure does not gate delete),
		// so a mark-only error can still carry a real, non-zero deletedRows.
		// Omitting it here would leave no record of how many rows this
		// destructive DELETE actually removed.
		slog.Warn("daily pending_proposals prune (SQLite): mark/delete failed",
			"err", err, "marked_rows", markedRows, "rows_deleted", deletedRows)
		s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
		return
	}
	slog.Info(
		"daily pending_proposals prune (SQLite): completed",
		"rows_marked", markedRows,
		"rows_deleted", deletedRows,
		"resolved_retention", pendingProposalsResolvedRetention,
		"pending_decision_retention", pendingProposalsPendingDecisionRetention,
		"pending_task_retention", pendingProposalsPendingTaskRetention,
	)
}

// markStaleGoalFamilyProposalsSQLite is the SQLite-dispatch counterpart to
// markStaleGoalFamilyProposalsPG (F184-06/F184-07). It type-asserts
// s.pendingProposalsPruneSQLite against PendingProposalsGoalFamilyTTLStore —
// see that interface's doc comment for why this is a runtime type-assertion
// rather than a PendingProposalsPruneStore method. A store that doesn't
// implement it is warn-logged and skipped (never an error): in production
// the wired store is always the real storage/sqlite.ProposalStore, which
// implements both interfaces; only a stripped-down test double could lack
// it. dryRun is intentionally NOT a parameter here — it always reads the
// current pendingProposalsGoalFamilyTTLDryRun default, matching the PG
// counterpart, so a test exercising "completely unconfigured" behaviour can
// call this (or the public runDailyPendingProposalsPrune dispatcher) without
// having any way to accidentally override the gate per-call.
func (s *Scheduler) markStaleGoalFamilyProposalsSQLite(ctx context.Context) {
	gf, ok := s.pendingProposalsPruneSQLite.(PendingProposalsGoalFamilyTTLStore)
	if !ok {
		slog.Warn("daily pending_proposals prune (SQLite): wired store does not implement goal-family TTL (F184-06), skipping")
		return
	}
	rows, err := gf.MarkStaleGoalFamilyProposals(
		ctx,
		pendingProposalsPendingGoalFamilyTTLRetentionDuration,
		pendingProposalsGoalFamilyTTLReason,
		pendingProposalsGoalFamilyTTLDryRun,
	)
	if err != nil {
		slog.Warn("daily pending_proposals prune (SQLite): goal-family TTL step failed", "err", err)
		s.jobFailed(ctx, dailyPendingProposalsPruneJobName)
		return
	}
	if pendingProposalsGoalFamilyTTLDryRun {
		slog.Info(
			"daily pending_proposals prune (SQLite): goal-family TTL dry-run (F184-07, no write performed)",
			"rows_would_mark", rows,
			"goal_family_retention", pendingProposalsPendingGoalFamilyTTLRetentionDuration,
			"dry_run", true,
		)
		return
	}
	slog.Info(
		"daily pending_proposals prune (SQLite): marked TTL-stale goal-family proposals (F184-06)",
		"rows_updated", rows,
		"goal_family_retention", pendingProposalsPendingGoalFamilyTTLRetentionDuration,
	)
}

// weeklyAIConceptReview fetches active concepts with sufficient review history,
// asks Claude to evaluate them, and raises a pending concept_status proposal for
// each one it would mark mastered or not helpful. No concept changes until the
// user accepts. All errors are logged at warn level so the scheduler keeps
// running other jobs. [F1224-692]
func (s *Scheduler) weeklyAIConceptReview() {
	// Independent timeout — MUST NOT inherit a request context.
	ctx, cancel := context.WithTimeout(context.Background(), weeklyAIReviewTimeout)
	defer cancel()

	concepts, err := s.learning.ListForAIReview(ctx, aiReviewMinReviewCount)
	if err != nil {
		slog.Warn("weekly AI concept review: listing concepts failed", "err", err)
		s.jobFailed(ctx, weeklyAIConceptReviewJobName)
		return
	}

	if len(concepts) == 0 {
		slog.Info("weekly AI concept review: no concepts eligible for review")
		return
	}

	// Nowhere to put a proposal: do not pay for the model. [F1224-694]
	if s.proposals == nil {
		slog.Warn("weekly AI concept review: no proposal store")
		s.jobFailed(ctx, weeklyAIConceptReviewJobName)
		return
	}
	concepts, ok := s.conceptsToReview(ctx, concepts)
	if !ok {
		s.jobFailed(ctx, weeklyAIConceptReviewJobName)
		return
	}
	if len(concepts) == 0 {
		slog.Info("weekly AI concept review: every eligible concept was already proposed or turned down")
		return
	}

	inputs := make([]ai.ReviewInput, 0, len(concepts))
	for _, c := range concepts {
		inputs = append(inputs, ai.ReviewInput{
			ID:          c.ID,
			Title:       c.Title,
			Content:     c.Content,
			ReviewCount: c.ReviewCount,
			Stability:   c.Stability,
		})
	}

	results := s.reviewer.ReviewConcepts(ctx, inputs)
	// nil: the model gave nothing usable. Empty but not nil: nothing to change.
	if results == nil {
		s.jobFailed(ctx, weeklyAIConceptReviewJobName)
	}
	if len(results) == 0 {
		slog.Info("weekly AI concept review: no status changes recommended")
		return
	}

	proposed := s.proposeConceptStatuses(ctx, concepts, results)

	slog.Info(
		"weekly AI concept review: completed",
		"eligible_concepts", len(concepts),
		"ai_results", len(results),
		"proposed", proposed,
	)
}
