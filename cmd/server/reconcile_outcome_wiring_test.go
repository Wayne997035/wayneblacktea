package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/labstack/echo/v4"
)

// TestWireHandlers_ReconcileOutcomeStoreWired drives the handler production
// wiring builds: a PR that closes a task must leave a success outcome in the
// bundle's outcome store. [F1224-147]
func TestWireHandlers_ReconcileOutcomeStoreWired(t *testing.T) {
	stores := newRuntimeWiringStores(t) // sets a non-nil WORKSPACE_ID
	ctx := context.Background()
	wsID := stores.WorkspaceID()
	if wsID == nil {
		t.Fatal("fixture: stores.WorkspaceID() is nil")
	}
	task, err := stores.GTD().CreateTask(ctx, gtd.CreateTaskParams{Title: "wired reconcile"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	prURL := "https://github.com/owner/repo/pull/55"
	if _, err := stores.GTD().UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{PRUrl: &prURL}); err != nil {
		t.Fatalf("set pr_url: %v", err)
	}

	h := wireHandlers(stores, aiWiring{}, "test-key", nil, nil, nil, nil).reconcile

	body := `{"merged_prs":[{"url":"` + prURL + `","head_ref":"feature/w","repo":"owner/repo"}]}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/tasks/reconcile-merged-prs",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	if err := h.Reconcile(echo.New().NewContext(req, rec)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	rows, err := stores.Outcome().ListRecentOutcomes(ctx, nil, "task", 10)
	if err != nil {
		t.Fatalf("ListRecentOutcomes: %v", err)
	}
	if len(rows) != 1 || rows[0].EntityID != task.ID || rows[0].Result != "success" {
		t.Fatalf("outcome rows = %+v, want one success for %s (body %s)", rows, task.ID, rec.Body.String())
	}
	if rows[0].WorkspaceID == nil || *rows[0].WorkspaceID != *wsID {
		t.Errorf("workspace_id = %v, want %s", rows[0].WorkspaceID, wsID)
	}
}
