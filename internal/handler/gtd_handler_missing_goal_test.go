package handler_test

// HTTP status and text for a project write that names a goal that is not there.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

// [F1224-156] 400 "goal not found" on create, update and single accept; the
// batch row carries the same text; a refused proposal stays pending.
func TestMissingGoal_HTTPAndMCPMessages(t *testing.T) {
	ctx := context.Background()
	proposals, propStore, sdb := openGoalProjectSQLiteHandler(t)
	gtdStore := wbtsqlite.NewGTDStore(sdb)
	projects := handler.NewGTDHandler(gtdStore)

	e := newEcho()
	e.POST("/api/projects", projects.CreateProject)
	e.PATCH("/api/projects/:id", projects.UpdateProject)
	e.POST("/api/proposals/confirm-batch", proposals.ConfirmBatch)
	e.POST("/api/proposals/:id/confirm", proposals.ConfirmProposal)

	missing := uuid.New().String()
	wantRefused := func(name string, code int, body []byte) {
		t.Helper()
		var got struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &got); err != nil || code != http.StatusBadRequest || got.Error != "goal not found" {
			t.Errorf("%s = %d %s, want 400 goal not found", name, code, body)
		}
	}

	rec := performRequest(e, http.MethodPost, "/api/projects",
		`{"name":"n1","title":"t","goal_id":"`+missing+`"}`)
	wantRefused("create", rec.Code, rec.Body.Bytes())

	existing, err := gtdStore.CreateProject(ctx, gtd.CreateProjectParams{Name: "n2", Title: "t"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	rec = performRequest(e, http.MethodPatch, "/api/projects/"+existing.ID.String(),
		`{"title":"t","goal_id":"`+missing+`"}`)
	wantRefused("update", rec.Code, rec.Body.Bytes())

	seed := func(name string) uuid.UUID {
		t.Helper()
		p, err := propStore.Create(ctx, proposal.CreateParams{
			Type:    proposal.TypeProject,
			Payload: []byte(`{"name":"` + name + `","title":"t","goal_id":"` + missing + `"}`),
		})
		if err != nil {
			t.Fatalf("Create proposal: %v", err)
		}
		return p.ID
	}
	stillPending := func(id uuid.UUID) {
		t.Helper()
		p, err := propStore.Get(ctx, id)
		if err != nil || p.Status != string(proposal.StatusPending) {
			t.Errorf("proposal = (%+v, %v), want pending", p, err)
		}
	}

	single := seed("p-single")
	rec = performRequest(e, http.MethodPost, "/api/proposals/"+single.String()+"/confirm", `{"action":"accept"}`)
	wantRefused("accept", rec.Code, rec.Body.Bytes())
	stillPending(single)

	batch := seed("p-batch")
	rec = performRequest(e, http.MethodPost, "/api/proposals/confirm-batch",
		`{"ids":["`+batch.String()+`"],"action":"accept"}`)
	var out struct {
		Results []struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) != 1 ||
		out.Results[0].OK || out.Results[0].Error != "goal not found" {
		t.Errorf("batch = %d %s", rec.Code, rec.Body.String())
	}
	stillPending(batch)
}
