# Retention Policy

wayneblacktea keeps durable user knowledge and decisions, but prunes operational
telemetry so the single-tenant database does not grow without bound.

As of the `chore/scheduler-prune-factory` refactor (commit `501969e`), the daily
TTL-prune jobs tagged `PrunerSpec{...}` below run through one shared registry —
`Scheduler.WithPruner` / `runPrune` (`internal/scheduler/scheduler.go`) —
instead of one bespoke method per table; each row's retention/schedule values
now live in that table's `PrunerSpec` literal under `cmd/server`: in
`storePrunerSpecs` (`scheduler_jobs.go`), or in `wireScheduler`,
`pgPrunerSpecs`, `registerWebSessionPruner`, `registerPresenceSessionPruner`
and `registerApprovalPruners` (all `main.go`) for `discipline_event_m8`, the
Postgres-only jobs, `web_session`, `presence_session`, the two approval
tables and the SQLite run history, and in `registerNoticeJobs` (`attention_wiring.go`) for
`attention_mutes`. References below name the function rather than a line
number, because line numbers drift with every edit to those files.

| Table | TTL | Enforcement |
|-------|-----|-------------|
| `guard_events` | 30 days | `scheduler.runDailyGuardPrune` at 23:30 Asia/Taipei |
| `guard_bypasses` | 30 days by `created_at` | `scheduler.runDailyGuardPrune` at 23:30 Asia/Taipei |
| `discipline_events` | 30 days | `scheduler.runDailyDisciplinePrune` at 23:00 Asia/Taipei |
| `pending_proposals` | accepted/rejected: 90 days, except `type='task'` rows with `proposed_by='scheduler:decision_outcome_review'`, which are never deleted; pending `type='decision'`: 180 days; pending `type='task'`: marked `rejected` (reason `ttl-expired-30d`) after 30 days; pending `goal`/`project`/`concept`/`knowledge`/`playbook`: marked `rejected` (reason `ttl-expired-90d`) after 90 days; pending `concept_status`: marked `rejected` (reason `expired by scheduler`) after 30 days by `cognitive-proposal-cleanup` at 02:00 — marked rows then age out under the 90-day accepted/rejected rule | `scheduler.runDailyPendingProposalsPrune` at 03:00 Asia/Taipei |
| `knowledge_items` | Ebbinghaus decay, low-importance rows only | `decay.Pruner` daily decay job |
| `concepts` | Ebbinghaus decay, low-importance rows only | `decay.Pruner` daily decay job |
| `memory_atoms` | 90 days for low-value atoms | `decay.Pruner` via atom store pruning |
| `session_handoffs`[^3] | Open (unresolved) rows kept forever; resolved rows pruned after 365 days (`PrunerSpec{Name:"session_handoff"}` in `storePrunerSpecs`) | `resolve_handoff` / auto-handoff lifecycle; `scheduler.runPrune`, job `daily-session_handoff-prune` at 04:45 Asia/Taipei |
| `outcomes` + `evaluations` | 90 days (`PrunerSpec{Name:"outcome"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-outcome-prune` at 03:30 Asia/Taipei |
| `reflections` | 180 days (`PrunerSpec{Name:"reflection"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-reflection-prune` at 03:45 Asia/Taipei |
| `behavior_rules`[^1] | 365 days (`PrunerSpec{Name:"behavior_rule"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-behavior_rule-prune` at 04:00 Asia/Taipei |
| `discipline_events_m8` | 90 days (`PrunerSpec{Name:"discipline_event_m8"}` in `wireScheduler`) | `scheduler.runPrune`, job `daily-discipline_event_m8-prune` at 03:50 Asia/Taipei |
| `ai_cost_ledger`[^2] | 30 days, both backends (`PrunerSpec{Name:"ai_cost_ledger"}` in `pgPrunerSpecs`; `PrunerSpec{Name:"ai_cost_ledger_sqlite"}` in `registerApprovalPruners`) | `scheduler.runPrune`, jobs `daily-ai_cost_ledger-prune` at 04:15 and `daily-ai_cost_ledger_sqlite-prune` at 05:40 Asia/Taipei |
| `work_session_evidence` | 90 days (`PrunerSpec{Name:"work_session_evidence"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-work_session_evidence-prune` at 04:20 Asia/Taipei |
| `activity_log` | 365 days (`PrunerSpec{Name:"activity_log"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-activity_log-prune` at 04:35 Asia/Taipei |
| `completion_candidates` | 30 days, resolved rows only (`PrunerSpec{Name:"candidate"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-candidate-prune` at 23:00 Asia/Taipei |
| `merged_prs_observed` | 30 days (`PrunerSpec{Name:"merged_prs_observed"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-merged_prs_observed-prune` at 03:00 Asia/Taipei |
| `deletion_tombstones` | 30 days, the window in which `restore_project` can undo a delete (`PrunerSpec{Name:"deletion_tombstones"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-deletion_tombstones-prune` at 04:50 Asia/Taipei |
| `project_status_snapshots`[^4] | 180 days (`PrunerSpec{Name:"project_status_snapshot"}` in `storePrunerSpecs`) | `scheduler.runPrune`, job `daily-project_status_snapshot-prune` at 04:40 Asia/Taipei |
| `runtime_runs` + `runtime_turns` + `trace_spans` + `runtime_actions`[^5] | 30 days by `started_at`, both backends (`PrunerSpec{Name:"runtime_run"}` in `pgPrunerSpecs`; `PrunerSpec{Name:"runtime_run_sqlite"}` in `registerApprovalPruners`) | `scheduler.runPrune`, job `daily-runtime_run-prune` at 04:55 (Postgres) or `daily-runtime_run_sqlite-prune` at 05:35 (SQLite) Asia/Taipei |
| `action_approvals`[^6] | 30 days by `expires_at`, both backends (`PrunerSpec{Name:"action_approval"}` in `pgPrunerSpecs`; `PrunerSpec{Name:"action_approval_sqlite"}` in `registerApprovalPruners`) | `scheduler.runPrune`, job `daily-action_approval-prune` at 05:05 (Postgres) or `daily-action_approval_sqlite-prune` at 05:20 (SQLite) Asia/Taipei |
| `action_approval_requests` | 30 days by `created_at`, decided or not, both backends; the rows hold the text the user was shown (`PrunerSpec{Name:"action_approval_request"}` in `registerApprovalPruners`) | `scheduler.runPrune`, job `daily-action_approval_request-prune` at 05:15 Asia/Taipei |
| `web_sessions` | rows expire 30 days after last use and are deleted 24 hours after expiry, both backends (`PrunerSpec{Name:"web_session"}` in `registerWebSessionPruner`) | `scheduler.runPrune`, job `daily-web_session-prune` at 05:10 Asia/Taipei |
| `presence_sessions` | 30 days by `updated_at`, both backends; the rows hold a short redacted summary of the conversation, and the last question when no page received the result of its run (redacted, up to 4,000 characters). Rows are deleted; copies in backups last as long as the database keeps them (`PrunerSpec{Name:"presence_session"}` in `registerPresenceSessionPruner`, `main.go`) | `scheduler.runPrune`, job `daily-presence_session-prune` at 05:25 Asia/Taipei |
| `attention_mutes` | 30 days after `until`, both backends; a row without an end (dismissed forever) is kept | `scheduler.runPrune` (`PrunerSpec{Name:"attention_mute"}` in `registerNoticeJobs`), job `daily-attention_mute-prune` at 05:30 Asia/Taipei |
| `operators` + `operator_state` | Not pruned: four rows each per workspace, one per operator, updated in place, so they do not grow (both backends) | none needed |

Decisions are intentionally excluded from decay pruning.

[^1]: The `behavior_rules` prune job only deletes rows where `status IN ('rejected', 'deprecated')` and `created_at` is older than the 365-day cutoff (`BehaviorRuleStore.PruneOlderThan` in `internal/storage/sqlite/behaviorrule.go`). Rows with `status='active'` or `status='proposed'` are **never** auto-pruned regardless of age — they are only removed via an explicit `Deprecate` call, which itself only relabels the status (the row still isn't deleted until it ages past the cutoff).
[^2]: Each backend registers its own job. On Postgres `NewAICostLedgerPrunerAdapter` wraps a `*pgxpool.Pool` directly (`internal/scheduler/scheduler.go`, adapter for the shared `PrunerStore` interface) and issues a parameterized `DELETE ... WHERE created_at < $1`, with the 30-day cutoff computed app-side (`time.Now().Add(-retention)`) rather than via Postgres `NOW() - INTERVAL` as before the `chore/scheduler-prune-factory` refactor (commit `501969e`) — needed to conform to the shared `PrunerStore.PruneOlderThan(ctx, cutoff time.Time)` contract used by every registry-driven prune job. On SQLite `AICostStore.PruneOlderThan` (`internal/storage/sqlite/ai_cost.go`) deletes the rows the conversation and the operators write.
[^3]: `session.Store.PruneOlderThan` (`internal/session/store.go`) only deletes rows where `resolved_at IS NOT NULL` and `resolved_at` is older than the cutoff. Open handoffs (`resolved_at IS NULL`) are never deleted regardless of age — they are the "what to continue" signal the next session reads.
[^4]: The `project_status_snapshots` prune job is **Postgres-only**: there is no SQLite implementation of `snapshot.StoreIface`, so the pruner is only wired when a Postgres snapshot store is configured.
[^5]: Each backend registers its own job: `pgPrunerSpecs` is only registered when a Postgres pool is configured, and `registerApprovalPruners` adds `runtime_run_sqlite` only for a SQLite database. One run deletes `trace_spans` first (rows whose `started_at` is older than the cutoff, plus every span of a run that is about to be deleted), then `runtime_actions` rows whose `started_at` is older than the cutoff, then `runtime_runs` and `runtime_turns` rows whose `started_at` is older than the cutoff (`Store.PruneOlderThan` in `internal/runtime/store.go`; the `runtime_turns.started_at` index keeps it from scanning the whole table). If the `trace_spans` delete fails, nothing else is deleted; if the `runtime_actions` delete fails, no run or turn is deleted. The SQLite store implements the same `PruneOlderThan`. `runtime_runs` and `trace_spans` are written by the conversation Runner (once a provider key is set) and by the operators; `runtime_turns` is written only by the conversation Runner (an operator run is stored through `RecordRun`, which writes no turn rows). `runtime_actions` is written by the Capability Gateway, which the conversation calls when the model asks for a capability; an operator also adds a row itself, without going through the Gateway, when it creates a proposal.
[^6]: Each backend registers its own job: `pgPrunerSpecs` is only registered when a Postgres pool is configured, and `registerApprovalPruners` adds the SQLite one only for a SQLite database. The 30 days count from `expires_at`, not from creation or use.
