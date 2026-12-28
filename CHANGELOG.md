# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed — wbt-3.0 (breaking for some callers)

- The Go module path ends in `/v3`: `go install github.com/Wayne997035/wayneblacktea/v3/cmd/wbt@latest`. `…/v2/cmd/wbt@latest` stays at the last 2.x version.
- The weekly concept review no longer changes concepts by itself: it raises `concept_status` proposals, and a concept changes only when one is accepted. `GET /api/proposals` lists them and accepts `type=concept_status`.
- Four weekly scheduler jobs (reflection, consolidation, knowledge consolidation, playbook promotion) are now run by the standing operators at the same times.
- Signing in on the web creates a session of 30 days that can be ended from the workspace page. Everyone signs in once more after the upgrade.
- A write authorised by the browser cookie must send an `Origin` that equals one entry of `ALLOWED_ORIGINS` exactly; otherwise it answers 403 `bad_origin`.
- The chat uses only Claude and Groq, Claude first. `AI_FALLBACK_PROVIDERS` can narrow that set but not add to it, and a model without a price in the rate table is left out with a warning at startup.

### Added — wbt-3.0

- Home page: what is in progress, what waits for you and what was done today (`GET /api/today`), with at most one reminder above it that can be dismissed, postponed or turned off by kind.
- Chat: the assistant can look up progress and recent decisions, and can propose a new task. A proposed write shows a card with every argument and runs only after it is approved; an approval expires after 24 hours.
- Chat: any reply can be answered again by Claude Sonnet 5.6, and either version can be the one later turns read.
- Chat: a stop button. An answer that was stopped before it was seen is taken out of the history.
- Chat: a conversation survives a reload, a dropped connection and a server restart, with a bounded and redacted summary. A question that was still being answered comes back too, marked as not finished, and can be sent again. It can be discarded. The chat WebSocket takes an optional `client_id`, a UUID of the page, that lets that page take its session back.
- Chat: voice input with Groq transcription, and answers read aloud while voice mode is on. Speaking stops the reading or the reply in progress. Needs `GROQ_API_KEY`.
- Chat: one picture per question, from a file, a paste, a drop or the camera. It is resized in the page, kept in memory only, and read by Claude; at most 100 looks a day.
- Chat: one QR code and one linear barcode per picture are read by a decoder on the server, apart from what the model says it sees, and can be copied.
- Chat: a persona with six settings (`GET` and `PUT /api/control/persona`).
- Chat: a question whose reply failed can be sent again with one button, and stays in the conversation so that "try again" means that question.
- Run history at `/runs` and `GET /api/runtime/runs`: what each conversation and operator run did, how it ended, which models it used and what it cost. Kept for 30 days.
- Four standing operators on the run history page (`GET /api/operators` and five controls): activity review, activity digest, knowledge digest and playbook review. Each can be paused, turned off, run now or tried without saving anything. A run is limited to US$0.03, five model calls and five minutes, all four together to US$0.10 a day, and an operator that fails three times in a row stops. They only create proposals.
- Discord: one message at nine in the morning, Taipei time, with what is due today, how many concepts wait for review and which scheduled jobs failed. No message when there is nothing to say.
- Knowledge search compares Chinese by pairs of neighbouring characters, so a whole question finds the notes about it. Nothing is sent to a provider for this.
- Memory atoms, procedural memories and skills are found by a whole question, in Chinese or English, in the chat, in a second answer and in `assemble_context`. They used to need the exact phrase.
- Knowledge search returns the items that share the most words with the question when neither full-text nor vector search finds anything.

### Fixed — wbt-3.0

- Web: a list, card or calendar that could not be read says so and can be tried again. It used to look empty. What was read before stays on screen.
- Web: a dialog with typed text asks before it closes, also when Escape is pressed more than once.
- Web: the page header and the bars below it stay in place while a page scrolls, and nothing scrolls sideways on a phone. The calendar bar scrolls away there.
- Web: the add menu on the GTD page works with the keyboard alone, and a key pressed on a button inside a card no longer opens the card.
- Web: controls are at least 44 px high on a phone.
- Web: text is readable in both themes. Some labels could hardly be seen in the light one.
- Web: a failed save says that the save failed, and a list that is cut short says so.
- Web: the focus stays on the page after a proposal is handled, a concept is rated or a form is closed. A knowledge entry can be rated with the keyboard.
- Web: the pending proposals on the knowledge page start folded, and on a phone so does the overview above the chat.
- Web: the details of a day in the calendar open below the page header, which used to cover their title and close button.
- The AI cost card also works on SQLite, and cost rows are removed after their retention there too.
- Finding completed tasks no longer needs a second database connection while it reads the first.
- A context pack that is full keeps what the search found, also when the matching words are not in the summary it shows.
- An archived concept is no longer up for review, sent to the model or counted as mastered. The history and the totals already left it out.
- A concept is archived only when its review has been due, and left, for 90 days. Before, every concept older than 90 days was archived, also one reviewed the same day.

### Security — wbt-3.0

- Claude, Groq and the Gemini embeddings no longer follow a redirect. Claude and Gemini used to take the API key along to the new host, and all three what was sent.
- Browser sessions are stored as hashed tokens, can be revoked, and are checked again while a chat connection is open.
- Limits on the chat: 12 messages a minute with a burst of 6, and US$0.20 for one run.
- A run that carries a picture is offered no tools.

### Internal — wbt-3.0

- Migrations 000093 to 000103 on both backends. They add tables, one index and one proposal type.

### Changed — wbt-2.0 close-out (breaking for some callers)

- `add_vision_item` always returns `{"item": …, "warnings": […]}`; it used to return the bare item when there were no warnings.
- MCP integer arguments with a fraction or outside the integer range are now refused with an error instead of being truncated.
- `POST /api/projects` and `PATCH /api/projects/:id` answer 400 `goal not found` when `goal_id` names no goal. The MCP project tools refuse the same way.
- `GET /api/proposals` without `type` returns every type; it used to return concepts only.
- `list_tasks` full rows no longer carry `checklist`; read it with `get_task`, which now returns it as a JSON array instead of a base64 string.
- Three MCP arguments now have an upper bound and are lowered to it without an error: `list_reflections` `limit` 100, `analyze_recent_patterns` `days` 365, `system_health` `stuck_threshold_hours` 168.

### Added — wbt-2.0 close-out

- `update_goal` and `delete_goal` MCP tools. A goal that still has projects is not deleted.
- `complete_task` takes an optional `result` (`success`, `partial`, `failure`) and stores it as the task's real outcome. Reconciling a merged PR records its result too.
- Goals, projects and tasks can be deleted from the web UI after a confirmation.
- `DELETE /api/goals/:id`, `/api/projects/:id` and `/api/tasks/:id`. A goal with projects and a project with tasks answer 409 and nothing is deleted.

### Removed — wbt-2.0 close-out

- The daily job that proposed "Record outcome for decision …" tasks.

### Fixed — wbt-2.0 close-out

- Background classification is capped at 50 calls per UTC day for MCP activity, and separately at 50 for `POST /api/activity`.
- The default Groq model has a price, so its spend shows up in the AI cost report.
- `openai-compatible` API keys are not sent to another origin when the provider redirects.
- URL redaction covers URLs without a host, spaces after a quote, split schemes and every DSN password spelling.
- A task created or moved while its project is being deleted no longer ends up pointing at the missing project.
- On SQLite, a task promoted from a vision item keeps the link to that item.
- Skill outcomes are recorded in one transaction, and decision read-backs stay inside the workspace.
- Accepting a playbook proposal over HTTP (`POST /api/proposals/:id/confirm` and `/confirm-batch`) creates the playbook. It used to mark the proposal accepted and create nothing.
- `GET /api/proposals` lists playbook proposals and accepts `type=playbook`.
- Web UI: the proposals page no longer crashes on a playbook proposal or an unknown type, shows the text of task, decision and playbook proposals in full on request, and a page that crashes keeps the menu.
- Web UI: dialogs are centred, pending tasks read as pending, long proposal tags are clipped, and each result of a batch proposal action lands on its own row.
- Web UI: after a batch of proposals, the notice gives every reason a row failed, in the interface language, and says how many rows were already handled.
- Web UI: deleting a goal, project or task that is already gone says so and closes the dialog, and on the GTD page keyboard focus moves to the section heading after a delete. When a slow delete or save fails, focus goes back to the button.
- Web UI: the task list falls back to all projects when the selected project is deleted, and long proposal titles wrap inside their cards.
- Discord shutdown is bounded in time.

### Internal — wbt-2.0 close-out

- `cmd/server` is linted locally and in CI, and the frontend gate reruns when the embedded `dist` no longer matches its sources.
- Local files such as `.env*` stay out of the Docker build context.
- `docs/mcp-tool-retention-matrix.md` records why each of the 97 MCP tools stays; tests keep it and `docs/mcp-tools.md` in step with the registered tools.

### Added — Full-repo audit

- Dead code removal: unused SQL queries, orphan files, and duplicated helpers consolidated across several commits; `internal/storage/sqlite/schema.sql`'s exported `Schema()` accessor removed (zero remaining callers).
- REST API: 13 unused endpoints removed.
- Retention: three new daily pruners added — `activity_log` (365 days), `project_status_snapshots` (180 days, Postgres-only), and `session_handoffs` (365 days, resolved rows only; open handoffs are never pruned). See `docs/retention-policy.md`.
- SQLite: schema evolution now runs through golang-migrate against the embedded `migrations/sqlite/*.sql` set (baseline `000012_sqlite_baseline` through `000072`) instead of the old `schema.sql`-applied-idempotently mechanism. A pre-existing DB with no `schema_migrations` table is adopted by Force-stamping it at the latest version rather than replaying history; `schema.sql` is retired to a test-fixture-only role.
- Docs: internal planning docs archived to `docs/internal/`, `AGENTS.md` and `docs/ci-secrets.md` rewritten to match the workflows that actually exist, and the `docs/operations.md` legacy-000011 backfill section corrected.

### Added — wbt-2.0 P2 Action Lifecycle

- Work session evidence chain: `finish_work` accepts an `evidence` array (command output, PR/CI links, Railway deploy logs, manual notes); `get_work_session_trace` reads it back to reconstruct what was actually verified.
- Deferred-task semantics and outcome linkage wired into the work-session lifecycle, plus retention indexes for the new evidence tables.

### Added — wbt-2.0 P1 Context Pack MVP

- `assemble_context` MCP tool: a deterministic, budget-bounded context pack assembled from 10 domain stores (decisions, knowledge, procedural memories, atoms, outcomes, and related session history) — read-only, with additive ranking, per-type caps, and rune-budget trimming.
- `knowledge.SearchReadOnly` added (both backends) so context assembly never bumps recall stats — keeps the tool genuinely side-effect-free.

### Added — wbt-2.0 P0 doc sprint

- `docs/mcp-tools.md`, `docs/architecture.md`, `docs/retention-policy.md`, `DESIGN.md`, and `security.md` synced to the code as it stood at that point (88 MCP tools documented, scheduler jobs 3→19, bounded contexts 7→22).

### Added — Phase 2 install simplification

- `wbt setup`: one-command install. Reads/creates global config, ensures SQLite directory, resolves the HTTP port, reclaims it if occupied, spawns `wayneblacktea-server` in the background via `nohup` (PID file at `$XDG_STATE_HOME/wayneblacktea/server.pid`), polls `/health`, then registers the HTTP MCP transport with Claude Code via `claude mcp add`. Supports `--port`, `--no-mcp`, `--mcp-name`, `--server-bin` flags. Reuses an already-running healthy instance instead of double-spawning.
- `wbt status`: reports whether the background server is running and healthy. Supports `--format plain` (default, one-line summary) and `--format json` (machine-readable shape with `pid` / `port` / `transport` / `healthy` / `pid_file` / `started_at`).
- `wbt stop`: terminates the background server identified by the PID file and removes the PID file. Idempotent.
- `wbt restart`: `wbt stop` followed by `wbt setup`.
- `internal/lifecycle` package: PID file management, port reclamation (`KillOccupier`), `NohupSupervisor` for background process spawning, all unit-tested against real processes / sockets.
- README: install section rewritten around `wbt setup` (was `wbt init`); sister-command table added.
- `docs/install.md`: "Quick start" rewritten with `wbt setup` flow + expected checkmark output; new "Migration from earlier wbt" subsection documents `wbt init` as deprecated alias.
- `scripts/install.sh`: trims to download + verify + extract + write `.env`; prints "next: run `wbt setup`" hint instead of inlining MCP registration logic. Avoids duplicating `wbt setup` orchestration in two places.

### Deprecated — Phase 2 install simplification

- `wbt init`: deprecated alias for `wbt setup`. Still runs, prints a stderr deprecation notice. Will be removed in a future major version.

### Added — Sprint 0517-P1

- Dashboard: new `/proposals` page lists pending proposals for review.
- Dashboard: `HandoffCard` now displays the `next_actions` field from session handoffs.
- GTD Store interface: `GetTaskByID(ctx, uuid) (*gtd.Task, error)` added to both SQLite and Postgres backends.
- Session rows now carry `branch_name`, `pr_url`, `commit_shas`, and `next_actions` fields.
- `list_decisions` MCP tool: fixed a fallthrough bug in the switch statement that could return incorrect results.
- `cmd/server`: HTTP security response headers added (`X-Content-Type-Options`, `X-Frame-Options`, and others).
- Build: `go test` now runs with `-p 4` for parallel package execution.

### Fixed — Sprint 0517-P1

- `posttooluse` handler: `actor`, `action`, and `notes` fields are now sanitized before DB write.
- `autolog` handler: input fields are now validated before DB write.
- `autolog` middleware: `project_id` is now correctly propagated from task lookup context.

### Added — Phase A (schema)
- 10 domain tables now carry a nullable `workspace_id` column with a partial
  index (`WHERE workspace_id IS NOT NULL`) for future per-workspace scoping.
- `tasks.importance` (SMALLINT 1-3, CHECK constrained) and `tasks.context`
  (TEXT) for richer GTD entries.
- `pending_proposals` table for agent-originated entities awaiting user
  confirmation (CHECK constraints on `type` and `status`, partial indexes on
  pending status and workspace).

### Added — Phase B1 (proposal gate + GTD richness)
- New MCP tools: `propose_goal`, `propose_project`, `list_pending_proposals`,
  `confirm_proposal`. `confirm_proposal action='accept'` materialises the
  entity and resolves the proposal in a single transaction.
- `add_task` accepts `importance` (1-3) and `context` parameters.
- `add_knowledge` (MCP and HTTP) auto-creates a pending concept proposal
  for review-eligible types (`article`, `til`, `zettelkasten`); MCP returns
  the proposal ID alongside the knowledge item.
- `internal/proposal` bounded context: Store with `WithTx` for atomic
  materialisation, opaque JSONB payload, idempotent `Resolve`.

### Added — Phase B2 (workspace plumbing)
- `internal/runtime` package exposing `WorkspaceIDFromEnv` and
  `UserIDFromEnv`. Empty `WORKSPACE_ID` preserves legacy behaviour.
- All seven domain stores (`gtd`, `decision`, `session`, `workspace`,
  `knowledge`, `learning`, `proposal`) now hold the workspace at init and
  apply it to every read and write. `WithTx` preserves the scope.
- All `sql/queries/*.sql` use the `sqlc.narg('workspace_id')` pattern so
  NULL disables filtering and a UUID enforces strict scoping.
- `cmd/server`, `cmd/mcp`, `cmd/seed` read `WORKSPACE_ID` at startup.

### Added — Phase C (storage interface lift + SQLite v1)
- `internal/storage` package with `Backend` enum, `BackendFromEnv`,
  `EnsureSupported`, and `ResolveFromEnv`.
- Per-domain `StoreIface` declared in `internal/<domain>/iface.go`. Each
  concrete `*Store` is checked at compile time. SQLite-backed stores can
  satisfy the same surface when implemented.
- `internal/storage/sqlite` package: pure-Go (modernc.org/sqlite, no
  CGo) backend.
  - `sqlite.Open` opens a file or `:memory:` DB and applies the embedded
    schema idempotently (`CREATE TABLE IF NOT EXISTS …`).
  - `sqlite.GTDStore` fully satisfies `gtd.StoreIface`: create / list /
    update / delete goals, projects, tasks, and activity log, including
    workspace scoping, importance/context, and the WeeklyProgress query.
    10 unit tests pass against in-memory SQLite.
  - Other six domain stores (decision / session / workspace / knowledge /
    learning / proposal) are deferred to follow-up commits — the schema
    contains the tables but no Go-side `Store` ships in this commit.
- Entry-point binaries currently still fail-fast on
  `STORAGE_BACKEND=sqlite`. Lifting that gate happens once the remaining
  six stores ship.

### Added — Phase D (open source readiness)
- README.md with architecture diagram, env var table, and phase summary.
- LICENSE (MIT).
- CONTRIBUTING.md with workflow + code style.
- `.goreleaser.yml` cross-compiling `wayneblacktea-server` and
  `wayneblacktea-mcp` for macOS/Linux on amd64 and arm64.

[Unreleased]: https://github.com/Wayne997035/wayneblacktea/commits/master
