package handler_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// TestGTDHandler_CreateTask_UnknownProject_Returns400: POST /api/tasks whose
// project_id names no project answers 400 {"error":"project not found"} (static
// text, UUID not echoed) and writes nothing. The handler sits on a real SQLite
// store, so the 400 can only come from the store's guard through the handler's
// error mapping: with the guard gone the store would create the row and answer
// 201. An existing project and an omitted project_id still answer 201.
func TestGTDHandler_CreateTask_UnknownProject_Returns400(t *testing.T) {
	ctx := context.Background()
	sdb, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("wbtsqlite.Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := sdb.Close(); cerr != nil {
			t.Logf("close sqlite: %v", cerr)
		}
	})
	store := wbtsqlite.NewGTDStore(sdb)
	proj, err := store.CreateProject(ctx, gtd.CreateProjectParams{Name: "http-create-proj", Title: "http create"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	missing := uuid.New().String()

	tests := []struct {
		name     string
		title    string
		body     string
		wantCode int
		wantBody string // exact, "" = not checked
		wantRows int
	}{
		{
			name:     "unknown project",
			title:    "http-unknown-project",
			body:     `{"title":"http-unknown-project","project_id":"` + missing + `"}`,
			wantCode: http.StatusBadRequest,
			wantBody: `{"error":"project not found"}`,
			wantRows: 0,
		},
		{
			name:     "nil uuid project",
			title:    "http-nil-project",
			body:     `{"title":"http-nil-project","project_id":"` + uuid.Nil.String() + `"}`,
			wantCode: http.StatusBadRequest,
			wantBody: `{"error":"project not found"}`,
			wantRows: 0,
		},
		{
			name:     "existing project",
			title:    "http-existing-project",
			body:     `{"title":"http-existing-project","project_id":"` + proj.ID.String() + `"}`,
			wantCode: http.StatusCreated,
			wantRows: 1,
		},
		{
			name:     "project omitted",
			title:    "http-no-project",
			body:     `{"title":"http-no-project"}`,
			wantCode: http.StatusCreated,
			wantRows: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEcho()
			h := handler.NewGTDHandler(store)
			e.POST("/api/tasks", h.CreateTask)
			rec := performRequest(e, http.MethodPost, "/api/tasks", tc.body) // [F1203-69]
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantBody != "" {
				if got := strings.TrimSpace(rec.Body.String()); got != tc.wantBody {
					t.Errorf("body = %q, want %q", got, tc.wantBody)
				}
				if strings.Contains(rec.Body.String(), missing) {
					t.Errorf("body %q echoes the caller's project_id", rec.Body.String())
				}
			}
			var n int
			row := sdb.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE title = ?", tc.title)
			if err := row.Scan(&n); err != nil {
				t.Fatalf("count tasks: %v", err)
			}
			if n != tc.wantRows {
				t.Errorf("tasks titled %q = %d, want %d", tc.title, n, tc.wantRows)
			}
		})
	}
}
