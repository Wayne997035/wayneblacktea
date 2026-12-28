# wayneblacktea -- Architecture

This document describes the system's components and how data flows between them.

## Overview

wayneblacktea runs as two binaries from a single Go module:

| Binary | Role |
|--------|------|
| `wayneblacktea-server` | HTTP REST API + embedded React dashboard + Discord bot + background scheduler |
| `wbt` | One-click installer CLI (`wbt setup` / `wbt serve` / `wbt mcp` / `wbt status` / ...) |

A third binary, `wbt-doctor`, is a thin shim that execs `wbt doctor` — kept only so pre-existing Stop-hook configs with a hard-coded binary path keep working.

## Component diagram

```mermaid
graph TD
    subgraph Clients
        CC[Claude Code / Editor]
        DISC[Discord]
        FE[React Dashboard]
    end

    subgraph wayneblacktea-server
        API[HTTP API - Echo router]
        AUTH[Auth middleware]
        ALOG[Activity autolog middleware]
        SCH[Scheduler - gocron]
        AI[AI pipeline]
        BOT[Discord bot]
    end

    subgraph MCP runtime
        MCP[MCP stdio server]
    end

    subgraph Storage
        PG[(PostgreSQL + pgvector)]
        SQ[(SQLite)]
    end

    subgraph External APIs
        CLAUDE[Anthropic Claude]
        GEMINI[Google Gemini - embeddings]
        GROQ[Groq - Discord analyser]
        NOTION[Notion]
    end

    CC -->|stdio JSON-RPC| MCP
    FE -->|HTTPS + X-API-Key| AUTH
    DISC -->|slash commands| BOT

    MCP --> PG
    MCP --> SQ
    AUTH --> API
    API --> ALOG
    API --> PG
    API --> SQ

    SCH --> AI
    AI --> CLAUDE
    AI --> GEMINI
    AI --> PG

    SCH --> BOT
    BOT --> GROQ

    API -->|sync_to_notion| NOTION
```

## Data flow: session start

```mermaid
sequenceDiagram
    participant User
    participant Editor as Claude Code
    participant MCP as MCP server
    participant DB as PostgreSQL

    User->>Editor: opens project
    Editor->>MCP: get_today_context
    MCP->>DB: query goals, projects, progress, handoff
    DB-->>MCP: rows
    MCP-->>Editor: today's context
    Editor-->>User: active work + pending handoff
```

## Data flow: knowledge save via Discord

```mermaid
sequenceDiagram
    participant User
    participant Discord
    participant Bot as Discord Bot
    participant AI as AI pipeline
    participant DB as PostgreSQL

    User->>Discord: paste URL in channel
    Discord-->>Bot: message event
    Bot->>AI: classify + summarise URL
    AI->>Bot: title, summary, tags, knowledge_type
    Bot->>DB: insert knowledge item
    Bot-->>Discord: confirmation message
```

## Activity auto-classify pipeline

Every write request through the HTTP API passes through two middleware layers:

1. **Autolog middleware** -- records each tool call to the activity log, keyed by actor (`claude-code`, `human`, etc.).
2. **Classify middleware** -- runs an async AI classifier that detects task intent in free-text fields and proposes tasks if a pattern is found.

Both layers are non-blocking: the HTTP response is not held while classification runs.

## Storage backends

| Backend | When to use | Notes |
|---------|-------------|-------|
| PostgreSQL + pgvector | Production, full feature set | ivfflat ANN index backs semantic search and vector dedup |
| SQLite | Local development, zero infra | No ANN index — `SearchByCosine` brute-force-scans the most recent 200 rows and scores them Go-side with `localai.CosineSimilarity` (`internal/storage/sqlite/knowledge.go:544`). **Exception: decision semantic search is unsupported on SQLite** — the `decisions` table has no `embedding` column on this backend (migration 000020 added it, 000026's FK-drop table rebuild never carried it into the rebuilt table, and no SQLite writer for it exists — see `migrations/HISTORICAL_EXCEPTIONS.md`). `internal/storage/sqlite.DecisionStore.SearchByCosine` reports this by returning `decision.ErrCosineUnsupported` (`errors.Is`-checkable) instead of issuing SQL against a nonexistent column. |

The backend is selected at startup via `STORAGE_BACKEND`. All domain stores implement the same interface, so the rest of the codebase is backend-agnostic.

SQLite schema evolution runs through golang-migrate against the embedded `migrations/sqlite/*.sql` set (baseline `000012_sqlite_baseline` through `000072`), mounted on the same connection Open() already holds — the same runner mechanism Postgres uses. A pre-existing DB with no `schema_migrations` table (an install predating this runner) is detected via an adoption probe and Force-stamped at the latest version instead of replaying history. `internal/storage/sqlite/schema.sql` is retired as the runtime authority and kept only as a historical fixture for two test helpers that reconstruct a pre-migration-runner database.

## Bounded contexts

23 bounded contexts (spanning 25 `internal/*` store-owning packages — `Watchdog / Discipline` bundles three packages into one row, see below); each owns its schema tables and service layer. They share a workspace scope predicate but do not reach into each other's stores directly.

| Context | Key tables | Operations |
|---------|-----------|-----------|
| GTD | `goals`, `projects`, `tasks`, `activity_log` | Goals > Projects > Tasks hierarchy |
| Decisions | `decisions` | Log + query by repo or project |
| Knowledge | `knowledge_items` | Save, dedup, full-text + semantic search, Notion sync |
| Learning | `concepts`, `review_schedule` | FSRS spaced-repetition scheduling |
| Sessions | `session_handoffs` | Cross-session continuity |
| Proposals | `pending_proposals` | Agent-originated pending entities |
| Workspace | `repos`, `workspace_preferences` | Repo state, per-workspace model preference |
| Architecture Snapshots | `project_arch` | Cached architecture summary + file map per repo slug, refreshed after Claude reads 3+ `internal/` files |
| Status Snapshots | `project_status_snapshots` | Weekly project status digest with a 24h cache, force-refreshed by the `saturday-status-snapshot` job |
| Memory Atoms | `memory_atoms`, `memory_links` | Atomic fact units extracted from decisions/knowledge/procedural memories; directed graph via typed links |
| Outcomes & Evaluations | `outcomes`, `evaluations` | Closes the Action→Result loop: `record_outcome` captures what happened, `evaluate_outcome` attaches structured analysis |
| Reflections | `reflections` | Reflection records built from recent activity + decisions; the weekly knowledge proposals from the same input come from the `activity_review` operator |
| Behavior Rules | `behavior_rules` | AI-derived or manually-authored agent-behavior rules; proposal → active promotion via `apply_behavior_rules` outcomes |
| Skills | `skills` | Named skill records (triggers/steps/failure-modes/verification-checklist) consolidated from memory atoms, with success/failure counters |
| Procedural Memories | `procedural_memories` | Reusable how-to approach records (`add_procedural` / `query_procedural` / `mark_procedural_used`) |
| Playbooks | `playbooks` | Generalised procedural rules derived from recurring decisions, proposed weekly by the `playbook_review` operator, surfaced via `list_playbooks` |
| Operators | `operators`, `operator_state` | Standing model jobs with a fixed manifest and budget; their only write is a proposal awaiting confirmation |
| Watchdog / Discipline | `discipline_events`, `discipline_events_m8`, `guard_events`, `guard_bypasses` | MCP tool-call drift detection (`discipline` pkg), in-process meta-cognition event logging (`watchdog` pkg), and Bash-command guard/bypass audit (`guard` pkg) — 3 packages, 1 conceptual context |
| AI Cost Ledger | `ai_cost_ledger` | Per-call Anthropic API token usage + computed USD cost; fire-and-forget goroutine writes bounded by a semaphore |
| Vision | `vision_items` | Deferred "future work" capture ("未來想做" / "之後再說") |
| Work Sessions | `work_sessions`, `work_session_tasks` | Session Core data model tracking task work-in-progress spans |
| Completion Candidates | `completion_candidates` | Detection rules surfacing GTD tasks that look done but whose status is still pending/in_progress |
| Merged PRs | `merged_prs_observed` | Observed merged PRs persisted for a daily fuzzy-match detector that reconciles legacy backlog tasks missing `branch_name`/`pr_url` linkage |

## Scheduler jobs

The table lists every job registered via `gocron.WithName` in `internal/scheduler/` (`scheduler.go`, the single-purpose jobs in `behavior_governance.go` / `atom_bridge.go` / `atom_consolidation.go`, and the 5-job loop in `cognitive_jobs.go`). The daily prune jobs are registered through `Scheduler.WithPruner` with the specs built in `cmd/server`. All times are Asia/Taipei; prune jobs and AI-calling jobs use `gocron.WithSingletonMode(LimitModeReschedule)` so a slow run is dropped rather than piled up.

The four weekly model jobs that only create proposals are not scheduler jobs of their own. They run as standing operators (`internal/operator`, missions in `internal/scheduler/operator_missions.go`), each with a weekly slot: `activity_review` and `activity_digest` on Saturday 23:00, `knowledge_digest` on Sunday 01:00, `playbook_review` on Sunday 03:00. `operator-tick` starts whatever is due, and `/api/operators` pauses, disables, runs and dry-runs them.

| Job (`gocron.WithName`) | Schedule | What it does |
|-----|-----------|-------------|
| `operator-tick` | Every minute, and once at startup | Records runs whose lease ran out and starts the operators whose slot has come; wired only when the server builds the operators |
| `cognitive-proposal-cleanup` | Daily 02:00 | Marks scheduler-originated pending proposals `rejected` (reason `expired by scheduler`) once older than 30 days |
| `weekly-ai-concept-review` | Weekly Sunday 02:00 | Asks the model about active concepts with at least 5 reviews and creates a pending concept_status proposal for each one it would mark mastered or not_helpful; nothing changes until it is accepted |
| `cognitive-behavior-rule-candidate` | Weekly Saturday 03:00 | Reviews the last 7 days of reflections with detected patterns and proposes behavior-rule candidates |
| `daily-pending-proposals-prune` | Daily 03:00 | Marks stale pending `task` proposals (30 days) and pending `goal` / `project` / `concept` / `knowledge` / `playbook` proposals (90 days) rejected, then deletes long-resolved `pending_proposals` rows per per-status retention |
| `daily-merged-prs-observed-prune` | Daily 03:00 | Deletes `merged_prs_observed` rows older than 30 days |
| `cognitive-daily-reflection` | Daily 03:15 | Builds a plain-text reflection summary from recent activity + decisions and stores a `daily` reflection record (no LLM call) |
| `daily-outcome-prune` | Daily 03:30 | Deletes `outcomes` + `evaluations` rows older than 90 days |
| `cognitive-knowledge-to-skill-candidate` | Weekly Wednesday 03:30 | Finds `knowledge_items` with `recall_count > 3` and proposes them as skill candidates |
| `daily-reflection-prune` | Daily 03:45 | Deletes `reflections` rows older than 180 days |
| `daily-discipline-event-m8-prune` | Daily 03:50 | Deletes `discipline_events_m8` rows older than 90 days |
| `daily-behavior-rule-prune` | Daily 04:00 | Deletes rejected/deprecated `behavior_rules` rows older than 365 days (active/proposed rows are never auto-pruned) |
| `cognitive-weekly-goal-review` | Weekly Sunday 04:00 | Creates one pending knowledge proposal per active goal for weekly review |
| `daily-ai-cost-ledger-prune` | Daily 04:15 | Deletes `ai_cost_ledger` rows older than 30 days (on SQLite `daily-ai_cost_ledger_sqlite-prune`, daily 05:40) |
| `weekly-behavior-governance` | Weekly Wednesday 04:15 | Applies recent outcomes to linked behavior rules (confidence up/down) and auto-deprecates active rules stuck below 0.10 confidence for 30+ days |
| `weekly-atom-bridge` | Weekly Saturday 04:15 | Promotes consolidated memory atoms (content ≥80 chars, ≥2 tags) into pending knowledge proposals |
| `daily-work-session-evidence-prune` | Daily 04:20 | Deletes `work_session_evidence` rows older than 90 days |
| `daily-atom-consolidation` | Daily 04:30 | Once total atoms exceed 80% of capacity, clusters keyword-related atoms (>3 per cluster) and uses Haiku to condense each cluster into one atom |
| `daily-activity-log-prune` | Daily 04:35 | Deletes `activity_log` rows older than 365 days |
| `daily-project-status-snapshot-prune` | Daily 04:40 | Deletes `project_status_snapshots` rows older than 180 days (Postgres-only) |
| `daily-session-handoff-prune` | Daily 04:45 | Deletes resolved `session_handoffs` rows older than 365 days (open handoffs are never pruned) |
| `daily-runtime_run-prune` | Daily 04:55 | Deletes `trace_spans`, `runtime_actions`, `runtime_runs` and `runtime_turns` rows whose `started_at` is older than 30 days, and the spans of the deleted runs (Postgres; SQLite has its own job, `daily-runtime_run_sqlite-prune`, at 05:35) |
| `daily-action_approval-prune` | Daily 05:05 | Deletes `action_approvals` rows whose `expires_at` is more than 30 days past (Postgres-only) |
| `daily-notion-briefing` | Daily 08:00 | Posts active tasks + pending handoffs to the Notion morning briefing page |
| `daily-review-reminder` | Daily 09:00 | Sends one Discord message with the tasks due today, the number of concepts due for review and the scheduled jobs that failed in the last 24 hours; sends nothing when there is nothing to say |
| `cognitive-stuck-task-detection` | Daily 09:00 | Finds `in_progress` tasks not updated in 7 days and proposes a follow-up task per stuck task |
| `daily-decay-prune` | Daily 23:00 | Runs the memory-decay pruner over stale rows |
| `daily-discipline-prune` | Daily 23:00 | Deletes `discipline_events` rows older than 30 days |
| `daily-candidate-prune` | Daily 23:00 | Deletes resolved `completion_candidates` rows older than 30 days |
| `saturday-status-snapshot` | Weekly Saturday 23:00 | Force-refreshes `project_status_snapshots` for every known slug regardless of the 24h cache |
| `daily-guard-prune` | Daily 23:30 | Deletes `guard_events` + `guard_bypasses` rows older than 30 days |

## MCP server wiring

wayneblacktea exposes two MCP transports that share the same tool registry (`internal/mcp.New`):

- **stdio** (`wbt mcp`) — calls `internal/mcprunner.Run`, which resolves its own storage backend and opens a **dedicated pgxpool/SQLite connection per client process** (`storage.ResolveFromEnv` + `buildStores`). `wbt init` writes `.mcp.json` automatically, pointing `command` at `wbt` with `args: ["mcp"]` and injecting only the storage environment; provider keys stay in `.env` / process environment when present.
- **HTTP** (`POST /mcp`, `cmd/server/main.go`) — mounted on the same Echo router as the REST API via `mcphttp.NewStreamableHTTPServer`, so a client connects with `claude mcp add --transport http wayneblacktea http://<host>/mcp`. Auth is `apimw.APIKeyMiddleware`: the `X-API-Key` header (or the `wbt_session` httpOnly cookie for the React SPA). Unlike stdio, the HTTP transport **reuses the same `stores` / pgxpool instance already constructed for the Echo HTTP handlers** — per `main.go:397`, "no separate DB connections needed" — so it does not open a second connection pool per request or per MCP session.

Both transports wire the same optional AI features (activity classifier, decision drafter, snapshot support, completion-candidate + merged-PRs stores) through a single shared assembly function, `internal/mcp.WireOptionalCapabilities` (backed by `internal/mcp.Resolve{Snapshot,Candidate,MergedPRs}Store`) — `cmd/server/main.go` and `internal/mcprunner.Run` both call it immediately after `mcp.New(stores)` instead of hand-wiring `With*` calls independently, which is what keeps the two transports from silently drifting apart. Each capability is gated on its own precondition (LLM provider chain configured; `CLAUDE_API_KEY` + a Postgres pool for snapshot; a resolvable store for completion-candidates / merged-PRs) — never on transport-specific state — and a `CapabilityReport` is logged after wiring so any capability left unset is an observed fact, not a silent omission. A registry test (`internal/mcp/capabilities_test.go`) fails when the set of `With*` setters on `Server` changes; `TestWireOptionalCapabilities_ReportMatchesServerFields` (`internal/mcp/capabilities_wiring_test.go`) fails when a capability is reported as wired while its `Server` field is still empty, or when `CapabilityReport` gains a boolean without a row in that test.

## Conversation capabilities

The chat loop may ask only for capabilities registered in `cmd/server/runtime_wiring.go`, and the Capability Gateway (`internal/capability/gateway.go`) allows only reads.

| Capability | Returns |
|------------|---------|
| `list_recent_decisions` | The most recent recorded decisions, optionally for one repository |
| `get_progress` | Tasks in progress, items waiting on the user, tasks completed today and the server version. It reads `internal/today`, the same query `GET /api/today` serves |

## Dashboard

The React dashboard (`web/`) is built once at compile time and embedded into the `wayneblacktea-server` binary via `//go:embed`. It is served at `GET /` by the same Echo process that handles the API.

Tech: React 19, TypeScript 5.9, Vite 7, TanStack Query, Zustand, Tailwind CSS v4, Lucide React.
