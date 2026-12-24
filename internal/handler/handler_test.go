package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/labstack/echo/v4"
)

// ---- fake store implementations ----

type fakeGTDStore struct {
	goals          []db.Goal
	projects       []db.Project
	tasks          []db.Task
	allStatusTasks []db.Task
	allStatusCalls int
	tasksCalls     int
	// filteredCalls/capturedFilter back TasksFiltered (GET /api/tasks's
	// ?status= query param, GTD-fix ListTasks). capturedFilter records the
	// last gtd.TaskFilter passed in, so tests can assert the handler actually
	// forwarded the parsed status rather than merely returning 200.
	filteredCalls  int
	capturedFilter *gtd.TaskFilter
	// projectsFilteredCalls/capturedProjectsStatus back ProjectsFiltered
	// (GET /api/projects's ?status= query param, ListProjects). Mirrors the
	// filteredCalls/capturedFilter pair above for tasks.
	projectsFilteredCalls    int
	capturedProjectsStatus   *string
	createdGoal              *db.Goal
	createdProj              *db.Project
	createdTask              *db.Task
	capturedTaskParams       *gtd.CreateTaskParams
	updatedTask              *db.Task
	updatedProj              *db.Project
	updatedGoal              *db.Goal
	completed                *db.Task
	completed_               int64
	total_                   int64
	err                      error
	beginTaskCalls           int
	capturedUpdateTaskParams *gtd.UpdateTaskParams
	beginTaskResult          *db.Task
	// pullForwardTasks/pullForwardErr are separate from the shared err field
	// above so tests can exercise the PullForwardTasks error path without
	// also breaking ActiveGoals/ListActiveProjects, which the handler calls
	// first in GetTodayContext.
	pullForwardTasks []db.Task
	pullForwardErr   error
}

func (f *fakeGTDStore) ActiveGoals(_ context.Context) ([]db.Goal, error) {
	return f.goals, f.err
}

func (f *fakeGTDStore) ListActiveProjects(_ context.Context) ([]db.Project, error) {
	return f.projects, f.err
}

func (f *fakeGTDStore) ProjectsFiltered(_ context.Context, status string) ([]db.Project, error) {
	f.projectsFilteredCalls++
	f.capturedProjectsStatus = &status
	return f.projects, f.err
}

func (f *fakeGTDStore) GetProjectByID(_ context.Context, id uuid.UUID) (*db.Project, error) {
	if f.err != nil {
		return nil, f.err
	}
	for i := range f.projects {
		if f.projects[i].ID == id {
			return &f.projects[i], nil
		}
	}
	return nil, gtd.ErrNotFound
}

func (f *fakeGTDStore) CreateGoal(_ context.Context, _ gtd.CreateGoalParams) (*db.Goal, error) {
	return f.createdGoal, f.err
}

func (f *fakeGTDStore) CreateProject(_ context.Context, _ gtd.CreateProjectParams) (*db.Project, error) {
	return f.createdProj, f.err
}

func (f *fakeGTDStore) Tasks(_ context.Context, _ *uuid.UUID) ([]db.Task, error) {
	f.tasksCalls++
	return f.tasks, f.err
}

func (f *fakeGTDStore) TasksByProjectAllStatuses(_ context.Context, _ uuid.UUID) ([]db.Task, error) {
	f.allStatusCalls++
	return f.allStatusTasks, f.err
}

func (f *fakeGTDStore) TasksFiltered(_ context.Context, filter gtd.TaskFilter) ([]db.Task, error) {
	f.filteredCalls++
	f.capturedFilter = &filter
	return f.tasks, f.err
}

func (f *fakeGTDStore) PullForwardTasks(_ context.Context, _ time.Time) ([]db.Task, error) {
	return f.pullForwardTasks, f.pullForwardErr
}

func (f *fakeGTDStore) CreateTask(_ context.Context, p gtd.CreateTaskParams) (*db.Task, error) {
	f.capturedTaskParams = &p
	return f.createdTask, f.err
}

func (f *fakeGTDStore) CompleteTask(_ context.Context, _ uuid.UUID, _ *string) (*db.Task, error) {
	return f.completed, f.err
}

func (f *fakeGTDStore) UpdateTaskStatus(_ context.Context, _ uuid.UUID, _ gtd.TaskStatus) (*db.Task, error) {
	return f.updatedTask, f.err
}

func (f *fakeGTDStore) UpdateTask(_ context.Context, _ uuid.UUID, p gtd.UpdateTaskParams) (*db.Task, error) {
	f.capturedUpdateTaskParams = &p
	return f.updatedTask, f.err
}

func (f *fakeGTDStore) UpdateProjectStatus(_ context.Context, _ uuid.UUID, _ gtd.ProjectStatus) (*db.Project, error) {
	return f.updatedProj, f.err
}

func (f *fakeGTDStore) UpdateGoal(_ context.Context, _ uuid.UUID, _ gtd.UpdateGoalParams) (*db.Goal, error) {
	return f.updatedGoal, f.err
}

func (f *fakeGTDStore) UpdateProject(_ context.Context, _ uuid.UUID, _ gtd.UpdateProjectParams) (*db.Project, error) {
	return f.updatedProj, f.err
}

func (f *fakeGTDStore) WeeklyProgress(_ context.Context) (int64, int64, error) {
	return f.completed_, f.total_, f.err
}

func (f *fakeGTDStore) WorkspaceID() pgtype.UUID {
	return pgtype.UUID{}
}

func (f *fakeGTDStore) AddChecklistItem(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ gtd.ChecklistItem) ([]gtd.ChecklistItem, error) {
	return nil, f.err
}

func (f *fakeGTDStore) UpdateChecklistItem(
	_ context.Context, _ uuid.UUID, _ uuid.UUID, _ uuid.UUID, _ gtd.UpdateChecklistItemParams,
) ([]gtd.ChecklistItem, error) {
	return nil, f.err
}

func (f *fakeGTDStore) DeleteChecklistItem(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ uuid.UUID) error {
	return f.err
}

func (f *fakeGTDStore) BeginTask(_ context.Context, _ uuid.UUID) (*db.Task, error) {
	f.beginTaskCalls++
	if f.beginTaskResult != nil {
		return f.beginTaskResult, f.err
	}
	return f.updatedTask, f.err
}

func (f *fakeGTDStore) GetTaskByID(_ context.Context, _ uuid.UUID) (*db.Task, error) {
	return f.updatedTask, f.err
}

func (f *fakeGTDStore) DeleteGoal(_ context.Context, _ uuid.UUID, _ string) error { return f.err }

func (f *fakeGTDStore) DeleteProjectExpecting(_ context.Context, _ uuid.UUID, _, _ string) (int, error) {
	return 0, f.err
}

func (f *fakeGTDStore) DeleteTask(_ context.Context, _ uuid.UUID, _ string) error { return f.err }

type fakeSessionStore struct {
	handoff   *db.SessionHandoff
	setResult *db.SessionHandoff
	err       error
}

func (f *fakeSessionStore) LatestHandoff(_ context.Context) (*db.SessionHandoff, error) {
	return f.handoff, f.err
}

func (f *fakeSessionStore) SetHandoff(_ context.Context, _ session.HandoffParams) (*db.SessionHandoff, error) {
	return f.setResult, f.err
}

func (f *fakeSessionStore) UpdateEmbeddingByID(_ context.Context, _ uuid.UUID, _ []byte, _ string, _ int) error {
	return nil
}

type fakeWorkspaceStore struct {
	repos     []db.Repo
	repo      *db.Repo
	err       error
	model     string
	upsertErr error
	gotModel  string
}

func (f *fakeWorkspaceStore) ActiveRepos(_ context.Context) ([]db.Repo, error) {
	return f.repos, f.err
}

func (f *fakeWorkspaceStore) UpsertRepo(_ context.Context, _ workspace.UpsertRepoParams) (*db.Repo, error) {
	return f.repo, f.err
}

func (f *fakeWorkspaceStore) GetModelPreference(_ context.Context) (string, error) {
	return f.model, f.err
}

func (f *fakeWorkspaceStore) UpsertModelPreference(_ context.Context, model string) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.gotModel = model
	return nil
}

type fakeDecisionStore struct {
	list []db.Decision
	item *db.Decision
	err  error
}

// [F1003-11] All dropped in favor of List — mirrors handler.decisionStore's
// interface change (decision_handler.go's doc comment).
func (f *fakeDecisionStore) List(_ context.Context, _ decision.ListParams) ([]db.Decision, error) {
	return f.list, f.err
}

func (f *fakeDecisionStore) ByRepo(_ context.Context, _ string, _, _ int32) ([]db.Decision, error) {
	return f.list, f.err
}

func (f *fakeDecisionStore) ByProject(_ context.Context, _ uuid.UUID, _, _ int32) ([]db.Decision, error) {
	return f.list, f.err
}

func (f *fakeDecisionStore) Log(_ context.Context, _ decision.LogParams) (*db.Decision, error) {
	return f.item, f.err
}

// ---- helpers ----

func newEcho() *echo.Echo {
	return echo.New()
}

func performRequest(e *echo.Echo, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// ---- GTD handler tests ----

func TestGTDHandler_ListGoals(t *testing.T) {
	goalID := uuid.New()
	cases := []struct {
		name     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "returns active goals",
			store:    &fakeGTDStore{goals: []db.Goal{{ID: goalID, Title: "Finish MVP"}}},
			wantCode: http.StatusOK,
		},
		{
			name:     "store error → 500",
			store:    &fakeGTDStore{err: errors.New("db down")},
			wantCode: http.StatusInternalServerError,
		},
		{
			name:     "empty list → 200 with empty array",
			store:    &fakeGTDStore{goals: []db.Goal{}},
			wantCode: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.GET("/api/goals", h.ListGoals)
			rec := performRequest(e, http.MethodGet, "/api/goals", "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// TestGTDHandler_ListGoals_NilSliceReturnsEmptyArrayNotNull covers the
// nil-guard added for GTD c282cc04 item #3. A nil goals slice (the
// fakeGTDStore zero value — distinct from the pre-existing "empty list"
// case above which explicitly seeds []db.Goal{}) must still serialize as
// "[]", never "null" — asserted on the raw body string since json decode of
// "null" into a slice looks identical to json decode of "[]".
func TestGTDHandler_ListGoals_NilSliceReturnsEmptyArrayNotNull(t *testing.T) {
	e := newEcho()
	h := handler.NewGTDHandler(&fakeGTDStore{}) // goals field left nil
	e.GET("/api/goals", h.ListGoals)
	rec := performRequest(e, http.MethodGet, "/api/goals", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Errorf("raw body = %q, want exactly %q", got, "[]")
	}
}

// TestGTDHandler_ListProjects verifies that ListProjects returns [] (not
// null) when the store returns a nil slice, propagates store errors as 500,
// and — GTD-fix gtd-list-api-filters — reads the status query param instead
// of always calling ListActiveProjects: valid values are forwarded verbatim
// to ProjectsFiltered (asserted via capturedProjectsStatus), unset preserves
// the historical active-only default, and unrecognised values are rejected
// with 400 (previously there was no filter capability at all, so a bad value
// silently returned the unfiltered active set — the bug this fixes: a
// completed project like wbt-core-mvp was permanently invisible via this
// endpoint no matter what a caller passed).
func TestGTDHandler_ListProjects(t *testing.T) {
	projID := uuid.New()
	cases := []struct {
		name                  string
		query                 string
		store                 *fakeGTDStore
		wantCode              int
		wantExactBody         string
		wantProjFilteredCalls int    // -1 = don't check
		wantProjStatusFwd     string // asserted against capturedProjectsStatus; only checked when wantProjFilteredCalls > 0
	}{
		{
			name:                  "returns active projects",
			query:                 "",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "",
		},
		{
			name:                  "store error → 500",
			query:                 "",
			store:                 &fakeGTDStore{err: errors.New("db down")},
			wantCode:              http.StatusInternalServerError,
			wantProjFilteredCalls: 1,
		},
		{
			name:                  "empty list → 200 with empty array",
			query:                 "",
			store:                 &fakeGTDStore{projects: []db.Project{}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
		},
		{
			name:                  "status=active → forwarded, 200",
			query:                 "?status=active",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "active",
		},
		{
			// Core regression case: previously ListProjects always called
			// ListActiveProjects regardless of query, so a completed project
			// (e.g. wbt-core-mvp) never reached the caller through any query.
			name:                  "status=all → forwarded to ProjectsFiltered (opts into every status)",
			query:                 "?status=all",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "all",
		},
		{
			name:                  "status=completed → exact match forwarded",
			query:                 "?status=completed",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "completed",
		},
		{
			// archived is a real gtd.ProjectStatus value confirmed present in
			// production (1 row measured directly against the DB), not just
			// the active/completed pair the original ticket mentioned — the
			// whitelist MUST include it or a real status becomes "invalid".
			name:                  "status=archived → exact match forwarded",
			query:                 "?status=archived",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "archived",
		},
		{
			name:                  "status=on_hold → exact match forwarded",
			query:                 "?status=on_hold",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "on_hold",
		},
		{
			// Closes the empty-list-contract gap on the filtered branch
			// itself (same class of case the review round added to
			// TestGTDHandler_ListTasks): a status filter that legitimately
			// matches zero rows must still hit the nil-guard, not just the
			// unfiltered default branch.
			name:                  "status=archived + nil result → [] (filtered branch honours empty-list contract)",
			query:                 "?status=archived",
			store:                 &fakeGTDStore{},
			wantCode:              http.StatusOK,
			wantExactBody:         "[]",
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "archived",
		},
		{
			// Unrecognised status MUST fail loudly (400), matching ListTasks'
			// contract, not silently fall back to active-only.
			name:                  "status=bogus → 400, store never called",
			query:                 "?status=bogus",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusBadRequest,
			wantProjFilteredCalls: 0,
		},
		{
			// Enum membership is case-sensitive, matching ListTasks' contract.
			name:                  "status=Active (wrong case) → 400",
			query:                 "?status=Active",
			store:                 &fakeGTDStore{},
			wantCode:              http.StatusBadRequest,
			wantProjFilteredCalls: 0,
		},
		{
			name:                  "status= (empty value) → treated as unset default",
			query:                 "?status=",
			store:                 &fakeGTDStore{projects: []db.Project{{ID: projID, Title: "Ship it"}}},
			wantCode:              http.StatusOK,
			wantProjFilteredCalls: 1,
			wantProjStatusFwd:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.GET("/api/projects", h.ListProjects)
			rec := performRequest(e, http.MethodGet, "/api/projects"+tc.query, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantExactBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantExactBody {
					t.Errorf("body: got %q, want %q", got, tc.wantExactBody)
				}
			}
			if tc.store.projectsFilteredCalls != tc.wantProjFilteredCalls {
				t.Errorf("ProjectsFiltered calls: got %d, want %d", tc.store.projectsFilteredCalls, tc.wantProjFilteredCalls)
			}
			if tc.wantProjFilteredCalls > 0 {
				if tc.store.capturedProjectsStatus == nil {
					t.Fatal("capturedProjectsStatus is nil despite ProjectsFiltered being called")
				}
				if *tc.store.capturedProjectsStatus != tc.wantProjStatusFwd {
					t.Errorf("capturedProjectsStatus = %q, want %q", *tc.store.capturedProjectsStatus, tc.wantProjStatusFwd)
				}
			}
		})
	}
}

// TestGTDHandler_ListProjects_InvalidStatusMessage locks the exact 400 body
// for an unrecognised status value, matching ListTasks' error-message style.
func TestGTDHandler_ListProjects_InvalidStatusMessage(t *testing.T) {
	e := newEcho()
	h := handler.NewGTDHandler(&fakeGTDStore{})
	e.GET("/api/projects", h.ListProjects)
	rec := performRequest(e, http.MethodGet, "/api/projects?status=bogus", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal error body: %v", err)
	}
	want := "status must be one of: active, all, completed, archived, on_hold"
	if body["error"] != want {
		t.Errorf("error message = %q, want %q", body["error"], want)
	}
}

// TestGTDHandler_ListProjects_NilSliceReturnsEmptyArrayNotNull is the
// ListProjects counterpart to TestGTDHandler_ListGoals_NilSliceReturnsEmptyArrayNotNull.
func TestGTDHandler_ListProjects_NilSliceReturnsEmptyArrayNotNull(t *testing.T) {
	e := newEcho()
	h := handler.NewGTDHandler(&fakeGTDStore{}) // projects field left nil
	e.GET("/api/projects", h.ListProjects)
	rec := performRequest(e, http.MethodGet, "/api/projects", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
		t.Errorf("raw body = %q, want exactly %q", got, "[]")
	}
}

func TestGTDHandler_CreateGoal(t *testing.T) {
	newGoal := &db.Goal{ID: uuid.New(), Title: "Launch v1"}
	cases := []struct {
		name     string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			// area is now required at the HTTP boundary too (GTD c282cc04
			// item #2: validation sinks so MCP and HTTP get the same
			// guarantee — MCP's create_goal already required area via
			// requiredMsg). Body updated from the pre-existing
			// {"title":"Launch v1"} to include area so this happy-path case
			// still exercises 201, not the new 400.
			name:     "creates goal",
			body:     `{"title":"Launch v1","area":"work"}`,
			store:    &fakeGTDStore{createdGoal: newGoal},
			wantCode: http.StatusCreated,
		},
		{
			name:     "missing title → 400",
			body:     `{"area":"work"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			// New case for GTD c282cc04 item #2: area is required, mirroring
			// the MCP create_goal tool's existing requiredMsg("area", ...).
			name:     "missing area → 400",
			body:     `{"title":"Launch v1"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "blank area → 400",
			body:     `{"title":"Launch v1","area":"   "}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid JSON → 400",
			body:     `{invalid`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			body:     `{"title":"Launch v1","area":"work"}`,
			store:    &fakeGTDStore{err: errors.New("db write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.POST("/api/goals", h.CreateGoal)
			rec := performRequest(e, http.MethodPost, "/api/goals", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestGTDHandler_CreateTask(t *testing.T) {
	taskID := uuid.New()
	dueStr := "2026-12-31T00:00:00Z"
	dueTime, _ := time.Parse(time.RFC3339, dueStr)

	cases := []struct {
		name          string
		body          string
		store         *fakeGTDStore
		wantCode      int
		checkDueDate  bool
		expectDueDate bool
	}{
		{
			name:          "with due_date → persisted",
			body:          `{"title":"Ship E3","due_date":"` + dueStr + `"}`,
			store:         &fakeGTDStore{createdTask: &db.Task{ID: taskID, Title: "Ship E3"}},
			wantCode:      http.StatusCreated,
			checkDueDate:  true,
			expectDueDate: true,
		},
		{
			name:          "without due_date → nil",
			body:          `{"title":"Ship E3"}`,
			store:         &fakeGTDStore{createdTask: &db.Task{ID: taskID, Title: "Ship E3"}},
			wantCode:      http.StatusCreated,
			checkDueDate:  true,
			expectDueDate: false,
		},
		{
			name:     "invalid due_date format → 400",
			body:     `{"title":"Ship E3","due_date":"not-a-date"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing title → 400",
			body:     `{"due_date":"` + dueStr + `"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			body:     `{"title":"Ship E3"}`,
			store:    &fakeGTDStore{err: errors.New("db write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.POST("/api/tasks", h.CreateTask)
			rec := performRequest(e, http.MethodPost, "/api/tasks", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.checkDueDate && rec.Code == http.StatusCreated {
				if tc.expectDueDate {
					if tc.store.capturedTaskParams == nil || tc.store.capturedTaskParams.DueDate == nil {
						t.Error("expected DueDate to be propagated to store, got nil")
					} else if !tc.store.capturedTaskParams.DueDate.Equal(dueTime) {
						t.Errorf("DueDate mismatch: got %v, want %v", tc.store.capturedTaskParams.DueDate, dueTime)
					}
				} else {
					if tc.store.capturedTaskParams != nil && tc.store.capturedTaskParams.DueDate != nil {
						t.Errorf("expected DueDate to be nil, got %v", tc.store.capturedTaskParams.DueDate)
					}
				}
			}
		})
	}
}

// TestGTDHandler_CreateTask_Validation covers the vagueness/kind validation paths
// added in MCP-3 sprint. Split from TestGTDHandler_CreateTask to keep cyclomatic
// complexity below the gocyclo threshold.
func TestGTDHandler_CreateTask_Validation(t *testing.T) {
	taskID := uuid.New()

	cases := []struct {
		name              string
		body              string
		store             *fakeGTDStore
		wantCode          int
		strictEnv         bool
		wantWarningsSet   bool
		wantWarningsEmpty bool
	}{
		{
			name:     "invalid kind → 400",
			body:     `{"title":"Fix login","kind":"unknown-kind"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			// strict mode: vague description blocks the request with 400
			name:      "strict mode + vague description → 400",
			body:      `{"title":"Fix login","description":"TBD","kind":"general"}`,
			store:     &fakeGTDStore{createdTask: &db.Task{ID: taskID, Title: "Fix login"}},
			wantCode:  http.StatusBadRequest,
			strictEnv: true,
		},
		{
			// warn mode (default): vague description proceeds with X-Vagueness-Warnings header
			name:            "warn mode + vague description → 201 with warnings header",
			body:            `{"title":"Fix login","description":"TBD","kind":"general"}`,
			store:           &fakeGTDStore{createdTask: &db.Task{ID: taskID, Title: "Fix login"}},
			wantCode:        http.StatusCreated,
			wantWarningsSet: true,
		},
		{
			// chore kind bypasses all vagueness checks even when strict mode is active
			name:              "chore + TBD description → 201 (bypass)",
			body:              `{"title":"Cleanup temp files","description":"TBD","kind":"chore"}`,
			store:             &fakeGTDStore{createdTask: &db.Task{ID: taskID, Title: "Cleanup temp files"}},
			wantCode:          http.StatusCreated,
			strictEnv:         true,
			wantWarningsEmpty: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.strictEnv {
				t.Setenv("WBT_STRICT_VAGUENESS", "true")
			}
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.POST("/api/tasks", h.CreateTask)
			rec := performRequest(e, http.MethodPost, "/api/tasks", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			hdr := rec.Header().Get("X-Vagueness-Warnings")
			if tc.wantWarningsSet && hdr == "" {
				t.Error("expected X-Vagueness-Warnings header to be set, got empty")
			}
			if tc.wantWarningsEmpty && hdr != "" {
				t.Errorf("expected no X-Vagueness-Warnings header, got: %s", hdr)
			}
		})
	}
}

// TestGTDHandler_CreateTask_AssigneeErrorMapping verifies the p6-7 HTTP
// error-mapping change: gtd.ErrInvalidAssignee (returned by the domain-layer
// gate now embedded in CreateTask on both backends) surfaces as 400, not the
// generic 500 every other store error maps to. The fake store here stands in
// for the real Store/GTDStore — the domain-layer gate itself is covered by
// TestStore_CreateTask_InvalidAssignee_PG / TestGTDStore_CreateTask_InvalidAssignee_SQLite.
func TestGTDHandler_CreateTask_AssigneeErrorMapping(t *testing.T) {
	cases := []struct {
		name     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "invalid assignee → 400",
			store:    &fakeGTDStore{err: fmt.Errorf("creating task %q: %w", "x", gtd.ErrInvalidAssignee)},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "unrelated store error still → 500",
			store:    &fakeGTDStore{err: errors.New("db write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.POST("/api/tasks", h.CreateTask)
			rec := performRequest(e, http.MethodPost, "/api/tasks", `{"title":"x","assignee":"gemini"}`)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestGTDHandler_CreateProject(t *testing.T) {
	newProj := &db.Project{ID: uuid.New(), Name: "wayneblacktea", Title: "Personal OS"}
	cases := []struct {
		name     string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "creates project",
			body:     `{"name":"wayneblacktea","title":"Personal OS"}`,
			store:    &fakeGTDStore{createdProj: newProj},
			wantCode: http.StatusCreated,
		},
		{
			name:     "missing name → 400",
			body:     `{"title":"Personal OS"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing title → 400",
			body:     `{"name":"wayneblacktea"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "conflict → 409",
			body:     `{"name":"dup","title":"Dup"}`,
			store:    &fakeGTDStore{err: gtd.ErrConflict},
			wantCode: http.StatusConflict,
		},
		// repo_name validation (GTD c282cc04 item #2: validation sinks so
		// HTTP gets the same guarantee create_project's MCP tool already had).
		{
			name:     "invalid repo_name → 400",
			body:     `{"name":"wayneblacktea","title":"Personal OS","repo_name":"bad repo name!"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "valid repo_name → 201",
			body:     `{"name":"wayneblacktea","title":"Personal OS","repo_name":"wayneblacktea"}`,
			store:    &fakeGTDStore{createdProj: newProj},
			wantCode: http.StatusCreated,
		},
		{
			// store-level ErrInvalidRepoName backstop mapped to 400, not the
			// generic 500 every other store error maps to.
			name:     "store rejects repo_name → 400",
			body:     `{"name":"wayneblacktea","title":"Personal OS"}`,
			store:    &fakeGTDStore{err: gtd.ErrInvalidRepoName},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.POST("/api/projects", h.CreateProject)
			rec := performRequest(e, http.MethodPost, "/api/projects", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestGTDHandler_GetProject(t *testing.T) {
	id := uuid.New()
	proj := db.Project{ID: id, Name: "wayneblacktea", Title: "Personal OS"}
	cases := []struct {
		name     string
		paramID  string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "found",
			paramID:  id.String(),
			store:    &fakeGTDStore{projects: []db.Project{proj}},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid UUID → 400",
			paramID:  "not-a-uuid",
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "not in list → 404",
			paramID:  uuid.New().String(),
			store:    &fakeGTDStore{projects: []db.Project{proj}},
			wantCode: http.StatusNotFound,
		},
		{
			name:     "store error → 500",
			paramID:  id.String(),
			store:    &fakeGTDStore{err: errors.New("db")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.GET("/api/projects/:id", h.GetProject)
			rec := performRequest(e, http.MethodGet, "/api/projects/"+tc.paramID, "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestGTDHandler_UpdateGoal(t *testing.T) {
	id := uuid.New()
	updated := &db.Goal{ID: id, Title: "New Title", Status: "active"}
	cases := []struct {
		name     string
		paramID  string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "success — full update",
			paramID:  id.String(),
			body:     `{"title":"New Title","status":"active"}`,
			store:    &fakeGTDStore{updatedGoal: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "with due_date → 200",
			paramID:  id.String(),
			body:     `{"title":"Goal With Due","due_date":"2027-01-01T00:00:00Z"}`,
			store:    &fakeGTDStore{updatedGoal: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid UUID → 400",
			paramID:  "not-a-uuid",
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "empty title → 400",
			paramID:  id.String(),
			body:     `{"title":"  "}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing title → 400",
			paramID:  id.String(),
			body:     `{"area":"work"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid due_date format → 400",
			paramID:  id.String(),
			body:     `{"title":"T","due_date":"not-a-date"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "not found → 404",
			paramID:  id.String(),
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{err: gtd.ErrNotFound},
			wantCode: http.StatusNotFound,
		},
		{
			name:     "invalid status → 400",
			paramID:  id.String(),
			body:     `{"title":"T","status":"bogus"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			paramID:  id.String(),
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{err: errors.New("db down")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.PATCH("/api/goals/:id", h.UpdateGoal)
			rec := performRequest(e, http.MethodPatch, "/api/goals/"+tc.paramID, tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestGTDHandler_UpdateProject(t *testing.T) {
	id := uuid.New()
	goalID := uuid.New()
	updated := &db.Project{ID: id, Title: "New Title", Status: "active"}
	cases := []struct {
		name     string
		paramID  string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "success — full update",
			paramID:  id.String(),
			body:     `{"title":"New Title","status":"active","priority":2}`,
			store:    &fakeGTDStore{updatedProj: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "with goal_id → 200",
			paramID:  id.String(),
			body:     `{"title":"T","goal_id":"` + goalID.String() + `"}`,
			store:    &fakeGTDStore{updatedProj: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid UUID → 400",
			paramID:  "not-a-uuid",
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "empty title → 400",
			paramID:  id.String(),
			body:     `{"title":""}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing title → 400",
			paramID:  id.String(),
			body:     `{"area":"work"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "not found → 404",
			paramID:  id.String(),
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{err: gtd.ErrNotFound},
			wantCode: http.StatusNotFound,
		},
		{
			name:     "invalid status → 400",
			paramID:  id.String(),
			body:     `{"title":"T","status":"garbage"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid priority → 400",
			paramID:  id.String(),
			body:     `{"title":"T","priority":10}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			paramID:  id.String(),
			body:     `{"title":"Title"}`,
			store:    &fakeGTDStore{err: errors.New("db down")},
			wantCode: http.StatusInternalServerError,
		},
		// repo_name validation (GTD c282cc04 item #2).
		{
			name:     "invalid repo_name → 400",
			paramID:  id.String(),
			body:     `{"title":"T","repo_name":"bad repo name!"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "valid repo_name → 200",
			paramID:  id.String(),
			body:     `{"title":"T","repo_name":"wayneblacktea"}`,
			store:    &fakeGTDStore{updatedProj: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "explicit empty repo_name (clear) → 200",
			paramID:  id.String(),
			body:     `{"title":"T","repo_name":""}`,
			store:    &fakeGTDStore{updatedProj: updated},
			wantCode: http.StatusOK,
		},
		{
			// store-level ErrInvalidRepoName backstop mapped to 400.
			name:     "store rejects repo_name → 400",
			paramID:  id.String(),
			body:     `{"title":"T"}`,
			store:    &fakeGTDStore{err: gtd.ErrInvalidRepoName},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.PATCH("/api/projects/:id", h.UpdateProject)
			rec := performRequest(e, http.MethodPatch, "/api/projects/"+tc.paramID, tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// TestGTDHandler_ListProjectTasks verifies the ?status=all opt-in routes to
// TasksByProjectAllStatuses (so completed rows show up on the project-detail
// page) while every other input — including unset, empty, and unknown values
// — preserves the active-only default that GTD list pages depend on.
func TestGTDHandler_ListProjectTasks(t *testing.T) {
	projID := uuid.New()
	pendingTask := db.Task{ID: uuid.New(), Title: "open thing", Status: "pending"}
	completedTask := db.Task{ID: uuid.New(), Title: "shipped thing", Status: "completed"}

	cases := []struct {
		name             string
		paramID          string
		query            string
		store            *fakeGTDStore
		wantCode         int
		wantAllCalls     int
		wantActiveCalls  int
		wantBodyContains string // optional substring assertion against rec.Body
		wantExactBody    string // optional exact body assertion (after TrimSpace)
	}{
		{
			name:            "no status param → active-only path (existing contract)",
			paramID:         projID.String(),
			query:           "",
			store:           &fakeGTDStore{tasks: []db.Task{pendingTask}, allStatusTasks: []db.Task{pendingTask, completedTask}},
			wantCode:        http.StatusOK,
			wantActiveCalls: 1,
			// Completed task MUST NOT leak into the default response even though
			// the all-status fixture includes it — guards against accidental routing.
			wantBodyContains: "open thing",
		},
		{
			name:             "status=all → all-status path returns completed rows",
			paramID:          projID.String(),
			query:            "?status=all",
			store:            &fakeGTDStore{tasks: []db.Task{pendingTask}, allStatusTasks: []db.Task{pendingTask, completedTask}},
			wantCode:         http.StatusOK,
			wantAllCalls:     1,
			wantBodyContains: "shipped thing",
		},
		{
			name:            "status=active → unknown value routes to default (active-only)",
			paramID:         projID.String(),
			query:           "?status=active",
			store:           &fakeGTDStore{tasks: []db.Task{pendingTask}, allStatusTasks: []db.Task{pendingTask, completedTask}},
			wantCode:        http.StatusOK,
			wantActiveCalls: 1,
		},
		{
			name:     "invalid project UUID → 400 before either store call",
			paramID:  "not-a-uuid",
			query:    "?status=all",
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:            "store error on default path → 500",
			paramID:         projID.String(),
			query:           "",
			store:           &fakeGTDStore{err: errors.New("db down")},
			wantCode:        http.StatusInternalServerError,
			wantActiveCalls: 1,
		},
		{
			name:         "store error on all-status path → 500",
			paramID:      projID.String(),
			query:        "?status=all",
			store:        &fakeGTDStore{err: errors.New("db down")},
			wantCode:     http.StatusInternalServerError,
			wantAllCalls: 1,
		},
		{
			name:            "nil tasks → [] (active path)",
			paramID:         projID.String(),
			query:           "",
			store:           &fakeGTDStore{},
			wantCode:        http.StatusOK,
			wantActiveCalls: 1,
			wantExactBody:   "[]",
		},
		{
			name:          "nil tasks → [] (status=all path)",
			paramID:       projID.String(),
			query:         "?status=all",
			store:         &fakeGTDStore{},
			wantCode:      http.StatusOK,
			wantAllCalls:  1,
			wantExactBody: "[]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.GET("/api/projects/:id/tasks", h.ListProjectTasks)
			rec := performRequest(e, http.MethodGet, "/api/projects/"+tc.paramID+"/tasks"+tc.query, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.store.allStatusCalls != tc.wantAllCalls {
				t.Errorf("TasksByProjectAllStatuses calls: got %d, want %d", tc.store.allStatusCalls, tc.wantAllCalls)
			}
			if tc.store.tasksCalls != tc.wantActiveCalls {
				t.Errorf("Tasks calls: got %d, want %d", tc.store.tasksCalls, tc.wantActiveCalls)
			}
			if tc.wantBodyContains != "" && !strings.Contains(rec.Body.String(), tc.wantBodyContains) {
				t.Errorf("body missing %q: %s", tc.wantBodyContains, rec.Body.String())
			}
			if tc.wantExactBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantExactBody {
					t.Errorf("body: got %q, want %q", got, tc.wantExactBody)
				}
			}
		})
	}
}

// TestGTDHandler_ListTasks verifies that ListTasks returns [] (not null) when
// the store returns a nil slice, handles branch filtering, propagates store
// errors as 500, and — GTD-fix gtd-list-api-filters — reads the status query
// param instead of silently ignoring it: valid values are forwarded verbatim
// to TasksFiltered (asserted via capturedFilter), unset preserves the
// historical active-only default, and unrecognised values are rejected with
// 400 (previously silently ignored, returning the unfiltered default as if
// the filter had been applied — the bug this fixes).
func TestGTDHandler_ListTasks(t *testing.T) {
	task1 := db.Task{ID: uuid.New(), Title: "first task", Status: "pending"}

	cases := []struct {
		name              string
		query             string
		store             *fakeGTDStore
		wantCode          int
		wantExactBody     string
		wantFilteredCalls int    // -1 = don't check
		wantStatusFwd     string // asserted against capturedFilter.Status; only checked when wantFilteredCalls > 0
	}{
		{
			name:              "nil tasks → []",
			query:             "",
			store:             &fakeGTDStore{},
			wantCode:          http.StatusOK,
			wantExactBody:     "[]",
			wantFilteredCalls: 1,
			wantStatusFwd:     "",
		},
		{
			name:              "nil tasks + branch filter → []",
			query:             "?branch=feature/x",
			store:             &fakeGTDStore{},
			wantCode:          http.StatusOK,
			wantExactBody:     "[]",
			wantFilteredCalls: 1,
		},
		{
			name:              "store error → 500",
			query:             "",
			store:             &fakeGTDStore{err: errors.New("db down")},
			wantCode:          http.StatusInternalServerError,
			wantFilteredCalls: 1,
		},
		{
			name:              "tasks present → 200 with data",
			query:             "",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
		},
		{
			// Explicit "active" alias behaves identically to unset — both are
			// the historical pending+in_progress default.
			name:              "status=active → forwarded, 200",
			query:             "?status=active",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "active",
		},
		{
			// This is the core regression case: previously ListTasks always
			// called Tasks(ctx, nil) (active-only) regardless of status=all,
			// so completed/cancelled tasks never reached the caller.
			name:              "status=all → forwarded to TasksFiltered (opts into every status)",
			query:             "?status=all",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "all",
		},
		{
			name:              "status=pending → exact match forwarded",
			query:             "?status=pending",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "pending",
		},
		{
			name:              "status=in_progress → exact match forwarded",
			query:             "?status=in_progress",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "in_progress",
		},
		{
			name:              "status=completed → exact match forwarded",
			query:             "?status=completed",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "completed",
		},
		{
			// Closes the gap flagged in review: a status filter that legitimately
			// matches zero rows (store returns nil, same zero-value fakeGTDStore
			// as the "nil tasks → []" case above) MUST still hit the nil-guard on
			// the *filtered* branch, not just the unfiltered default branch —
			// same contract, second code path. See also
			// empty_list_contract_test.go's "ListTasks_status_all_filter" row for
			// the sibling assertion on the ?status=all variant.
			name:              "status=cancelled + nil result → [] (filtered branch honours empty-list contract)",
			query:             "?status=cancelled",
			store:             &fakeGTDStore{},
			wantCode:          http.StatusOK,
			wantExactBody:     "[]",
			wantFilteredCalls: 1,
			wantStatusFwd:     "cancelled",
		},
		{
			name:              "status=cancelled → exact match forwarded",
			query:             "?status=cancelled",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "cancelled",
		},
		{
			// Unrecognised status MUST fail loudly (400), not silently fall
			// back to the default the way branch/pr_url unmatched values
			// silently produce an empty filtered list — a caller filtering on
			// a typo'd status must find out, not get an unfiltered response
			// they'll misread as "no tasks match".
			name:              "status=bogus → 400, store never called",
			query:             "?status=bogus",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusBadRequest,
			wantFilteredCalls: 0,
		},
		{
			// Enum membership is case-sensitive, matching the list_tasks MCP
			// tool's mcp.Enum(...) (no case-folding there either).
			name:              "status=Active (wrong case) → 400",
			query:             "?status=Active",
			store:             &fakeGTDStore{},
			wantCode:          http.StatusBadRequest,
			wantFilteredCalls: 0,
		},
		{
			// ?status= (present but empty) is wire-identical to status
			// omitted entirely — both decode to "" via c.QueryParam.
			name:              "status= (empty value) → treated as unset default",
			query:             "?status=",
			store:             &fakeGTDStore{tasks: []db.Task{task1}},
			wantCode:          http.StatusOK,
			wantFilteredCalls: 1,
			wantStatusFwd:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.GET("/api/tasks", h.ListTasks)
			rec := performRequest(e, http.MethodGet, "/api/tasks"+tc.query, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantExactBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantExactBody {
					t.Errorf("body: got %q, want %q", got, tc.wantExactBody)
				}
			}
			if tc.store.filteredCalls != tc.wantFilteredCalls {
				t.Errorf("TasksFiltered calls: got %d, want %d", tc.store.filteredCalls, tc.wantFilteredCalls)
			}
			if tc.wantFilteredCalls > 0 {
				if tc.store.capturedFilter == nil {
					t.Fatal("capturedFilter is nil despite TasksFiltered being called")
				}
				if tc.store.capturedFilter.Status != tc.wantStatusFwd {
					t.Errorf("capturedFilter.Status = %q, want %q", tc.store.capturedFilter.Status, tc.wantStatusFwd)
				}
				// Limit must be a positive value — TaskFilter.Limit=0 would
				// translate to a literal `LIMIT 0` in both backends' SQL
				// (zero rows), silently breaking every case above.
				if tc.store.capturedFilter.Limit <= 0 {
					t.Errorf("capturedFilter.Limit = %d, want > 0 (a zero Limit means SQL LIMIT 0 → always empty)", tc.store.capturedFilter.Limit)
				}
			}
		})
	}
}

// TestGTDHandler_ListTasks_InvalidStatusMessage locks the exact 400 body for
// an unrecognised status value so the error is actionable (names the valid
// vocabulary) rather than a bare "invalid request".
func TestGTDHandler_ListTasks_InvalidStatusMessage(t *testing.T) {
	e := newEcho()
	h := handler.NewGTDHandler(&fakeGTDStore{})
	e.GET("/api/tasks", h.ListTasks)
	rec := performRequest(e, http.MethodGet, "/api/tasks?status=bogus", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal error body: %v", err)
	}
	want := "status must be one of: active, all, pending, in_progress, completed, cancelled"
	if body["error"] != want {
		t.Errorf("error message = %q, want %q", body["error"], want)
	}
}

func TestGTDHandler_CompleteTask(t *testing.T) {
	id := uuid.New()
	done := &db.Task{ID: id, Status: "completed"}
	cases := []struct {
		name     string
		paramID  string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "completes task",
			paramID:  id.String(),
			body:     `{}`,
			store:    &fakeGTDStore{completed: done},
			wantCode: http.StatusOK,
		},
		{
			name:     "with artifact",
			paramID:  id.String(),
			body:     `{"artifact":"https://example.com/pr/1"}`,
			store:    &fakeGTDStore{completed: done},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid UUID → 400",
			paramID:  "not-uuid",
			body:     `{}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "not found → 404",
			paramID:  id.String(),
			body:     `{}`,
			store:    &fakeGTDStore{err: gtd.ErrNotFound},
			wantCode: http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.PATCH("/api/tasks/:id/complete", h.CompleteTask)
			rec := performRequest(e, http.MethodPatch, "/api/tasks/"+tc.paramID+"/complete", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// TestGTDHandler_UpdateTask exercises the PATCH /api/tasks/:id handler,
// covering: partial patch success, validation rejections (empty title,
// out-of-range priority/importance, status=completed), all-nil rejection,
// backward-compat status-only, and not-found.
func TestGTDHandler_UpdateTask(t *testing.T) {
	id := uuid.New()
	updated := &db.Task{ID: id, Title: "new title", Status: "in_progress"}

	cases := []struct {
		name     string
		paramID  string
		body     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "partial patch — description only",
			paramID:  id.String(),
			body:     `{"description":"new desc"}`,
			store:    &fakeGTDStore{updatedTask: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "backward compat — status only",
			paramID:  id.String(),
			body:     `{"status":"in_progress"}`,
			store:    &fakeGTDStore{updatedTask: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "all-nil body → 400 at least one field required",
			paramID:  id.String(),
			body:     `{}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "empty title → 400",
			paramID:  id.String(),
			body:     `{"title":"   "}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "priority out of range → 400",
			paramID:  id.String(),
			body:     `{"priority":6}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "importance out of range → 400",
			paramID:  id.String(),
			body:     `{"importance":4}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "status=completed → 400 (use complete_task)",
			paramID:  id.String(),
			body:     `{"status":"completed"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid UUID → 400",
			paramID:  "not-a-uuid",
			body:     `{"description":"x"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "task not found → 404",
			paramID:  id.String(),
			body:     `{"description":"x"}`,
			store:    &fakeGTDStore{err: gtd.ErrNotFound},
			wantCode: http.StatusNotFound,
		},
		{
			name:     "store error → 500",
			paramID:  id.String(),
			body:     `{"description":"x"}`,
			store:    &fakeGTDStore{err: errors.New("db down")},
			wantCode: http.StatusInternalServerError,
		},
		// branch_name validation (M-2)
		{
			name:     "branch_name too long → 400",
			paramID:  id.String(),
			body:     `{"branch_name":"` + strings.Repeat("a", 256) + `"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "branch_name with newline control char → 400",
			paramID:  id.String(),
			body:     "{\"branch_name\":\"feature/bad\nname\"}",
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "branch_name with DEL (0x7F) → 400",
			paramID:  id.String(),
			body:     "{\"branch_name\":\"feature/bad\x7fname\"}",
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "branch_name with U+200B zero-width space → 400",
			paramID:  id.String(),
			body:     "{\"branch_name\":\"feature/bad\u200bname\"}",
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		// pr_url validation (M-1)
		{
			name:     "pr_url not a GitHub PR URL → 400",
			paramID:  id.String(),
			body:     `{"pr_url":"https://notgithub.com/foo/bar/pull/1"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "pr_url points to issues not pulls → 400",
			paramID:  id.String(),
			body:     `{"pr_url":"https://github.com/foo/bar/issues/1"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "pr_url javascript scheme → 400",
			paramID:  id.String(),
			body:     `{"pr_url":"javascript:alert(1)"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "valid pr_url → 200",
			paramID:  id.String(),
			body:     `{"pr_url":"https://github.com/owner/repo/pull/42"}`,
			store:    &fakeGTDStore{updatedTask: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "valid branch_name → 200",
			paramID:  id.String(),
			body:     `{"branch_name":"feature/my-feature"}`,
			store:    &fakeGTDStore{updatedTask: updated},
			wantCode: http.StatusOK,
		},
		// kind field (GTD c282cc04 item #1).
		{
			name:     "valid kind → 200",
			paramID:  id.String(),
			body:     `{"kind":"chore"}`,
			store:    &fakeGTDStore{updatedTask: updated},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid kind → 400",
			paramID:  id.String(),
			body:     `{"kind":"bogus"}`,
			store:    &fakeGTDStore{},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.PATCH("/api/tasks/:id", h.UpdateTask)
			rec := performRequest(e, http.MethodPatch, "/api/tasks/"+tc.paramID, tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// TestGTDHandler_UpdateTask_KindWiredToParams verifies that a PATCH body's
// "kind" field actually reaches gtd.UpdateTaskParams.Kind (not just that the
// HTTP response is 200) — the capturedUpdateTaskParams field on fakeGTDStore
// records exactly what the handler passed to the store.
func TestGTDHandler_UpdateTask_KindWiredToParams(t *testing.T) {
	id := uuid.New()
	store := &fakeGTDStore{updatedTask: &db.Task{ID: id, Kind: "chore"}}
	e := newEcho()
	h := handler.NewGTDHandler(store)
	e.PATCH("/api/tasks/:id", h.UpdateTask)
	rec := performRequest(e, http.MethodPatch, "/api/tasks/"+id.String(), `{"kind":"chore"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if store.capturedUpdateTaskParams == nil || store.capturedUpdateTaskParams.Kind == nil {
		t.Fatal("capturedUpdateTaskParams.Kind was not set")
	}
	if got := *store.capturedUpdateTaskParams.Kind; got != "chore" {
		t.Errorf("capturedUpdateTaskParams.Kind = %q, want %q", got, "chore")
	}
}

// TestGTDHandler_UpdateTask_AssigneeErrorMapping verifies the p6-7 HTTP
// error-mapping change: gtd.ErrInvalidAssignee and
// gtd.ErrAssigneeRequiredForInProgress (both returned by the domain-layer
// gate now embedded in UpdateTask on both backends) surface as 400, not the
// generic 500 every other store error maps to. errors.Is-based matching (not
// string matching) proves the mapping works even through fmt.Errorf %w
// wrapping, matching how the real Store wraps these errors.
func TestGTDHandler_UpdateTask_AssigneeErrorMapping(t *testing.T) {
	id := uuid.New()

	cases := []struct {
		name     string
		store    *fakeGTDStore
		wantCode int
	}{
		{
			name:     "invalid assignee → 400",
			store:    &fakeGTDStore{err: fmt.Errorf("updating task %s: %w", id, gtd.ErrInvalidAssignee)},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "in_progress requires assignee → 400",
			store:    &fakeGTDStore{err: fmt.Errorf("updating task %s: %w", id, gtd.ErrAssigneeRequiredForInProgress)},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "not found still takes precedence → 404",
			store:    &fakeGTDStore{err: gtd.ErrNotFound},
			wantCode: http.StatusNotFound,
		},
		{
			name:     "unrelated store error still → 500",
			store:    &fakeGTDStore{err: errors.New("db down")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(tc.store)
			e.PATCH("/api/tasks/:id", h.UpdateTask)
			rec := performRequest(e, http.MethodPatch, "/api/tasks/"+id.String(), `{"status":"in_progress"}`)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// ---- Workspace handler tests ----

func TestWorkspaceHandler_ListRepos(t *testing.T) {
	cases := []struct {
		name     string
		store    *fakeWorkspaceStore
		wantCode int
	}{
		{
			name:     "returns repos",
			store:    &fakeWorkspaceStore{repos: []db.Repo{{ID: uuid.New(), Name: "wayneblacktea"}}},
			wantCode: http.StatusOK,
		},
		{
			name:     "store error → 500",
			store:    &fakeWorkspaceStore{err: errors.New("db error")},
			wantCode: http.StatusInternalServerError,
		},
		{
			name:     "empty list → 200",
			store:    &fakeWorkspaceStore{repos: []db.Repo{}},
			wantCode: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewWorkspaceHandler(tc.store)
			e.GET("/api/workspace/repos", h.ListRepos)
			rec := performRequest(e, http.MethodGet, "/api/workspace/repos", "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
}

func TestWorkspaceHandler_UpsertRepo(t *testing.T) {
	repo := &db.Repo{ID: uuid.New(), Name: "Wayne997035/wayneblacktea"}
	cases := []struct {
		name     string
		body     string
		store    *fakeWorkspaceStore
		wantCode int
	}{
		{
			name:     "upserts repo",
			body:     `{"name":"Wayne997035/wayneblacktea","language":"Go"}`,
			store:    &fakeWorkspaceStore{repo: repo},
			wantCode: http.StatusOK,
		},
		{
			name:     "missing name → 400",
			body:     `{"language":"Go"}`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid JSON → 400",
			body:     `{bad`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			body:     `{"name":"Wayne997035/wayneblacktea"}`,
			store:    &fakeWorkspaceStore{err: errors.New("write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewWorkspaceHandler(tc.store)
			e.POST("/api/workspace/repos", h.UpsertRepo)
			rec := performRequest(e, http.MethodPost, "/api/workspace/repos", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestWorkspaceHandler_GetSettings(t *testing.T) {
	cases := []struct {
		name     string
		store    *fakeWorkspaceStore
		wantCode int
		wantBody string
	}{
		{
			name:     "returns model",
			store:    &fakeWorkspaceStore{model: "claude-opus-4-8"},
			wantCode: http.StatusOK,
			wantBody: "claude-opus-4-8",
		},
		{
			name:     "store error → 500",
			store:    &fakeWorkspaceStore{err: errors.New("db error")},
			wantCode: http.StatusInternalServerError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewWorkspaceHandler(tc.store)
			e.GET("/api/workspace/settings", h.GetSettings)
			rec := performRequest(e, http.MethodGet, "/api/workspace/settings", "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d", rec.Code, tc.wantCode)
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Errorf("body %q missing %q", rec.Body.String(), tc.wantBody)
			}
		})
	}
}

func TestWorkspaceHandler_PatchSettings(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		store     *fakeWorkspaceStore
		wantCode  int
		wantModel string
	}{
		{
			name:      "valid model → 200 + persisted",
			body:      `{"model_preference":"claude-haiku-4-5"}`,
			store:     &fakeWorkspaceStore{},
			wantCode:  http.StatusOK,
			wantModel: "claude-haiku-4-5",
		},
		{
			name:     "model not in allowlist → 400",
			body:     `{"model_preference":"gpt-4"}`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "shell-injection attempt → 400 (whitelist rejects)",
			body:     `{"model_preference":"$(rm -rf /)"}`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing model → 400",
			body:     `{}`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid JSON → 400",
			body:     `{bad`,
			store:    &fakeWorkspaceStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			body:     `{"model_preference":"claude-sonnet-4-6"}`,
			store:    &fakeWorkspaceStore{upsertErr: errors.New("write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewWorkspaceHandler(tc.store)
			e.PATCH("/api/workspace/settings", h.PatchSettings)
			rec := performRequest(e, http.MethodPatch, "/api/workspace/settings", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantModel != "" && tc.store.gotModel != tc.wantModel {
				t.Errorf("persisted model = %q, want %q", tc.store.gotModel, tc.wantModel)
			}
		})
	}
}

// TestUpsertRepo_RejectsBadSlug verifies the write-boundary defence added in
// M-1 round-2 fix: the canonical POST /api/workspace/repos path must reject
// a hostile name before it reaches the store. [F0925-29] The rule is now
// validator.ValidRepoPath (the workspace repo name rule), not RepoSlugRe:
// production repo names are directory names, not GitHub owner/repo slugs, and
// the slug that reaches `gh -R` is validated at the reconcile boundary.
func TestUpsertRepo_RejectsBadSlug(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode int
		wantBody string
	}{
		{
			name:     "path traversal segment",
			body:     `{"name":"../etc/passwd"}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name must be a repo path",
		},
		{
			name:     "shell metacharacter semicolon",
			body:     `{"name":"owner;rm -rf"}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name must be a repo path",
		},
		{
			name:     "embedded newline",
			body:     `{"name":"owner\nrepo"}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name must be a repo path",
		},
		{
			name:     "segment starting with a dash",
			body:     `{"name":"-x/y"}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name must be a repo path",
		},
		{
			name:     "empty segment",
			body:     `{"name":"a//b"}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name must be a repo path",
		},
		{
			name:     "empty string still 400 (preserves existing behaviour)",
			body:     `{"name":""}`,
			wantCode: http.StatusBadRequest,
			wantBody: "name is required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			// store should NOT be called when slug is rejected — supply a
			// store with err set so any accidental call surfaces as 500
			// (not the expected 400) and fails the test.
			h := handler.NewWorkspaceHandler(&fakeWorkspaceStore{err: errors.New("store must not be called")})
			e.POST("/api/workspace/repos", h.UpsertRepo)
			rec := performRequest(e, http.MethodPost, "/api/workspace/repos", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tc.wantBody)
			}
		})
	}
}

// TestUpsertRepo_AcceptsRepoPaths pins the shapes production actually stores.
// Before [F0925-29] the handler demanded an owner/repo slug and rejected all
// sixteen production repo names ("wayneblacktea" was the old "no slash
// separator" reject case).
func TestUpsertRepo_AcceptsRepoPaths(t *testing.T) {
	for _, name := range []string{"wayneblacktea", "Flare-Go/auth", "owner/repo", "_project"} {
		t.Run(name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewWorkspaceHandler(&fakeWorkspaceStore{repo: &db.Repo{ID: uuid.New(), Name: name}})
			e.POST("/api/workspace/repos", h.UpsertRepo)
			rec := performRequest(e, http.MethodPost, "/api/workspace/repos", `{"name":"`+name+`"}`)
			if rec.Code != http.StatusOK {
				t.Errorf("got status %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestUpsertRepo_StoreRejectionIs400 covers the store backstop: a store that
// rejects the name with validator.ErrInvalidRepoName is a caller error (400),
// not an internal error (500).
func TestUpsertRepo_StoreRejectionIs400(t *testing.T) {
	e := newEcho()
	storeErr := fmt.Errorf("upserting repo: %w", validator.ErrInvalidRepoName)
	h := handler.NewWorkspaceHandler(&fakeWorkspaceStore{err: storeErr})
	e.POST("/api/workspace/repos", h.UpsertRepo)
	rec := performRequest(e, http.MethodPost, "/api/workspace/repos", `{"name":"wayneblacktea"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("got status %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
}

// ---- Decision handler tests ----

func TestDecisionHandler_ListDecisions(t *testing.T) {
	cases := []struct {
		name     string
		query    string
		store    *fakeDecisionStore
		wantCode int
	}{
		{
			name:     "list all (no filter)",
			query:    "",
			store:    &fakeDecisionStore{list: []db.Decision{{ID: uuid.New(), Title: "Use Echo"}}},
			wantCode: http.StatusOK,
		},
		{
			name:     "filter by repo",
			query:    "?repo_name=wayneblacktea",
			store:    &fakeDecisionStore{list: []db.Decision{}},
			wantCode: http.StatusOK,
		},
		{
			name:     "filter by project_id",
			query:    "?project_id=" + uuid.New().String(),
			store:    &fakeDecisionStore{list: []db.Decision{}},
			wantCode: http.StatusOK,
		},
		{
			name:     "invalid project_id → 400",
			query:    "?project_id=not-uuid",
			store:    &fakeDecisionStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			query:    "",
			store:    &fakeDecisionStore{err: errors.New("db error")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewDecisionHandler(tc.store)
			e.GET("/api/decisions", h.ListDecisions)
			rec := performRequest(e, http.MethodGet, "/api/decisions"+tc.query, "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestDecisionHandler_LogDecision(t *testing.T) {
	d := &db.Decision{ID: uuid.New(), Title: "Use Echo"}
	validBody := `{"title":"Use Echo","context":"Need HTTP","decision":"Echo","rationale":"Fast"}`
	cases := []struct {
		name     string
		body     string
		store    *fakeDecisionStore
		wantCode int
	}{
		{
			name:     "logs decision",
			body:     validBody,
			store:    &fakeDecisionStore{item: d},
			wantCode: http.StatusCreated,
		},
		{
			name:     "missing required fields → 400",
			body:     `{"title":"Use Echo"}`,
			store:    &fakeDecisionStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "invalid JSON → 400",
			body:     `{bad`,
			store:    &fakeDecisionStore{},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "store error → 500",
			body:     validBody,
			store:    &fakeDecisionStore{err: errors.New("db write fail")},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewDecisionHandler(tc.store)
			e.POST("/api/decisions", h.LogDecision)
			rec := performRequest(e, http.MethodPost, "/api/decisions", tc.body)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

// ---- Context handler tests ----

func TestContextHandler_GetTodayContext(t *testing.T) {
	now := time.Now()
	_ = now // used in setup
	cases := []struct {
		name      string
		gtdStore  *fakeGTDStore
		sessStore *fakeSessionStore
		wantCode  int
	}{
		{
			name: "returns full context",
			gtdStore: &fakeGTDStore{
				goals:      []db.Goal{{ID: uuid.New(), Title: "Goal 1"}},
				projects:   []db.Project{{ID: uuid.New(), Name: "proj1", Title: "Project 1"}},
				completed_: 3,
				total_:     10,
			},
			sessStore: &fakeSessionStore{err: session.ErrNotFound},
			wantCode:  http.StatusOK,
		},
		{
			name: "includes pending handoff",
			gtdStore: &fakeGTDStore{
				goals:    []db.Goal{},
				projects: []db.Project{},
			},
			sessStore: &fakeSessionStore{handoff: &db.SessionHandoff{ID: uuid.New(), Intent: "continue"}},
			wantCode:  http.StatusOK,
		},
		{
			name:      "gtd error → 500",
			gtdStore:  &fakeGTDStore{err: errors.New("db fail")},
			sessStore: &fakeSessionStore{},
			wantCode:  http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewContextHandler(tc.gtdStore, tc.sessStore)
			e.GET("/api/context/today", h.GetTodayContext)
			rec := performRequest(e, http.MethodGet, "/api/context/today", "")
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantCode == http.StatusOK {
				var resp map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Errorf("response not valid JSON: %v", err)
				}
				for _, key := range []string{"goals", "projects", "weekly_progress"} {
					if _, ok := resp[key]; !ok {
						t.Errorf("missing key %q in response", key)
					}
				}
			}
		})
	}
}

// TestContextHandler_PendingHandoffNextActionsDecodedAsArray verifies that
// buildPendingHandoffHTTPView correctly decodes the next_actions []byte column
// into a typed JSON array — NOT a raw base64 string — when the HTTP endpoint
// returns pending_handoff.
//
// This is a regression test for the M-3 bug where jsonText(h) was returned
// instead of jsonText(buildPendingHandoffHTTPView(h)), causing next_actions to
// appear as the base64 string "W10=" in the API response.
func TestContextHandler_PendingHandoffNextActionsDecodedAsArray(t *testing.T) {
	nextActionsJSON := []byte(`[{"step":1,"title":"check deploy","command":"railway status","expected":"running","status":"pending"}]`)
	handoff := &db.SessionHandoff{
		ID:          uuid.New(),
		Intent:      "test",
		NextActions: nextActionsJSON,
		// Fresh created_at so the dashboard freshness guard surfaces it; this
		// test verifies next_actions decoding, not staleness (see
		// TestFreshDashboardHandoff for the staleness window).
		CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}

	e := newEcho()
	h := handler.NewContextHandler(
		&fakeGTDStore{goals: []db.Goal{}, projects: []db.Project{}},
		&fakeSessionStore{handoff: handoff},
	)
	e.GET("/api/context/today", h.GetTodayContext)
	rec := performRequest(e, http.MethodGet, "/api/context/today", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	var resp map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}

	rawHandoff, ok := resp["pending_handoff"]
	if !ok {
		t.Fatal("response missing pending_handoff field")
	}

	var pendingHandoff map[string]json.RawMessage
	if err := json.Unmarshal(rawHandoff, &pendingHandoff); err != nil {
		t.Fatalf("pending_handoff is not a JSON object: %v — got: %s", err, string(rawHandoff))
	}

	rawNextActions, ok := pendingHandoff["next_actions"]
	if !ok {
		t.Fatal("pending_handoff missing next_actions field")
	}

	// next_actions must be a JSON array, not a quoted base64 string like "W10=".
	if strings.HasPrefix(string(rawNextActions), `"`) {
		t.Errorf("next_actions is a quoted string (likely base64), want JSON array — got: %s", string(rawNextActions))
	}

	var nextActions []map[string]any
	if err := json.Unmarshal(rawNextActions, &nextActions); err != nil {
		t.Fatalf("next_actions cannot be unmarshalled as array: %v — got: %s", err, string(rawNextActions))
	}
	if len(nextActions) != 1 {
		t.Fatalf("expected 1 next action, got %d", len(nextActions))
	}
	if step, _ := nextActions[0]["step"].(float64); step != 1 {
		t.Errorf("next_actions[0].step = %v, want 1", nextActions[0]["step"])
	}
	if title, _ := nextActions[0]["title"].(string); title != "check deploy" {
		t.Errorf("next_actions[0].title = %q, want %q", title, "check deploy")
	}
}

// ---- API key middleware tests ----

func TestAPIKeyMiddleware(t *testing.T) {
	const testKey = "test-secret-key"
	cases := []struct {
		name     string
		key      string
		wantCode int
	}{
		{
			name:     "valid key → passes through",
			key:      testKey,
			wantCode: http.StatusOK,
		},
		{
			name:     "missing key → 401",
			key:      "",
			wantCode: http.StatusUnauthorized,
		},
		{
			name:     "wrong key → 401",
			key:      "wrong-key",
			wantCode: http.StatusUnauthorized,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			e.Use(apimw.APIKeyMiddleware(testKey, nil, "", nil))
			e.GET("/test", func(c echo.Context) error {
				return c.String(http.StatusOK, "ok")
			})

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
			if tc.key != "" {
				req.Header.Set("X-API-Key", tc.key)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
}

// TestAPIKeyMiddleware_Cookie tests that the middleware also accepts a valid
// wbt_session cookie (browser SPA path) and rejects invalid ones.
func TestAPIKeyMiddleware_Cookie(t *testing.T) {
	const testKey = "test-secret-key"

	sessions := newSessionStore(t)
	validToken := seedSession(t, sessions, testKey, time.Now())
	expiredToken := seedSession(t, sessions, testKey, time.Now().Add(-websession.TTL-time.Minute))

	cases := []struct {
		name      string
		cookieVal string
		wantCode  int
	}{
		{
			name:      "valid session cookie → 200",
			cookieVal: validToken,
			wantCode:  http.StatusOK,
		},
		{
			name:      "invalid cookie value → 401",
			cookieVal: "bad-token",
			wantCode:  http.StatusUnauthorized,
		},
		{
			name:      "expired cookie → 401",
			cookieVal: expiredToken,
			wantCode:  http.StatusUnauthorized,
		},
		{
			name:      "no header and no cookie → 401",
			cookieVal: "",
			wantCode:  http.StatusUnauthorized,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			e.Use(apimw.APIKeyMiddleware(testKey, sessions, "", nil))
			e.GET("/test", func(c echo.Context) error {
				return c.String(http.StatusOK, "ok")
			})

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
			if tc.cookieVal != "" {
				req.AddCookie(&http.Cookie{
					Name:  handler.WbtSessionCookie,
					Value: tc.cookieVal,
				})
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}
