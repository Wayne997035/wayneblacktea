package main

// [F1224-174] The three DELETE routes exist, need authentication, are rate
// limited, and run actually registers them.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	echolog "github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"
)

const deleteRouteKey = "test-delete-route-key"

var gtdDeletePaths = []string{"/api/goals/:id", "/api/projects/:id", "/api/tasks/:id"}

// deleteCountingStore counts deletes. The embedded interface is nil: any other
// call would panic, which is the point.
type deleteCountingStore struct {
	gtd.StoreIface
	deletes int
}

func (s *deleteCountingStore) GetProjectByID(context.Context, uuid.UUID) (*db.Project, error) {
	return &db.Project{}, nil
}

func (s *deleteCountingStore) GetTaskByID(context.Context, uuid.UUID) (*db.Task, error) {
	return &db.Task{}, nil
}

func (s *deleteCountingStore) DeleteGoal(context.Context, uuid.UUID, string) error {
	s.deletes++
	return nil
}

func (s *deleteCountingStore) DeleteProjectExpecting(context.Context, uuid.UUID, string, string) (int, error) {
	s.deletes++
	return 0, nil
}

func (s *deleteCountingStore) DeleteTask(context.Context, uuid.UUID, string) error {
	s.deletes++
	return nil
}

// deleteRouter wires the routes the way run does, with a limiter that lets two
// requests through and then refuses.
func deleteRouter(store gtd.StoreIface) *echo.Echo {
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(deleteRouteKey, nil, "", nil))
	limiter := echolog.RateLimiter(echolog.NewRateLimiterMemoryStoreWithConfig(
		echolog.RateLimiterMemoryStoreConfig{Rate: rate.Limit(0.001), Burst: 2}))
	registerGTDDeleteRoutes(api, handler.NewGTDHandler(store), limiter)
	return e
}

func sendDelete(e *echo.Echo, pattern, key string) int {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodDelete,
		strings.Replace(pattern, ":id", uuid.NewString(), 1), nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Code
}

func TestRoutes_GTDDeleteRegistered(t *testing.T) {
	registered := map[string]bool{}
	for _, r := range deleteRouter(&deleteCountingStore{}).Routes() {
		if r.Method == http.MethodDelete {
			registered[r.Path] = true
		}
	}
	for _, path := range gtdDeletePaths {
		if !registered[path] {
			t.Errorf("DELETE %s is not registered", path)
		}
	}
}

func TestRoutes_GTDDeleteRequiresAuth(t *testing.T) {
	for _, path := range gtdDeletePaths {
		t.Run(path, func(t *testing.T) {
			store := &deleteCountingStore{}
			e := deleteRouter(store)
			if code := sendDelete(e, path, ""); code != http.StatusUnauthorized {
				t.Errorf("without a key = %d, want 401", code)
			}
			if store.deletes != 0 {
				t.Errorf("unauthenticated request deleted %d times", store.deletes)
			}
			if code := sendDelete(e, path, deleteRouteKey); code != http.StatusOK || store.deletes != 1 {
				t.Errorf("with the key = %d and %d deletes, want 200 and 1", code, store.deletes)
			}
		})
	}
}

func TestRoutes_GTDDeleteRateLimited(t *testing.T) {
	for _, path := range gtdDeletePaths {
		t.Run(path, func(t *testing.T) {
			e := deleteRouter(&deleteCountingStore{})
			codes := []int{}
			for range 3 {
				codes = append(codes, sendDelete(e, path, deleteRouteKey))
			}
			if codes[0] != http.StatusOK || codes[2] != http.StatusTooManyRequests {
				t.Errorf("codes = %v, want 200 first and 429 past the burst of 2", codes)
			}
		})
	}
}

// runCallsDeleteRoutes reports whether func run in src calls
// registerGTDDeleteRoutes with the api group and the mutation limiter.
func runCallsDeleteRoutes(t *testing.T, src string) bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	isIdent := func(e ast.Expr, name string) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok && isIdent(call.Fun, "registerGTDDeleteRoutes") && len(call.Args) == 3 &&
				isIdent(call.Args[0], "api") && isIdent(call.Args[2], "mutationRL") {
				found = true
			}
			return true
		})
	}
	return found
}

func TestRun_CallsGTDDeleteRoutes(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !runCallsDeleteRoutes(t, string(src)) {
		t.Error("run does not call registerGTDDeleteRoutes(api, ..., mutationRL)")
	}
	const onRoot = "package main\nfunc run() { registerGTDDeleteRoutes(e, handlers.gtd, mutationRL) }\n"
	if runCallsDeleteRoutes(t, onRoot) {
		t.Error("positive control: registering on the root router was accepted")
	}
}
