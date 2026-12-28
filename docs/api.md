# wayneblacktea HTTP API

All `/api/*` routes require auth. Replace `https://your-host` and `YOUR_API_KEY` throughout.

## Authentication

**Session cookie (browser):** `POST /api/session` with `X-API-Key: YOUR_API_KEY` header → returns `wbt_session` cookie.

**Bearer token (scripts/API):** `Authorization: Bearer YOUR_API_KEY` on every request.

---

## Endpoint reference

| Method | Path | Auth | Rate limit | Description |
|--------|------|------|-----------|-------------|
| GET | `/health` | No | — | Server liveness: `{"status":"ok"}` |
| POST | `/api/session` | X-API-Key | 10/min | Issue browser session cookie |
| DELETE | `/api/session` | Cookie | 30/s | Log out this browser |
| GET | `/api/sessions` | Yes | — | Logged-in devices |
| DELETE | `/api/sessions/:id` | Yes | 30/s | Log out another device |
| GET | `/api/context/today` | Yes | — | Goals + projects + weekly progress + handoff |
| GET | `/api/today` | Yes | — | In progress, waiting on you, done today, and at most one reminder |
| GET | `/api/attention/mutes` | Yes | — | Reminders currently muted |
| POST | `/api/attention/mutes` | Yes | 30/s | Dismiss or postpone a reminder, or turn a kind off |
| DELETE | `/api/attention/mutes/:key` | Yes | 30/s | Lift one mute |
| GET | `/api/goals` | Yes | — | Active goals ordered by due date |
| POST | `/api/goals` | Yes | 30/s | Create goal |
| DELETE | `/api/goals/:id` | Yes | 30/s | Delete a goal that has no projects |
| DELETE | `/api/projects/:id` | Yes | 30/s | Delete a project that has no tasks |
| DELETE | `/api/tasks/:id` | Yes | 30/s | Delete a task |
| GET | `/api/projects` | Yes | — | Active projects |
| POST | `/api/projects` | Yes | 30/s | Create project |
| GET | `/api/projects/:id` | Yes | — | Project + recent decisions |
| GET | `/api/projects/:id/tasks` | Yes | — | Tasks for a project |
| POST | `/api/tasks` | Yes | 30/s | Create task |
| PATCH | `/api/tasks/:id/complete` | Yes | 30/s | Complete task + record artifact |
| GET | `/api/decisions` | Yes | — | List decisions (`repo_name`, `project_id`, `limit`, `offset`); returns `{"decisions":[...],"offset":N,"limit":N,"has_more":bool}` |
| POST | `/api/decisions` | Yes | 30/s | Log a decision |
| GET | `/api/knowledge` | Yes | — | List knowledge (`limit`, `offset`) |
| POST | `/api/knowledge` | Yes | 20/s | Save knowledge item |
| GET | `/api/knowledge/search` | Yes | 20/s | Full-text + vector search (`q`, `limit`) |
| GET | `/api/proposals` | Yes | 10/s | List proposals, newest first (`status`=`pending` (default), `accepted`, `rejected`, `all`; `type` = `concept`, `goal`, `project`, `task`, `decision`, `knowledge`, `playbook` or `concept_status`; omitting `type` returns all types) |
| GET | `/api/proposals/pending` | Yes | 10/s | Pending proposals |
| POST | `/api/proposals/:id/confirm` | Yes | 10/s | Accept or reject proposal |
| GET | `/api/search` | Yes | 20/s | Cross-domain search (`q`) |
| GET | `/api/control/persona` | Yes | — | Conversation persona (the defaults when none is stored) |
| PUT | `/api/control/persona` | Yes | 30/s | Replace the persona |
| GET | `/api/voice` | Yes | — | Whether voice input is on: `{"enabled":bool}` |
| POST | `/api/voice/transcriptions` | Yes | 1/s, burst 5 | Turn one recorded clip into text (`lang`=`zh` or `en`) |
| GET | `/api/dashboard/stats` | Yes | 30/s | Aggregate counts |
| GET | `/api/dashboard/recent-decisions` | Yes | 30/s | Recent decisions |
| GET | `/api/learning/reviews` | Yes | — | Concepts due for review |
| POST | `/api/learning/reviews/:id/submit` | Yes | 30/s | Submit FSRS review rating |
| POST | `/api/learning/concepts` | Yes | 30/s | Create concept + schedule |
| GET | `/api/learning/suggestions` | Yes | — | Learning suggestions |
| POST | `/api/learning/from-knowledge` | Yes | 30/s | Create concept from knowledge item |
| POST | `/api/activity` | Yes | 30/s | Log activity entry |
| POST | `/api/auto-handoff` | Yes | 5/s | Create session handoff (for a Stop hook you write yourself; the bundled `wbt doctor` hook does not call it) |
| GET | `/api/workspace/repos` | Yes | — | Tracked repositories |
| POST | `/api/workspace/repos` | Yes | 30/s | Create/update repository |
| GET | `/api/vision` | Yes | — | List vision items (`?status=`, `?initiative=`) |
| POST | `/api/vision` | Yes | 30/s | Add vision item |
| PATCH | `/api/vision/:id` | Yes | 30/s | Update vision item |
| GET | `/api/runtime/actions` | Session cookie | — | Writes proposed in conversation, waiting for or decided by the user |
| POST | `/api/runtime/actions/:id/approve` | Session cookie | 30/s | Approve one proposed write and run it |
| POST | `/api/runtime/actions/:id/reject` | Session cookie | 30/s | Reject one proposed write |
| GET | `/api/runtime/runs` | Session cookie or X-API-Key | — | What each conversation run and operator run did, how it ended and what it cost |
| GET | `/api/operators` | Session cookie or X-API-Key | — | The four standing operators: state, latest run and spend |
| POST | `/api/operators/:key/pause` | Session cookie or X-API-Key | 30/s | Stop the schedule of one operator |
| POST | `/api/operators/:key/resume` | Session cookie or X-API-Key | 30/s | Make a paused, disabled or degraded operator active again |
| POST | `/api/operators/:key/disable` | Session cookie or X-API-Key | 30/s | Stop the schedule and cancel the run in progress |
| POST | `/api/operators/:key/run` | Session cookie or X-API-Key | 30/s | Run one operator now, in the background |
| POST | `/api/operators/:key/dry-run` | Session cookie or X-API-Key | 30/s | Preview what a run would propose; asks the model and costs money |
| POST | `/api/presence/sessions` | Session cookie or X-API-Key | — | Start a chat session, or resume one |
| GET | `/api/presence/sessions/:id/control` | Session cookie or X-API-Key | — | WebSocket of that session (`?client_id=` UUID of the page) |
| GET | `/api/presence/images` | Session cookie or X-API-Key | — | Whether a chat message can carry an image: `{"enabled":bool}` |
| POST | `/api/presence/images` | Session cookie or X-API-Key | 1/s, burst 5 | Upload one JPEG and get the id a message refers to |
| GET/POST | `/mcp` | X-API-Key | 120/s | HTTP MCP transport (streamable HTTP) |

---

## Request bodies

### POST /api/goals

```json
{"title": "Ship v2", "area": "engineering", "description": "...", "due_date": "2026-12-31T00:00:00Z"}
```

`title` and `area` required. `due_date` in RFC3339.

### POST /api/projects

```json
{"name": "sprint-5", "title": "Sprint 5", "area": "engineering", "priority": 1, "goal_id": "UUID"}
```

`name` (unique slug), `title`, `area` required. `priority` 1–5.

A `goal_id` that names no goal is refused with 400 `goal not found`, here and on `PATCH /api/projects/:id`.

### DELETE /api/goals/:id, /api/projects/:id, /api/tasks/:id

No body. Success is 200 `{"deleted":true}`. The delete is permanent: the web UI cannot undo it.

| Endpoint | Refused when | Errors |
|----------|--------------|--------|
| `/api/goals/:id` | the goal has projects, whatever their status | 400 `invalid goal id`, 404 `goal not found`, 409 `goal has projects` |
| `/api/projects/:id` | the project has tasks, including completed and cancelled ones | 400 `invalid project id`, 404 `project not found`, 409 `project has tasks` |
| `/api/tasks/:id` | never | 400 `invalid task id`, 404 `task not found` |

A refused request deletes nothing. 429 past the rate limit, 500 `internal server error` otherwise.

### POST /api/tasks

```json
{"title": "Write runbook", "project_id": "UUID", "priority": 2, "importance": 1, "context": "..."}
```

`title` required. `priority` 1–5 (execution order). `importance` 1=high 2=medium 3=low.

### PATCH /api/tasks/:id/complete

```json
{"artifact": "https://github.com/your-org/repo/pull/42"}
```

### POST /api/decisions

```json
{
  "title": "Use pgvector", "context": "Need semantic search", "decision": "Adopt pgvector",
  "rationale": "Avoids separate vector DB", "repo_name": "wayneblacktea", "alternatives": "Pinecone"
}
```

`title`, `context`, `decision`, `rationale` required.

### POST /api/knowledge

```json
{"type": "til", "title": "Go generics tip", "content": "...", "url": "https://...", "tags": "go,generics"}
```

`type` and `title` required. Types: `article` `til` `bookmark` `zettelkasten`.

Response includes `concept_proposal_id` when a spaced-repetition card is auto-proposed.

### POST /api/proposals/:id/confirm

```json
{"action": "accept"}
```

`action`: `accept` (materialises entity) or `reject`.

Accepting a `playbook` proposal creates the playbook first and marks the proposal second; these are two separate writes. If marking fails, the response is an error, the playbook already exists and the proposal stays pending, so accepting it again creates a second playbook. Two requests accepting the same proposal at the same time can also create two. `POST /api/proposals/confirm-batch` applies the same rule to each id.

A proposal of a type the server does not know is never marked accepted; it can still be rejected.

The weekly concept review raises `concept_status` proposals (`payload`: `source_entity_id`, `title`, `new_status` = `mastered` or `not_helpful`, `review_count`); no concept changes until one is accepted. Accepting it sets that status and returns the concept as `concept`; a concept that already has the status is left as it is and the proposal is accepted. When it cannot be applied the proposal stays pending and can still be rejected: `409` with `{"error":"concept no longer exists"}` or `{"error":"concept status already changed"}`; in `POST /api/proposals/confirm-batch` that row is `ok:false` with the same `error`.

### POST /api/learning/reviews/:id/submit

```json
{"rating": 3}
```

Ratings: 1=Again 2=Hard 3=Good 4=Easy.

### POST /api/learning/concepts

```json
{"title": "FSRS algorithm", "content": "An open scheduler...", "tags": "learning"}
```

### POST /api/learning/from-knowledge

```json
{"knowledge_id": "KNOWLEDGE_UUID"}
```

### POST /api/activity

```json
{"actor": "claude-code", "action": "completed sprint-5 runbook", "project_id": "UUID"}
```

### POST /api/auto-handoff

```json
{"intent": "Continue sprint-5 docs PR", "context_summary": "api.md done"}
```

### POST /api/workspace/repos

```json
{"name": "wayneblacktea", "path": "/Users/YOURNAME/project", "language": "Go", "current_branch": "main"}
```

### POST /api/vision

```json
{"title": "Multi-tenant support", "why_blocked": "Waiting for auth redesign", "depends_on": ["task-uuid"], "parent_initiative": "platform-v2", "context_md": "# Notes\n..."}
```

`title` and `why_blocked` required. `depends_on` is a JSON array of strings. All other fields optional.

### PATCH /api/vision/:id

```json
{"status": "discussing", "context_md": "Updated notes", "last_discussed_at": "2026-05-09T10:00:00Z"}
```

All fields optional. Status values: `open` `discussing` `maturing` `promoted` `dismissed`. `last_discussed_at` in RFC3339.

### Logged-in devices: /api/session, /api/sessions

`GET /api/sessions` returns an array, one entry per login under the current API key. `current` marks the login that asked; it is `false` everywhere for a request with `X-API-Key`:

```json
[{"id": "UUID", "user_agent": "Mozilla/5.0 ...", "created_at": "RFC3339", "last_seen_at": "RFC3339", "expires_at": "RFC3339", "current": true}]
```

A login ends 30 days after its last use. Both `DELETE`s answer 204 without a body. `DELETE /api/session` needs the cookie: with only `X-API-Key` it gets 401.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_session_id` | `:id` is not a UUID |
| 404 | `session_not_found` | no such login, or already logged out |
| 409 | `current_session` | `:id` is this browser's own login; use `DELETE /api/session` |
| 503 | `session_store_unavailable` | the logins could not be read or written. Any request with a cookie can get this one |

### Proposed writes: /api/runtime/actions

All three endpoints need a browser login session. A request carrying only `X-API-Key` gets 403 `session_required`; the two `POST`s also need an `Origin` on the allow list (403 `bad_origin`). Each call is bounded to 5 seconds. No LLM provider key is needed.

`GET /api/runtime/actions` returns `{"actions":[...]}`, at most 20: every unexpired `awaiting` one first, then those decided or expired in the last 24 hours, newest first. One entry:

```json
{"id": "UUID", "capability": "create_task", "capability_version": "1", "args": {"title": "File taxes", "due_date": "2026-12-25"}, "target_hash": "sha256:...", "state": "awaiting", "created_at": "RFC3339", "expires_at": "RFC3339", "decided_at": null, "task_id": null}
```

`state` is `awaiting`, `executed`, `rejected` or `expired`. A proposal can be approved for 24 hours.

`POST /api/runtime/actions/:id/approve` takes the `target_hash` of the entry the user saw and returns the updated entry. Approving an executed one again returns the same result and creates nothing more.

```json
{"target_hash": "sha256:..."}
```

`POST /api/runtime/actions/:id/reject` takes `{}` and returns the updated entry; rejecting again is also 200.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | bad id, or approve without `target_hash` |
| 403 | `session_required`, `bad_origin` | see above |
| 404 | `not_found` | no such proposal |
| 409 | `already_decided` | approving a rejected one, or rejecting an executed one |
| 409 | `target_changed` | what would run is no longer what was shown; nothing ran |
| 410 | `approval_expired` | older than 24 hours; nothing ran |
| 503 | `approval_unavailable` | could not be processed; read the list again |

### Run history: /api/runtime/runs

`GET /api/runtime/runs?filter=<f>&cursor=<c>` returns `{"runs":[...],"next_cursor":"..."}`: finished conversation runs and operator runs (`trigger_type` is `operator`; a run that did not ask the model is not listed), at most 20 per page, newest first (`started_at` descending, then `id` descending). There is no page-size parameter. With nothing to show it returns `{"runs":[]}`. Runs are kept for 30 days. A request is bounded to 5 seconds. It never carries conversation text, tool arguments or error messages.

- `filter`: absent or empty is every run; `failed` is a failed run; `awaiting` has an action waiting for the user that has not expired; `denied` has an action that was blocked or that the user rejected. Anything else is 400.
- `cursor`: absent or empty is the first page; for the next one send `next_cursor` back unchanged. The key is there only when there is a next page.

One entry:

```json
{"id":"7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11","trigger_type":"user_intent","status":"completed","finish_reason":"approval_required","started_at":"2026-12-26T01:02:03.456Z","step_count":1,"models":["claude-haiku-5-5"],"cost_micro_usd":873,"cost_complete":true,"actions":[{"capability":"create_task","status":"pending","approval":"awaiting"}],"steps":[{"type":"trigger","duration_ms":0},{"type":"context_compile","duration_ms":41,"status":"ok"},{"type":"model_call","duration_ms":1204,"turn":1,"status":"ok","model":"claude-haiku-5-5","finish_reason":"tool_use"},{"type":"capability","duration_ms":18,"turn":1,"status":"pending","capability":"create_task"},{"type":"result","duration_ms":0,"status":"completed","finish_reason":"approval_required"}]}
```

| Field | Meaning |
|-------|---------|
| `id`, `trigger_type`, `status`, `started_at` | The run; `status` is `completed`, `failed` or `cancelled` |
| `finish_reason`, `error_code` | Codes; absent when empty |
| `step_count` | Number of model calls, failed ones included |
| `models` | Models of those calls, in order, without repeats; `[]` when none |
| `cost_micro_usd` | Recorded cost of those calls, in millionths of a US dollar |
| `cost_complete` | `false` means some cost could not be counted and the real amount may be higher |
| `actions[]` | `capability`, `status`, `error_code` (absent when empty), oldest first; `[]` when none |
| `actions[].approval` | `awaiting`, `executed`, `rejected` or `expired`; absent when the action needed no approval |
| `steps[]` | `type` (`trigger`, `context_compile`, `model_call`, `capability`, `result`) and `duration_ms`, in order; `[]` when none |
| `steps[]` extras | `turn`, `status`, `model`, `capability`, `finish_reason`, `error_code`, each absent when empty |

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | `filter` or `cursor` is not understood |
| 500 | `runs_unavailable` | the history could not be read |

### Operators: /api/operators

Four standing operators turn stored data into proposals that wait for your confirmation. They write nothing else. Each runs once a week and can also be run, previewed, paused or disabled.

| `key` | Slot (Asia/Taipei) | Proposes |
|-------|--------------------|----------|
| `activity_review` | Saturday 23:00 | knowledge, from the last 7 days of activity and decisions |
| `activity_digest` | Saturday 23:00 | one knowledge entry per source, from the last 30 days of activity |
| `knowledge_digest` | Sunday 01:00 | one knowledge entry per group of items that share tags |
| `playbook_review` | Sunday 03:00 | playbooks, from the last 30 days of decisions |

`GET /api/operators` returns `{"operators":[...],"daily_spent_micro_usd":n,"daily_limit_micro_usd":n}`. `operators` always has the four, in the order above. The five controls are `POST` with no body and return that one operator, in the same shape as an entry of the list.

| Route | Success | Effect |
|-------|---------|--------|
| `POST /api/operators/:key/pause` | 200 | stops the schedule; a run in progress finishes |
| `POST /api/operators/:key/resume` | 200 | resumes the schedule from the next slot; also reopens a disabled operator and one stopped by repeated failures |
| `POST /api/operators/:key/disable` | 200 | stops the schedule, cancels the run in progress; it cannot be run by hand afterwards |
| `POST /api/operators/:key/run` | 202 | starts one run in the background |
| `POST /api/operators/:key/dry-run` | 202 | starts one dry run in the background |

Pausing a paused operator, resuming an active one or disabling a disabled one is 200 and changes nothing. A dry run really asks the model and is billed like a run, but stores no proposal: it only replaces the preview in `dry_run`.

Limits: one run sends at most 40,000 characters per model call, makes at most 5 calls, makes no further call once it has spent US$0.03 and lasts at most 5 minutes. No call is made once all operators together have spent US$0.10 in a Taipei day; because spend is checked before each call, the calls already under way can take a total past its limit. A call whose cost is unknown counts as US$0.01. None of these can be changed through the API. A failed run is tried again after 1 hour, then after 6 hours; the third failure in a row stops the schedule (`degraded`) until `resume`. A slot missed while the server was down is made up once. Without `CLAUDE_API_KEY` every operator is `not_configured`.

Example (only one of the four operators shown, with every field set):

```json
{"operators":[{"key":"activity_review","version":1,"manifest":{"objective":"Turn the last 7 days of activity and decisions into knowledge proposals","schedule":{"weekday":6,"hour":23,"minute":0,"timezone":"Asia/Taipei"},"capabilities":["propose_knowledge"],"budget":{"max_input_chars":40000,"max_calls":5,"max_cost_micro_usd":30000,"max_duration_seconds":300}},"status":"active","lifecycle":"active","failure_streak":1,"next_run_at":"2026-12-26T03:10:04.512Z","backoff_until":"2026-12-26T03:10:04.512Z","last_run":{"started_at":"2026-12-26T02:10:00.123Z","finished_at":"2026-12-26T02:10:04.512Z","outcome":"failed","error_code":"write_failed","proposals":2,"cost_micro_usd":1312,"run_id":"7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11"},"today_spent_micro_usd":2625,"dry_run":{"finished_at":"2026-12-26T01:30:02.007Z","outcome":"succeeded","cost_micro_usd":1313,"items":[{"type":"knowledge","title":"Write the failing test first","content":"All three fixes this week started from a failing test."}]}}],"daily_spent_micro_usd":2625,"daily_limit_micro_usd":100000}
```

Money is an integer in millionths of a US dollar; times are UTC.

| Field | Meaning |
|-------|---------|
| `key`, `version` | which operator, and the version of its manifest |
| `manifest` | fixed in code. `weekday` 0 is Sunday; `capabilities` is `propose_knowledge` or `propose_playbook` |
| `status` | the first that applies: `running` (a run holds the lease), `not_configured` (no model key), else `lifecycle` |
| `lifecycle` | `active`, `paused`, `degraded` (3 failures in a row) or `disabled`. While `status` is `running`, this says which controls apply |
| `failure_streak` | failures in a row |
| `next_run_at` | next scheduled run; absent unless `lifecycle` is `active` and a model key is set |
| `backoff_until` | when a failed run is tried again; absent when empty |
| `last_run` | the latest run that was not a dry run; absent before the first one |
| `last_run.outcome`, `dry_run.outcome` | `succeeded`, `nothing_to_do` (too little data, no model call), `no_new_input` (all handled before, no model call), `failed`, `cancelled` (disabled), `interrupted` (the process went away) |
| `last_run.error_code`, `dry_run.error_code` | for `failed`: `max_turns_exceeded`, `max_cost_exceeded`, `max_duration_exceeded`, `daily_budget_exceeded`, `model_error`, `unusable_reply`, `read_failed`, `write_failed`, `state_unavailable` or `internal_error`; for `interrupted`: `interrupted`; absent otherwise |
| `last_run.run_id` | the `id` of the entry in `GET /api/runtime/runs`; absent when the run did not ask the model |
| `today_spent_micro_usd` | spent by this operator today (Taipei), dry runs included |
| `dry_run` | the latest dry run, replaced by the next; absent before the first one. `items` is `[]` when there is nothing |
| `daily_spent_micro_usd`, `daily_limit_micro_usd` | the four `today_spent_micro_usd` added up, and the daily limit |

Each request is bounded to 5 seconds. Errors are `{"error":code}` and never carry the underlying error text. A missing credential is 401, a cookie write from another origin is 403 `bad_origin`, and too many writes are 429, as on the other routes.

| Status | `error` | When |
|--------|---------|------|
| 404 | `unknown_operator` | no operator has this `key` |
| 409 | `not_configured` | `run` or `dry-run` without a model key |
| 409 | `operator_disabled` | `pause`, `run` or `dry-run` of a disabled operator |
| 409 | `already_running` | `run` or `dry-run` while it is running |
| 409 | `daily_budget_exceeded` | `run` or `dry-run` after the day's limit was reached |
| 500 | `operators_unavailable` | reading or writing failed, or the server is shutting down |

### Chat: re-answering with the stronger model

Frames on the chat WebSocket are `{"type": ..., "payload": ...}`. The full conversation and its versions live in memory and end with the connection; a short redacted summary is stored and can be resumed (see below).

A question whose reply failed stays in the live conversation, marked as unanswered with the code `model_error` or `runtime_error`, so that a later message such as "try again" can refer to it. It is not part of the stored summary. The last question is stored separately, and comes back as `unfinished` in `context.updated`, when its reply failed, or was cancelled because the connection dropped, and no page received the result. A question whose failure the page did receive, one the user stopped, a refused (`model_refused`) one and a `rejected` one are not kept that way. A cancelled or `rejected` question is otherwise not kept at all, and a refusal also forgets the unanswered questions before it.

| Client frame | Payload | Effect |
|--------------|---------|--------|
| `user.text` | `{"text": "...", "image_id": "UUID"}` | ask a question; `image_id` is optional (absent or `""` means no image), `text` must not be blank |
| `answer.retry` | `{"turn_id": "..."}` | answer that turn again with Claude Sonnet 5.6, from the history before it |
| `answer.select` | `{"turn_id": "...", "version": 1}` | the version (1 or 2) later turns read; no reply, unknown ids and versions are ignored |
| `user.new_conversation` | none | deletes this session's stored summary and stops further writes; no reply, close the socket afterwards |

`runtime.step` carries `turn` (counted from 1), `finish_reason` and, only on a step where a tool timed out, `alert: true`.

`runtime.result` carries `status`, `text`, `finish_reason`, `error_code`, `run_id` and:

| Field | Value |
|-------|-------|
| `turn_id` | the completed turn; `""` for a `user.text` that failed or was refused; the requested id for every outcome of `answer.retry` |
| `version` | 1 or 2 on success, else 0 |
| `model` | the model that answered; `""` on failure |
| `can_reanswer` | true only on a version 1 that can be answered again |
| `retry` | true when the result answers `answer.retry` |

Re-answering needs `CLAUDE_API_KEY`; `AI_FALLBACK_PROVIDERS` does not affect it, and each press is a paid request. A turn can be re-answered once, only among the newest 20, and not when it or a later turn proposed a write. A failed attempt keeps the first answer and can be repeated. `error_code` adds `reanswer_unavailable` (no stronger model, unknown or old turn, two versions already, or a proposal) and `model_refused`; `busy` applies while another answer is running.

### Chat: limits

All sessions share one budget of messages that reach a model: 6 at once, then 12 a minute (one every 5 seconds). `user.text` and `answer.retry` both count. A request over the budget gets one `runtime.result` with `status` `rejected` and `error_code` `rate_limited` (for `user.text`: empty `text` and `turn_id`, `retry: false`; for `answer.retry`: the requested `turn_id`, `retry: true`). No `presence.state` frame is sent, no model is called, nothing is added to the history, and the server does not send the request again: keep the text and let the user resend it.

A request refused as `invalid_text`, `busy` or `reanswer_unavailable` does not count. One that passes the budget and is then refused for its image does. Image uploads have their own limits (see below) and do not count.

One run may cost US$0.20. A run that has cost more asks no model again: it ends as `failed` with `error_code` `runtime_error` and `finish_reason` `max_cost_exceeded`. An answer already received is kept.

### Chat: asking about an image

Upload first, then name the image in a message; a WebSocket frame is too small for the image itself.

`GET /api/presence/images` answers 200 `{"enabled":true}` or `{"enabled":false}`. It is true only when a model that reads images (Claude, `CLAUDE_API_KEY`) is among the chat candidates.

`POST /api/presence/images` takes the raw JPEG bytes with `Content-Type: image/jpeg` and answers 201 `{"image_id":"UUID"}`. A cookie-authenticated upload needs a matching `Origin`.

| Limit | Value |
|-------|-------|
| request body | 1,000,000 bytes |
| width and height | 1568 pixels each |
| images per message | 1 |
| looks per day (Asia/Taipei) | 100; each question or re-answer that carries an image is one |
| uploads | 1/s, burst 5 |
| lifetime | 30 minutes after the last use |

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | empty body |
| 401 | `unauthorized` | no valid key or session |
| 403 | `bad_origin` | cookie upload from another origin |
| 413 | `image_too_large` | over the byte or pixel limit. When the declared `Content-Length` is already over, the body is the server-wide 413 one |
| 415 | `unsupported_image` | not `image/jpeg`, or the content does not decode |
| 429 | — | uploading too fast |
| 503 | `image_unavailable` | no model that reads images |

A refused message gets one `runtime.result` with `status` `rejected` and `error_code` `image_unavailable` (no model that reads images), `image_expired` (the image is gone or the id is wrong) or `image_daily_limit`. `answer.retry` of a question with an image gives the same three, with `retry: true`; it is never answered from the text alone. A failed model call is `failed` with `model_error` or `model_refused`, and no other provider takes over.

- The image is held in memory only: no table, file or log has it or its id. It is not tied to a conversation, so an image uploaded before `user.new_conversation` or a reconnect can still be sent. A restart loses it, and its id then gives `image_expired`. At most 32 MiB of images are held; the least recently used go first.
- The server re-encodes the JPEG, which drops position data and every other metadata, the orientation tag included: **turn the image upright before uploading it.**
- The daily count is in memory too and starts from zero after a restart. It stops a runaway; the spend is in the cost ledger.
- The image is sent to Anthropic, and how long Anthropic keeps it follows Anthropic's policy; this server cannot delete it there.
- A reply to a message with an image has no tools: nothing can be read or changed by it. Later turns do not see the image again; attach it again to ask about details.

A server without this feature ignores `image_id` and answers from the text alone, so deploy the server before a page that sends it.

A `completed` `runtime.result` of a question with an image, and of its re-answer, has one more key, `perception`:

```json
{"codes":[{"format":"ean_13","value":"4710088412348"}],"text":["淨重 500 g"],"entities":[{"name":"燕麥片","basis":"label"}],"uncertainty":["有效日期反光,看不清楚"]}
```

All four keys are always there, as an empty array when there is nothing. Every other result has no `perception` key.

| Key | Who says it | Content |
|-----|-------------|---------|
| `codes` | a decoder in the server | at most one QR code and one linear code. `format` is `qr_code`, `ean_13`, `upc_a`, `code_128` or `code_39`; `value` is one line of at most 1,000 characters, a longer one ending in `…` |
| `text` | the model, copying | words in the image: at most 20 of 200 characters |
| `entities` | the model, inferring | at most 10, `name` at most 120 characters, `basis` `code` (a code's own content names it), `label` (the name was read on it) or `appearance` (it only looks like it), in that order |
| `uncertainty` | the model | what it could not make out: at most 5 of 200 characters |

- `text` of the result is still the answer for a person. `perception` is held in memory only: it is not stored or logged and `context.updated` does not carry it, so it is gone after a reload.
- EAN-8 and UPC-E are not read: they are so short that a decoder reads them out of other codes, and a made-up number is worse than none. Data Matrix, Aztec, ITF, Code 93, Codabar and RSS are not read either.
- With a Code 39 label and an EAN-13 on the same package only the Code 39 is read.
- Reading runs at upload time for at most 2 seconds; an upload with no readable code still answers 201.
- A correct number does not say what the thing is, and Code 39 has no mandatory check digit: compare with the package.

### Chat: stopping a reply

| Client frame | Payload | Effect |
|--------------|---------|--------|
| `user.interrupt` | none (not read) | stops the reply in progress, or takes back one the page had not seen; it does not extend the sign-in session |

Each `user.interrupt` gets exactly one `runtime.interrupted`, in order: `{"outcome": "cancelled", "proposal": false}`.

| Field | Value |
|-------|-------|
| `outcome` | `cancelled`: the run in progress was stopped; `retracted`: a result already sent was taken out of the history; `none`: nothing was taken away |
| `proposal` | true when the run had already created an approval card, which stays |

A stopped run sends no `runtime.step` or `runtime.result`: `presence.state` `READY` comes first, then `runtime.interrupted`. A `user.text` or `answer.retry` sent right behind the stop is accepted, and its frames follow that answer. Stopped answers leave the history and the stored summary.

Stopping is best effort. A card already created is not withdrawn, and the provider may still charge for a cancelled call, which the cost ledger books with 0 tokens under a caller ending in `.cancelled`.

A server without this message closes the socket with 1008, so deploy the server before a page that sends it.

### Chat: resuming a conversation

The server stores the last 3 exchanges of a session (redacted, then clipped), up to 4 server sentences on each, and the last 5 run outcomes, for 30 days. It also stores the last admitted question when no page received the result of its run (redacted, then clipped to 4,000 characters), until a newer question takes its place.

`POST /api/presence/sessions` takes an optional body of at most 1 KB; an empty one starts a new conversation:

```json
{"resume_id": "UUID", "last_seq": 42, "client_id": "UUID"}
```

It answers 201 `{"id": "UUID", "resumed": true|false}`. A session that does not exist, is older than 30 days or belongs to another workspace gives a new `id` and `resumed: false`. `client_id` is the one the page put on its WebSocket URL; when it matches the page that holds the session, the old socket is closed and a retry resumes.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | bad JSON, `resume_id` not a UUID, `last_seq` outside 0..2^53, more than 1 KB |
| 409 | `session_already_connected` | the session is connected or being torn down |
| 429 | `too_many_sessions` | session limit reached |
| 503 | `recovery_unavailable` | the stored summary could not be read |

A resumed session sends `presence.state` `RECONNECTING`, then `context.updated`, then `READY`:

```json
{"summary": [{"user": "...", "assistant": "...", "proposal": false, "image": true}], "recent_runs": [{"run_id": "...", "status": "completed", "finished_at": "RFC3339"}], "unfinished": {"text": "...", "image": false}}
```

In `summary`, `image` is present, and `true`, only on a turn whose question had an image.

`unfinished` is the last question when no page received the result of its run; `text` is redacted and `image` says the question had an image, which is not stored. It is not counted in `summary`. The key is absent when a page received the result, when the reply was completed or refused (`model_refused`), when the user stopped the run, and when the message was `rejected` (a `rejected` message leaves an earlier `unfinished` question as it was).

### Persona: /api/control/persona

`GET` answers 200 with the stored settings, or the defaults below. `PUT` replaces
the whole object and answers 200 with what it wrote. A change applies to the next
message.

```json
{"directness":0.85,"humor":0.25,"verbosity":"adaptive","initiative":0.65,"challenge_level":0.7,"context_mode":"execution"}
```

Exactly these six keys, all required, matched case-sensitively. The four numbers
are in [0,1]; `verbosity` is `minimal`, `adaptive` or `detailed`; `context_mode`
is `incident`, `exploration` or `execution`. The body is at most 1024 bytes.
`incident` changes what is sent to the model (humor 0, directness 1, verbosity
`minimal`), not what is stored. The fixed rules (truthfulness, uncertainty and
risk disclosure, authority visibility) have no setting.

A cookie-authenticated `PUT` needs a matching `Origin`. No LLM key is needed. On
any error nothing is written.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid request body` | not a JSON object, a wrong type, or data after the object |
| 400 | `unknown field` | any key other than the six |
| 400 | `all of directness, humor, verbosity, initiative, challenge_level, context_mode are required` | a key is missing or `null` |
| 400 | `directness, humor, initiative and challenge_level must be numbers between 0 and 1` | out of range |
| 400 | `verbosity must be one of minimal, adaptive, detailed` | other value |
| 400 | `context_mode must be one of incident, exploration, execution` | other value |
| 401 | — | no valid key or session |
| 403 | `bad_origin` | cookie write from another origin |
| 413 | `request body too large` | more than 1024 bytes |
| 500 | `internal server error` | the settings could not be read or written |

### Voice input: /api/voice/transcriptions

The body is the raw audio, at most 1 MiB, with `Content-Type` `audio/webm`,
`audio/mp4` or `audio/ogg` (parameters allowed). Success is 200
`{"text":"..."}`; a clip with no human voice gives `""`. Voice input needs
`GROQ_API_KEY`: each request is sent to Groq and is paid. Neither the audio nor
the text is stored or logged. A cookie-authenticated `POST` needs a matching
`Origin`.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | `lang` is not `zh` or `en`, or the body is empty |
| 401, 403 | `unauthorized`, `bad_origin` | no valid credential; cookie write from another origin |
| 413 | `audio_too_large` | more than 1 MiB. A request that declares a `Content-Length` over the server-wide 1 MB limit gets the server's generic 413 body instead |
| 415 | `unsupported_audio` | other content type |
| 429 | — | rate limit |
| 502 | `transcription_failed` | Groq failed or took more than 15 seconds; no retry |
| 503 | `voice_unavailable` | no `GROQ_API_KEY` |

### Reminders

`GET /api/today` has an optional `notice`, the one thing worth saying now. The key is absent when there is nothing to say.

```json
{"key": "due:7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11:2026-12-24", "kind": "due", "when": "today", "title": "Renew the domain", "count": 2}
```

| Field | Meaning |
|-------|---------|
| `kind` | `setup`, `due`, `job_failed`, `proposals_waiting` or `tasks_stale` |
| `when` | `due` only: `overdue`, `today` or `tomorrow` |
| `title` | `due` and `setup` only |
| `ref` | `setup`: the setting id; `job_failed`: the job name; otherwise absent |
| `count` | always present. `due`: other tasks with the same `when`; `proposals_waiting` and `tasks_stale`: the total; otherwise 0 |

`GET /api/attention/mutes` returns the mutes still in force, newest first; `{"mutes":[]}` when there are none. A mute without `until` lasts until lifted.

```json
{"mutes": [{"key": "kind:due", "created_at": "2026-12-24T04:00:00Z"}, {"key": "setup:llm_down", "until": "2027-01-23T04:00:00Z", "created_at": "2026-12-24T04:00:00Z"}]}
```

`POST /api/attention/mutes` takes `{"key": "...", "mode": "..."}`, at most 1024 bytes, and returns 204. `ack` (30 days) and `tomorrow` (until the next midnight in Asia/Taipei) take only the key of one notice; `forever` takes only `all` or `kind:<kind>`.

`DELETE /api/attention/mutes/:key` takes the URL-encoded key (`encodeURIComponent`) and returns 204, also when there was no mute.

| Status | `error` | When |
|--------|---------|------|
| 400 | `invalid_request` | body is not one JSON object, or an unknown key or mode |
| 401 | — | no valid key or session |
| 403 | `bad_origin` | cookie write from another origin |
| 413 | `request_too_large` | more than 1024 bytes |
| 429 | — | rate limit |
| 500 | `attention_unavailable` | the mutes could not be read or written |

---

## Errors

All errors: `{"error": "human-readable message"}`

| Status | Meaning |
|--------|---------|
| `400` | Bad request — missing or invalid field |
| `401` | Missing or invalid API key |
| `404` | Resource not found |
| `409` | Conflict (e.g. duplicate project name) |
| `429` | Rate limit exceeded |
| `500` | Internal server error |

---

## curl examples

```bash
# Health check
curl https://your-host/health

# List active projects
curl -H "Authorization: Bearer YOUR_API_KEY" https://your-host/api/projects

# Create a task
curl -s -X POST https://your-host/api/tasks \
  -H "Authorization: Bearer YOUR_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"title":"Write API docs","priority":1}'

# Search knowledge
curl -H "Authorization: Bearer YOUR_API_KEY" \
  "https://your-host/api/knowledge/search?q=go+generics&limit=5"

# Cross-domain search
curl -H "Authorization: Bearer YOUR_API_KEY" \
  "https://your-host/api/search?q=pgvector"
```
