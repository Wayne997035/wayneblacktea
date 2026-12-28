package main

import (
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v3/internal/completioncandidate"
	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/mergedprs"
	"github.com/Wayne997035/wayneblacktea/v3/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
)

// storePrunerSpecs lists the store-backed daily TTL pruners wireScheduler
// registers, in registration order. A pruner whose store is unavailable is
// left out. [F1224-193]
func storePrunerSpecs(
	stores storage.ServerStores,
	snapStore snapshot.StoreIface,
	candidateStore completioncandidate.Store,
	mergedPRsStore mergedprs.Store,
) []scheduler.PrunerSpec {
	var specs []scheduler.PrunerSpec
	if candidateStore != nil {
		// 30-day TTL, 23:00 Asia/Taipei.
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "candidate",
			Store:     scheduler.NewCandidatePrunerAdapter(candidateStore),
			Retention: 30 * 24 * time.Hour,
			Hour:      23,
			Minute:    0,
		})
	}
	if mergedPRsStore != nil {
		// 30-day TTL, 03:00 Asia/Taipei — keeps it inside the existing 03:00
		// pending_proposals cluster instead of growing the 23:00 cluster,
		// avoiding multiple concurrent DELETEs against large tables.
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "merged_prs_observed",
			Store:     scheduler.NewMergedPRsPrunerAdapter(mergedPRsStore),
			Retention: 30 * 24 * time.Hour,
			Hour:      3,
			Minute:    0,
		})
	}
	// Wire outcome pruner — Postgres only (outcomes table requires pgx pool;
	// SQLite local dev has no growth concern requiring scheduled TTL).
	// 90-day TTL, 03:30 — avoids overlap with the 03:00 pending_proposals +
	// merged_prs cluster.
	if stores.PgxPool() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "outcome",
			Store:     stores.Outcome(),
			Retention: 90 * 24 * time.Hour,
			Hour:      3,
			Minute:    30,
		})
	}
	// Wire reflection pruner (both backends; reflections accumulate on weekly
	// Saturday cron + per-cycle generate_reflection; 180-day TTL per §1.3).
	// 03:45 avoids overlap with the 03:00/03:30 pending_proposals/outcome cluster.
	if stores.Reflection() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "reflection",
			Store:     stores.Reflection(),
			Retention: 180 * 24 * time.Hour,
			Hour:      3,
			Minute:    45,
		})
	}
	// Wire behavior rule pruner (both backends; 365-day TTL for rejected/deprecated
	// rows; active/proposed rows never auto-pruned).
	// 04:00 is distinct from the 03:00/03:30/03:45 cluster to avoid gocron
	// singleton-mode reschedule interference under slow DB conditions.
	if stores.BehaviorRule() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "behavior_rule",
			Store:     stores.BehaviorRule(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    0,
		})
	}
	// Wire work_session_evidence pruner (both backends; 90-day TTL,
	// wbt-2.0 P2.4). 04:20 avoids overlap
	// with the 03:00-04:15 prune cluster (outcome 03:30, reflection 03:45,
	// discipline-event-m8 03:50, behavior-rule 04:00, ai-cost-ledger 04:15)
	// and the 04:15/04:30 weekly/daily atom jobs.
	if stores.WorkSession() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "work_session_evidence",
			Store:     stores.WorkSession(),
			Retention: 90 * 24 * time.Hour,
			Hour:      4,
			Minute:    20,
		})
	}
	// Wire activity_log pruner (both backends; 365-day TTL). 04:35 avoids
	// the 03:00-04:30 prune
	// cluster (pending-proposals/merged-prs 03:00, outcome 03:30, reflection
	// 03:45, discipline-event-m8 03:50, behavior-rule 04:00, ai-cost-ledger
	// 04:15, work-session-evidence 04:20, atom-consolidation 04:30).
	if stores.GTD() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "activity_log",
			Store:     stores.GTD(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    35,
		})
	}
	// Wire project_status_snapshots pruner (Postgres only — snapStore is nil
	// under SQLite or when CLAUDE_API_KEY is unset; see buildSnapshotDeps).
	// 180-day TTL.
	if snapStore != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "project_status_snapshot",
			Store:     snapStore,
			Retention: 180 * 24 * time.Hour,
			Hour:      4,
			Minute:    40,
		})
	}
	// Wire session_handoffs pruner (both backends; 365-day TTL for resolved
	// handoffs; open handoffs never pruned).
	if stores.Session() != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "session_handoff",
			Store:     stores.Session(),
			Retention: 365 * 24 * time.Hour,
			Hour:      4,
			Minute:    45,
		})
	}
	// [F191-08] Wire deletion_tombstones pruner (both backends; 30-day TTL,
	// decision 17a1086b). 04:50 avoids the 03:00-04:45 prune cluster
	// documented on the pruners above.
	if gtdStore := stores.GTD(); gtdStore != nil {
		specs = append(specs, scheduler.PrunerSpec{
			Name:      "deletion_tombstones",
			Store:     scheduler.NewDeletionTombstonePrunerAdapter(gtdStore),
			Retention: gtd.DeletionTombstoneRetention,
			Hour:      4,
			Minute:    50,
		})
	}
	return specs
}

// registerSchedulerJobs registers the non-pruner jobs on sched, plus the
// SQLite pending-proposals prune. [F1224-194]
func registerSchedulerJobs(sched *scheduler.Scheduler, stores storage.ServerStores, aiw aiWiring) error {
	// Wire behavior governance weekly job (Wednesday 04:15 Asia/Taipei). Applies
	// outcome→rule confidence updates and auto-deprecates stale low-confidence rules.
	// Startup-fatal if it errors (registering a gocron job should not fail in practice).
	if err := sched.WithBehaviorGovernance(stores.Outcome(), stores.BehaviorRule(), stores.WorkspaceID()); err != nil {
		return fmt.Errorf("wiring behavior governance: %w", err)
	}
	// Wire Memory-9 atom consolidation (daily 04:30 Asia/Taipei). Skipped when
	// CLAUDE_API_KEY is absent (atomizer nil) or atom store unavailable. Both
	// conditions are nil-safe inside WithAtomConsolidator.
	if atomizer := ai.NewAtomizer(); atomizer != nil {
		atomizer.WithCostRecorder(aiw.costRecorder, stores.WorkspaceID())
		if err := sched.WithAtomConsolidator(scheduler.NewAtomConsolidDeps(stores.Atom(), atomizer, stores.WorkspaceID())); err != nil {
			return fmt.Errorf("wiring atom consolidator: %w", err)
		}
	}
	// Wire atom-bridge weekly job (Saturday 04:15 Asia/Taipei). Promotes
	// consolidated atoms into pending knowledge proposals. Skipped when atom
	// or proposal store is unavailable; nil-safe inside WithAtomBridge.
	if stores.Atom() != nil && stores.Proposal() != nil {
		if err := sched.WithAtomBridge(scheduler.NewAtomBridgeDeps(stores.Atom(), stores.Proposal(), stores.WorkspaceID())); err != nil {
			return fmt.Errorf("wiring atom bridge: %w", err)
		}
	}
	// Wire Memory-7 cognitive jobs. All 5 jobs are nil-safe: if the stores are
	// absent (missing CLAUDE_API_KEY, etc.) each job logs an info-level skip
	// and returns without error. Jobs 2/4/5 (stuck_task_detection,
	// knowledge_to_skill_candidate, proposal_cleanup) have SQLite parity via a narrow adapter (GTD decision
	// G4, 6ea0b014) — cognitiveSQLite stays a true nil interface (not a
	// typed-nil pointer boxed into a non-nil interface) when the backend is
	// Postgres, so the jobs' `deps.sqlite != nil` checks behave correctly.
	var cognitiveSQLite scheduler.CognitiveSQLiteStore
	if sqliteDB := stores.SqliteDB(); sqliteDB != nil {
		cognitiveSQLite = wbtsqlite.NewCognitiveJobsStore(sqliteDB)
	}
	if err := sched.WithCognitiveDeps(scheduler.NewCognitiveDeps(
		stores.Reflection(),
		stores.GTD(),
		stores.Proposal(),
		stores.WorkspaceID(),
		cognitiveSQLite,
	)); err != nil {
		return fmt.Errorf("wiring cognitive deps: %w", err)
	}
	// Wire the SQLite-only counterpart to daily-pending-proposals-prune (GTD
	// 80cf80b6 — PR #152 2nd-army finding). Extracted to its own function
	// (rather than inlined here) purely to keep wireScheduler's cyclomatic
	// complexity from growing further — wireScheduler was already over the
	// gocyclo threshold before this PR; this extraction keeps this PR's own
	// contribution net-zero on that metric rather than adding to a
	// pre-existing, out-of-scope debt. Mirrors the buildKnowledgeConsolidDeps
	// extraction precedent in internal/scheduler/scheduler.go.
	//
	// [F1224-604] The standing operators run the four weekly proposal jobs.
	if err := registerOperatorTick(sched, aiw.operators); err != nil {
		return fmt.Errorf("wiring operator tick: %w", err)
	}
	return wirePendingProposalsPruneSQLite(sched, stores)
}
