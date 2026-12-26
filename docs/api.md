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
| GET | `/api/context/today` | Yes | — | Goals + projects + weekly progress + handoff |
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
| GET | `/api/proposals` | Yes | 10/s | List proposals, newest first (`status`=`pending` (default), `accepted`, `rejected`, `all`; `type` = `concept`, `goal`, `project`, `task`, `decision`, `knowledge` or `playbook`; omitting `type` returns all types) |
| GET | `/api/proposals/pending` | Yes | 10/s | Pending proposals |
| POST | `/api/proposals/:id/confirm` | Yes | 10/s | Accept or reject proposal |
| GET | `/api/search` | Yes | 20/s | Cross-domain search (`q`) |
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
