package gtd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/likeescape"
	"github.com/Wayne997035/wayneblacktea/v2/internal/pgconv"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// jsonMarshal / jsonUnmarshal are thin aliases for encoding/json so that the
// json package appears referenced from this file (avoiding blank-import hacks).
var (
	jsonMarshal   = json.Marshal
	jsonUnmarshal = json.Unmarshal
)

// Store handles all database operations for the GTD bounded context.
//
// Every method automatically applies the configured workspace scope: NULL →
// no filter (legacy mode); set → strict per-workspace reads and writes.
type Store struct {
	q           *db.Queries
	dbtx        db.DBTX // retained for hand-written queries outside of sqlc
	workspaceID pgtype.UUID
}

// NewStore returns a Store backed by the given DBTX (pool or transaction)
// scoped to the optional workspaceID. nil workspaceID = legacy unscoped mode.
func NewStore(dbtx db.DBTX, workspaceID *uuid.UUID) *Store {
	return &Store{q: db.New(dbtx), dbtx: dbtx, workspaceID: pgconv.ToUUID(workspaceID)}
}

// WithTx returns a Store bound to tx, preserving the workspace scope, for use
// in multi-store transactions.
func (s *Store) WithTx(tx pgx.Tx) *Store {
	return &Store{q: s.q.WithTx(tx), dbtx: tx, workspaceID: s.workspaceID}
}

// WorkspaceID exposes the configured workspace UUID (or zero pgtype.UUID).
func (s *Store) WorkspaceID() pgtype.UUID {
	return s.workspaceID
}

// ListActiveProjects returns all active projects ordered by priority.
//
// [F170-04] Contract unchanged — the underlying query gained row_limit /
// row_offset, and this method passes db.UnboundedRowLimit so its non-MCP
// callers (HTTP dashboard, context handler, qa-seed) keep getting every row.
// Truncating them here would have been a silent behaviour change; the callers
// that need a cap ask for one through ActiveProjectsPage instead.
func (s *Store) ListActiveProjects(ctx context.Context) ([]db.Project, error) {
	return s.ActiveProjectsPage(ctx, db.UnboundedRowLimit, 0)
}

// ActiveProjectsPage returns at most limit active projects starting at offset,
// in the same order as ListActiveProjects — [F170-04].
//
// It exists because list_projects had no cap of any kind: a proposal-shaped
// or prompt-injected caller could make one tool call and take as much of the
// caller's context window as the projects table happened to be big. limit <= 0
// is treated as "one row" rather than "no limit" so a caller cannot disable
// the cap by passing 0 through.
func (s *Store) ActiveProjectsPage(ctx context.Context, limit, offset int32) ([]db.Project, error) {
	rows, err := s.q.ListActiveProjects(ctx, db.ListActiveProjectsParams{
		WorkspaceID: s.workspaceID,
		RowLimit:    db.ClampRowLimit(limit),
		RowOffset:   db.ClampRowOffset(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("listing active projects: %w", err)
	}
	return rows, nil
}

// ProjectsFiltered returns projects matching status, scoped to the
// configured workspace. Status "" or "active" → active only, ordered
// identically to ListActiveProjects so the default (unset status) query is
// byte-identical to the pre-existing GET /api/projects contract; "all" →
// every status; any other value → exact match. All three branches share one
// total order, priority ASC, updated_at DESC, id ASC, so equal-priority rows
// with the same updated_at never come back in an unstable order
// (TestPGStore_ProjectsFiltered_TieBreaksByID) [F1124-04]. Callers (the HTTP handler) validate status against an allowlist
// before calling — this method does not itself reject unrecognised values,
// mirroring TasksFiltered's contract.
//
// Hand-rolled (not sqlc), following ProjectsByRepoName's precedent just
// above, to avoid a sqlc regen on every contributor's machine for one query.
func (s *Store) ProjectsFiltered(ctx context.Context, status string) ([]db.Project, error) {
	const selectCols = `id, goal_id, name, title, description, status, area, priority,
		created_at, updated_at, workspace_id, repo_name`
	var (
		rows pgx.Rows
		err  error
	)
	switch status {
	case "", "active":
		// [F170-04] id tiebreaker added alongside ListActiveProjects': the
		// byte-identity contract between these two is asserted by
		// TestPGStore_ProjectsFiltered_ActiveDefault_ByteIdenticalToListActiveProjects
		// and only holds if BOTH order totally.
		q := `SELECT ` + selectCols + `
			FROM projects
			WHERE status = 'active'
			  AND ($1::uuid IS NULL OR workspace_id = $1)
			ORDER BY priority ASC, updated_at DESC, id ASC`
		rows, err = s.dbtx.Query(ctx, q, s.workspaceID)
	case "all":
		q := `SELECT ` + selectCols + `
			FROM projects
			WHERE ($1::uuid IS NULL OR workspace_id = $1)
			ORDER BY priority ASC, updated_at DESC, id ASC`
		rows, err = s.dbtx.Query(ctx, q, s.workspaceID)
	default:
		q := `SELECT ` + selectCols + `
			FROM projects
			WHERE status = $1
			  AND ($2::uuid IS NULL OR workspace_id = $2)
			ORDER BY priority ASC, updated_at DESC, id ASC`
		rows, err = s.dbtx.Query(ctx, q, status, s.workspaceID)
	}
	if err != nil {
		return nil, fmt.Errorf("listing filtered projects (status=%q): %w", status, err)
	}
	defer rows.Close()
	var out []db.Project
	for rows.Next() {
		var p db.Project
		if err := rows.Scan(
			&p.ID, &p.GoalID, &p.Name, &p.Title, &p.Description, &p.Status, &p.Area, &p.Priority,
			&p.CreatedAt, &p.UpdatedAt, &p.WorkspaceID, &p.RepoName,
		); err != nil {
			return nil, fmt.Errorf("scanning filtered project (status=%q): %w", status, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating filtered projects (status=%q): %w", status, err)
	}
	return out, nil
}

// GetProjectByID returns a single project by UUID, regardless of status.
func (s *Store) GetProjectByID(ctx context.Context, id uuid.UUID) (*db.Project, error) {
	row, err := s.q.GetProjectByID(ctx, db.GetProjectByIDParams{
		ID:          id,
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("querying project %s: %w", id, err)
	}
	return &row, nil
}

// ProjectByName returns a single project by unique name.
func (s *Store) ProjectByName(ctx context.Context, name string) (*db.Project, error) {
	row, err := s.q.GetProjectByName(ctx, db.GetProjectByNameParams{
		Name:        name,
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("querying project %q: %w", name, err)
	}
	return &row, nil
}

// ProjectsByRepoName returns every project whose `repo_name` column matches
// the given repo, scoped to the configured workspace. Empty result is not an
// error — repos without paired projects are normal.
//
// Hand-rolled (not sqlc) so adding the new column doesn't require a sqlc
// regen on every contributor's machine. db.Project already carries a
// RepoName field (pgtype.Text) — populated below same as every other
// project read path.
//
// Empty input → empty result fast-path (avoids a wildcard scan on the
// composite index).
func (s *Store) ProjectsByRepoName(ctx context.Context, repoName string) ([]db.Project, error) {
	if repoName == "" {
		return nil, nil
	}
	const q = `SELECT id, goal_id, name, title, description, status, area, priority,
		created_at, updated_at, workspace_id, repo_name
		FROM projects
		WHERE repo_name = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY priority ASC, created_at ASC`
	rows, err := s.dbtx.Query(ctx, q, repoName, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing projects for repo %q: %w", repoName, err)
	}
	defer rows.Close()
	var out []db.Project
	for rows.Next() {
		var p db.Project
		if err := rows.Scan(
			&p.ID, &p.GoalID, &p.Name, &p.Title, &p.Description, &p.Status, &p.Area, &p.Priority,
			&p.CreatedAt, &p.UpdatedAt, &p.WorkspaceID, &p.RepoName,
		); err != nil {
			return nil, fmt.Errorf("scanning project for repo %q: %w", repoName, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating projects for repo %q: %w", repoName, err)
	}
	return out, nil
}

// CreateProject inserts a new project.
//
// Hand-rolled INSERT (instead of sqlc CreateProject) so that the repo_name
// column added in migration 000037 is included without requiring a sqlc
// regen on every contributor's machine.
func (s *Store) CreateProject(ctx context.Context, p CreateProjectParams) (*db.Project, error) {
	if !validator.IsValidRepoName(p.RepoName) {
		return nil, fmt.Errorf("creating project %q: %w", p.Name, ErrInvalidRepoName)
	}
	area := p.Area
	if area == "" {
		area = "projects"
	}
	priority := p.Priority
	if priority == 0 {
		priority = 3
	}
	// [F1224-155][F1224-154] The goal check is part of the INSERT, and FOR SHARE
	// makes it wait out a concurrent DeleteGoal and then re-read the row. No row
	// inserted and no error therefore means the goal is not there.
	const q = `INSERT INTO projects
		(goal_id, name, title, description, status, area, priority, repo_name, workspace_id)
		SELECT $1::uuid, $2::text, $3::text, $4::text, 'active', $5::text, $6::int, $7::text, $8::uuid
		WHERE $1::uuid IS NULL OR EXISTS (
			SELECT 1 FROM goals
			WHERE id = $1::uuid AND ($8::uuid IS NULL OR workspace_id = $8::uuid)
			FOR SHARE)
		RETURNING id, goal_id, name, title, description, status, area, priority,
		          created_at, updated_at, workspace_id, repo_name`
	rows, err := s.dbtx.Query(
		ctx, q,
		pgconv.ToUUID(p.GoalID), p.Name, p.Title, pgconv.ToText(p.Description),
		area, priority, pgconv.ToText(p.RepoName), s.workspaceID,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("creating project %q: %w", p.Name, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if rErr := rows.Err(); rErr != nil {
			// pgx's Query() sends parse/bind/describe/execute but does not wait
			// for the server's response — a constraint violation on this
			// INSERT...RETURNING statement surfaces here, via rows.Err() after
			// rows.Next() fails, NOT via the err returned by Query() above (that
			// branch only catches connection-level failures). Without this
			// check the projects_name_key UNIQUE violation this method exists
			// to detect (see doc comment + the pgErr.Code check a few lines up)
			// falls through to the generic wrap below and never becomes
			// ErrConflict — round-2 security review Minor 3 (handler mapping
			// gtd.ErrConflict → 409) is dead code without this fix.
			var pgErr *pgconn.PgError
			if errors.As(rErr, &pgErr) && pgErr.Code == "23505" {
				return nil, ErrConflict
			}
			return nil, fmt.Errorf("iterating create project %q: %w", p.Name, rErr)
		}
		if p.GoalID != nil {
			return nil, ErrGoalNotFound
		}
		return nil, fmt.Errorf("creating project %q: no row returned", p.Name)
	}
	var row db.Project
	if err := rows.Scan(
		&row.ID, &row.GoalID, &row.Name, &row.Title, &row.Description, &row.Status, &row.Area, &row.Priority,
		&row.CreatedAt, &row.UpdatedAt, &row.WorkspaceID, &row.RepoName,
	); err != nil {
		return nil, fmt.Errorf("scanning created project %q: %w", p.Name, err)
	}
	return &row, nil
}

// Tasks returns pending/in-progress tasks, optionally filtered by project.
func (s *Store) Tasks(ctx context.Context, projectID *uuid.UUID) ([]db.Task, error) {
	if projectID != nil {
		rows, err := s.q.GetTasksByProject(ctx, db.GetTasksByProjectParams{
			ProjectID:   pgconv.ToUUID(projectID),
			WorkspaceID: s.workspaceID,
		})
		if err != nil {
			return nil, fmt.Errorf("listing tasks for project %s: %w", *projectID, err)
		}
		return rows, nil
	}
	rows, err := s.q.GetAllPendingTasks(ctx, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing all pending tasks: %w", err)
	}
	return rows, nil
}

// TasksByProjectAllStatuses returns every task belonging to projectID
// regardless of status, ordered by COALESCE(updated_at, created_at) DESC.
// The active-only Tasks(...) is the right call for GTD list pages; this
// variant exists so the project-detail UI can render a "completed" section
// without resurrecting completed rows in the global pending lists.
func (s *Store) TasksByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) ([]db.Task, error) {
	rows, err := s.q.ListProjectTasksAllStatuses(ctx, db.ListProjectTasksAllStatusesParams{
		ProjectID:   pgconv.ToUUID(&projectID),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("listing all-status tasks for project %s: %w", projectID, err)
	}
	return rows, nil
}

// CountTasksByProjectAllStatuses returns the same row count
// TasksByProjectAllStatuses would return (same WHERE clause) without
// loading full task rows. Used by delete_project's step-1 preview,
// which only ever needed len(tasks).
func (s *Store) CountTasksByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) (int, error) {
	count, err := s.q.CountTasksByProjectAllStatuses(ctx, db.CountTasksByProjectAllStatusesParams{
		ProjectID:   pgconv.ToUUID(&projectID),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		return 0, fmt.Errorf("counting all-status tasks for project %s: %w", projectID, err)
	}
	return int(count), nil
}

// TasksByDueDateRange returns pending / in_progress tasks whose due_date
// falls inside [from, to] (inclusive on both ends), scoped to the
// configured workspace. The status filter intentionally excludes
// 'completed' so the calendar's planning view shows only work that still
// needs to happen.
//
// Hand-rolled query (rather than sqlc-generated) keeps the timeline
// feature self-contained without churning the sql/queries/ codegen surface.
func (s *Store) TasksByDueDateRange(ctx context.Context, from, to time.Time) ([]db.Task, error) {
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE status IN ('pending','in_progress')
		  AND due_date IS NOT NULL
		  AND due_date >= $1
		  AND due_date <= $2
		  AND ($3::uuid IS NULL OR workspace_id = $3)
		ORDER BY due_date ASC, created_at ASC`
	rows, err := s.dbtx.Query(ctx, q, from, to, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing tasks by due date range: %w", err)
	}
	defer rows.Close()
	var out []db.Task
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning task by due date: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating tasks by due date: %w", err)
	}
	return out, nil
}

// TasksFiltered returns tasks matching the given TaskFilter with pagination.
// It is the query backing the list_tasks MCP tool. The existing Tasks method
// is left untouched so its non-test callers keep active-only semantics.
//
// Status "" or "active" → pending+in_progress; "all" → every task status; any
// other value → exact match. Callers pass Limit+1 to detect has_more without a
// COUNT query.
//
// Hand-rolled (not sqlc) to keep this feature self-contained without
// churning the sql/queries/ codegen surface.
func (s *Store) TasksFiltered(ctx context.Context, f TaskFilter) ([]db.Task, error) {
	const selectCols = `id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at`
	return s.queryFilteredTasks(ctx, selectCols, f)
}

// queryFilteredTasks executes the status-conditional query and scans the results.
func (s *Store) queryFilteredTasks(ctx context.Context, selectCols string, f TaskFilter) ([]db.Task, error) {
	var rows pgx.Rows
	var err error
	var updatedSinceArg any
	if f.UpdatedSince != nil {
		updatedSinceArg = *f.UpdatedSince
	}
	// [F1203-81] CompletedSince is the last positional parameter of every
	// branch (append-only, no renumbering), nil = no filter.
	var completedSinceArg any
	if f.CompletedSince != nil {
		completedSinceArg = *f.CompletedSince
	}
	// [F0930-20] likePattern is built once in Go (empty Q → empty pattern,
	// the "$N::text = '' OR ..." guard below then no-ops exactly like area's
	// existing empty-string convention) and bound as one parameter — never
	// string-concatenated into the SQL text itself. likeescape.Escape (D15,
	// the same shared helper skill/atom already use on both backends) backslash-
	// escapes \, % and _ in Q so a caller's literal wildcard character can
	// never act as one.
	var likePattern string
	if f.Q != "" {
		likePattern = "%" + likeescape.Escape(f.Q) + "%"
	}
	// The area predicate is appended as the LAST positional parameter of each
	// branch rather than renumbering the existing ones — renumbering three
	// near-identical queries by hand is exactly the edit that silently swaps
	// two placeholders. Empty string means "every area", so existing callers
	// are unaffected without needing a nil-able type. Q follows the same
	// append-only convention, one slot after area.
	//
	// area is selected so every task object carries its classification,
	// consistent across all read paths.
	switch f.Status {
	case "", "active":
		q := `SELECT ` + selectCols + `
			FROM tasks
			WHERE status IN ('pending','in_progress')
			  AND ($1::uuid IS NULL OR project_id = $1)
			  AND ($2::uuid IS NULL OR workspace_id = $2)
			  AND ($5::timestamptz IS NULL OR updated_at >= $5)
			  AND ($6::text = '' OR area = $6)
			  AND ($7::text = '' OR title ILIKE $7 ESCAPE '\')
			  AND ($8::timestamptz IS NULL OR completed_at >= $8) -- [F1203-81]
			ORDER BY priority ASC, created_at ASC
			LIMIT $3 OFFSET $4`
		rows, err = s.dbtx.Query(ctx, q, pgconv.ToUUID(f.ProjectID), s.workspaceID, f.Limit, f.Offset,
			updatedSinceArg, f.Area, likePattern, completedSinceArg)
	case "all":
		q := `SELECT ` + selectCols + `
			FROM tasks
			WHERE ($1::uuid IS NULL OR project_id = $1)
			  AND ($2::uuid IS NULL OR workspace_id = $2)
			  AND ($5::timestamptz IS NULL OR updated_at >= $5)
			  AND ($6::text = '' OR area = $6)
			  AND ($7::text = '' OR title ILIKE $7 ESCAPE '\')
			  AND ($8::timestamptz IS NULL OR completed_at >= $8) -- [F1203-81]
			ORDER BY priority ASC, created_at ASC
			LIMIT $3 OFFSET $4`
		rows, err = s.dbtx.Query(ctx, q, pgconv.ToUUID(f.ProjectID), s.workspaceID, f.Limit, f.Offset,
			updatedSinceArg, f.Area, likePattern, completedSinceArg)
	default:
		q := `SELECT ` + selectCols + `
			FROM tasks
			WHERE status = $1
			  AND ($2::uuid IS NULL OR project_id = $2)
			  AND ($3::uuid IS NULL OR workspace_id = $3)
			  AND ($6::timestamptz IS NULL OR updated_at >= $6)
			  AND ($7::text = '' OR area = $7)
			  AND ($8::text = '' OR title ILIKE $8 ESCAPE '\')
			  AND ($9::timestamptz IS NULL OR completed_at >= $9) -- [F1203-81]
			ORDER BY priority ASC, created_at ASC
			LIMIT $4 OFFSET $5`
		rows, err = s.dbtx.Query(ctx, q, f.Status, pgconv.ToUUID(f.ProjectID), s.workspaceID,
			f.Limit, f.Offset, updatedSinceArg, f.Area, likePattern, completedSinceArg)
	}
	if err != nil {
		return nil, fmt.Errorf("listing filtered tasks: %w", err)
	}
	defer rows.Close()
	var out []db.Task
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning filtered task: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating filtered tasks: %w", err)
	}
	return out, nil
}

// TaskAreaCounts implements StoreIface.
//
// LEFT JOIN from task_areas (not an aggregate over tasks) so an area with no
// open tasks still comes back as a zero row. The status and workspace
// predicates sit in the JOIN condition, not in WHERE — moving either one to
// WHERE turns the outer join back into an inner join and makes empty areas
// vanish, which is the one behaviour this method is built to prevent.
func (s *Store) TaskAreaCounts(ctx context.Context) ([]AreaCount, error) {
	const q = `
		SELECT a.area, a.label,
		       COALESCE(SUM(CASE WHEN t.status = 'pending'     THEN 1 ELSE 0 END), 0) AS pending,
		       COALESCE(SUM(CASE WHEN t.status = 'in_progress' THEN 1 ELSE 0 END), 0) AS in_progress
		  FROM task_areas a
		  LEFT JOIN tasks t
		         ON t.area = a.area
		        AND t.status IN ('pending','in_progress')
		        AND ($1::uuid IS NULL OR t.workspace_id = $1)
		 WHERE a.archived = FALSE
		 GROUP BY a.area, a.label, a.sort_order
		 ORDER BY a.sort_order ASC, a.area ASC`
	rows, err := s.dbtx.Query(ctx, q, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("counting task areas: %w", err)
	}
	defer rows.Close()
	var out []AreaCount
	for rows.Next() {
		var c AreaCount
		if err := rows.Scan(&c.Area, &c.Label, &c.Pending, &c.InProgress); err != nil {
			return nil, fmt.Errorf("scanning task area count: %w", err)
		}
		c.Open = c.Pending + c.InProgress
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating task area counts: %w", err)
	}
	return out, nil
}

// TaskAreaExists implements StoreIface.
func (s *Store) TaskAreaExists(ctx context.Context, area string) (bool, error) {
	var exists bool
	if err := s.dbtx.QueryRow(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM task_areas WHERE area = $1 AND archived = FALSE)`,
		area,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("checking task area: %w", err)
	}
	return exists, nil
}

// TasksForTimeline returns all tasks (any status) where created_at OR
// (status='completed' AND completed_at) falls inside [from, to] (inclusive),
// scoped to the configured workspace. Used by the timeline aggregator to
// build historical task_created / task_completed events without scanning
// every active task in the workspace.
//
// Hand-rolled query (not sqlc) to keep the timeline feature self-contained
// without churning the sql/queries/ codegen surface.
func (s *Store) TasksForTimeline(ctx context.Context, from, to time.Time) ([]db.Task, error) {
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE (
		    (created_at >= $1 AND created_at <= $2)
		    OR (status = 'completed' AND completed_at >= $1 AND completed_at <= $2) -- [F1203-79]
		)
		AND ($3::uuid IS NULL OR workspace_id = $3)
		ORDER BY COALESCE(updated_at, created_at) DESC
		LIMIT 10000`
	rows, err := s.dbtx.Query(ctx, q, from, to, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing tasks for timeline [%s, %s]: %w", from.Format(time.RFC3339), to.Format(time.RFC3339), err)
	}
	defer rows.Close()
	var out []db.Task
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning task for timeline: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating tasks for timeline: %w", err)
	}
	return out, nil
}

// UpcomingTasks returns pending and in_progress tasks relevant to the upcoming
// window anchored at refDate (in the given tz). The days parameter controls how
// far ahead the "upcoming" bucket extends beyond today+2; limit caps the total
// row count returned before Go-side grouping so callers can apply limit after
// bucket assignment.
//
// The query fetches:
//   - All pending/in_progress tasks with a due_date up to refDate+days (in UTC)
//   - All pending/in_progress tasks with no due_date, regardless of importance
//     (for the unscheduled bucket; priority-ordered so high-importance surfaces first)
//
// Hand-rolled (not sqlc) to keep this feature self-contained.
func (s *Store) UpcomingTasks(ctx context.Context, refDate time.Time, days, limit int) ([]db.Task, error) {
	// Extend the window to end of day on refDate + days in UTC.
	windowEnd := refDate.UTC().AddDate(0, 0, days).Truncate(24 * time.Hour).Add(24*time.Hour - time.Nanosecond)
	// We fetch a bit more than limit to allow Go-side grouping to fill all
	// buckets; multiply by 2 as a practical over-fetch factor, floor at limit.
	fetchLimit := limit * 2
	if fetchLimit < limit {
		fetchLimit = limit
	}
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE status IN ('pending','in_progress')
		  AND ($1::uuid IS NULL OR workspace_id = $1)
		  AND (
		      (due_date IS NOT NULL AND due_date <= $2)
		      OR (due_date IS NULL)
		  )
		ORDER BY due_date ASC NULLS LAST, priority ASC, created_at ASC
		LIMIT $3`
	rows, err := s.dbtx.Query(ctx, q, s.workspaceID, windowEnd, fetchLimit)
	if err != nil {
		return nil, fmt.Errorf("listing upcoming tasks: %w", err)
	}
	defer rows.Close()
	var out []db.Task
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning upcoming task: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating upcoming tasks: %w", err)
	}
	return out, nil
}

// PullForwardTasks returns up to PullForwardCap pending/in_progress tasks
// with importance=1 (high) whose due_date is NULL or falls on/after
// "tomorrow" (midnight, Asia/Taipei, relative to refDate — see
// PullForwardTomorrowStart). Tasks due today or overdue are excluded — those
// already surface as "today" work via UpcomingTasks / GroupUpcomingTasks;
// this query surfaces important work that hasn't yet entered the due-date
// radar. Ordered due_date ASC NULLS LAST, priority ASC. Workspace scoped,
// read-only, evaluated fresh on every call.
//
// Hand-rolled (not sqlc) to match the sibling UpcomingTasks query style.
func (s *Store) PullForwardTasks(ctx context.Context, refDate time.Time) ([]db.Task, error) {
	tomorrowStart, err := PullForwardTomorrowStart(refDate)
	if err != nil {
		return nil, fmt.Errorf("listing pull-forward tasks: %w", err)
	}
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE status IN ('pending','in_progress')
		  AND importance = 1
		  AND ($1::uuid IS NULL OR workspace_id = $1)
		  AND (due_date IS NULL OR due_date >= $2)
		ORDER BY due_date ASC NULLS LAST, priority ASC
		LIMIT $3`
	rows, err := s.dbtx.Query(ctx, q, s.workspaceID, tomorrowStart, PullForwardCap)
	if err != nil {
		return nil, fmt.Errorf("listing pull-forward tasks: %w", err)
	}
	defer rows.Close()
	var out []db.Task
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning pull-forward task: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating pull-forward tasks: %w", err)
	}
	return out, nil
}

// CreateTask inserts a new task.
// Hand-rolled INSERT so that all columns (including branch_name/pr_url from
// migration 000047 and vision_item_id from migration 000050) are included
// without requiring a sqlc regen on every contributor's machine.
func (s *Store) CreateTask(ctx context.Context, p CreateTaskParams) (*db.Task, error) {
	priority := p.Priority
	if priority == 0 {
		priority = 3
	}
	kind := p.Kind
	if kind == "" {
		kind = "general"
	}

	// Domain-layer gate (P6.7, sunk from the MCP-only guard in P6.6): any
	// non-empty assignee MUST resolve through the canonical actor allowlist
	// before it reaches storage, regardless of caller (MCP, HTTP, or a
	// WithTx transactional materialiser). Empty stays empty (unowned task —
	// new tasks always insert as 'pending' below, so no in_progress guard
	// applies here).
	assignee := p.Assignee
	if strings.TrimSpace(assignee) != "" {
		normalized, err := NormalizeActor(assignee)
		if err != nil {
			// [F1213-41] length only: this error is logged by many callers and a
			// title can carry a credential.
			return nil, fmt.Errorf("creating task (title_len=%d): %w", len(p.Title), err)
		}
		assignee = normalized
	}

	// A project the task points at must exist in this store's workspace (also
	// under WithTx). uuid.Nil is an id no project has, so it is refused too.
	// The error is returned as is: callers match it with errors.Is.
	// [F1203-65] project guard on create, same rule UpdateTask applies
	if err := s.checkTaskProject(ctx, &ProjectRef{ID: p.ProjectID}); err != nil {
		return nil, err
	}

	area := p.Area
	if area == "" {
		area = "unsorted"
	}
	// [F1224-175][F1224-177] The project check is part of the INSERT, and
	// FOR SHARE makes it wait out a concurrent delete_project (which locks the
	// project row FOR UPDATE) and then re-read the row.
	const q = `INSERT INTO tasks
		(project_id, title, description, status, priority, assignee, due_date, importance, context, kind,
		 branch_name, pr_url, commit_shas, workspace_id, vision_item_id, area)
		SELECT $1, $2, $3, 'pending', $4, $5, $6, $7, $8, $9, $10, $11, '{}', $12, $13, $14
		WHERE $1::uuid IS NULL OR EXISTS (
			SELECT 1 FROM projects
			WHERE id = $1::uuid AND ($12::uuid IS NULL OR workspace_id = $12::uuid)
			FOR SHARE)
		RETURNING id, project_id, title, description, status, priority, assignee,
		          due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		          branch_name, pr_url, commit_shas, vision_item_id, area`
	rows, err := s.dbtx.Query(
		ctx, q,
		pgconv.ToUUID(p.ProjectID), p.Title, pgconv.ToText(p.Description), priority, pgconv.ToText(assignee),
		pgconv.ToTimestamptz(p.DueDate), toInt2(p.Importance), pgconv.ToText(p.Context), kind,
		pgconv.ToText(coalesceStringPtr(p.BranchName)), pgconv.ToText(coalesceStringPtr(p.PRUrl)),
		s.workspaceID, pgconv.ToUUID(p.VisionItemID), area,
	)
	if err != nil {
		return nil, fmt.Errorf("creating task (title_len=%d): %w", len(p.Title), err) // [F1213-41]
	}
	defer rows.Close()
	if !rows.Next() {
		if rErr := rows.Err(); rErr != nil {
			return nil, fmt.Errorf("iterating create task (title_len=%d): %w", len(p.Title), rErr) // [F1213-41]
		}
		if p.ProjectID != nil {
			return nil, ErrProjectNotFound // [F1224-175] deleted since the check above
		}
		return nil, fmt.Errorf("creating task (title_len=%d): no row returned", len(p.Title)) // [F1213-41]
	}
	var t db.Task
	if err := rows.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
		&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
		&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.VisionItemID, &t.Area,
	); err != nil {
		return nil, fmt.Errorf("scanning created task (title_len=%d): %w", len(p.Title), err) // [F1213-41]
	}
	return &t, nil
}

// coalesceStringPtr returns the dereferenced value when non-nil, else empty string.
func coalesceStringPtr(ptr *string) string {
	if ptr != nil {
		return *ptr
	}
	return ""
}

func toInt2(v *int16) pgtype.Int2 {
	if v == nil {
		return pgtype.Int2{}
	}
	return pgtype.Int2{Int16: *v, Valid: true}
}

// BatchCompleteTasksByPRMatch implements StoreIface.BatchCompleteTasksByPRMatch
// for the Postgres backend. Runs inside a single transaction so a partial
// auto-close cannot leave half the matches done. See iface.go for contract.
func (s *Store) BatchCompleteTasksByPRMatch(ctx context.Context, matches []Match) (map[uuid.UUID]bool, error) {
	if len(matches) == 0 {
		return map[uuid.UUID]bool{}, nil
	}
	beginner, ok := s.dbtx.(txBeginner)
	if !ok {
		return nil, fmt.Errorf("BatchCompleteTasksByPRMatch: dbtx does not support Begin")
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("BatchCompleteTasksByPRMatch: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	qtx := s.q.WithTx(tx)
	applied := make(map[uuid.UUID]bool, len(matches))
	// [F1124-83] Each task row stays locked until this batch commits, so two
	// concurrent batches that touch the same tasks in opposite order would
	// deadlock (40P01). Taking the locks in TaskID order makes every batch lock
	// in the same direction (as delete_project's ORDER BY id does). The sort is
	// stable, so repeated matches for one task keep their order and the first
	// still decides pr_url.
	ordered := slices.Clone(matches)
	slices.SortStableFunc(ordered, func(a, b Match) int { return bytes.Compare(a.TaskID[:], b.TaskID[:]) })
	for _, m := range ordered {
		ok, perr := s.applyOnePRMatch(ctx, tx, qtx, m)
		if perr != nil {
			return nil, fmt.Errorf("BatchCompleteTasksByPRMatch task %s: %w", m.TaskID, perr)
		}
		if ok {
			applied[m.TaskID] = true
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("BatchCompleteTasksByPRMatch: commit: %w", err)
	}
	committed = true
	return applied, nil
}

// applyOnePRMatch performs the per-task work for BatchCompleteTasksByPRMatch:
// guarded UPDATE (skip if already completed) + activity_log INSERT. Returns
// true when the row actually transitioned, false when it was already done.
func (s *Store) applyOnePRMatch(ctx context.Context, tx pgx.Tx, qtx *db.Queries, m Match) (bool, error) {
	// Guarded UPDATE: only flip tasks that are STILL pending/in_progress at
	// apply time. Setting status, artifact, and pr_url in one statement keeps
	// the row consistent. status IN ('pending','in_progress') mirrors the
	// exact precondition gtd.MatchMergedPRs used to select this task as a
	// candidate during preview (see reconcile.go) — this closes a CWE-367
	// TOCTOU gap where the confirm-gate could apply a match computed up to
	// reconcileTokenTTL earlier: previously the guard was merely
	// "status != 'completed'", so if a task was cancelled between preview and
	// confirm (e.g. via set_task_status), a still-valid reconcile_token would
	// silently re-complete it, overwriting the user's cancellation with a
	// fabricated pr_url/artifact. Tightening the guard makes the UPDATE a
	// no-op (RowsAffected=0) for any task whose status drifted away from
	// pending/in_progress in the confirm window, in addition to keeping the
	// original idempotency for already-completed tasks.
	const upd = `UPDATE tasks
		SET status     = 'completed',
		    artifact   = $1,
		    pr_url     = $1,
		    updated_at = NOW(),
		    completed_at = CASE WHEN status = 'completed' AND completed_at IS NOT NULL THEN completed_at ELSE NOW() END -- [F1203-76]
		WHERE id = $2
		  AND ($3::uuid IS NULL OR workspace_id = $3)
		  AND status IN ('pending', 'in_progress')`
	// [F1124-80] Run the UPDATE on the batch's own tx, not s.dbtx (which would
	// commit it on a separate connection), so "mark completed" and the
	// pr_auto_close audit row below commit or roll back together.
	res, err := tx.Exec(ctx, upd, m.PRUrl, m.TaskID, s.workspaceID)
	if err != nil {
		return false, fmt.Errorf("update task: %w", err)
	}
	if res.RowsAffected() == 0 {
		// Already completed or wrong workspace — idempotent no-op.
		return false, nil
	}

	// audit: record what closed the task and why.
	notes := fmt.Sprintf("auto-closed by reconcile_merged_prs reason=%s pr_url=%s head_ref=%s",
		m.Reason, m.PRUrl, m.PRHeadRef)
	if m.BodyExcerpt != "" {
		notes += " body=" + m.BodyExcerpt
	}
	if _, err := qtx.CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       "system",
		Action:      "pr_auto_close",
		Notes:       pgconv.ToText(sanitize.Notes(notes)),
		WorkspaceID: s.workspaceID,
	}); err != nil {
		return false, fmt.Errorf("activity log: %w", err)
	}
	return true, nil
}

// CompleteTask marks a task as completed with an optional artifact URL.
func (s *Store) CompleteTask(ctx context.Context, id uuid.UUID, artifact *string) (*db.Task, error) {
	var art pgtype.Text
	if artifact != nil {
		art = pgtype.Text{String: *artifact, Valid: true}
	}
	row, err := s.q.CompleteTask(ctx, db.CompleteTaskParams{
		ID:          id,
		Artifact:    art,
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("completing task %s: %w", id, err)
	}
	return &row, nil
}

// BeginTask atomically sets a task to in_progress and records a
// work_session_started activity log entry.
//
// Idempotency: if the task is already in_progress, the task row is returned
// as-is without writing a duplicate activity_log row.
// Returns ErrNotFound when no task matches id inside the configured workspace
// (scoped via the Store's own workspaceID, not a caller-supplied argument —
// see AddChecklistItem for the alternative pattern where the caller does pass
// an explicit workspace scope).
func (s *Store) BeginTask(ctx context.Context, id uuid.UUID) (*db.Task, error) {
	return BeginTaskOrchestration(ctx, id, &pgBeginTaskAdapter{s: s, id: id})
}

// pgBeginTaskAdapter is the Postgres-backed BeginTaskAdapter used by
// Store.BeginTask. Constructed fresh per call; holds the open tx and the
// sqlc-returned row as state between the interface's method calls.
type pgBeginTaskAdapter struct {
	s      *Store
	id     uuid.UUID
	tx     pgx.Tx
	qtx    *db.Queries
	result db.Task
}

func (a *pgBeginTaskAdapter) ReadExisting(ctx context.Context) (*db.Task, error) {
	return a.s.getTaskByID(ctx, a.id)
}

func (a *pgBeginTaskAdapter) BeginTx(ctx context.Context) error {
	beginner, ok := a.s.dbtx.(txBeginner)
	if !ok {
		return fmt.Errorf("dbtx does not support Begin")
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w", err) // context added one level up by BeginTaskOrchestration
	}
	a.tx = tx
	a.qtx = a.s.q.WithTx(tx)
	return nil
}

// GuardedUpdate uses BeginTaskStatus (AND status != 'in_progress' guard, AND
// [F0930-10] an assignee-blankness guard closing the same write-time TOCTOU
// window SEC-196-02 closed for UpdateTaskStatusGuarded) to prevent duplicate
// activity_log rows when two concurrent calls race and to reject a
// concurrent assignee clear between ReadExisting and this write. ErrNoRows
// here means not found, already in_progress, OR blank assignee —
// ResolveGuardBlocked re-reads to tell them apart.
func (a *pgBeginTaskAdapter) GuardedUpdate(ctx context.Context) (bool, error) {
	task, err := a.qtx.BeginTaskStatus(ctx, db.BeginTaskStatusParams{
		ID:          a.id,
		WorkspaceID: uuid.UUID(a.s.workspaceID.Bytes),
		SpaceChars:  AssigneeSpaceChars,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return true, nil
		}
		return false, fmt.Errorf("%w", err) // context added one level up by BeginTaskOrchestration
	}
	a.result = task
	return false, nil
}

// ResolveGuardBlocked re-reads (via the Store's outer dbtx, not the open tx —
// Postgres's connection pool has no single-writer constraint, so this read
// alongside a still-open tx is safe) to distinguish "already in_progress"
// (idempotent) from "not found" from (as of [F0930-10]) "blank assignee". It
// only commits the (empty, no-op) tx in the idempotent case; the other two
// cases fall through to the deferred Rollback.
func (a *pgBeginTaskAdapter) ResolveGuardBlocked(ctx context.Context) (*db.Task, error) {
	reread, err := a.s.getTaskByID(ctx, a.id)
	if err != nil {
		return nil, fmt.Errorf("%w", err) // ErrNotFound, transparently wrapped for wrapcheck
	}
	if reread.Status == string(TaskStatusInProgress) {
		if err := a.tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("%w", err) // context added one level up by BeginTaskOrchestration
		}
		return reread, nil
	}
	// [F0930-10] status != in_progress is already established above, so the
	// only remaining reason GuardedUpdate's WHERE clause could have matched
	// zero rows for a row that still exists is the assignee clause. Returned
	// bare (not wrapped) — BeginTaskOrchestration's own wrap
	// ("resolve guard-blocked: %w") is the only wrap this error gets, per
	// this adapter's existing not-found-case convention above.
	rereadAssignee := ""
	if reread.Assignee.Valid {
		rereadAssignee = reread.Assignee.String
	}
	if assigneeErr := RequireAssigneeForInProgress(rereadAssignee, TaskStatusInProgress); assigneeErr != nil {
		return nil, assigneeErr
	}
	return nil, ErrNotFound
}

// CreateActivityLog uses a.result.Title — the tx-fresh row returned by
// GuardedUpdate's RETURNING clause — rather than the pre-tx ReadExisting
// title, so a title edit racing with this BeginTask call cannot leave a
// stale title in the audit note.
func (a *pgBeginTaskAdapter) CreateActivityLog(ctx context.Context) error {
	_, err := a.qtx.CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       "system",
		Action:      "work_session_started",
		Notes:       pgconv.ToText(sanitize.Notes("task: " + a.result.Title)),
		WorkspaceID: a.s.workspaceID,
	})
	if err != nil {
		return fmt.Errorf("%w", err) // context added one level up by BeginTaskOrchestration
	}
	return nil
}

func (a *pgBeginTaskAdapter) Commit(ctx context.Context) (*db.Task, error) {
	if err := a.tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("%w", err) // context added one level up by BeginTaskOrchestration
	}
	return &a.result, nil
}

func (a *pgBeginTaskAdapter) Rollback(ctx context.Context) {
	_ = a.tx.Rollback(ctx)
}

// LogActivity records an activity entry. action is sanitised with
// sanitize.Notes the same way notes already was — control characters and
// ANSI escape sequences are stripped before the reserved-name check runs,
// so a caller cannot dodge IsReservedAuditAction by wrapping a reserved name
// in an escape sequence (F191-15, PG half; see SEC-PR191-R2-01). SQLite's
// twin (internal/storage/sqlite/gtd.go's GTDStore.LogActivity) does the
// same. Rejects action names reserved for the delete/restore transactions'
// own in-tx audit writes (SEC-PR191-02) — see IsReservedAuditAction's doc
// comment for why.
func (s *Store) LogActivity(ctx context.Context, actor, action string, projectID *uuid.UUID, notes string) error {
	action = sanitize.Notes(action) // [F191-15]
	if IsReservedAuditAction(action) {
		return ErrReservedAction
	}
	_, err := s.q.CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       actor,
		ProjectID:   pgconv.ToUUID(projectID),
		Action:      action,
		Notes:       pgconv.ToText(sanitize.Notes(notes)),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		return fmt.Errorf("logging activity: %w", err)
	}
	return nil
}

// ActiveGoals returns all active goals ordered by due date. [F170-05] — see
// ListActiveProjects for why the unbounded variant is kept.
func (s *Store) ActiveGoals(ctx context.Context) ([]db.Goal, error) {
	return s.ActiveGoalsPage(ctx, db.UnboundedRowLimit, 0)
}

// ActiveGoalsPage returns at most limit active goals starting at offset, in
// the same order as ActiveGoals — [F170-05].
func (s *Store) ActiveGoalsPage(ctx context.Context, limit, offset int32) ([]db.Goal, error) {
	rows, err := s.q.ListActiveGoals(ctx, db.ListActiveGoalsParams{
		WorkspaceID: s.workspaceID,
		RowLimit:    db.ClampRowLimit(limit),
		RowOffset:   db.ClampRowOffset(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("listing active goals: %w", err)
	}
	return rows, nil
}

// CreateGoal inserts a new goal.
func (s *Store) CreateGoal(ctx context.Context, p CreateGoalParams) (*db.Goal, error) {
	row, err := s.q.CreateGoal(ctx, db.CreateGoalParams{
		Title:       p.Title,
		Description: pgconv.ToText(p.Description),
		Area:        pgconv.ToText(p.Area),
		DueDate:     pgconv.ToTimestamptz(p.DueDate),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("creating goal (title_len=%d): %w", len(p.Title), err) // [F1213-55]
	}
	return &row, nil
}

// UpdateTaskStatus sets the status of a task by ID.
func (s *Store) UpdateTaskStatus(ctx context.Context, id uuid.UUID, status TaskStatus) (*db.Task, error) {
	// Domain-layer gate (P6.7): UpdateTaskStatus takes no assignee argument,
	// so an existing-row read is the only way to check "does this task have
	// an owner" before allowing the in_progress transition. Skipped entirely
	// for any other target status — no extra read on the hot pending/
	// completed/cancelled paths.
	if status == TaskStatusInProgress {
		existing, err := s.getTaskByID(ctx, id)
		if err != nil {
			return nil, err // ErrNotFound already wrapped
		}
		existingAssignee := ""
		if existing.Assignee.Valid {
			existingAssignee = existing.Assignee.String
		}
		if err := RequireAssigneeForInProgress(existingAssignee, status); err != nil {
			return nil, fmt.Errorf("updating task %s status: %w", id, err)
		}
	}

	row, err := s.q.UpdateTaskStatus(ctx, db.UpdateTaskStatusParams{
		ID:          id,
		Status:      string(status),
		SpaceChars:  AssigneeSpaceChars,
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// [F0930-10/7abfae44] Zero rows affected means either "not
			// found" or (only when status == in_progress, since the SQL
			// clause is a no-op otherwise) "assignee went blank between the
			// pre-read above and this write" — the same write-time TOCTOU
			// window SEC-196-02 closed for UpdateTaskStatusGuarded.
			if status == TaskStatusInProgress {
				reread, rereadErr := s.getTaskByID(ctx, id)
				if rereadErr != nil {
					return nil, rereadErr // ErrNotFound already wrapped by getTaskByID
				}
				rereadAssignee := ""
				if reread.Assignee.Valid {
					rereadAssignee = reread.Assignee.String
				}
				if assigneeErr := RequireAssigneeForInProgress(rereadAssignee, status); assigneeErr != nil {
					return nil, fmt.Errorf("updating task %s status: %w", id, assigneeErr)
				}
			}
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("updating task %s status: %w", id, err)
	}
	return &row, nil
}

// updateTaskStatusGuardedHookKey is a private context key used ONLY by this
// package's own tests (via WithUpdateTaskStatusGuardedTestHook in
// store_postgres_test.go) to run a synchronous callback between
// UpdateTaskStatusGuarded's pre-read and its guarded SQL UPDATE. This is the
// only deterministic way to exercise the reread branch's status-vs-assignee
// ordering fix ([F0930-07]) in a unit test: the pre-read above already
// rejects any assignee that is blank AT PRE-READ TIME with the identical
// wrapped error, so a blank assignee reaching the reread branch below can
// only happen via a write that lands strictly between the two statements —
// unreachable from any purely synchronous call without this hook, and a
// real goroutine race would be inherently flaky. ctx.Value lookup misses
// (returns nil) on every production code path.
type updateTaskStatusGuardedHookKeyType struct{}

var updateTaskStatusGuardedHookKey = updateTaskStatusGuardedHookKeyType{}

// UpdateTaskStatusGuarded sets the status of a task by ID, but only when the
// row's current status still equals expectedCurrentStatus — a conditional
// UPDATE closing the TOCTOU window between a caller's own read and this
// write (e7468e5d sub-item 2). Mirrors BeginTaskStatus's guarded-UPDATE
// shape (pgBeginTaskAdapter.GuardedUpdate above); unlike BeginTask this is a
// plain conditional UPDATE with no transaction/activity-log, so it does not
// meet ADR 0003's bar for a shared orchestration seam and is implemented
// plainly per-backend instead.
func (s *Store) UpdateTaskStatusGuarded(
	ctx context.Context, id uuid.UUID, newStatus TaskStatus, expectedCurrentStatus TaskStatus,
) (*db.Task, error) {
	// Domain-layer gate (P6.7), same as UpdateTaskStatus above — this method
	// also takes no assignee argument, so it needs the identical existing-row
	// read to check "does this task have an owner" before allowing the
	// in_progress transition. This pre-read is a fast-fail only: the guarded
	// UPDATE's WHERE clause re-checks assignee blankness (with the same
	// AssigneeSpaceChars charset) at write time, so a concurrent clear
	// between this read and the UPDATE cannot slip through.
	if newStatus == TaskStatusInProgress {
		existing, err := s.getTaskByID(ctx, id)
		if err != nil {
			return nil, err // ErrNotFound already wrapped
		}
		existingAssignee := ""
		if existing.Assignee.Valid {
			existingAssignee = existing.Assignee.String
		}
		if err := RequireAssigneeForInProgress(existingAssignee, newStatus); err != nil {
			return nil, fmt.Errorf("updating task %s status (guarded): %w", id, err)
		}
	}

	if hook, ok := ctx.Value(updateTaskStatusGuardedHookKey).(func()); ok && hook != nil {
		hook()
	}

	row, err := s.q.UpdateTaskStatusGuarded(ctx, db.UpdateTaskStatusGuardedParams{
		ID:             id,
		Status:         string(newStatus),
		ExpectedStatus: string(expectedCurrentStatus),
		SpaceChars:     AssigneeSpaceChars,
		WorkspaceID:    s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) { // [F0929-58] no row was updated by the guarded UPDATE
			// Zero rows matched for one of three reasons — re-read to tell
			// them apart:
			//  1. the row doesn't exist at all -> ErrNotFound;
			//  2. it exists, is still expectedCurrentStatus, but assignee is
			//     blank (the write-time TOCTOU window this method closes) ->
			//     the same wrapped RequireAssigneeForInProgress error the
			//     pre-read above returns, so tools_gtd.go's error mapping is
			//     unchanged regardless of which check caught it;
			//  3. anything else (status already moved) -> ErrConflict.
			reread, rereadErr := s.getTaskByID(ctx, id)
			if rereadErr != nil {
				return nil, rereadErr // ErrNotFound already wrapped by getTaskByID
			}
			// [F0930-07] Status drift is checked BEFORE assignee: if the
			// row's real status has already moved away from
			// expectedCurrentStatus, that is a genuine conflict regardless
			// of assignee state — a concurrent status change must never be
			// misreported as "assignee required" just because the row also
			// happens to have a blank assignee.
			if reread.Status != string(expectedCurrentStatus) {
				return nil, ErrConflict
			}
			if newStatus == TaskStatusInProgress {
				rereadAssignee := ""
				if reread.Assignee.Valid {
					rereadAssignee = reread.Assignee.String
				}
				if assigneeErr := RequireAssigneeForInProgress(rereadAssignee, newStatus); assigneeErr != nil { // [SEC-196-02]
					return nil, fmt.Errorf("updating task %s status (guarded): %w", id, assigneeErr)
				}
			}
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("updating task %s status (guarded): %w", id, err)
	}
	return &row, nil
}

// GetTaskByID returns a single task by UUID, scoped to the configured workspace.
// Returns ErrNotFound when no matching row exists. Satisfies StoreIface.
func (s *Store) GetTaskByID(ctx context.Context, id uuid.UUID) (*db.Task, error) {
	return s.getTaskByID(ctx, id)
}

// getTaskByID fetches a single task by ID, scoped to the configured workspace.
// Returns ErrNotFound when no matching row exists. Hand-rolled query (not sqlc)
// to avoid churning the codegen surface for a single read.
func (s *Store) getTaskByID(ctx context.Context, id uuid.UUID) (*db.Task, error) {
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		LIMIT 1`
	rows, err := s.dbtx.Query(ctx, q, id, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("querying task %s: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterating task %s: %w", id, err)
		}
		return nil, ErrNotFound
	}
	var t db.Task
	if err := rows.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
		&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
		&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
	); err != nil {
		return nil, fmt.Errorf("scanning task %s: %w", id, err)
	}
	return &t, nil
}

// FindTaskIDsByPrefix returns up to limit tasks whose id starts with prefix,
// scoped to the configured workspace, ordered by id for a deterministic
// candidate set across repeat calls and across backends [F0930-17]. Hand-rolled
// (not sqlc) like getTaskByID/TasksFiltered above, over the same table.
//
// prefix is the caller's own canonicalized standard id-text prefix (hex
// digits and dashes) — neither character is a LIKE wildcard, so no
// LIKE-escaping is needed here (unlike Q above, which can contain a
// caller-supplied % or _).
//
// Known and accepted (b046a047 item 3) [F1124-06]: id::text LIKE does not use
// the PK index, so this is a sequential scan of the workspace's tasks;
// accepted at single-tenant personal scale. Revisit if task count grows
// enough to show in resolve latency; a fix would be a new migration (not
// editing existing ones), for example an index on (id::text text_pattern_ops),
// which is unverified. Prefixes longer than 8 characters are covered by
// TestResolveTaskIDPrefix_PG (prefixCasePGLongPrefix).
func (s *Store) FindTaskIDsByPrefix(ctx context.Context, prefix string, limit int) ([]TaskIDTitle, error) {
	const q = `SELECT id, title FROM tasks
		WHERE id::text LIKE $1 || '%' AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY id LIMIT $3`
	rows, err := s.dbtx.Query(ctx, q, prefix, s.workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("finding tasks by id prefix %q: %w", prefix, err)
	}
	defer rows.Close()
	var out []TaskIDTitle
	for rows.Next() {
		var t TaskIDTitle
		if err := rows.Scan(&t.ID, &t.Title); err != nil {
			return nil, fmt.Errorf("scanning task id prefix candidate: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating task id prefix candidates: %w", err)
	}
	return out, nil
}

// coalesceString returns ptr if non-nil, otherwise fallback.
func coalesceString(ptr *string, fallback string) string {
	if ptr != nil {
		return *ptr
	}
	return fallback
}

// coalesceInt32 returns ptr if non-nil, otherwise fallback.
func coalesceInt32(ptr *int32, fallback int32) int32 {
	if ptr != nil {
		return *ptr
	}
	return fallback
}

// resolveAssigneeForUpdate merges and validates the assignee column for an
// UpdateTask write in one pass: p.Assignee == nil preserves existing; a
// NEW value that is non-empty after TrimSpace must resolve through
// NormalizeActor (P6.7 domain-layer gate) before merging in; a TrimSpace-empty
// value (literal "" or any whitespace-only string — tab, NBSP, ideographic
// space, ...) is the explicit-clear case [F0930-08]. The
// merged result is then checked against RequireAssigneeForInProgress using
// status (already merged by the caller), rejecting a write that would leave
// the row in_progress with no resolved assignee. Extracted from UpdateTask —
// which pre-reads `existing` and merges every other field inline — to keep
// its cyclomatic complexity within the gocyclo budget.
func resolveAssigneeForUpdate(p *UpdateTaskParams, existingAssignee pgtype.Text, status string) (pgtype.Text, error) {
	assignee := existingAssignee
	if p.Assignee != nil {
		newAssignee := *p.Assignee
		if strings.TrimSpace(newAssignee) != "" {
			normalized, err := NormalizeActor(newAssignee)
			if err != nil {
				return pgtype.Text{}, err
			}
			newAssignee = normalized
		} else {
			newAssignee = "" // [F0930-08] D7: whitespace-only input is an explicit clear, same as ""
		}
		assignee = pgconv.ToText(newAssignee)
	}
	mergedAssignee := ""
	if assignee.Valid {
		mergedAssignee = assignee.String
	}
	if err := RequireAssigneeForInProgress(mergedAssignee, TaskStatus(status)); err != nil {
		return pgtype.Text{}, err
	}
	return assignee, nil
}

// taskUpdateMergedFields holds the per-column values produced by merging an
// UpdateTaskParams against the existing row: nil fields fall back to the
// existing value, non-nil fields overwrite it.
type taskUpdateMergedFields struct {
	title       string
	description pgtype.Text
	priority    int32
	importance  pgtype.Int2
	dueDate     pgtype.Timestamptz
	taskContext pgtype.Text
	status      string
	kind        string
	branchName  pgtype.Text
	prURL       pgtype.Text
}

// mergeTaskUpdateFields applies UpdateTask's "nil means keep existing" merge
// rule to every optional column except assignee (handled separately by
// resolveAssigneeForUpdate since it also needs status for validation).
// Extracted verbatim out of UpdateTask to keep that function under the
// gocyclo budget; the branching logic is unchanged.
func mergeTaskUpdateFields(p *UpdateTaskParams, existing *db.Task) taskUpdateMergedFields {
	title := coalesceString(p.Title, existing.Title)

	var description pgtype.Text
	if p.Description != nil {
		description = pgconv.ToText(*p.Description)
	} else {
		description = existing.Description
	}

	priority := coalesceInt32(p.Priority, existing.Priority)

	var importance pgtype.Int2
	if p.Importance != nil {
		importance = pgtype.Int2{Int16: *p.Importance, Valid: true}
	} else {
		importance = existing.Importance
	}

	var dueDate pgtype.Timestamptz
	if p.DueDate != nil {
		dueDate = pgconv.ToTimestamptz(p.DueDate)
	} else {
		dueDate = existing.DueDate
	}

	var taskContext pgtype.Text
	if p.Context != nil {
		taskContext = pgconv.ToText(*p.Context)
	} else {
		taskContext = existing.Context
	}

	var status string
	if p.Status != nil {
		status = *p.Status
	} else {
		status = existing.Status
	}

	kind := existing.Kind
	if p.Kind != nil {
		kind = *p.Kind
	}

	var branchName pgtype.Text
	if p.BranchName != nil {
		branchName = pgconv.ToText(*p.BranchName)
	} else {
		branchName = existing.BranchName
	}

	var prURL pgtype.Text
	if p.PRUrl != nil {
		prURL = pgconv.ToText(*p.PRUrl)
	} else {
		prURL = existing.PRUrl
	}

	return taskUpdateMergedFields{
		title:       title,
		description: description,
		priority:    priority,
		importance:  importance,
		dueDate:     dueDate,
		taskContext: taskContext,
		status:      status,
		kind:        kind,
		branchName:  branchName,
		prURL:       prURL,
	}
}

// UpdateTask performs a partial update of a task by ID. A nil field in p keeps
// the stored value. p.Project is the typed target for project_id: a non-nil
// ProjectRef with a nil ID clears the column to NULL, one with an ID sets it
// (see ProjectRef). Pre-reads the existing task to fill nil params, checks the
// target project when an ID is given, then executes a single UPDATE RETURNING.
// Returns ErrNotFound when no row matching id exists in the configured workspace,
// and ErrProjectNotFound when p.Project.ID names no project in that workspace.
func (s *Store) UpdateTask(ctx context.Context, id uuid.UUID, p UpdateTaskParams) (*db.Task, error) {
	existing, err := s.getTaskByID(ctx, id)
	if err != nil {
		return nil, err // ErrNotFound propagated as-is
	}

	// [F1011-12] Step 2 of the order documented on ProjectRef: the task has been
	// read, so an unknown task already returned ErrNotFound above; now check the
	// project. A rejection here returns before any column is written.
	if err := s.checkTaskProject(ctx, p.Project); err != nil {
		return nil, err
	}

	// Merge: keep existing values for unspecified fields.
	merged := mergeTaskUpdateFields(&p, existing)

	assignee, err := resolveAssigneeForUpdate(&p, existing.Assignee, merged.status)
	if err != nil {
		return nil, fmt.Errorf("updating task %s: %w", id, err)
	}

	// commit_shas is append-only, atomically, at the SQL layer — never a
	// Go-side read-modify-write of the array (P7: that pattern raced under
	// concurrent complete_task calls on the same task, TOCTOU between the
	// getTaskByID read above and this UPDATE). $12 is nil (NULL) when the
	// caller didn't pass AppendCommitSHA, in which case commit_shas is left
	// untouched entirely.
	//
	// [F1011-12] project_id is decided in SQL, not by the Go-side merge above:
	// $16 true = write $17 (NULL clears), false = keep the stored value. A bare
	// COALESCE cannot do this, since NULL is a legal value to write here.
	setProject, projectTarget := taskProjectWriteArgs(p.Project)
	const q = `UPDATE tasks
		SET title       = $1,
		    description = $2,
		    priority    = $3,
		    importance  = $4,
		    assignee    = $5,
		    due_date    = $6,
		    context     = $7,
		    status      = $8,
		    kind        = $9,
		    branch_name = $10,
		    pr_url      = $11,
		    commit_shas = CASE WHEN $12::text IS NOT NULL THEN array_append(commit_shas, $12::text) ELSE commit_shas END,
		    area        = COALESCE($15::text, area),
		    project_id  = CASE WHEN $16::boolean THEN $17::uuid ELSE project_id END,
		    completed_at = CASE WHEN $8::text = 'completed'
		        THEN (CASE WHEN status = 'completed' AND completed_at IS NOT NULL THEN completed_at ELSE NOW() END)
		        ELSE NULL END, -- [F1203-76][F1203-77][F1203-78]
		    updated_at  = NOW()
		WHERE id = $13
		  AND ($14::uuid IS NULL OR workspace_id = $14)
		  AND (NOT $16::boolean OR $17::uuid IS NULL OR EXISTS (
		      SELECT 1 FROM projects
		      WHERE id = $17::uuid AND ($14::uuid IS NULL OR workspace_id = $14::uuid)
		      FOR SHARE)) -- [F1224-176][F1224-177] same guard as CreateTask
		RETURNING id, project_id, title, description, status, priority, assignee,
		          due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		          branch_name, pr_url, commit_shas, area, completed_at` // [R1-J2]
	rows, err := s.dbtx.Query(
		ctx, q,
		merged.title, merged.description, merged.priority, merged.importance, assignee,
		merged.dueDate, merged.taskContext, merged.status, merged.kind,
		merged.branchName, merged.prURL, p.AppendCommitSHA,
		id, s.workspaceID, p.Area,
		setProject, projectTarget,
	)
	if err != nil {
		return nil, fmt.Errorf("updating task %s: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if rErr := rows.Err(); rErr != nil {
			return nil, fmt.Errorf("iterating update result for task %s: %w", id, rErr)
		}
		if p.Project == nil || p.Project.ID == nil {
			return nil, ErrNotFound
		}
		// [F1224-176] 0 rows is either the task or the target project gone.
		// Close first so a tx-backed store has its connection back.
		rows.Close()
		if _, err := s.getTaskByID(ctx, id); err != nil {
			return nil, err
		}
		return nil, ErrProjectNotFound
	}
	var t db.Task
	if err := rows.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
		&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
		&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
	); err != nil {
		return nil, fmt.Errorf("scanning updated task %s: %w", id, err)
	}
	return &t, nil
}

// checkTaskProject validates the project a task is about to be pointed at.
// [F1011-12] Nothing to check when ref is nil (omitted) or ref.ID is nil
// (clear to NULL). Otherwise the project must exist in this store's workspace:
// GetProjectByID is workspace-scoped, so a project of another workspace reads as
// missing. Its ErrNotFound becomes ErrProjectNotFound (never ErrNotFound, which
// the MCP layer reports as "task not found"); any other error is returned as is.
func (s *Store) checkTaskProject(ctx context.Context, ref *ProjectRef) error {
	if ref == nil || ref.ID == nil {
		return nil
	}
	if _, err := s.GetProjectByID(ctx, *ref.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrProjectNotFound
		}
		return err
	}
	return nil
}

// taskProjectWriteArgs turns the tri-state into the two UPDATE parameters that
// drive the CASE on project_id: write reports "set or clear" (ref != nil) and
// target carries the new value (NULL for clear). [F1011-12] The decision stays
// in SQL so an update that omits Project never rewrites the column.
func taskProjectWriteArgs(ref *ProjectRef) (write bool, target pgtype.UUID) {
	if ref == nil {
		return false, pgtype.UUID{}
	}
	return true, pgconv.ToUUID(ref.ID)
}

// UpdateGoal performs a full update of a goal by ID, replacing all mutable fields.
func (s *Store) UpdateGoal(ctx context.Context, id uuid.UUID, p UpdateGoalParams) (*db.Goal, error) {
	row, err := s.q.UpdateGoal(ctx, db.UpdateGoalParams{
		ID:          id,
		Title:       p.Title,
		Description: pgconv.ToText(p.Description),
		Area:        pgconv.ToText(p.Area),
		Status:      string(p.Status),
		DueDate:     pgconv.ToTimestamptz(p.DueDate),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("updating goal %s: %w", id, err)
	}
	return &row, nil
}

// GetGoalByID returns one goal of this workspace, whatever its status, or
// ErrNotFound.
func (s *Store) GetGoalByID(ctx context.Context, id uuid.UUID) (*db.Goal, error) {
	const q = `SELECT id, title, description, status, area, due_date, created_at, updated_at, workspace_id
		FROM goals
		WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2)`
	var g db.Goal
	err := s.dbtx.QueryRow(ctx, q, id, s.workspaceID).Scan(
		&g.ID, &g.Title, &g.Description, &g.Status, &g.Area, &g.DueDate, &g.CreatedAt, &g.UpdatedAt, &g.WorkspaceID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("querying goal %s: %w", id, err)
	}
	return &g, nil
}

// DeleteGoal hard-deletes a goal no project references and writes the
// goal_deleted audit row in the same transaction [F1224-153].
//
// [F1224-154] The schema does not tie projects to goals, so the goal row is
// locked first and the project check is a separate statement: under READ COMMITTED that statement
// takes a fresh snapshot, so it sees an insert the lock made it wait for. The
// project writers lock the same row FOR SHARE before pointing at it. The
// project check deliberately ignores the workspace: refusing too often is safe.
func (s *Store) DeleteGoal(ctx context.Context, id uuid.UUID, actor string) error {
	beginner, ok := s.dbtx.(interface {
		BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("dbtx does not support BeginTx (cannot delete goal atomically)")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("deleting goal %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var locked uuid.UUID
	err = tx.QueryRow(ctx,
		`SELECT id FROM goals WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2) FOR UPDATE`,
		id, s.workspaceID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("locking goal %s: %w", id, err)
	}

	var referenced bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE goal_id = $1)`, id).
		Scan(&referenced); err != nil {
		return fmt.Errorf("checking projects of goal %s: %w", id, err)
	}
	if referenced {
		return ErrGoalHasProjects
	}

	if _, err := tx.Exec(ctx,
		`DELETE FROM goals WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2)`,
		id, s.workspaceID); err != nil {
		return fmt.Errorf("deleting goal %s: %w", id, err)
	}
	if _, err := s.q.WithTx(tx).CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       actor,
		Action:      "goal_deleted",
		Notes:       pgconv.ToText("goal_id=" + id.String()),
		WorkspaceID: s.workspaceID,
	}); err != nil {
		return fmt.Errorf("writing delete audit log for goal %s: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing delete of goal %s: %w", id, err)
	}
	return nil
}

// UpdateProject performs a full update of a project by ID, replacing all mutable fields.
//
// Hand-rolled UPDATE (instead of sqlc UpdateProject) so that the repo_name
// column added in migration 000037 is handled without requiring a sqlc regen.
// RepoName semantics: nil → preserve existing DB value; non-nil → overwrite
// (empty string clears to NULL).
func (s *Store) UpdateProject(ctx context.Context, id uuid.UUID, p UpdateProjectParams) (*db.Project, error) {
	if p.RepoName != nil && !validator.IsValidRepoName(*p.RepoName) {
		return nil, fmt.Errorf("updating project %s: %w", id, ErrInvalidRepoName)
	}
	area := p.Area
	if area == "" {
		area = "projects"
	}
	priority := p.Priority
	if priority == 0 {
		priority = 3
	}

	var (
		rows pgx.Rows
		err  error
	)
	// Two query branches: include repo_name in the SET only when the caller
	// explicitly provides it; otherwise omit it so the existing value is kept.
	if p.RepoName != nil {
		const q = `UPDATE projects
			SET title       = $1,
			    description = $2,
			    area        = $3,
			    priority    = $4,
			    status      = $5,
			    goal_id     = $6,
			    repo_name   = $7,
			    updated_at  = NOW()
			WHERE id = $8
			  AND ($9::uuid IS NULL OR workspace_id = $9)
			  AND ($6::uuid IS NULL OR goal_id IS NOT DISTINCT FROM $6::uuid OR EXISTS (
			      SELECT 1 FROM goals g
			      WHERE g.id = $6::uuid AND ($9::uuid IS NULL OR g.workspace_id = $9::uuid)
			      FOR SHARE))
			RETURNING id, goal_id, name, title, description, status, area, priority,
			          created_at, updated_at, workspace_id, repo_name`
		rows, err = s.dbtx.Query(
			ctx, q,
			p.Title, pgconv.ToText(p.Description), area, priority, string(p.Status), pgconv.ToUUID(p.GoalID),
			pgconv.ToText(*p.RepoName),
			id, s.workspaceID,
		)
	} else {
		const q = `UPDATE projects
			SET title       = $1,
			    description = $2,
			    area        = $3,
			    priority    = $4,
			    status      = $5,
			    goal_id     = $6,
			    updated_at  = NOW()
			WHERE id = $7
			  AND ($8::uuid IS NULL OR workspace_id = $8)
			  AND ($6::uuid IS NULL OR goal_id IS NOT DISTINCT FROM $6::uuid OR EXISTS (
			      SELECT 1 FROM goals g
			      WHERE g.id = $6::uuid AND ($8::uuid IS NULL OR g.workspace_id = $8::uuid)
			      FOR SHARE))
			RETURNING id, goal_id, name, title, description, status, area, priority,
			          created_at, updated_at, workspace_id, repo_name`
		rows, err = s.dbtx.Query(
			ctx, q,
			p.Title, pgconv.ToText(p.Description), area, priority, string(p.Status), pgconv.ToUUID(p.GoalID),
			id, s.workspaceID,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("updating project %s: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if rErr := rows.Err(); rErr != nil {
			return nil, fmt.Errorf("iterating update result for project %s: %w", id, rErr)
		}
		rows.Close() // frees the connection for the re-read when dbtx is a tx
		return nil, s.unwrittenProjectUpdate(ctx, id, p.GoalID)
	}
	var row db.Project
	if err := rows.Scan(
		&row.ID, &row.GoalID, &row.Name, &row.Title, &row.Description, &row.Status, &row.Area, &row.Priority,
		&row.CreatedAt, &row.UpdatedAt, &row.WorkspaceID, &row.RepoName,
	); err != nil {
		return nil, fmt.Errorf("scanning updated project %s: %w", id, err)
	}
	return &row, nil
}

// unwrittenProjectUpdate explains an UpdateProject that matched no row: with a
// goal in the request and the project still readable, the goal is what failed
// [F1224-155].
func (s *Store) unwrittenProjectUpdate(ctx context.Context, id uuid.UUID, goalID *uuid.UUID) error {
	if goalID == nil {
		return ErrNotFound
	}
	if _, err := s.GetProjectByID(ctx, id); err != nil {
		return err
	}
	return ErrGoalNotFound
}

// UpdateProjectStatus sets the status of a project by ID.
func (s *Store) UpdateProjectStatus(ctx context.Context, id uuid.UUID, status ProjectStatus) (*db.Project, error) {
	row, err := s.q.UpdateProjectStatus(ctx, db.UpdateProjectStatusParams{
		ID:          id,
		Status:      string(status),
		WorkspaceID: s.workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("updating project %s status: %w", id, err)
	}
	return &row, nil
}

// txBeginner abstracts the Begin method shared by *pgxpool.Pool and pgx.Tx
// (a tx Begin starts a savepoint, which preserves atomicity for nested calls).
// DeleteTask no longer uses it: it needs a transaction at a fixed isolation
// level, which only a pool can begin (see txOptionsBeginner).
type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// DeleteTask permanently removes a task by ID and replicates the cascade
// behaviour previously enforced by foreign keys (red line #9; see migration
// 000026):
//
//   - work_session_tasks rows referencing the deleted task are removed
//     (was ON DELETE CASCADE)
//   - work_sessions.current_task_id pointing at the deleted task is set NULL
//     (was ON DELETE SET NULL)
//
// All statements run inside a single transaction so a partial state is
// impossible. Workspace authorisation is enforced by an explicit pre-check
// inside the tx BEFORE any cleanup runs: if the task does not exist in the
// configured workspace the call is a silent no-op (matching the pre-fix
// behaviour where a workspace-mismatched DELETE simply affected 0 rows). The
// pre-check ensures cleanup never touches another workspace's join rows or
// work_sessions; the parent DELETE's workspace filter is now redundant
// defence-in-depth. See DeleteTaskOrchestration (deletetask_orchestration.go)
// for the shared control flow this delegates to.
// DeleteProject deletes a project and every task under it, returning how many
// tasks were removed. actor identifies who requested the delete and is
// written into the activity_log audit row this call produces (see
// DeleteProjectOrchestration).
func (s *Store) DeleteProject(ctx context.Context, id uuid.UUID, actor string) (int, error) {
	return s.DeleteProjectExpecting(ctx, id, actor, "")
}

// DeleteProjectExpecting is DeleteProject that refuses, rolling back the whole
// delete, when the tasks it locks are not the set expectedTaskSet digests
// (TaskSetDigest). "" skips that preview check only: the delete is still
// refused when the tasks it deletes differ from the tasks it locked.
// [PR #200 SE-01, SE-R2-01]
func (s *Store) DeleteProjectExpecting(ctx context.Context, id uuid.UUID, actor, expectedTaskSet string) (int, error) {
	return DeleteProjectOrchestration(ctx, id, actor, time.Now().UTC(), expectedTaskSet, &pgDeleteProjectAdapter{s: s, id: id})
}

// TaskIDsByProjectAllStatuses returns the ids CountTasksByProjectAllStatuses
// counts. It is the same query the delete locks with (projectTaskIDs), so the
// preview and the delete name the same set. [PR #200 SE-01, DBI-R2-02]
func (s *Store) TaskIDsByProjectAllStatuses(ctx context.Context, projectID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.dbtx.Query(ctx, projectTaskIDs, projectID, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("listing task ids for project %s: %w", projectID, err)
	}
	return scanPGTaskIDs(rows)
}

func scanPGTaskIDs(rows pgx.Rows) ([]uuid.UUID, error) {
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("%w", err)
		}
		ids = append(ids, uuid.UUID(id.Bytes))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	return ids, nil
}

type pgDeleteProjectAdapter struct {
	s      *Store
	id     uuid.UUID
	tx     pgx.Tx
	locked []uuid.UUID // the task ids LockTaskRows locked; see execLockedTasks
}

// projectTaskIDs names the project's tasks: the delete locks them with it
// (LockTaskRows) and the step-1 preview lists them with it
// (TaskIDsByProjectAllStatuses), so both name the same set. Kept in one place
// so a workspace scope can never be present on one and missing on the other.
const projectTaskIDs = `SELECT id FROM tasks WHERE project_id = $1 AND ($2::uuid IS NULL OR workspace_id = $2)`

// PGDeleteLockTable is a table delete_task and delete_project lock before they clean any reference
// row. It has a project_id column and a column naming a task, so a delete_task(K) and a
// delete_project(P) can each need rows of it that the other already holds. [F1013-23]
type PGDeleteLockTable struct {
	Table      string // the table
	TaskColumn string // its column naming a task
}

// PGDeleteLockTables lists every such table in the order both deletes lock them; the order is the lock
// order, so a table added or moved here changes it for both. Within a table the rows are locked in id
// order (ORDER BY id before the locking clause; no statement updates an id, though no test proves the
// resulting lock order, see LockTaskRows), so two deletes that need the same rows of one table are
// meant to take them in the same order too. Both adapters build their SQL
// from this list, and it is exported so the schema-derived guard
// (TestPGDeleteLocks_PrelockCoversEveryProjectAndTaskRefTable, [F1013-24]) can fail when a table with
// both a project_id and a task column is missing from it. SQLite has no counterpart: its single
// connection already keeps two deletes from interleaving, and TestSQLiteCrossObjectDeletes_ConcurrentEndState
// [F1013-25] pins that both backends end in the same state.
var PGDeleteLockTables = []PGDeleteLockTable{
	{Table: "work_sessions", TaskColumn: "current_task_id"},
	{Table: "vision_items", TaskColumn: "promoted_task_id"},
	{Table: "decisions", TaskColumn: "task_id"},
	{Table: "knowledge_items", TaskColumn: "task_id"},
}

// lockByTaskSQL locks the rows of l that name the task $1. Only the table and column names of
// PGDeleteLockTables are spliced in; the value is a parameter. [F1013-23]
func (l PGDeleteLockTable) lockByTaskSQL() string {
	return `SELECT id FROM ` + l.Table + ` WHERE ` + l.TaskColumn + ` = $1 ORDER BY id FOR UPDATE`
}

// lockByTaskSetOrProjectSQL locks the rows of l that name one of the tasks $1 or carry project_id $2,
// which is the union of what delete_project's task-reference and project_id cleanups update. Only the
// table and column names of PGDeleteLockTables are spliced in; the values are parameters. [F1013-23]
func (l PGDeleteLockTable) lockByTaskSetOrProjectSQL() string {
	return `SELECT id FROM ` + l.Table + ` WHERE ` + l.TaskColumn + ` = ANY($1::uuid[]) OR project_id = $2 ORDER BY id FOR UPDATE`
}

// execLockedTasks runs a statement taking $1 = the task ids LockTaskRows
// locked. Every task-reference cleanup uses it instead of re-reading the
// project's tasks, so a task moved into the project after the lock never has
// its references cleared, and a locked task cannot be missed. [PR #200 SE-R2-01]
func (a *pgDeleteProjectAdapter) execLockedTasks(ctx context.Context, q string) error {
	return a.run(ctx, q, a.locked)
}

// execByProject runs a statement taking $1 = project id alone. The five
// project_id back-references are cleaned without a workspace predicate on
// purpose: WorkspacePrecheck has already established the project belongs to
// this workspace, and filtering on the *referencing* row's workspace would
// skip precisely the rows whose workspace disagrees — leaving a dangling
// project_id, which is the failure this whole interface exists to prevent.
// pgDeleteTaskAdapter cleans its task_id back-references the same way.
func (a *pgDeleteProjectAdapter) execByProject(ctx context.Context, q string) error {
	return a.run(ctx, q, a.id)
}

func (a *pgDeleteProjectAdapter) run(ctx context.Context, q string, args ...any) error {
	if _, err := a.tx.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteProjectOrchestration
	}
	return nil
}

// txOptionsBeginner is satisfied by *pgxpool.Pool, which is what a Store is
// built on in production (internal/storage/factory.go). A Store made by WithTx
// sits on a pgx.Tx, which cannot choose an isolation level.
type txOptionsBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// BeginTx pins READ COMMITTED instead of inheriting the server default. The
// DELETE must see a task moved into the project after LockTaskRows so the set
// check refuses it; under REPEATABLE READ it would not, and that task would be
// left pointing at the deleted project. [PR #200 SE-R2-01, DBI-R2-03]
func (a *pgDeleteProjectAdapter) BeginTx(ctx context.Context) error {
	beginner, ok := a.s.dbtx.(txOptionsBeginner)
	if !ok {
		return errors.New("dbtx cannot begin a READ COMMITTED transaction (delete_project must not run on a WithTx store)")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	a.tx = tx
	return nil
}

func (a *pgDeleteProjectAdapter) WorkspacePrecheck(ctx context.Context) (bool, error) {
	var exists bool
	if err := a.tx.QueryRow(
		ctx,
		`SELECT EXISTS(
		    SELECT 1 FROM projects
		     WHERE id = $1
		       AND ($2::uuid IS NULL OR workspace_id = $2)
		 )`, a.id, a.s.workspaceID,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("%w", err)
	}
	if !exists {
		return false, nil
	}
	// [F1224-175][F1224-176] The task writers check the project FOR SHARE in
	// the statement that writes, so this lock makes them wait for the delete.
	// No row means another delete removed the project while this one waited:
	// still true, so that LockTaskRows' set comparison refuses as before.
	var locked uuid.UUID
	err := a.tx.QueryRow(
		ctx,
		`SELECT id FROM projects
		  WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2)
		    FOR UPDATE`, a.id, a.s.workspaceID,
	).Scan(&locked)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("%w", err)
	}
	return true, nil
}

// LockTaskRows locks the project's task rows (ORDER BY id before FOR UPDATE)
// and remembers their ids for the snapshot and the cleanups. delete_task also
// takes its task row before it touches any reference row
// (pgDeleteTaskAdapter.WorkspacePrecheck), so a delete_project and a
// delete_task on the same task both start from the task row. While the lock
// is held an update_task that moves one of them out waits until this delete
// ends, and a second delete_project of the same project queues behind it
// (TestDeleteProjectOrchestration_PGSecondDeleterRefused).
//
// What is NOT proven [F1124-05]: lock order and deadlock freedom. PostgreSQL
// documents, at https://www.postgresql.org/docs/current/sql-select.html (The
// Locking Clause, Caution): "It is possible for a SELECT command running at
// the READ COMMITTED transaction isolation level and using ORDER BY and a
// locking clause to return rows out of order." That caveat is about ordering
// columns changed by a concurrent update (tasks.id is never updated), but no
// test makes dropping ORDER BY fail, so this comment asserts no deadlock
// freedom; a residual 40P01 is retried by the MCP delete tools (F203-01).
//
// Once the task rows are locked it also locks, table by table (prelockRefRows), the reference rows that match when it runs; a row
// committed later is taken by the cleanups in their own order, and the MCP delete tools retry that 40P01 (F203-01). [F1013-23] [F203-02]
// [PR #200 SE-R2-01] [F202-01]
func (a *pgDeleteProjectAdapter) LockTaskRows(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := a.tx.Query(ctx, projectTaskIDs+` ORDER BY id FOR UPDATE`, a.id, a.s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	ids, err := scanPGTaskIDs(rows)
	if err != nil {
		return nil, err
	}
	a.locked = ids
	if err := a.prelockRefRows(ctx); err != nil {
		return nil, err
	}
	return ids, nil
}

// prelockRefRows takes, one table of PGDeleteLockTables at a time, the row locks that the task-reference
// stage and the project_id stage below would otherwise take in two separate passes over the same tables.
// Without it delete_project takes every table's task-reference rows first and the project_id rows
// afterwards, while delete_task takes its rows one table after another: two overlapping deletes can each
// hold a row the other needs next, and one is aborted with SQLSTATE 40P01. delete_task takes the same
// tables in the same order (pgDeleteTaskAdapter.prelockRefRows). The statements lock the rows that match when they run; a row
// committed later is taken by the cleanups in their own order, and the MCP delete tools retry that 40P01 (F203-01). [F1013-23] [F203-02]
func (a *pgDeleteProjectAdapter) prelockRefRows(ctx context.Context) error {
	for _, l := range PGDeleteLockTables {
		if _, err := a.tx.Exec(ctx, l.lockByTaskSetOrProjectSQL(), a.locked, a.id); err != nil {
			return fmt.Errorf("prelock %s rows: %w", l.Table, err)
		}
	}
	return nil
}

func (a *pgDeleteProjectAdapter) CleanupWorkSessionTasks(ctx context.Context) error {
	return a.execLockedTasks(ctx, `DELETE FROM work_session_tasks WHERE task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) NullifyWorkSessionsCurrentTask(ctx context.Context) error {
	return a.execLockedTasks(ctx, `UPDATE work_sessions SET current_task_id = NULL, updated_at = NOW()
		WHERE current_task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) CleanupCompletionCandidates(ctx context.Context) error {
	return a.execLockedTasks(ctx, `DELETE FROM completion_candidates WHERE task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) ResetPromotedVisionItems(ctx context.Context) error {
	return a.execLockedTasks(ctx, `UPDATE vision_items SET promoted_task_id = NULL, status = 'open'
		WHERE promoted_task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) NullifyDecisionTaskRefs(ctx context.Context) error {
	return a.execLockedTasks(ctx, `UPDATE decisions SET task_id = NULL WHERE task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) NullifyKnowledgeItemTaskRefs(ctx context.Context) error {
	return a.execLockedTasks(ctx, `UPDATE knowledge_items SET task_id = NULL WHERE task_id = ANY($1::uuid[])`)
}

func (a *pgDeleteProjectAdapter) NullifyActivityLogProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE activity_log SET project_id = NULL WHERE project_id = $1`)
}

func (a *pgDeleteProjectAdapter) NullifyDecisionProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE decisions SET project_id = NULL WHERE project_id = $1`)
}

func (a *pgDeleteProjectAdapter) NullifyKnowledgeItemProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE knowledge_items SET project_id = NULL WHERE project_id = $1`)
}

func (a *pgDeleteProjectAdapter) NullifySessionHandoffProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE session_handoffs SET project_id = NULL WHERE project_id = $1`)
}

func (a *pgDeleteProjectAdapter) NullifyWorkSessionProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE work_sessions SET project_id = NULL WHERE project_id = $1`)
}

// NullifyVisionItemProjectRefs NULLs vision_items.project_id (migration
// 000029). [F191-01]
func (a *pgDeleteProjectAdapter) NullifyVisionItemProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE vision_items SET project_id = NULL WHERE project_id = $1`)
}

// NullifyProceduralMemoryProjectRefs NULLs procedural_memories.project_id
// (migration 000032). [F191-01]
func (a *pgDeleteProjectAdapter) NullifyProceduralMemoryProjectRefs(ctx context.Context) error {
	return a.execByProject(ctx, `UPDATE procedural_memories SET project_id = NULL WHERE project_id = $1`)
}

// SnapshotProjectAndTasks copies the project row and the locked task rows
// into deletion_tombstones (design 1/2) via to_jsonb() in SQL — never
// assembled from db.Task/db.Project, which deliberately omit columns (e.g.
// area, added in 000079) that a struct-based snapshot would silently drop on
// restore. Two statements, not a UNION: a project row and a task row have
// different entity_kind/project_id semantics (a project's own project_id
// column is itself, design 8's exemption; a task's project_id is the
// project it belonged to), and to_jsonb(p) vs to_jsonb(t) each need their own
// FROM clause.
//
// The task statement copies exactly the rows LockTaskRows locked (by id, not by
// re-reading project_id), so a task moved into the project after the lock is
// never tombstoned and a locked task cannot be missed. [PR #200 SE-R2-01] The
// project statement shares WorkspacePrecheck's predicate: if it were ever
// wrong, the snapshot would silently capture 0 rows while the delete that
// follows still succeeds — F191-04 asserts the task snapshot's row count
// equals the locked count specifically to catch that.
//
// deletion_tombstones.workspace_id is set from the SOURCE row's own
// workspace_id (p.workspace_id / t.workspace_id), not a.s.workspaceID: the
// tombstone must record what the deleted row's workspace actually was, which
// a store running unscoped (workspaceID NULL = "no filter") would otherwise
// lose.
func (a *pgDeleteProjectAdapter) SnapshotProjectAndTasks(
	ctx context.Context, deletionID uuid.UUID, deletedAt time.Time, deletedBy string,
) error {
	// [SEC-PR191-01] Prune tombstone rows that already fell out of the
	// retention window before writing this delete's own snapshot — every
	// delete is a write path, so this keeps deletion_tombstones bounded
	// even when the scheduled pruner hasn't run yet (e.g. a fresh stdio
	// process, which has no pruner wired at all). cutoff is derived from
	// deletedAt — the single clock read this whole deletion already took —
	// not a fresh time.Now(), so it can't disagree with the deleted_at this
	// same call is about to write.
	if _, err := a.tx.Exec(
		ctx,
		`DELETE FROM deletion_tombstones WHERE deleted_at < $1`,
		deletedAt.Add(-DeletionTombstoneRetention),
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteProjectOrchestration
	}

	const projectQ = `INSERT INTO deletion_tombstones
		(id, workspace_id, deletion_id, entity_kind, entity_id, project_id, payload, deleted_by, deleted_at)
		SELECT gen_random_uuid(), p.workspace_id, $2, 'project', p.id, p.id, to_jsonb(p), $3, $4
		  FROM projects p
		 WHERE p.id = $1
		   AND ($5::uuid IS NULL OR p.workspace_id = $5)`
	if _, err := a.tx.Exec(ctx, projectQ, a.id, deletionID, deletedBy, deletedAt, a.s.workspaceID); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteProjectOrchestration
	}

	const taskQ = `INSERT INTO deletion_tombstones
		(id, workspace_id, deletion_id, entity_kind, entity_id, project_id, payload, deleted_by, deleted_at)
		SELECT gen_random_uuid(), t.workspace_id, $2, 'task', t.id, t.project_id, to_jsonb(t), $3, $4
		  FROM tasks t
		 WHERE t.id = ANY($1::uuid[])
		   AND ($5::uuid IS NULL OR t.workspace_id = $5)`
	if _, err := a.tx.Exec(ctx, taskQ, a.locked, deletionID, deletedBy, deletedAt, a.s.workspaceID); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteProjectOrchestration
	}
	return nil
}

// WriteDeletionAuditLog writes one activity_log row inside the same tx as
// the delete: if this insert fails, the whole delete rolls back rather than
// leaving a delete with no record of who did it. notes carries only the
// deletion id, the deleted project's id, and the task count — never a name
// or other stored text, so the audit trail cannot leak stored user content
// back out through a log line. project_id is NULL: the project row this
// audit entry is about no longer exists by the time Commit runs.
func (a *pgDeleteProjectAdapter) WriteDeletionAuditLog(ctx context.Context, deletionID uuid.UUID, deletedBy string, taskCount int) error {
	notes := sanitize.Notes(fmt.Sprintf("deletion_id=%s project_id=%s tasks=%d", deletionID, a.id, taskCount))
	if _, err := a.s.q.WithTx(a.tx).CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       deletedBy,
		Action:      "project_deleted",
		Notes:       pgconv.ToText(notes),
		WorkspaceID: a.s.workspaceID,
	}); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteProjectOrchestration
	}
	return nil
}

func (a *pgDeleteProjectAdapter) DeleteTaskRows(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := a.tx.Query(ctx,
		`DELETE FROM tasks WHERE project_id = $1 AND ($2::uuid IS NULL OR workspace_id = $2) RETURNING id`,
		a.id, a.s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	return scanPGTaskIDs(rows)
}

func (a *pgDeleteProjectAdapter) DeleteProjectRow(ctx context.Context) error {
	return a.run(ctx, `DELETE FROM projects WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2)`, a.id, a.s.workspaceID)
}

func (a *pgDeleteProjectAdapter) Commit(ctx context.Context) error {
	if err := a.tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

func (a *pgDeleteProjectAdapter) Rollback(ctx context.Context) {
	if a.tx != nil {
		_ = a.tx.Rollback(ctx)
	}
}

// DeleteTask permanently removes a task by ID. actor identifies who
// requested the delete and is written into the activity_log audit row this
// call produces (see DeleteTaskOrchestration).
func (s *Store) DeleteTask(ctx context.Context, id uuid.UUID, actor string) error {
	return DeleteTaskOrchestration(ctx, id, actor, time.Now().UTC(), &pgDeleteTaskAdapter{s: s, id: id})
}

// pgDeleteTaskAdapter is the Postgres-backed DeleteTaskAdapter used by
// Store.DeleteTask. Constructed fresh per call; holds the open tx as state
// between the interface's method calls.
type pgDeleteTaskAdapter struct {
	s  *Store
	id uuid.UUID
	tx pgx.Tx
}

// BeginTx pins READ COMMITTED instead of inheriting the server default.
// [F202-03] WorkspacePrecheck waits for the task row when a delete_project holds
// it. At READ COMMITTED a row deleted meanwhile is skipped and delete_task is a
// quiet no-op; at REPEATABLE READ the same wait fails with SQLSTATE 40001, so
// the outcome would depend on the server setting. Only a pool can choose an
// isolation level; a Store made by WithTx sits on a pgx.Tx, which cannot.
func (a *pgDeleteTaskAdapter) BeginTx(ctx context.Context) error {
	beginner, ok := a.s.dbtx.(txOptionsBeginner)
	if !ok {
		return errors.New("dbtx cannot begin a READ COMMITTED transaction (delete_task must not run on a WithTx store)")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	a.tx = tx
	return nil
}

// WorkspacePrecheck reports whether the task exists in the adapter's workspace
// and, when it does, locks its row until this transaction ends.
// [F202-01] delete_project locks the task row before it cleans any reference
// row; taking the same row first here keeps both deletes in one order, so a
// delete_task and a delete_project on the same task queue instead of deadlocking.
//
// Once the task row is locked it also locks, table by table (prelockRefRows), the reference rows that match when it runs; a row
// committed later is taken by the cleanups in their own order, and the MCP delete tools retry that 40P01 (F203-01). [F1013-23] [F203-02]
func (a *pgDeleteTaskAdapter) WorkspacePrecheck(ctx context.Context) (bool, error) {
	// [F202-01] The statement below must keep its row lock clause (FOR UPDATE):
	// without it this is a plain read and the order above is lost.
	var id uuid.UUID
	err := a.tx.QueryRow(
		ctx,
		`SELECT id FROM tasks
		  WHERE id = $1
		    AND ($2::uuid IS NULL OR workspace_id = $2)
		    FOR UPDATE`, a.id, a.s.workspaceID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// absent, in another workspace, or deleted while this waited for the lock
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	if err := a.prelockRefRows(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// prelockRefRows takes, one table of PGDeleteLockTables at a time and in the order delete_project takes
// them (pgDeleteProjectAdapter.prelockRefRows), the row locks the reference cleanups below would
// otherwise take one statement at a time. The cleanups then update rows this transaction already holds,
// except rows committed after the pre-lock ran. The TestE979_* probes stay green with this half removed;
// what it adds is the id order within one table, which TestPGDeleteLocks_RowsOfOneTableLockedInIDOrder
// pins: its delete_task cell turns red without this half or its ORDER BY. [F1013-23]
func (a *pgDeleteTaskAdapter) prelockRefRows(ctx context.Context) error {
	for _, l := range PGDeleteLockTables {
		if _, err := a.tx.Exec(ctx, l.lockByTaskSQL(), a.id); err != nil {
			return fmt.Errorf("prelock %s rows: %w", l.Table, err)
		}
	}
	return nil
}

// CleanupWorkSessionTasks removes join-table rows (was ON DELETE CASCADE on
// work_session_tasks.task_id).
func (a *pgDeleteTaskAdapter) CleanupWorkSessionTasks(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`DELETE FROM work_session_tasks WHERE task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// NullifyWorkSessionsCurrentTask NULLs out work_sessions.current_task_id
// (was ON DELETE SET NULL).
func (a *pgDeleteTaskAdapter) NullifyWorkSessionsCurrentTask(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`UPDATE work_sessions
		   SET current_task_id = NULL,
		       updated_at      = NOW()
		 WHERE current_task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// CleanupCompletionCandidates removes completion_candidates rows
// referencing this task.
func (a *pgDeleteTaskAdapter) CleanupCompletionCandidates(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`DELETE FROM completion_candidates WHERE task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// ResetPromotedVisionItems resets vision_items that were promoted from this
// task.
func (a *pgDeleteTaskAdapter) ResetPromotedVisionItems(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`UPDATE vision_items
		    SET promoted_task_id = NULL,
		        status           = 'open'
		  WHERE promoted_task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// DeleteTaskRow deletes the task itself, scoped to the configured workspace.
// NullifyDecisionTaskRefs NULLs decisions.task_id (migration 000048). No FK
// exists to do this (red line #9), so before this method every delete_task
// left the column pointing at a row that was gone.
func (a *pgDeleteTaskAdapter) NullifyDecisionTaskRefs(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`UPDATE decisions SET task_id = NULL WHERE task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// NullifyKnowledgeItemTaskRefs NULLs knowledge_items.task_id (migration
// 000049). Same gap, same reason.
func (a *pgDeleteTaskAdapter) NullifyKnowledgeItemTaskRefs(ctx context.Context) error {
	if _, err := a.tx.Exec(
		ctx,
		`UPDATE knowledge_items SET task_id = NULL WHERE task_id = $1`, a.id,
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

func (a *pgDeleteTaskAdapter) DeleteTaskRow(ctx context.Context) error {
	if err := a.s.q.WithTx(a.tx).DeleteTask(ctx, db.DeleteTaskParams{
		ID:          a.id,
		WorkspaceID: a.s.workspaceID,
	}); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

func (a *pgDeleteTaskAdapter) Commit(ctx context.Context) error {
	if err := a.tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

func (a *pgDeleteTaskAdapter) Rollback(ctx context.Context) {
	_ = a.tx.Rollback(ctx)
}

// SnapshotTask copies the task row into deletion_tombstones (design 1/2) via
// to_jsonb() in SQL — see pgDeleteProjectAdapter.SnapshotProjectAndTasks for
// the full rationale (never assembled from db.Task, same workspace predicate
// as WorkspacePrecheck, tombstone.workspace_id from the source row).
func (a *pgDeleteTaskAdapter) SnapshotTask(ctx context.Context, deletionID uuid.UUID, deletedAt time.Time, deletedBy string) error {
	// [SEC-PR191-01] Same expired-tombstone prune as
	// pgDeleteProjectAdapter.SnapshotProjectAndTasks — see that method's
	// comment for the full rationale.
	if _, err := a.tx.Exec(
		ctx,
		`DELETE FROM deletion_tombstones WHERE deleted_at < $1`,
		deletedAt.Add(-DeletionTombstoneRetention),
	); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}

	const q = `INSERT INTO deletion_tombstones
		(id, workspace_id, deletion_id, entity_kind, entity_id, project_id, payload, deleted_by, deleted_at)
		SELECT gen_random_uuid(), t.workspace_id, $2, 'task', t.id, t.project_id, to_jsonb(t), $3, $4
		  FROM tasks t
		 WHERE t.id = $1
		   AND ($5::uuid IS NULL OR t.workspace_id = $5)`
	if _, err := a.tx.Exec(ctx, q, a.id, deletionID, deletedBy, deletedAt, a.s.workspaceID); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// WriteDeletionAuditLog writes one activity_log row inside the same tx as
// the delete (design 3, P2(a)) — see pgDeleteProjectAdapter's twin for the
// redaction rationale. project_id is NULL per design 3 (uniform across both
// entity kinds, not just "project no longer exists").
func (a *pgDeleteTaskAdapter) WriteDeletionAuditLog(ctx context.Context, deletionID uuid.UUID, deletedBy string) error {
	notes := sanitize.Notes(fmt.Sprintf("deletion_id=%s task_id=%s", deletionID, a.id))
	if _, err := a.s.q.WithTx(a.tx).CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       deletedBy,
		Action:      "task_deleted",
		Notes:       pgconv.ToText(notes),
		WorkspaceID: a.s.workspaceID,
	}); err != nil {
		return fmt.Errorf("%w", err) // context added one level up by DeleteTaskOrchestration
	}
	return nil
}

// LatestActivityAt returns the created_at of the most-recent activity_log row,
// workspace-scoped, or nil if the table is empty.
func (s *Store) LatestActivityAt(ctx context.Context) (*time.Time, error) {
	const q = `SELECT created_at FROM activity_log
		WHERE ($1::uuid IS NULL OR workspace_id = $1)
		ORDER BY created_at DESC LIMIT 1`
	var ts pgtype.Timestamptz
	err := s.dbtx.QueryRow(ctx, q, s.workspaceID).Scan(&ts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // sentinel: empty table is not an error; callers render null timestamp
	}
	if err != nil {
		return nil, fmt.Errorf("LatestActivityAt: %w", err)
	}
	if !ts.Valid {
		return nil, nil //nolint:nilnil // sentinel: NULL timestamp in DB is not an error
	}
	t := ts.Time.UTC()
	return &t, nil
}

// automationActions is the set of action strings considered "automation"
// for ListRecentAutomation. Filtering is done Go-side for SQLite compat.
var automationActions = map[string]bool{
	"task:begin":               true,
	"task:completed":           true,
	"task:updated":             true,
	"task:added":               true,
	"decision:logged":          true,
	"plan:confirmed":           true,
	"session:handoff":          true,
	"worksession:started":      true,
	"worksession:finished":     true,
	"worksession:checkpointed": true,
	"dashboard:reconciled":     true,
}

// ListRecentAutomation returns recent automation activity_log rows, filtered
// Go-side by automationActions, workspace-scoped.
// Query: WHERE workspace_id=? AND created_at >= NOW()-7d ORDER BY created_at DESC LIMIT 200,
// then filter in Go, then slice to limit.
func (s *Store) ListRecentAutomation(ctx context.Context, limit int32) ([]db.ActivityLog, error) {
	since := time.Now().UTC().Add(-7 * 24 * time.Hour)
	const q = `SELECT id, actor, project_id, action, notes, created_at, workspace_id
		FROM activity_log
		WHERE created_at >= $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY created_at DESC
		LIMIT 200`
	rows, err := s.dbtx.Query(ctx, q, since, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("ListRecentAutomation: %w", err)
	}
	defer rows.Close()
	var out []db.ActivityLog
	for rows.Next() {
		var a db.ActivityLog
		if err := rows.Scan(
			&a.ID, &a.Actor, &a.ProjectID, &a.Action, &a.Notes, &a.CreatedAt, &a.WorkspaceID,
		); err != nil {
			return nil, fmt.Errorf("ListRecentAutomation scan: %w", err)
		}
		if automationActions[a.Action] {
			out = append(out, a)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListRecentAutomation iter: %w", err)
	}
	if len(out) > int(limit) {
		out = out[:limit]
	}
	return out, nil
}

// LatestActionAt returns the created_at of the most-recent activity_log row
// matching the given action, workspace-scoped, or nil if none found.
func (s *Store) LatestActionAt(ctx context.Context, action string) (*time.Time, error) {
	const q = `SELECT created_at FROM activity_log
		WHERE action = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY created_at DESC LIMIT 1`
	var ts pgtype.Timestamptz
	err := s.dbtx.QueryRow(ctx, q, action, s.workspaceID).Scan(&ts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // sentinel: no matching action row is not an error; callers render null timestamp
	}
	if err != nil {
		return nil, fmt.Errorf("LatestActionAt: %w", err)
	}
	if !ts.Valid {
		return nil, nil //nolint:nilnil // sentinel: NULL timestamp in DB is not an error
	}
	t := ts.Time.UTC()
	return &t, nil
}

// ListActivityLogsSince returns activity_log rows created on or after since,
// scoped to the configured workspace. Results are ordered created_at ASC.
// maxRows caps the result set; callers should use a sensible bound (e.g. 500).
func (s *Store) ListActivityLogsSince(ctx context.Context, since time.Time, maxRows int32) ([]db.ActivityLog, error) {
	const q = `SELECT id, actor, project_id, action, notes, created_at, workspace_id
		FROM activity_log
		WHERE created_at >= $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY created_at ASC
		LIMIT $3`
	rows, err := s.dbtx.Query(ctx, q, since, s.workspaceID, maxRows)
	if err != nil {
		return nil, fmt.Errorf("listing activity logs since %s: %w", since.Format(time.RFC3339), err)
	}
	defer rows.Close()
	var out []db.ActivityLog
	for rows.Next() {
		var a db.ActivityLog
		if err := rows.Scan(
			&a.ID, &a.Actor, &a.ProjectID, &a.Action, &a.Notes, &a.CreatedAt, &a.WorkspaceID,
		); err != nil {
			return nil, fmt.Errorf("scanning activity log: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating activity logs: %w", err)
	}
	return out, nil
}

// PruneOlderThan hard-deletes activity_log rows created before cutoff.
// Global cleanup (no workspace filter) — activity_log is an observability
// table, not user-authored data, and the retention job runs once for the
// whole deployment regardless of how many workspaces exist. cutoff is
// computed server-side by the caller (scheduler) and passed as a
// parameterised argument — never built from user input.
func (s *Store) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	const q = `DELETE FROM activity_log WHERE created_at < $1`
	tag, err := s.dbtx.Exec(ctx, q, cutoff)
	if err != nil {
		return 0, fmt.Errorf("pruning activity_log: %w", err)
	}
	return tag.RowsAffected(), nil
}

// isUniqueViolationPG reports whether err is a Postgres unique-constraint
// violation (SQLSTATE 23505) — RestoreProject's write-back uses this to
// detect "this group's payload carries an id that already exists" (the
// RefusesWhenTaskIDTaken path: a task id collision only a live INSERT can
// catch, not the id/name precheck above it) — same check CreateProject uses
// two methods up (pgErr.Code == "23505").
func isUniqueViolationPG(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// findAndLockRestorableGroup is RestoreProject's find-and-lock step, split
// out to keep RestoreProject's cyclomatic complexity under the project's
// gocyclo threshold (SEC-PR191-01 added the retention bound and the two
// FOR UPDATE locks, pushing the combined function over it). Returns the
// group's deletion_id and the project payload's stored name (used by the
// caller's id/name precheck), or ErrNotFound when no group is found within
// the retention window and workspace scope.
//
// [SEC-PR191-01] deleted_at >= retentionCutoff enforces the 30-day restore
// window at the lookup itself, not just via the scheduled pruner (which
// doesn't run on every process — stdio transport wires none at all). The
// first FOR UPDATE locks the row this SELECT actually returns; the second
// lock extends that to every row in the group (the SELECT only locked the
// single project row it returned) before any write — a concurrent prune or
// a second restore racing on the same deletion_id now blocks here instead
// of interleaving with the writes RestoreProject performs afterward.
func (s *Store) findAndLockRestorableGroup(ctx context.Context, tx pgx.Tx, id uuid.UUID) (uuid.UUID, string, error) {
	retentionCutoff := time.Now().UTC().Add(-DeletionTombstoneRetention)
	var deletionID uuid.UUID
	var payloadName string
	if err := tx.QueryRow(
		ctx,
		`SELECT deletion_id, payload->>'name'
		   FROM deletion_tombstones
		  WHERE entity_kind = 'project' AND project_id = $1
		    AND ($2::uuid IS NULL OR workspace_id = $2)
		    AND deleted_at >= $3
		  ORDER BY deleted_at DESC
		  LIMIT 1
		    FOR UPDATE`,
		id, s.workspaceID, retentionCutoff,
	).Scan(&deletionID, &payloadName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", ErrNotFound
		}
		return uuid.Nil, "", fmt.Errorf("finding deletion group for project %s: %w", id, err)
	}

	if _, err := tx.Exec(
		ctx,
		`SELECT 1 FROM deletion_tombstones WHERE deletion_id = $1 FOR UPDATE`,
		deletionID,
	); err != nil {
		return uuid.Nil, "", fmt.Errorf("locking deletion group for project %s: %w", id, err)
	}
	return deletionID, payloadName, nil
}

// clearMissingRestoredGoal drops the goal_id of a just-restored project when
// that goal no longer exists [F1224-157]. FOR SHARE waits out a concurrent
// DeleteGoal and holds off a later one until the restore commits [F1224-154].
func (s *Store) clearMissingRestoredGoal(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) error {
	var goalID uuid.UUID
	err := tx.QueryRow(ctx,
		`SELECT id FROM goals
		  WHERE id = (SELECT goal_id FROM projects WHERE id = $1)
		    AND ($2::uuid IS NULL OR workspace_id = $2)
		    FOR SHARE`,
		projectID, s.workspaceID).Scan(&goalID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("checking goal of restored project %s: %w", projectID, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET goal_id = NULL WHERE id = $1`, projectID); err != nil {
		return fmt.Errorf("clearing goal of restored project %s: %w", projectID, err)
	}
	return nil
}

// RestoreProject reverses the most recent delete_project for id within the
// 30-day retention window (design 4, decisions 3cc5350f/17a1086b, F191-11).
//
// The tombstone group is found by its most recent entity_kind='project' row
// for this project_id, then everything after — conflict check, write-back,
// consume, audit — operates on that group's deletion_id alone, NEVER on
// project_id: a project can have an earlier, unrelated delete_task group
// still inside the retention window (assertTaskTombstones's sibling test,
// RestoreLeavesEarlierDeleteTaskTombstoneIntact), and project_id would reach
// both.
//
// Write-back uses jsonb_populate_record(NULL::<table>, payload).* rather
// than a hand-maintained column list: the composite type IS the projects/
// tasks row type, so Postgres maps JSON keys to columns by name, and a
// column added to either table later needs no matching update here (unlike
// the SQLite twin, which has no equivalent and must name every column by
// hand — see gtd_softdelete_test.go's round-trip test for why this was
// verified rather than assumed).
//
// Every step — the two INSERTs, the DELETE that consumes the group, and the
// activity_log audit row — runs inside one tx: any failure (including a
// unique-constraint hit on either INSERT) rolls the whole restore back, so a
// partially-written project/task set or a consumed-but-failed-to-write group
// can never happen (P2(a)).
func (s *Store) RestoreProject(ctx context.Context, id uuid.UUID, actor string) (*db.Project, int, error) {
	beginner, ok := s.dbtx.(txBeginner)
	if !ok {
		return nil, 0, errors.New("dbtx does not support Begin (cannot run restore atomically)")
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("restoring project %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	deletionID, payloadName, err := s.findAndLockRestorableGroup(ctx, tx, id)
	if err != nil {
		return nil, 0, err
	}

	// Precheck (design "已定案" 2): an id or name collision is rejected
	// before anything is written, distinct from the write-time unique-
	// violation catches below which handle a task id collision the
	// precheck cannot see (it only looks at projects).
	var conflict bool
	if err := tx.QueryRow(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM projects WHERE id = $1 OR name = $2)`,
		id, payloadName,
	).Scan(&conflict); err != nil {
		return nil, 0, fmt.Errorf("checking restore conflict for project %s: %w", id, err)
	}
	if conflict {
		return nil, 0, ErrConflict
	}

	if _, err := tx.Exec(
		ctx,
		`INSERT INTO projects
		 SELECT (jsonb_populate_record(NULL::projects, payload)).*
		   FROM deletion_tombstones
		  WHERE deletion_id = $1 AND entity_kind = 'project'`,
		deletionID,
	); err != nil {
		if isUniqueViolationPG(err) {
			return nil, 0, ErrConflict
		}
		return nil, 0, fmt.Errorf("restoring project row %s: %w", id, err)
	}

	if err := clearInvalidRestoredRepoName(ctx, tx, id); err != nil { // [F0925-37]
		return nil, 0, err
	}
	// Before the audit write and on tx, so the lock is held until commit.
	if err := s.clearMissingRestoredGoal(ctx, tx, id); err != nil {
		return nil, 0, err
	}

	tasksRestored, err := restoreProjectTasks(ctx, tx, id, deletionID)
	if err != nil {
		return nil, 0, err
	}

	if _, err := tx.Exec(
		ctx,
		`DELETE FROM deletion_tombstones WHERE deletion_id = $1`, deletionID,
	); err != nil {
		return nil, 0, fmt.Errorf("consuming tombstone group for project %s: %w", id, err)
	}

	// [F191-12] notes carries only the deletion id and the write-back
	// count — never the restored project's name, so the audit trail cannot
	// leak stored user content back out through a log line. project_id
	// (unlike the delete side's audit row) is populated: the restored
	// project exists again by the time this insert runs.
	notes := sanitize.Notes(fmt.Sprintf("deletion_id=%s tasks=%d", deletionID, tasksRestored))
	if _, err := s.q.WithTx(tx).CreateActivityLog(ctx, db.CreateActivityLogParams{
		Actor:       actor,
		Action:      "project_restored",
		ProjectID:   pgconv.ToUUID(&id),
		Notes:       pgconv.ToText(notes),
		WorkspaceID: s.workspaceID,
	}); err != nil {
		return nil, 0, fmt.Errorf("writing restore audit log for project %s: %w", id, err)
	}

	var restored db.Project
	if err := tx.QueryRow(
		ctx,
		`SELECT id, goal_id, name, title, description, status, area, priority,
		        created_at, updated_at, workspace_id, repo_name
		   FROM projects WHERE id = $1`, id,
	).Scan(
		&restored.ID, &restored.GoalID, &restored.Name, &restored.Title, &restored.Description,
		&restored.Status, &restored.Area, &restored.Priority, &restored.CreatedAt, &restored.UpdatedAt,
		&restored.WorkspaceID, &restored.RepoName,
	); err != nil {
		return nil, 0, fmt.Errorf("reading back restored project %s: %w", id, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("committing restore of project %s: %w", id, err)
	}
	return &restored, tasksRestored, nil
}

// restoreProjectTasks is RestoreProject's task step, extracted to keep
// RestoreProject under the gocyclo threshold; behaviour and error wrapping of
// the task insert are unchanged. It runs on RestoreProject's tx and returns the
// number of task rows written back.
//
// [DB218-01] A tombstone written before 000091 has no completed_at key, so
// jsonb_populate_record restores a completed task with completed_at NULL; the
// UPDATE re-applies 000091's backfill rule to this project's restored rows.
func restoreProjectTasks(ctx context.Context, tx pgx.Tx, id, deletionID uuid.UUID) (int, error) {
	taskTag, err := tx.Exec(
		ctx,
		`INSERT INTO tasks
		 SELECT (jsonb_populate_record(NULL::tasks, payload)).*
		   FROM deletion_tombstones
		  WHERE deletion_id = $1 AND entity_kind = 'task'`,
		deletionID,
	)
	if err != nil {
		if isUniqueViolationPG(err) {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("restoring tasks for project %s: %w", id, err)
	}
	if _, err := tx.Exec(
		ctx,
		`UPDATE tasks SET completed_at = updated_at
		  WHERE project_id = $1 AND status = 'completed' AND completed_at IS NULL`, id,
	); err != nil {
		return 0, fmt.Errorf("backfilling completed_at for restored project %s: %w", id, err)
	}
	return int(taskTag.RowsAffected()), nil
}

// clearInvalidRestoredRepoName is RestoreProject's [F0925-30] step, extracted
// only to bring RestoreProject's cyclomatic complexity back under the
// gocyclo threshold — behaviour and error wrapping are unchanged. The
// tombstone payload predates the workspace repo name rule (the cleanup
// migration clears table columns, not tombstone JSON), so a restored
// repo_name breaking it is cleared to NULL — the restore itself still
// succeeds. NULL (a project with no linked repo) stays NULL. Runs on the
// same tx as the rest of RestoreProject, so it shares that transaction's
// commit/rollback boundary.
func clearInvalidRestoredRepoName(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var restoredRepo pgtype.Text
	if err := tx.QueryRow(ctx, `SELECT repo_name FROM projects WHERE id = $1`, id).Scan(&restoredRepo); err != nil {
		return fmt.Errorf("reading restored repo_name for project %s: %w", id, err)
	}
	if restoredRepo.Valid && !validator.IsValidRepoName(restoredRepo.String) {
		if _, err := tx.Exec(ctx, `UPDATE projects SET repo_name = NULL WHERE id = $1`, id); err != nil {
			return fmt.Errorf("clearing restored repo_name for project %s: %w", id, err)
		}
	}
	return nil
}

// PruneDeletionTombstones hard-deletes deletion_tombstones rows older than
// cutoff (design 6, decision 17a1086b, F191-13). No per-group logic is
// needed here: every row a single delete_project/delete_task call wrote
// shares the exact same deleted_at value (design 1, asserted by
// TestDeleteProject_SnapshotsProjectAndTasksWithArea), so a plain range
// DELETE can never remove half of a group. Global cleanup (no workspace
// filter), mirroring PruneOlderThan's activity_log contract.
func (s *Store) PruneDeletionTombstones(ctx context.Context, cutoff time.Time) (int64, error) {
	const q = `DELETE FROM deletion_tombstones WHERE deleted_at < $1`
	tag, err := s.dbtx.Exec(ctx, q, cutoff)
	if err != nil {
		return 0, fmt.Errorf("pruning deletion_tombstones: %w", err)
	}
	return tag.RowsAffected(), nil
}

// TopPendingTask returns the single highest-priority pending task in the
// configured workspace, ordered by priority ASC NULLS LAST, importance ASC
// NULLS LAST, created_at ASC. Returns nil, nil when no pending task exists.
func (s *Store) TopPendingTask(ctx context.Context) (*db.Task, error) {
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE status = 'pending'
		  AND ($1::uuid IS NULL OR workspace_id = $1)
		ORDER BY priority ASC NULLS LAST, importance ASC NULLS LAST, created_at ASC
		LIMIT 1`
	rows, err := s.dbtx.Query(ctx, q, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("querying top pending task: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterating top pending task: %w", err)
		}
		return nil, nil //nolint:nilnil // sentinel: no pending task is not an error; callers render {"task":null}
	}
	var t db.Task
	if err := rows.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
		&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
		&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
	); err != nil {
		return nil, fmt.Errorf("scanning top pending task: %w", err)
	}
	return &t, nil
}

// RecentCompletedTasks returns recently-completed tasks for a project,
// scoped to the configured workspace, ordered by completed_at DESC. Hand-written
// query (not sqlc) to avoid touching codegen for a single new read.
func (s *Store) RecentCompletedTasks(ctx context.Context, projectID uuid.UUID, limit int32) ([]db.Task, error) {
	const q = `SELECT id, project_id, title, description, status, priority, assignee,
		due_date, artifact, created_at, updated_at, workspace_id, importance, context, checklist, kind,
		branch_name, pr_url, commit_shas, area, completed_at
		FROM tasks
		WHERE status = 'completed'
		  AND project_id = $1
		  AND ($2::uuid IS NULL OR workspace_id = $2)
		ORDER BY completed_at DESC NULLS LAST, id DESC -- [F1203-80]
		LIMIT $3`
	rows, err := s.dbtx.Query(ctx, q, projectID, s.workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing recent completed tasks for project %s: %w", projectID, err)
	}
	defer rows.Close()
	out := make([]db.Task, 0, limit)
	for rows.Next() {
		var t db.Task
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Assignee,
			&t.DueDate, &t.Artifact, &t.CreatedAt, &t.UpdatedAt, &t.WorkspaceID, &t.Importance, &t.Context, &t.Checklist, &t.Kind,
			&t.BranchName, &t.PRUrl, &t.CommitSHAs, &t.Area, &t.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning recent completed task: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating recent completed tasks: %w", err)
	}
	return out, nil
}

// RecentActivityByProject returns activity_log rows for a project since the
// given timestamp, scoped to the configured workspace, newest first. maxRows
// caps the result set so a hot project can't blow out memory.
func (s *Store) RecentActivityByProject(
	ctx context.Context, projectID uuid.UUID, since time.Time, maxRows int32,
) ([]db.ActivityLog, error) {
	const q = `SELECT id, actor, project_id, action, notes, created_at, workspace_id
		FROM activity_log
		WHERE project_id = $1
		  AND created_at >= $2
		  AND ($3::uuid IS NULL OR workspace_id = $3)
		ORDER BY created_at DESC, id DESC
		LIMIT $4`
	rows, err := s.dbtx.Query(ctx, q, projectID, since, s.workspaceID, maxRows)
	if err != nil {
		return nil, fmt.Errorf("listing recent activity for project %s: %w", projectID, err)
	}
	defer rows.Close()
	out := make([]db.ActivityLog, 0, maxRows)
	for rows.Next() {
		var a db.ActivityLog
		if err := rows.Scan(
			&a.ID, &a.Actor, &a.ProjectID, &a.Action, &a.Notes, &a.CreatedAt, &a.WorkspaceID,
		); err != nil {
			return nil, fmt.Errorf("scanning recent activity: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating recent activity: %w", err)
	}
	return out, nil
}

// WeeklyProgress returns completed task count this week and total week-relevant task count.
// total = tasks completed this week + pending/in_progress due this week or created this week.
func (s *Store) WeeklyProgress(ctx context.Context) (completed, total int64, err error) {
	completed, err = s.q.CountCompletedTasksThisWeek(ctx, s.workspaceID)
	if err != nil {
		return 0, 0, fmt.Errorf("counting completed tasks: %w", err)
	}
	total, err = s.q.CountWeeklyRelevantTasks(ctx, s.workspaceID)
	if err != nil {
		return 0, 0, fmt.Errorf("counting week-relevant tasks: %w", err)
	}
	return completed, total, nil
}

// loadChecklistTx reads the checklist column for taskID scoped to workspaceID
// inside an existing transaction (using FOR UPDATE to acquire a row lock).
// Returns ErrNotFound when the task row does not exist in the workspace.
func loadChecklistTx(ctx context.Context, tx pgx.Tx, taskID uuid.UUID, wsFilter pgtype.UUID) ([]ChecklistItem, error) {
	const q = `SELECT checklist FROM tasks WHERE id = $1 AND ($2::uuid IS NULL OR workspace_id = $2) LIMIT 1 FOR UPDATE`
	rows, err := tx.Query(ctx, q, taskID, wsFilter)
	if err != nil {
		return nil, fmt.Errorf("loading checklist for task %s: %w", taskID, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if rErr := rows.Err(); rErr != nil {
			return nil, fmt.Errorf("iterating checklist for task %s: %w", taskID, rErr)
		}
		return nil, ErrNotFound
	}
	var raw []byte
	if err := rows.Scan(&raw); err != nil {
		return nil, fmt.Errorf("scanning checklist for task %s: %w", taskID, err)
	}
	var items []ChecklistItem
	if len(raw) > 0 {
		if err := jsonUnmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("parsing checklist for task %s: %w", taskID, err)
		}
	}
	if items == nil {
		items = []ChecklistItem{}
	}
	return items, nil
}

// saveChecklistTx writes the serialised checklist back to the task row inside
// an existing transaction.
func saveChecklistTx(ctx context.Context, tx pgx.Tx, taskID uuid.UUID, wsFilter pgtype.UUID, items []ChecklistItem) error {
	data, err := jsonMarshal(items)
	if err != nil {
		return fmt.Errorf("marshalling checklist for task %s: %w", taskID, err)
	}
	const q = `UPDATE tasks SET checklist = $1, updated_at = NOW() WHERE id = $2 AND ($3::uuid IS NULL OR workspace_id = $3)`
	if _, err := tx.Exec(ctx, q, data, taskID, wsFilter); err != nil {
		return fmt.Errorf("saving checklist for task %s: %w", taskID, err)
	}
	return nil
}

// AddChecklistItem appends a new ChecklistItem (with a server-generated ID) to
// the task's checklist and returns the full updated slice.
// Returns ErrNotFound when no task matches taskID + workspaceID.
//
// The load+save pair runs inside a BEGIN/FOR UPDATE/COMMIT transaction to
// prevent lost updates when concurrent callers modify the same task's checklist.
func (s *Store) AddChecklistItem(
	ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID, item ChecklistItem,
) ([]ChecklistItem, error) {
	beginner, ok := s.dbtx.(txBeginner)
	if !ok {
		return nil, fmt.Errorf("AddChecklistItem task %s: dbtx does not support Begin", taskID)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("AddChecklistItem task %s: begin tx: %w", taskID, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	wsFilter := pgconv.ToUUID(&workspaceID)
	items, err := loadChecklistTx(ctx, tx, taskID, wsFilter)
	if err != nil {
		return nil, err
	}
	items = append(items, item)
	if err := saveChecklistTx(ctx, tx, taskID, wsFilter, items); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("AddChecklistItem task %s: commit: %w", taskID, err)
	}
	committed = true
	return items, nil
}

// ApplyChecklistItemPatch patches a single item in items identified by itemID
// using the fields set in update. It mutates items in place and returns
// ErrNotFound if itemID is not present. Extracted to keep UpdateChecklistItem
// below the gocyclo limit, and exported for use by the SQLite store.
func ApplyChecklistItemPatch(items []ChecklistItem, itemID uuid.UUID, update UpdateChecklistItemParams) ([]ChecklistItem, error) {
	now := time.Now().UTC()
	for i := range items {
		if items[i].ID != itemID {
			continue
		}
		if update.Title != nil {
			items[i].Title = *update.Title
		}
		if update.Notes != nil {
			items[i].Notes = *update.Notes
		}
		if update.EvidenceURL != nil {
			items[i].EvidenceURL = *update.EvidenceURL
		}
		if update.Done != nil {
			items[i].Done = *update.Done
			if *update.Done && items[i].CompletedAt == nil {
				items[i].CompletedAt = &now
			} else if !*update.Done {
				items[i].CompletedAt = nil
			}
		}
		return items, nil
	}
	return nil, ErrNotFound
}

// UpdateChecklistItem applies a partial patch to the checklist item identified
// by itemID inside the given task. Returns the full updated checklist.
// Returns ErrNotFound when task or item is not found.
//
// The load+save pair runs inside a BEGIN/FOR UPDATE/COMMIT transaction to
// prevent lost updates when concurrent callers modify the same task's checklist.
func (s *Store) UpdateChecklistItem(
	ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID,
	itemID uuid.UUID, update UpdateChecklistItemParams,
) ([]ChecklistItem, error) {
	beginner, ok := s.dbtx.(txBeginner)
	if !ok {
		return nil, fmt.Errorf("UpdateChecklistItem task %s: dbtx does not support Begin", taskID)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("UpdateChecklistItem task %s: begin tx: %w", taskID, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	wsFilter := pgconv.ToUUID(&workspaceID)
	items, err := loadChecklistTx(ctx, tx, taskID, wsFilter)
	if err != nil {
		return nil, err
	}
	items, err = ApplyChecklistItemPatch(items, itemID, update)
	if err != nil {
		return nil, err
	}
	if err := saveChecklistTx(ctx, tx, taskID, wsFilter, items); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("UpdateChecklistItem task %s: commit: %w", taskID, err)
	}
	committed = true
	return items, nil
}

// DeleteChecklistItem removes the item identified by itemID from the task's
// checklist. Returns ErrNotFound when task or item is not found.
//
// The load+save pair runs inside a BEGIN/FOR UPDATE/COMMIT transaction to
// prevent lost updates when concurrent callers modify the same task's checklist.
func (s *Store) DeleteChecklistItem(ctx context.Context, taskID uuid.UUID, workspaceID uuid.UUID, itemID uuid.UUID) error {
	beginner, ok := s.dbtx.(txBeginner)
	if !ok {
		return fmt.Errorf("DeleteChecklistItem task %s: dbtx does not support Begin", taskID)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return fmt.Errorf("DeleteChecklistItem task %s: begin tx: %w", taskID, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	wsFilter := pgconv.ToUUID(&workspaceID)
	items, err := loadChecklistTx(ctx, tx, taskID, wsFilter)
	if err != nil {
		return err
	}
	next := items[:0]
	found := false
	for _, it := range items {
		if it.ID == itemID {
			found = true
			continue
		}
		next = append(next, it)
	}
	if !found {
		return ErrNotFound
	}
	if err := saveChecklistTx(ctx, tx, taskID, wsFilter, next); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("DeleteChecklistItem task %s: commit: %w", taskID, err)
	}
	committed = true
	return nil
}
