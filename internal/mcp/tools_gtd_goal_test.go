package mcp

// update_goal / delete_goal and the caller-facing text for a missing goal.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

const goalNotFoundText = "goal not found"

func seedFullGoal(t *testing.T, s *Server) *db.Goal {
	t.Helper()
	due := time.Date(2027, 3, 4, 5, 6, 7, 0, time.UTC)
	g, err := s.gtd.CreateGoal(context.Background(), gtd.CreateGoalParams{
		Title: "title", Area: "area", Description: "description", DueDate: &due,
	})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}
	return g
}

func mustReadGoal(t *testing.T, s *Server, id uuid.UUID) *db.Goal {
	t.Helper()
	g, err := s.gtd.GetGoalByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetGoalByID: %v", err)
	}
	return g
}

func callUpdateGoal(t *testing.T, s *Server, id uuid.UUID, fields map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	args := map[string]any{"goal_id": id.String()}
	for k, v := range fields {
		args[k] = v
	}
	return callTool(t, s, "update_goal", args, s.handleUpdateGoal)
}

func callDeleteGoal(t *testing.T, s *Server, id uuid.UUID, fields map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	args := map[string]any{"goal_id": id.String()}
	for k, v := range fields {
		args[k] = v
	}
	return callTool(t, s, "delete_goal", args, s.handleDeleteGoal)
}

// [F1224-151] A title-only update leaves every other column alone.
func TestUpdateGoal_PreservesOmittedFields(t *testing.T) {
	s := newTestWorkSessionServer(t)
	before := seedFullGoal(t, s)
	if r := callUpdateGoal(t, s, before.ID, map[string]any{"title": "new title"}); r.IsError {
		t.Fatalf("update_goal: %s", resultText(r))
	}
	got := mustReadGoal(t, s, before.ID)
	if got.Title != "new title" {
		t.Errorf("title = %q", got.Title)
	}
	if got.Area != before.Area || got.Description != before.Description || got.Status != before.Status ||
		!got.DueDate.Valid || !got.DueDate.Time.Equal(before.DueDate.Time) {
		t.Errorf("omitted fields changed: %+v, was %+v", got, before)
	}
}

// [F1224-151] An empty description or due_date clears the column.
func TestUpdateGoal_EmptyStringClears(t *testing.T) {
	s := newTestWorkSessionServer(t)
	before := seedFullGoal(t, s)
	if r := callUpdateGoal(t, s, before.ID, map[string]any{"description": "", "due_date": ""}); r.IsError {
		t.Fatalf("update_goal: %s", resultText(r))
	}
	got := mustReadGoal(t, s, before.ID)
	if got.Description.Valid || got.DueDate.Valid {
		t.Errorf("description = %+v, due_date = %+v, want both NULL", got.Description, got.DueDate)
	}
}

// [F1224-151] A bad value is an error and the row is untouched; the length caps
// count runes, not bytes.
func TestUpdateGoal_RejectsInvalidValues(t *testing.T) {
	s := newTestWorkSessionServer(t)
	before := seedFullGoal(t, s)
	for name, fields := range map[string]map[string]any{
		"blank area":           {"area": "  "},
		"blank title":          {"title": "  "},
		"unknown status":       {"status": "done"},
		"empty status":         {"status": ""},
		"bad due_date":         {"due_date": "tomorrow"},
		"title too long":       {"title": strings.Repeat("中", 501)},
		"description too long": {"description": strings.Repeat("中", 5001)},
	} {
		t.Run(name, func(t *testing.T) {
			if r := callUpdateGoal(t, s, before.ID, fields); !r.IsError {
				t.Errorf("accepted: %s", resultText(r))
			}
			got := mustReadGoal(t, s, before.ID)
			if got.Title != before.Title || got.Area != before.Area || got.Status != before.Status ||
				got.Description != before.Description || !got.DueDate.Time.Equal(before.DueDate.Time) {
				t.Errorf("row changed: %+v", got)
			}
		})
	}

	t.Run("at the caps", func(t *testing.T) {
		r := callUpdateGoal(t, s, before.ID, map[string]any{
			"title": strings.Repeat("中", 500), "description": strings.Repeat("中", 5000),
		})
		if r.IsError {
			t.Fatalf("update_goal: %s", resultText(r))
		}
	})

	t.Run("missing goal", func(t *testing.T) {
		if r := callUpdateGoal(t, s, uuid.New(), map[string]any{"title": "x"}); resultText(r) != goalNotFoundText {
			t.Errorf("text = %q", resultText(r))
		}
	})
}

// [F1224-151] A goal that is not active can still be edited and keeps its status.
func TestUpdateGoal_NonActiveGoal(t *testing.T) {
	for _, status := range []string{"completed", "archived"} {
		t.Run(status, func(t *testing.T) {
			s := newTestWorkSessionServer(t)
			g := seedFullGoal(t, s)
			if r := callUpdateGoal(t, s, g.ID, map[string]any{"status": status}); r.IsError {
				t.Fatalf("set status: %s", resultText(r))
			}
			if r := callUpdateGoal(t, s, g.ID, map[string]any{"title": "renamed"}); r.IsError {
				t.Fatalf("rename: %s", resultText(r))
			}
			got := mustReadGoal(t, s, g.ID)
			if got.Title != "renamed" || got.Status != status {
				t.Errorf("title %q status %q, want renamed %q", got.Title, got.Status, status)
			}
		})
	}
}

func goalExists(t *testing.T, s *Server, id uuid.UUID) bool {
	t.Helper()
	_, err := s.gtd.GetGoalByID(context.Background(), id)
	return err == nil
}

func deleteGoalTwoCalls(t *testing.T) {
	s := newTestWorkSessionServer(t)
	g := seedFullGoal(t, s)
	token := extractToken(t, callDeleteGoal(t, s, g.ID, nil))
	if !goalExists(t, s, g.ID) {
		t.Fatal("first call deleted the goal")
	}
	r := callDeleteGoal(t, s, g.ID, map[string]any{"confirm": true, "deletion_token": token})
	if r.IsError || goalExists(t, s, g.ID) {
		t.Errorf("confirm: %s", resultText(r))
	}
}

func deleteGoalRefusesTaskToken(t *testing.T) {
	s := newTestWorkSessionServer(t)
	g := seedFullGoal(t, s)
	taskToken := extractToken(t, callDeleteTask(t, s, map[string]any{"task_id": seedTask(t, s).String()}))
	for _, issueGoalToken := range []bool{false, true} {
		if issueGoalToken {
			extractToken(t, callDeleteGoal(t, s, g.ID, nil))
		}
		r := callDeleteGoal(t, s, g.ID, map[string]any{"confirm": true, "deletion_token": taskToken})
		if !r.IsError || !goalExists(t, s, g.ID) {
			t.Fatalf("task token was accepted: %s", resultText(r))
		}
	}
}

func deleteGoalOwnQuota(t *testing.T) {
	s := newTestWorkSessionServer(t)
	base := time.Date(2026, 5, 14, 10, 0, 0, 0, time.UTC)
	s.nowFn = func() time.Time { return base }
	for range maxPendingDeletions {
		s.deleteTokens.Store(goalDeletionKey(uuid.NewString()), deletionToken{
			token: uuid.NewString(), expiresAt: base.Add(deleteTokenTTL),
		})
	}
	if r := callDeleteTask(t, s, map[string]any{"task_id": seedTask(t, s).String()}); r.IsError {
		t.Errorf("delete_task step 1: %s", resultText(r))
	}
	g := seedFullGoal(t, s)
	r := callDeleteGoal(t, s, g.ID, nil)
	if !r.IsError || !strings.Contains(resultText(r), "too many pending deletions") {
		t.Errorf("delete_goal past its quota: %s", resultText(r))
	}
}

func deleteGoalWithProjects(t *testing.T) {
	s := newTestWorkSessionServer(t)
	g := seedFullGoal(t, s)
	if _, err := s.gtd.CreateProject(context.Background(), gtd.CreateProjectParams{
		GoalID: &g.ID, Name: "under-goal", Title: "t",
	}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	token := extractToken(t, callDeleteGoal(t, s, g.ID, nil))
	r := callDeleteGoal(t, s, g.ID, map[string]any{"confirm": true, "deletion_token": token})
	if resultText(r) != "goal has projects; move or delete them first" || !goalExists(t, s, g.ID) {
		t.Errorf("confirm: %q", resultText(r))
	}
}

func deleteGoalMissing(t *testing.T) {
	s := newTestWorkSessionServer(t)
	r := callDeleteGoal(t, s, uuid.New(), nil)
	if resultText(r) != goalNotFoundText || strings.Contains(resultText(r), "deletion_token") {
		t.Errorf("step 1 = %q", resultText(r))
	}
}

// [F1224-152] Deleting takes two calls, and only a token issued for this goal.
func TestDeleteGoal_TwoStepConfirm(t *testing.T) {
	t.Run("first call keeps the goal, the token deletes it", deleteGoalTwoCalls)
	t.Run("a task token does not delete a goal", deleteGoalRefusesTaskToken)
	t.Run("a full goal quota leaves delete_task alone", deleteGoalOwnQuota)
	t.Run("a goal with projects is kept", deleteGoalWithProjects)
	t.Run("a missing goal gets no token", deleteGoalMissing)
}

func seedProjectProposal(t *testing.T, store *wbtsqlite.ProposalStore, goal uuid.UUID) uuid.UUID {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"name": "proposal-" + uuid.NewString(), "title": "t", "goal_id": goal.String(),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	p, err := store.Create(context.Background(), proposal.CreateParams{Type: proposal.TypeProject, Payload: payload})
	if err != nil {
		t.Fatalf("Create proposal: %v", err)
	}
	return p.ID
}

// [F1224-156] Every MCP path that writes a project says "goal not found", and a
// refused proposal stays pending.
func TestMissingGoal_HTTPAndMCPMessages(t *testing.T) {
	ctx := context.Background()
	s := newTestWorkSessionServer(t)
	missing := uuid.New()

	r := callTool(t, s, "create_project", map[string]any{
		"name": "n1", "title": "t", "area": "a", "goal_id": missing.String(),
	}, s.handleCreateProject)
	if !r.IsError || resultText(r) != goalNotFoundText {
		t.Errorf("create_project = %q", resultText(r))
	}

	existing, err := s.gtd.CreateProject(ctx, gtd.CreateProjectParams{Name: "n2", Title: "t"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	r = callTool(t, s, "update_project", map[string]any{
		"project_id": existing.ID.String(), "goal_id": missing.String(),
	}, s.handleUpdateProject)
	if !r.IsError || resultText(r) != goalNotFoundText {
		t.Errorf("update_project = %q", resultText(r))
	}

	assertAcceptRefused(t, s, missing)
}

// assertAcceptRefused drives both MCP accept paths with a project proposal that
// names goal, which does not exist.
func assertAcceptRefused(t *testing.T, s *Server, goal uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	stillPending := func(id uuid.UUID) {
		t.Helper()
		p, err := s.proposal.Get(ctx, id)
		if err != nil || p.Status != string(proposal.StatusPending) {
			t.Errorf("proposal = (%+v, %v), want pending", p, err)
		}
	}

	single := seedProjectProposal(t, s.sqliteProposal, goal)
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"proposal_id": single.String(), "action": "accept"}
	r, err := s.handleConfirmProposal(ctx, req)
	if err != nil || !r.IsError || resultText(r) != goalNotFoundText {
		t.Errorf("confirm_proposal = (%q, %v)", resultText(r), err)
	}
	stillPending(single)

	batch := seedProjectProposal(t, s.sqliteProposal, goal)
	req.Params.Arguments = map[string]any{"ids": []any{batch.String()}, "action": "accept"}
	r, err = s.handleConfirmProposals(ctx, req)
	if err != nil {
		t.Fatalf("confirm_proposals: %v", err)
	}
	var out proposal.BatchConfirmResult
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("decode %q: %v", resultText(r), err)
	}
	if len(out.Results) != 1 || out.Results[0].OK || out.Results[0].ErrMsg != goalNotFoundText {
		t.Errorf("confirm_proposals = %+v", out.Results)
	}
	stillPending(batch)
}
