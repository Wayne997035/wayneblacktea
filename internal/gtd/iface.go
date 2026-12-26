package gtd

import (
	"context"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// StoreIface is the backend-agnostic contract for the GTD bounded context.
// Postgres-backed *Store satisfies this interface; an upcoming SQLite-backed
// store will satisfy the same surface to enable swapping without changing
// HTTP handlers or MCP tools.
//
// Transactional helpers (WithTx) are intentionally absent — atomic
// multi-store operations stay on concrete pg.Store until the cross-backend
// unit-of-work design is settled (Phase C+).
type StoreIface interface {
	ListActiveProjects(ctx context.Context) ([]db.Project, error)
	// ActiveProjectsPage is ListActiveProjects with a row cap — [F170-04].
	// Same rows, same order, at most limit of them starting at offset.
	// list_projects (MCP) uses it; ListActiveProjects stays for the callers
	// whose contract really is "every row", so adding the cap could not
	// silently truncate them.
	//
	// limit <= 0 yields ONE row, not all of them (db.ClampRowLimit): a zero
	// limit is almost always an unset field, and resolving that to "no cap"
	// is how a pagination guard gets switched off by accident. Callers pass
	// limit+1 to detect has_more without a COUNT query, the same convention
	// TasksFiltered uses.
	ActiveProjectsPage(ctx context.Context, limit, offset int32) ([]db.Project, error)
	// ProjectsFiltered backs the `?status=` query param on GET /api/projects
	// (ListProjects). Status "" or "active" → active only (byte-identical to
	// ListActiveProjects, preserving the historical GET /api/projects
	// default); "all" → every status regardless of value; any other value →
	// exact match against a ProjectStatus (active/completed/archived/
	// on_hold). Callers MUST validate status against an allowlist before
	// calling — mirrors TasksFiltered's contract of not rejecting
	// unrecognised values itself.
	ProjectsFiltered(ctx context.Context, status string) ([]db.Project, error)
	GetProjectByID(ctx context.Context, id uuid.UUID) (*db.Project, error)
	ProjectByName(ctx context.Context, name string) (*db.Project, error)
	// ProjectsByRepoName returns every project whose `repo_name` column matches
	// the given repo, scoped to the configured workspace. Empty input or no
	// matches → empty slice (not an error). Used by the workspace overview
	// drill-down so a repo can list multiple paired projects.
	ProjectsByRepoName(ctx context.Context, repoName string) ([]db.Project, error)
	CreateProject(ctx context.Context, p CreateProjectParams) (*db.Project, error)
	Tasks(ctx context.Context, projectID *uuid.UUID) ([]db.Task, error)
	// TasksFiltered returns tasks matching f, with pagination. This is the
	// query backing the list_tasks MCP tool. The existing Tasks method is
	// left unchanged so its 16 non-test callers keep active-only semantics.
	// Status "" or "active" → pending+in_progress; "all" → every task status;
	// any other value → exact match. Callers pass Limit+1 to detect has_more
	// without a COUNT query.
	TasksFiltered(ctx context.Context, f TaskFilter) ([]db.Task, error)
	// TaskAreaCounts returns one AreaCount per non-archived task_areas row,
	// ordered by sort_order. Areas holding zero open tasks are still
	// returned with zeros — a bucket that silently disappears when it empties
	// is indistinguishable from one that was never there, and 'unsorted'
	// reaching zero is exactly the signal worth seeing.
	// This is the query behind the gtd/areas resource.
	TaskAreaCounts(ctx context.Context) ([]AreaCount, error)
	// TaskAreaExists reports whether area names a non-archived task_areas
	// row. add_task calls it to reject an unknown area at the write boundary
	// — there is no foreign key to do it (red line #9), so this is the only
	// thing standing between a typo and a bucket nobody ever looks in.
	TaskAreaExists(ctx context.Context, area string) (bool, error)
	// TasksByProjectAllStatuses returns ALL tasks for the project regardless
	// of status (pending / in_progress / completed / cancelled), ordered by
	// COALESCE(updated_at, created_at) DESC. Used by the project-detail UI
	// to render the "completed" section alongside open tasks. The active-only
	// Tasks variant remains the default for GTD list pages.
	TasksByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) ([]db.Task, error)
	// CountTasksByProjectAllStatuses returns the same row count
	// TasksByProjectAllStatuses would return (same WHERE clause, all
	// statuses, same workspace scoping) without loading full task rows.
	// Used by delete_project's step-1 preview, which only ever needed
	// len(tasks), not the tasks themselves.
	CountTasksByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) (int, error)
	// TaskIDsByProjectAllStatuses returns the ids CountTasksByProjectAllStatuses
	// counts (same WHERE clause). delete_project's step-1 preview digests them
	// (TaskSetDigest) so step 2 can refuse a delete whose task set changed.
	// [PR #200 SE-01]
	TaskIDsByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) ([]uuid.UUID, error)
	// TasksByDueDateRange returns pending or in_progress tasks whose
	// due_date falls inside [from, to] (inclusive on both ends), scoped to
	// the configured workspace. Used by the calendar timeline to surface
	// forward-looking "task_due" planning events. Results are ordered by
	// due_date ASC, created_at ASC for stable pagination.
	TasksByDueDateRange(ctx context.Context, from, to time.Time) ([]db.Task, error)
	// UpcomingTasks returns pending/in_progress tasks relevant to the upcoming
	// window rooted at refDate. days controls how far ahead to look; limit caps
	// the pre-grouping row count. Tasks with importance=1 and no due_date are
	// also included for the unscheduled_important bucket. Workspace scoped.
	UpcomingTasks(ctx context.Context, refDate time.Time, days, limit int) ([]db.Task, error)
	// TasksForTimeline returns all tasks (any status) where created_at OR
	// (status='completed' AND completed_at) falls inside [from, to] (inclusive).
	// Used by the timeline aggregator to surface task_created and task_completed
	// historical events from a date-range query instead of scanning every active
	// task. Results are ordered by COALESCE(updated_at, created_at) DESC,
	// capped at 10000 rows. Workspace scoping is applied by the implementation.
	TasksForTimeline(ctx context.Context, from, to time.Time) ([]db.Task, error)
	// PullForwardTasks returns up to PullForwardCap pending/in_progress tasks
	// with importance=1 (high) whose due_date is NULL or falls on/after
	// "tomorrow" (the day after refDate, evaluated in UTC). Tasks due today or
	// overdue are excluded — those already surface via UpcomingTasks /
	// GroupUpcomingTasks as "today" work; this query is specifically for
	// important work that hasn't yet entered the due-date radar, so it isn't
	// silently missed until due_date or a manual list_tasks query surfaces it.
	// Ordered due_date ASC NULLS LAST, priority ASC. Workspace scoped,
	// read-only (no mutation), evaluated fresh on every call — no caching or
	// persisted "already pulled" state.
	PullForwardTasks(ctx context.Context, refDate time.Time) ([]db.Task, error)
	CreateTask(ctx context.Context, p CreateTaskParams) (*db.Task, error)
	CompleteTask(ctx context.Context, id uuid.UUID, artifact *string) (*db.Task, error)
	// BatchCompleteTasksByPRMatch marks every Match in matches as completed,
	// sets pr_url + artifact = PR URL, and writes a single activity_log entry per
	// task (action="pr_auto_close"). Used by the reconcile_merged_prs MCP tool /
	// HTTP handler (sprint feature/gtd-enforce-server-side GTD-fix 9/12).
	//
	// Idempotent: a task already in 'completed' status is left untouched and not
	// re-logged. The guarded UPDATE also requires status IN
	// ('pending','in_progress') at apply time, not merely "not completed" — a
	// task cancelled between preview and confirm is likewise skipped (CWE-367
	// TOCTOU guard).
	//
	// Returns a map keyed by every Match's TaskID whose guarded UPDATE actually
	// affected a row this call (i.e. genuinely transitioned to completed).
	// Task IDs skipped by the guard (already completed, or drifted away from
	// pending/in_progress since preview) are simply ABSENT from the map — they
	// are never present with a false value, so callers can use the plain index
	// expression `applied[id]` (zero-value false for an absent key) or the
	// comma-ok form interchangeably.
	//
	// Callers MUST consult this map (not just its length) before treating a
	// match as "really applied" — e.g. before writing an audit-trail row via
	// completioncandidate.WriteAutoApplied, so a match the guard skipped never
	// produces a false "auto_applied" record (round-3 Finding 2). len(applied)
	// gives the aggregate applied count previously returned as a bare int.
	//
	// Returns an empty (non-nil) map + nil error on empty input.
	BatchCompleteTasksByPRMatch(ctx context.Context, matches []Match) (map[uuid.UUID]bool, error)
	// BeginTask atomically sets task status to in_progress and records a
	// work_session_started activity log entry. Returns ErrNotFound when no task
	// matches id inside the Store's configured workspace.
	// Idempotent: if already in_progress, returns the task without error and
	// without writing a duplicate activity_log entry.
	BeginTask(ctx context.Context, id uuid.UUID) (*db.Task, error)
	LogActivity(ctx context.Context, actor, action string, projectID *uuid.UUID, notes string) error
	// ListActivityLogsSince returns activity_log rows created on or after since,
	// scoped to the configured workspace. Results are ordered by created_at ASC.
	// maxRows caps the result set to prevent unbounded memory usage.
	ListActivityLogsSince(ctx context.Context, since time.Time, maxRows int32) ([]db.ActivityLog, error)
	// PruneOlderThan hard-deletes activity_log rows created before cutoff.
	// Global cleanup (no workspace filter) — called daily by the scheduler to
	// enforce the 365-day TTL.
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
	ActiveGoals(ctx context.Context) ([]db.Goal, error)
	// ActiveGoalsPage is ActiveGoals with a row cap — [F170-05]. Same
	// contract as ActiveProjectsPage above.
	ActiveGoalsPage(ctx context.Context, limit, offset int32) ([]db.Goal, error)
	CreateGoal(ctx context.Context, p CreateGoalParams) (*db.Goal, error)
	// GetGoalByID returns one goal of this workspace in any status, or
	// ErrNotFound [F1224-151].
	GetGoalByID(ctx context.Context, id uuid.UUID) (*db.Goal, error)
	// DeleteGoal hard-deletes a goal and writes a goal_deleted audit row in one
	// transaction [F1224-153]. ErrGoalHasProjects while any project references
	// it; ErrNotFound when this workspace has no such goal.
	DeleteGoal(ctx context.Context, id uuid.UUID, actor string) error
	UpdateTaskStatus(ctx context.Context, id uuid.UUID, status TaskStatus) (*db.Task, error)
	// UpdateTaskStatusGuarded performs the same status write as
	// UpdateTaskStatus, but only when the row's CURRENT status still equals
	// expectedCurrentStatus at write time — a conditional UPDATE closing the
	// TOCTOU window between a caller's read (GetTaskByID) and this write
	// (e7468e5d sub-item 2). Mirrors BeginTaskStatus's guarded-UPDATE shape
	// (store.go's pgBeginTaskAdapter.GuardedUpdate).
	//
	// Returns ErrNotFound when no row matches id at all (same as
	// UpdateTaskStatus). Returns ErrConflict when a row exists but its
	// current status no longer equals expectedCurrentStatus — the guard
	// blocked a stale write, and the DB row is left untouched.
	//
	// UpdateTaskStatus itself is UNCHANGED and kept for its ~20 existing
	// non-TOCTOU test call sites; this is an additive method, not a
	// signature change.
	UpdateTaskStatusGuarded(
		ctx context.Context, id uuid.UUID, newStatus TaskStatus, expectedCurrentStatus TaskStatus,
	) (*db.Task, error)
	// UpdateTask performs a partial update of a task, replacing only the fields
	// that are non-nil in p. Nil fields are preserved from the existing row.
	// Returns ErrNotFound when no row matching id exists in the configured workspace.
	UpdateTask(ctx context.Context, id uuid.UUID, p UpdateTaskParams) (*db.Task, error)
	// GetTaskByID returns a single task by UUID, scoped to the configured workspace.
	// Returns ErrNotFound when no matching row exists.
	GetTaskByID(ctx context.Context, id uuid.UUID) (*db.Task, error)
	// FindTaskIDsByPrefix returns up to limit tasks whose id (lowercase hex,
	// no dashes stripped) starts with prefix, scoped to the configured
	// workspace, ordered by id for deterministic candidate sets across
	// backends and across repeat calls [F0930-17]. prefix is the caller's
	// own canonicalized standard-id-text prefix (hex digits and dashes at
	// the standard UUID positions, produced by
	// internal/mcp/task_id_resolver.go's canonicalTaskIDPrefix) — this
	// method does no format validation of its own and never LIKE-escapes
	// prefix (neither hex digits nor dashes are LIKE wildcard characters).
	// Empty result (not an error) when no task matches.
	FindTaskIDsByPrefix(ctx context.Context, prefix string, limit int) ([]TaskIDTitle, error)
	UpdateProjectStatus(ctx context.Context, id uuid.UUID, status ProjectStatus) (*db.Project, error)
	// UpdateGoal performs a full update of a goal, replacing all mutable fields.
	UpdateGoal(ctx context.Context, id uuid.UUID, p UpdateGoalParams) (*db.Goal, error)
	// UpdateProject performs a full update of a project, replacing all mutable fields.
	UpdateProject(ctx context.Context, id uuid.UUID, p UpdateProjectParams) (*db.Project, error)
	// DeleteTask deletes a task by id. actor identifies who requested the
	// delete (the MCP handler's auditSessionID) — never a caller-supplied
	// tool argument, since a tool payload is adversarial input and could
	// otherwise forge an actor identity. actor is written into the
	// activity_log audit row this call produces (see DeleteTaskOrchestration).
	DeleteTask(ctx context.Context, id uuid.UUID, actor string) error
	// DeleteProject deletes a project together with every task under it and
	// returns how many tasks were removed. A project that does not exist in
	// the configured workspace is a no-op returning 0, not an error. actor
	// is written into the activity_log audit row this call produces (see
	// DeleteProjectOrchestration).
	DeleteProject(ctx context.Context, id uuid.UUID, actor string) (int, error)
	// DeleteProjectExpecting is DeleteProject that refuses with
	// ErrProjectTasksChanged, rolling the whole delete back, when the tasks it
	// locks are not the set expectedTaskSet digests. "" skips that preview
	// check only: the delete is still refused when the tasks it deletes differ
	// from the tasks it locked. [PR #200 SE-01, SE-R2-01]
	DeleteProjectExpecting(ctx context.Context, id uuid.UUID, actor, expectedTaskSet string) (int, error)
	// RestoreProject reverses the most recent delete_project for id within
	// the 30-day retention window (design 4), returning the restored
	// project and how many tasks were written back. actor identifies who
	// requested the restore, same provenance contract as DeleteTask's.
	// Returns ErrNotFound when no tombstone group exists for id within the
	// retention window, and ErrConflict when a project with the same id or
	// the same name already exists — the restore writes nothing in that case.
	RestoreProject(ctx context.Context, id uuid.UUID, actor string) (project *db.Project, tasksRestored int, err error)
	// PruneDeletionTombstones hard-deletes deletion_tombstones rows (and
	// every row sharing their deletion_id) older than cutoff. Global cleanup
	// (no workspace filter), mirroring PruneOlderThan's activity_log
	// contract — called daily by the scheduler to enforce the 30-day
	// retention window (design 6, decision 17a1086b).
	PruneDeletionTombstones(ctx context.Context, cutoff time.Time) (int64, error)
	WeeklyProgress(ctx context.Context) (completed, total int64, err error)
	// AddChecklistItem appends a new ChecklistItem to the task's checklist and
	// returns the full updated slice. The item's ID is generated server-side.
	// Returns ErrNotFound when no task matches taskID + workspaceID.
	AddChecklistItem(ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID, item ChecklistItem) ([]ChecklistItem, error)
	// UpdateChecklistItem applies a partial patch to the checklist item identified
	// by itemID inside the given task. Returns the full updated checklist.
	// Returns ErrNotFound when task or item is not found.
	UpdateChecklistItem(
		ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID,
		itemID uuid.UUID, update UpdateChecklistItemParams,
	) ([]ChecklistItem, error)
	// DeleteChecklistItem removes the item identified by itemID from the task's
	// checklist. Returns ErrNotFound when task or item is not found.
	DeleteChecklistItem(ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID, itemID uuid.UUID) error
	// TopPendingTask returns the single highest-priority pending task scoped to
	// the configured workspace. Returns nil, nil when none exist.
	TopPendingTask(ctx context.Context) (*db.Task, error)
	// RecentCompletedTasks returns recently-completed tasks for a project,
	// scoped to the configured workspace, ordered by updated_at DESC. Used by
	// the workspace repo overview to show "what got done lately".
	RecentCompletedTasks(ctx context.Context, projectID uuid.UUID, limit int32) ([]db.Task, error)
	// RecentActivityByProject returns activity_log rows for a project since
	// the given timestamp, scoped to the configured workspace, newest first.
	// maxRows caps the result set to bound memory.
	RecentActivityByProject(ctx context.Context, projectID uuid.UUID, since time.Time, maxRows int32) ([]db.ActivityLog, error)
	WorkspaceID() pgtype.UUID
}

// Compile-time assertion: pg-backed Store implements StoreIface.
var _ StoreIface = (*Store)(nil)
