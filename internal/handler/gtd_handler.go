package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// githubPRURLRe is the canonical GitHub PR URL pattern from the shared validator
// package. Kept as a package-level alias so call-sites within this file remain
// unchanged while the single source of truth lives in internal/validator.
var githubPRURLRe = validator.GitHubPRURLRe

// errMsgInvalidPRURL is the user-facing error string returned when a supplied
// pr_url does not match the GitHub PR URL regex. Hoisted to a constant so the
// CreateTask / UpdateTask / BeginTask handlers all surface the same phrasing
// (and the goconst linter stays happy).
const errMsgInvalidPRURL = "pr_url must be a valid GitHub PR URL (https://github.com/owner/repo/pull/N)"

// validateBranchName delegates to the shared internal/validator implementation
// so every branch_name writer enforces byte-identical invariants — see
// validator.ValidateBranchName's doc comment (sprint 8-7 gap E: this used to
// be a hand-duplicated byte-counting check here that disagreed with MCP's own
// byte-counting checks on CJK input). All three writers now call this single
// function and are rune-counted: this HTTP handler, MCP add_task/update_task
// (internal/mcp/tools_gtd.go), and MCP start_work
// (internal/mcp/tools_worksession.go's parseOptionalBranchName). If a fourth
// branch_name writer is ever added, it MUST also call
// validator.ValidateBranchName directly rather than reimplementing a length
// check — this comment intentionally names every current writer so a future
// omission is a visible discrepancy, not a silent gap.
func validateBranchName(s string) string {
	return validator.ValidateBranchName(s)
}

func validateTaskStatus(s string) string {
	switch gtd.TaskStatus(s) {
	case gtd.TaskStatusPending, gtd.TaskStatusInProgress, gtd.TaskStatusCancelled:
		return ""
	default:
		return "status must be one of: pending, in_progress, cancelled"
	}
}

func validatePriority(n int32) string {
	if n < 1 || n > 5 {
		return "priority must be between 1 and 5"
	}
	return ""
}

func validateImportance(n int16) string {
	if n < 1 || n > 3 {
		return "importance must be between 1 and 3"
	}
	return ""
}

// updateProjectMaxTitleLen and updateProjectMaxDescriptionLen mirror the
// update_project MCP tool's rune-based mcp.MaxLength(500)/mcp.MaxLength(5000)
// seam constraints (internal/mcp/tools_gtd.go registerGTDTools). Sprint 8-7
// gap D: the HTTP PATCH endpoint previously had no upper bound on either
// field, so a caller could store an unbounded title/description that the MCP
// path would have rejected outright.
const (
	updateProjectMaxTitleLen       = 500
	updateProjectMaxDescriptionLen = 5000
)

// validateUpdateProjectLengths applies the same rune-counted caps the
// update_project MCP tool enforces via its seam. Returns a non-empty
// user-facing error message on violation.
func validateUpdateProjectLengths(title, description string) string {
	if n := len([]rune(title)); n > updateProjectMaxTitleLen {
		return "title exceeds 500 characters"
	}
	if n := len([]rune(description)); n > updateProjectMaxDescriptionLen {
		return "description exceeds 5000 characters"
	}
	return ""
}

// GTDHandler handles all GTD-domain endpoints.
type GTDHandler struct {
	store gtdStore
}

// errGoalNotFoundText is the response body text for a goal that is not there.
const errGoalNotFoundText = "goal not found"

// httpAPIActor is the audit-log actor of a delete made through the HTTP API.
const httpAPIActor = "http-api"

// Response texts and the success body of the DELETE endpoints.
const (
	errInvalidTaskIDText = "invalid task id"
	errTaskNotFoundText  = "task not found"
	errProjectMissing    = "project not found"
	errInternalText      = "internal server error"
)

var deletedResponse = map[string]bool{"deleted": true}

// DeleteGoal is the handler behind DELETE /api/goals/:id. A goal with projects
// is kept. [F1224-170][F1224-171][F1224-172]
func (h *GTDHandler) DeleteGoal(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid goal id"))
	}
	err = h.store.DeleteGoal(c.Request().Context(), id, httpAPIActor)
	switch {
	case errors.Is(err, gtd.ErrNotFound):
		return c.JSON(http.StatusNotFound, errResp(errGoalNotFoundText))
	case errors.Is(err, gtd.ErrGoalHasProjects):
		return c.JSON(http.StatusConflict, errResp("goal has projects"))
	case err != nil:
		return deleteFailed(c, "DeleteGoal", err)
	}
	return c.JSON(http.StatusOK, deletedResponse)
}

// DeleteProject is the handler behind DELETE /api/projects/:id. A project with
// any task, finished ones included, is kept: the expected task set is the empty
// one, so this never takes tasks with it as DeleteProject on the store would.
// [F1224-170][F1224-171][F1224-172]
func (h *GTDHandler) DeleteProject(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid project id"))
	}
	ctx := c.Request().Context()
	// The store's delete is silent for a missing project, so read first.
	if _, err := h.store.GetProjectByID(ctx, id); err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp(errProjectMissing))
		}
		return deleteFailed(c, "DeleteProject", err)
	}
	_, err = h.store.DeleteProjectExpecting(ctx, id, httpAPIActor, gtd.TaskSetDigest(nil))
	switch {
	case errors.Is(err, gtd.ErrProjectTasksChanged):
		return c.JSON(http.StatusConflict, errResp("project has tasks"))
	case err != nil:
		return deleteFailed(c, "DeleteProject", err)
	}
	return c.JSON(http.StatusOK, deletedResponse)
}

// DeleteTask is the handler behind DELETE /api/tasks/:id.
// [F1224-170][F1224-171]
func (h *GTDHandler) DeleteTask(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp(errInvalidTaskIDText))
	}
	ctx := c.Request().Context()
	// The store's delete is silent for a missing task, so read first.
	if _, err := h.store.GetTaskByID(ctx, id); err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp(errTaskNotFoundText))
		}
		return deleteFailed(c, "DeleteTask", err)
	}
	if err := h.store.DeleteTask(ctx, id, httpAPIActor); err != nil {
		return deleteFailed(c, "DeleteTask", err)
	}
	return c.JSON(http.StatusOK, deletedResponse)
}

// deleteFailed logs the cause and answers with the generic 500. [F1224-173]
func deleteFailed(c echo.Context, op string, err error) error {
	c.Logger().Errorf("%s: %v", op, err)
	return c.JSON(http.StatusInternalServerError, errResp(errInternalText))
}

// NewGTDHandler creates a GTDHandler.
func NewGTDHandler(s gtdStore) *GTDHandler {
	return &GTDHandler{store: s}
}

// ListGoals returns all active goals.
func (h *GTDHandler) ListGoals(c echo.Context) error {
	goals, err := h.store.ActiveGoals(c.Request().Context())
	if err != nil {
		c.Logger().Errorf("ListGoals: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	if goals == nil {
		goals = []db.Goal{} // list endpoints MUST return [] not null (a nil slice marshals to JSON null and breaks frontend .length)
	}
	return c.JSON(http.StatusOK, goals)
}

type createGoalRequest struct {
	Title       string     `json:"title"`
	Area        string     `json:"area"`
	Description string     `json:"description"`
	DueDate     *time.Time `json:"due_date"`
}

// CreateGoal inserts a new goal.
func (h *GTDHandler) CreateGoal(c echo.Context) error {
	var req createGoalRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if req.Title == "" || strings.TrimSpace(req.Area) == "" {
		return c.JSON(http.StatusBadRequest, errResp("title and area are required"))
	}

	goal, err := h.store.CreateGoal(c.Request().Context(), gtd.CreateGoalParams{
		Title:       req.Title,
		Area:        req.Area,
		Description: req.Description,
		DueDate:     req.DueDate,
	})
	if err != nil {
		c.Logger().Errorf("CreateGoal: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusCreated, goal)
}

// listProjectsStatusEnum is the accepted vocabulary for GET /api/projects's
// status query param: "" (unset) and "all" as sentinels, plus every value
// gtd.ProjectStatus.IsValid() accepts. Built from the domain type's actual
// constants rather than hand-copied literals so this can't silently drift
// from gtd.ProjectStatus if a status is ever added/removed there. Derived
// from what production data actually contains (active/archived/completed
// measured directly against the DB), not just the two statuses a bug ticket
// happened to mention — on_hold is a real ProjectStatus value even though no
// row currently has it.
var listProjectsStatusEnum = map[string]bool{
	"":                                 true,
	statusAll:                          true,
	string(gtd.ProjectStatusActive):    true,
	string(gtd.ProjectStatusCompleted): true,
	string(gtd.ProjectStatusArchived):  true,
	string(gtd.ProjectStatusOnHold):    true,
}

// ListProjects returns projects filtered by the status query param (default:
// active, same as the historical contract).
//
// Query params:
//
//   - status unset or "active" → active only (unchanged default; existing
//     callers that don't pass status see byte-identical results).
//   - status=all → every status, so completed/archived/on_hold projects are
//     included (this is what makes a completed project like wbt-core-mvp
//     visible again).
//   - status=completed|archived|on_hold → exact match.
//   - any other value → 400 (previously there was no filter capability at
//     all — ListActiveProjects always ran regardless of any query param — so
//     an invalid value here is a new failure mode, not a regression: nothing
//     that worked before now fails).
func (h *GTDHandler) ListProjects(c echo.Context) error {
	status := c.QueryParam("status")
	if !listProjectsStatusEnum[status] {
		return c.JSON(http.StatusBadRequest, errResp(
			"status must be one of: active, all, completed, archived, on_hold",
		))
	}

	projects, err := h.store.ProjectsFiltered(c.Request().Context(), status)
	if err != nil {
		c.Logger().Errorf("ListProjects: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	if projects == nil {
		projects = []db.Project{} // list endpoints MUST return [] not null (a nil slice marshals to JSON null and breaks frontend .length)
	}
	return c.JSON(http.StatusOK, projects)
}

type createProjectRequest struct {
	Name        string     `json:"name"`
	Title       string     `json:"title"`
	Area        string     `json:"area"`
	Description string     `json:"description"`
	GoalID      *uuid.UUID `json:"goal_id"`
	Priority    int32      `json:"priority"`
	RepoName    string     `json:"repo_name"`
}

// CreateProject inserts a new project.
func (h *GTDHandler) CreateProject(c echo.Context) error {
	var req createProjectRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if req.Name == "" || req.Title == "" {
		return c.JSON(http.StatusBadRequest, errResp("name and title are required"))
	}
	if !validator.IsValidRepoName(req.RepoName) {
		return c.JSON(http.StatusBadRequest, errResp(validator.RepoNameMessage))
	}

	project, err := h.store.CreateProject(c.Request().Context(), gtd.CreateProjectParams{
		Name:        req.Name,
		Title:       req.Title,
		Area:        req.Area,
		Description: req.Description,
		GoalID:      req.GoalID,
		Priority:    req.Priority,
		RepoName:    req.RepoName,
	})
	if err != nil {
		if errors.Is(err, gtd.ErrConflict) {
			return c.JSON(http.StatusConflict, errResp("project name already exists"))
		}
		if errors.Is(err, gtd.ErrGoalNotFound) { // [F1224-156]
			return c.JSON(http.StatusBadRequest, errResp(errGoalNotFoundText))
		}
		if errors.Is(err, gtd.ErrInvalidRepoName) {
			return c.JSON(http.StatusBadRequest, errResp(err.Error()))
		}
		c.Logger().Errorf("CreateProject: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusCreated, project)
}

// GetProject returns a single project by ID (UUID path param).
func (h *GTDHandler) GetProject(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid project id"))
	}
	project, err := h.store.GetProjectByID(c.Request().Context(), id)
	if err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp("project not found"))
		}
		c.Logger().Errorf("GetProject: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, project)
}

// ListProjectTasks returns tasks for a specific project.
//
// Query params:
//
//   - status=all → return every task regardless of status, ordered by
//     COALESCE(updated_at, created_at) DESC. Used by the project-detail UI to
//     render the "completed" section.
//   - any other value (or unset) → default behaviour: only pending /
//     in_progress tasks. Preserves the prior contract so existing GTD list
//     pages do not regress.
//
// Unknown status values are treated as the default rather than 400 so future
// clients passing experimental filters degrade gracefully; the only opt-in
// is the explicit `all` token.
func (h *GTDHandler) ListProjectTasks(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid project id"))
	}

	var (
		tasks    []db.Task
		queryErr error
	)
	if c.QueryParam("status") == statusAll {
		tasks, queryErr = h.store.TasksByProjectAllStatuses(c.Request().Context(), id)
	} else {
		tasks, queryErr = h.store.Tasks(c.Request().Context(), &id)
	}
	if queryErr != nil {
		c.Logger().Errorf("ListProjectTasks: %v", queryErr)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	if tasks == nil {
		tasks = []db.Task{} // list endpoints MUST return [] not null (a nil slice marshals to JSON null and breaks frontend .length)
	}
	return c.JSON(http.StatusOK, tasks)
}

type createTaskRequest struct {
	Title       string     `json:"title"`
	ProjectID   *uuid.UUID `json:"project_id"`
	Description string     `json:"description"`
	Assignee    string     `json:"assignee"`
	Priority    int32      `json:"priority"`
	DueDate     *time.Time `json:"due_date"`
	Kind        string     `json:"kind"`
	Context     string     `json:"context"`
	Importance  int16      `json:"importance"`
	BranchName  string     `json:"branch_name"`
	PRUrl       string     `json:"pr_url"`
}

// validateCreateTaskRequest validates the optional extra fields on createTaskRequest
// and returns a user-facing error message, or "" if valid. This extracts branches
// from CreateTask to keep its cyclomatic complexity within the configured limit.
func validateCreateTaskRequest(req *createTaskRequest) string {
	if req.Importance != 0 {
		if msg := validateImportance(req.Importance); msg != "" {
			return msg
		}
	}
	if req.BranchName != "" {
		if msg := validateBranchName(req.BranchName); msg != "" {
			return msg
		}
	}
	if req.PRUrl != "" && !githubPRURLRe.MatchString(req.PRUrl) {
		return errMsgInvalidPRURL
	}
	return ""
}

// buildCreateTaskParams constructs gtd.CreateTaskParams from a validated request.
func buildCreateTaskParams(req *createTaskRequest, kind string) gtd.CreateTaskParams {
	p := gtd.CreateTaskParams{
		Title:       req.Title,
		ProjectID:   req.ProjectID,
		Description: req.Description,
		Assignee:    req.Assignee,
		Priority:    req.Priority,
		DueDate:     req.DueDate,
		Kind:        kind,
		Context:     req.Context,
	}
	if req.Importance != 0 {
		imp := req.Importance
		p.Importance = &imp
	}
	if req.BranchName != "" {
		bn := req.BranchName
		p.BranchName = &bn
	}
	if req.PRUrl != "" {
		pru := req.PRUrl
		p.PRUrl = &pru
	}
	return p
}

// CreateTask inserts a new task.
func (h *GTDHandler) CreateTask(c echo.Context) error {
	var req createTaskRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if req.Title == "" {
		return c.JSON(http.StatusBadRequest, errResp("title is required"))
	}

	kind := req.Kind
	if kind == "" {
		kind = "general"
	}
	if !validator.IsValidKind(kind) {
		return c.JSON(http.StatusBadRequest, errResp("kind must be one of: general, fix-pr, feature, refactor, research, chore"))
	}
	if msg := validateCreateTaskRequest(&req); msg != "" {
		return c.JSON(http.StatusBadRequest, errResp(msg))
	}

	// Vagueness and kind-field checks — warn-by-default, strict on opt-in.
	allWarnings := validator.CheckTaskInput(req.Description, kind)
	if len(allWarnings) > 0 && validator.StrictModeEnabled() {
		return c.JSON(http.StatusBadRequest, map[string]any{
			"error":    "vagueness check failed",
			"warnings": allWarnings,
		})
	}

	task, err := h.store.CreateTask(c.Request().Context(), buildCreateTaskParams(&req, kind))
	if err != nil {
		if errors.Is(err, gtd.ErrInvalidAssignee) {
			return c.JSON(http.StatusBadRequest, errResp(err.Error()))
		}
		// Static text: the caller's project_id is not echoed, and a missing
		// project reads the same as another workspace's.
		// [F1203-69] map the create-side project guard
		if errors.Is(err, gtd.ErrProjectNotFound) {
			return c.JSON(http.StatusBadRequest, errResp("project not found"))
		}
		c.Logger().Errorf("CreateTask: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}

	if len(allWarnings) > 0 {
		warningsJSON, _ := json.Marshal(allWarnings)
		c.Response().Header().Set("X-Vagueness-Warnings", string(warningsJSON))
	}
	return c.JSON(http.StatusCreated, task)
}

type updateGoalRequest struct {
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Area        string  `json:"area"`
	Status      string  `json:"status"`
	DueDate     *string `json:"due_date"`
}

// UpdateGoal handles PATCH /api/goals/:id — full update of a goal's mutable fields.
func (h *GTDHandler) UpdateGoal(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid goal id"))
	}

	var req updateGoalRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if strings.TrimSpace(req.Title) == "" {
		return c.JSON(http.StatusBadRequest, errResp("title is required"))
	}

	var dueDate *time.Time
	if req.DueDate != nil {
		t, parseErr := time.Parse(time.RFC3339, *req.DueDate)
		if parseErr != nil {
			return c.JSON(http.StatusBadRequest, errResp("due_date must be RFC3339"))
		}
		dueDate = &t
	}

	status := gtd.GoalStatus(req.Status)
	if status == "" {
		status = gtd.GoalStatusActive
	}
	if !status.IsValid() {
		return c.JSON(http.StatusBadRequest, errResp("invalid status value"))
	}

	goal, err := h.store.UpdateGoal(c.Request().Context(), id, gtd.UpdateGoalParams{
		Title:       strings.TrimSpace(req.Title),
		Description: req.Description,
		Area:        req.Area,
		Status:      status,
		DueDate:     dueDate,
	})
	if err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp(errGoalNotFoundText))
		}
		c.Logger().Errorf("UpdateGoal: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, goal)
}

type updateProjectRequest struct {
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Area        string     `json:"area"`
	Priority    int32      `json:"priority"`
	Status      string     `json:"status"`
	GoalID      *uuid.UUID `json:"goal_id"`
	RepoName    *string    `json:"repo_name"` // nil → preserve; empty string → clear to NULL
}

// UpdateProject handles PATCH /api/projects/:id — full update of a project's mutable fields.
func (h *GTDHandler) UpdateProject(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid project id"))
	}

	var req updateProjectRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if strings.TrimSpace(req.Title) == "" {
		return c.JSON(http.StatusBadRequest, errResp("title is required"))
	}
	if msg := validateUpdateProjectLengths(req.Title, req.Description); msg != "" {
		return c.JSON(http.StatusBadRequest, errResp(msg))
	}

	status := gtd.ProjectStatus(req.Status)
	if status == "" {
		status = gtd.ProjectStatusActive
	}
	if !status.IsValid() {
		return c.JSON(http.StatusBadRequest, errResp("invalid status value"))
	}
	if req.Priority != 0 && (req.Priority < 1 || req.Priority > 5) {
		return c.JSON(http.StatusBadRequest, errResp("priority must be between 1 and 5"))
	}
	if req.RepoName != nil && !validator.IsValidRepoName(*req.RepoName) {
		return c.JSON(http.StatusBadRequest, errResp(validator.RepoNameMessage))
	}

	project, err := h.store.UpdateProject(c.Request().Context(), id, gtd.UpdateProjectParams{
		Title:       strings.TrimSpace(req.Title),
		Description: req.Description,
		Area:        req.Area,
		Priority:    req.Priority,
		Status:      status,
		GoalID:      req.GoalID,
		RepoName:    req.RepoName,
	})
	if err != nil {
		return updateProjectError(c, err)
	}
	return c.JSON(http.StatusOK, project)
}

// updateProjectError maps a store error of UpdateProject to its response.
func updateProjectError(c echo.Context, err error) error {
	switch {
	case errors.Is(err, gtd.ErrNotFound):
		return c.JSON(http.StatusNotFound, errResp("project not found"))
	case errors.Is(err, gtd.ErrGoalNotFound): // [F1224-156]
		return c.JSON(http.StatusBadRequest, errResp(errGoalNotFoundText))
	case errors.Is(err, gtd.ErrInvalidRepoName):
		return c.JSON(http.StatusBadRequest, errResp(err.Error()))
	}
	c.Logger().Errorf("UpdateProject: %v", err)
	return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
}

type updateTaskRequest struct {
	Title       *string    `json:"title"`
	Description *string    `json:"description"`
	Priority    *int32     `json:"priority"`
	Importance  *int16     `json:"importance"`
	Assignee    *string    `json:"assignee"`
	DueDate     *time.Time `json:"due_date"`
	Context     *string    `json:"context"`
	Status      *string    `json:"status"`
	Kind        *string    `json:"kind"`        // nil → preserve; must be a validator.ValidTaskKinds value when present (GTD-c282cc04)
	BranchName  *string    `json:"branch_name"` // nil → preserve; empty string → clear to NULL
	PRUrl       *string    `json:"pr_url"`      // nil → preserve; empty string → clear to NULL
}

// updateTaskRequestIsEmpty returns true when all patch fields are nil (nothing to update).
func updateTaskRequestIsEmpty(req *updateTaskRequest) bool {
	return req.Title == nil && req.Description == nil && req.Priority == nil &&
		req.Importance == nil && req.Assignee == nil && req.DueDate == nil &&
		req.Context == nil && req.Status == nil && req.Kind == nil &&
		req.BranchName == nil && req.PRUrl == nil
}

// validateUpdateTaskGitFields validates the branch_name/pr_url pair used for
// git-integration bookkeeping (migration 000047). Extracted verbatim out of
// validateUpdateTaskFields to keep that function under the gocyclo budget;
// the branching logic is unchanged.
func validateUpdateTaskGitFields(req *updateTaskRequest) string {
	if req.BranchName != nil {
		if msg := validateBranchName(*req.BranchName); msg != "" {
			return msg
		}
	}
	if req.PRUrl != nil && *req.PRUrl != "" && !githubPRURLRe.MatchString(*req.PRUrl) {
		return errMsgInvalidPRURL
	}
	return ""
}

// validateUpdateTaskFields validates individual field values in the request,
// assuming the at-least-one-field check has already passed.
func validateUpdateTaskFields(req *updateTaskRequest) string {
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return "title must not be empty"
	}
	if req.Priority != nil {
		if msg := validatePriority(*req.Priority); msg != "" {
			return msg
		}
	}
	if req.Importance != nil {
		if msg := validateImportance(*req.Importance); msg != "" {
			return msg
		}
	}
	if req.Status != nil {
		if msg := validateTaskStatus(*req.Status); msg != "" {
			return msg
		}
	}
	if req.Kind != nil && !validator.IsValidKind(*req.Kind) {
		return "kind must be one of: general, fix-pr, feature, refactor, research, chore"
	}
	return validateUpdateTaskGitFields(req)
}

// validateUpdateTaskRequest validates the update request and returns a user-facing
// error message, or "" if valid.
func validateUpdateTaskRequest(req *updateTaskRequest) string {
	if updateTaskRequestIsEmpty(req) {
		return "at least one field is required"
	}
	return validateUpdateTaskFields(req)
}

// updateTaskParamsFromRequest converts a validated updateTaskRequest to gtd.UpdateTaskParams,
// normalizing fields such as trimming title whitespace.
func updateTaskParamsFromRequest(req *updateTaskRequest) gtd.UpdateTaskParams {
	var title *string
	if req.Title != nil {
		trimmed := strings.TrimSpace(*req.Title)
		title = &trimmed
	}
	return gtd.UpdateTaskParams{
		Title:       title,
		Description: req.Description,
		Priority:    req.Priority,
		Importance:  req.Importance,
		Assignee:    req.Assignee,
		DueDate:     req.DueDate,
		Context:     req.Context,
		Status:      req.Status,
		Kind:        req.Kind,
		BranchName:  req.BranchName,
		PRUrl:       req.PRUrl,
	}
}

// listTasksStatusEnum is the accepted vocabulary for GET /api/tasks's status
// query param, mirroring the list_tasks MCP tool's mcp.Enum(...) constraint
// (internal/mcp/tools_gtd.go registerGTDTools) so the HTTP and MCP surfaces
// enforce the identical status contract. "" (param absent) is included so the
// zero value of c.QueryParam("status") maps to the historical default
// (pending + in_progress) instead of falling into the "unknown value" branch.
var listTasksStatusEnum = map[string]bool{
	"":                               true,
	"active":                         true,
	statusAll:                        true,
	string(gtd.TaskStatusPending):    true,
	string(gtd.TaskStatusInProgress): true,
	string(gtd.TaskStatusCompleted):  true,
	string(gtd.TaskStatusCancelled):  true,
}

// listTasksMaxRows caps the row count TasksFiltered's LIMIT clause requests
// for GET /api/tasks. TaskFilter.Limit=0 would translate to a literal
// `LIMIT 0` in both backends' SQL (zero rows), not "unbounded" — this mirrors
// the 10000 cap gtd.Store.TasksForTimeline (and its SQLite twin) already use
// for "no real limit, but the SQL LIMIT clause still needs a positive value"
// personal-scale queries, rather than inventing a new magic number.
const listTasksMaxRows = 10000

// ListTasks returns tasks filtered by the status query param (default:
// pending/in_progress, same as the historical contract), optionally further
// filtered by branch_name or pr_url query parameters. The branch/pr_url
// filter is applied Go-side after fetching (personal-scale, low row count).
//
// Query params:
//
//   - status unset or "active" → pending + in_progress (unchanged default;
//     existing callers that don't pass status see byte-identical results).
//   - status=all → every status, so completed/cancelled tasks are included.
//     Mirrors the ?status=all contract already used by
//     GET /api/projects/:id/tasks and the list_tasks MCP tool.
//   - status=pending|in_progress|completed|cancelled → exact match.
//   - any other value → 400 (previously silently ignored, which is the bug
//     this fixes: a caller passing an unrecognised status believed it was
//     filtering when the server silently returned the unfiltered default).
func (h *GTDHandler) ListTasks(c echo.Context) error {
	status := c.QueryParam("status")
	if !listTasksStatusEnum[status] {
		return c.JSON(http.StatusBadRequest, errResp(
			"status must be one of: active, all, pending, in_progress, completed, cancelled",
		))
	}

	tasks, err := h.store.TasksFiltered(c.Request().Context(), gtd.TaskFilter{
		Status: status,
		Limit:  listTasksMaxRows,
	})
	if err != nil {
		c.Logger().Errorf("ListTasks: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	if tasks == nil {
		tasks = []db.Task{} // list endpoints MUST return [] not null (a nil slice marshals to JSON null and breaks frontend .length)
	}

	branchFilter := c.QueryParam("branch")
	prURLFilter := c.QueryParam("pr_url")

	if branchFilter == "" && prURLFilter == "" {
		return c.JSON(http.StatusOK, tasks)
	}

	// Apply Go-side filtering for new columns.
	filtered := tasks[:0]
	for _, t := range tasks {
		if branchFilter != "" && (!t.BranchName.Valid || t.BranchName.String != branchFilter) {
			continue
		}
		if prURLFilter != "" && (!t.PRUrl.Valid || t.PRUrl.String != prURLFilter) {
			continue
		}
		filtered = append(filtered, t)
	}
	return c.JSON(http.StatusOK, filtered)
}

// UpdateTask handles PATCH /api/tasks/:id — partial update of a task's mutable fields.
// At least one field must be provided. status="completed" is rejected (use CompleteTask).
func (h *GTDHandler) UpdateTask(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid task id"))
	}

	var req updateTaskRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}

	if msg := validateUpdateTaskRequest(&req); msg != "" {
		return c.JSON(http.StatusBadRequest, errResp(msg))
	}

	task, err := h.store.UpdateTask(c.Request().Context(), id, updateTaskParamsFromRequest(&req))
	if err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp("task not found"))
		}
		if errors.Is(err, gtd.ErrInvalidAssignee) || errors.Is(err, gtd.ErrAssigneeRequiredForInProgress) {
			return c.JSON(http.StatusBadRequest, errResp(err.Error()))
		}
		c.Logger().Errorf("UpdateTask: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, task)
}

type completeTaskRequest struct {
	Artifact *string `json:"artifact"`
}

// CompleteTask marks a task as completed.
// If the artifact is a GitHub PR URL or a 40-hex commit SHA, the corresponding
// task fields (pr_url / commit_shas) are updated as a side-effect so the HTTP
// path stays in parity with the MCP complete_task tool.
// SECURITY: only the string is stored — no HTTP fetch is made.
func (h *GTDHandler) CompleteTask(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid task id"))
	}

	var req completeTaskRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}

	task, err := h.store.CompleteTask(c.Request().Context(), id, req.Artifact)
	if err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp("task not found"))
		}
		c.Logger().Errorf("CompleteTask: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}

	if req.Artifact != nil && *req.Artifact != "" {
		if updated := gtd.ApplyArtifactSideEffects(c.Request().Context(), h.store, id, task, *req.Artifact); updated != nil {
			task = updated
		}
	}

	return c.JSON(http.StatusOK, task)
}
