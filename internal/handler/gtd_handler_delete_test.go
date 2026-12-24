package handler_test

// The three DELETE endpoints, against a real SQLite store. Expected values come
// from the endpoint contract: 200 {"deleted":true}; a missing row is 404; a row
// with children is 409 and nothing is deleted.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

const deletedBody = `{"deleted":true}`

type deleteFixture struct {
	store *wbtsqlite.GTDStore
	h     *handler.GTDHandler
}

func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()
	sdb, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("wbtsqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	store := wbtsqlite.NewGTDStore(sdb)
	return &deleteFixture{store: store, h: handler.NewGTDHandler(store)}
}

func (fx *deleteFixture) goal(t *testing.T) uuid.UUID {
	t.Helper()
	g, err := fx.store.CreateGoal(context.Background(), gtd.CreateGoalParams{Title: "goal " + uuid.NewString()})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	return g.ID
}

func (fx *deleteFixture) project(t *testing.T, goal *uuid.UUID) uuid.UUID {
	t.Helper()
	name := "delete-" + uuid.NewString()
	p, err := fx.store.CreateProject(context.Background(), gtd.CreateProjectParams{GoalID: goal, Name: name, Title: name})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p.ID
}

func (fx *deleteFixture) task(t *testing.T, project *uuid.UUID) uuid.UUID {
	t.Helper()
	task, err := fx.store.CreateTask(context.Background(), gtd.CreateTaskParams{ProjectID: project, Title: "task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

func (fx *deleteFixture) goalExists(id uuid.UUID) error {
	_, err := fx.store.GetGoalByID(context.Background(), id)
	return err
}

func (fx *deleteFixture) projectExists(id uuid.UUID) error {
	_, err := fx.store.GetProjectByID(context.Background(), id)
	return err
}

func (fx *deleteFixture) taskExists(id uuid.UUID) error {
	_, err := fx.store.GetTaskByID(context.Background(), id)
	return err
}

func (fx *deleteFixture) auditActor(t *testing.T, action string) string {
	t.Helper()
	logs, err := fx.store.ListActivityLogsSince(context.Background(), time.Now().Add(-time.Hour), 100)
	if err != nil {
		t.Fatalf("ListActivityLogsSince: %v", err)
	}
	for _, l := range logs {
		if l.Action == action {
			return l.Actor
		}
	}
	t.Fatalf("no %s audit row in %d rows", action, len(logs))
	return ""
}

func callDelete(t *testing.T, h echo.HandlerFunc, id string) (int, string) {
	t.Helper()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/", nil), rec)
	c.SetParamNames("id")
	c.SetParamValues(id)
	if err := h(c); err != nil {
		t.Fatalf("handler: %v", err)
	}
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func wantResponse(t *testing.T, h echo.HandlerFunc, id string, code int, body string) {
	t.Helper()
	gotCode, gotBody := callDelete(t, h, id)
	if gotCode != code || gotBody != body {
		t.Errorf("DELETE %s = %d %s, want %d %s", id, gotCode, gotBody, code, body)
	}
}

// [F1224-170] Each endpoint deletes the named row and only that row.
func TestGTDHandler_Delete_HappyPath(t *testing.T) {
	fx := newDeleteFixture(t)
	cases := []struct {
		name   string
		handle echo.HandlerFunc
		make   func() uuid.UUID
		exists func(uuid.UUID) error
		audit  string
	}{
		{"goal", fx.h.DeleteGoal, func() uuid.UUID { return fx.goal(t) }, fx.goalExists, ""},
		{"project", fx.h.DeleteProject, func() uuid.UUID { return fx.project(t, nil) }, fx.projectExists, "project_deleted"},
		{"task", fx.h.DeleteTask, func() uuid.UUID { return fx.task(t, nil) }, fx.taskExists, "task_deleted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, bystander := tc.make(), tc.make()
			wantResponse(t, tc.handle, id.String(), http.StatusOK, deletedBody)
			if err := tc.exists(id); !errors.Is(err, gtd.ErrNotFound) {
				t.Errorf("reading the deleted row = %v, want ErrNotFound", err)
			}
			if err := tc.exists(bystander); err != nil {
				t.Errorf("bystander: %v", err)
			}
			if tc.audit != "" {
				if actor := fx.auditActor(t, tc.audit); actor != "http-api" {
					t.Errorf("%s actor = %q, want http-api", tc.audit, actor)
				}
			}
		})
	}
}

// [F1224-171] A malformed id is 400 and an unknown one 404, never a false 200.
func TestGTDHandler_Delete_BadAndMissingID(t *testing.T) {
	fx := newDeleteFixture(t)
	cases := []struct {
		name    string
		handle  echo.HandlerFunc
		invalid string
		missing string
	}{
		{"goal", fx.h.DeleteGoal, `{"error":"invalid goal id"}`, `{"error":"goal not found"}`},
		{"project", fx.h.DeleteProject, `{"error":"invalid project id"}`, `{"error":"project not found"}`},
		{"task", fx.h.DeleteTask, `{"error":"invalid task id"}`, `{"error":"task not found"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantResponse(t, tc.handle, "abc", http.StatusBadRequest, tc.invalid)
			wantResponse(t, tc.handle, uuid.NewString(), http.StatusNotFound, tc.missing)
		})
	}
}

// [F1224-172] A goal with a project stays, and so does the project.
func TestGTDHandler_DeleteGoal_Blocked(t *testing.T) {
	fx := newDeleteFixture(t)
	goal := fx.goal(t)
	project := fx.project(t, &goal)
	wantResponse(t, fx.h.DeleteGoal, goal.String(), http.StatusConflict, `{"error":"goal has projects"}`)
	if err := fx.goalExists(goal); err != nil {
		t.Errorf("goal: %v", err)
	}
	if err := fx.projectExists(project); err != nil {
		t.Errorf("project: %v", err)
	}
}

// [F1224-172] A completed task still counts: the project and the task stay.
func TestGTDHandler_DeleteProject_BlockedByTasks(t *testing.T) {
	fx := newDeleteFixture(t)
	project := fx.project(t, nil)
	task := fx.task(t, &project)
	if _, err := fx.store.CompleteTask(context.Background(), task, nil); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	wantResponse(t, fx.h.DeleteProject, project.String(), http.StatusConflict, `{"error":"project has tasks"}`)
	if err := fx.projectExists(project); err != nil {
		t.Errorf("project: %v", err)
	}
	if err := fx.taskExists(task); err != nil {
		t.Errorf("task: %v", err)
	}
}

const storeSecret = "pq: password=hunter2 host=db.internal"

// failingDeleteStore fails one store call and lets the reads before it succeed.
type failingDeleteStore struct {
	*fakeGTDStore
	failing string
}

func (f *failingDeleteStore) fail(call string) error {
	if f.failing == call {
		return errors.New(storeSecret)
	}
	return nil
}

func (f *failingDeleteStore) GetProjectByID(context.Context, uuid.UUID) (*db.Project, error) {
	return &db.Project{}, f.fail("GetProjectByID")
}

func (f *failingDeleteStore) GetTaskByID(context.Context, uuid.UUID) (*db.Task, error) {
	return &db.Task{}, f.fail("GetTaskByID")
}

func (f *failingDeleteStore) DeleteGoal(context.Context, uuid.UUID, string) error {
	return f.fail("DeleteGoal")
}

func (f *failingDeleteStore) DeleteProjectExpecting(context.Context, uuid.UUID, string, string) (int, error) {
	return 0, f.fail("DeleteProjectExpecting")
}

func (f *failingDeleteStore) DeleteTask(context.Context, uuid.UUID, string) error {
	return f.fail("DeleteTask")
}

// [F1224-173] Any other store error is a generic 500.
func TestGTDHandler_Delete_StoreErrorIsGeneric(t *testing.T) {
	calls := map[string]func(*handler.GTDHandler) echo.HandlerFunc{
		"DeleteGoal":             func(h *handler.GTDHandler) echo.HandlerFunc { return h.DeleteGoal },
		"GetProjectByID":         func(h *handler.GTDHandler) echo.HandlerFunc { return h.DeleteProject },
		"DeleteProjectExpecting": func(h *handler.GTDHandler) echo.HandlerFunc { return h.DeleteProject },
		"GetTaskByID":            func(h *handler.GTDHandler) echo.HandlerFunc { return h.DeleteTask },
		"DeleteTask":             func(h *handler.GTDHandler) echo.HandlerFunc { return h.DeleteTask },
	}
	for call, pick := range calls {
		t.Run(call, func(t *testing.T) {
			h := handler.NewGTDHandler(&failingDeleteStore{fakeGTDStore: &fakeGTDStore{}, failing: call})
			wantResponse(t, pick(h), uuid.NewString(), http.StatusInternalServerError, `{"error":"internal server error"}`)
		})
	}
}
