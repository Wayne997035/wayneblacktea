package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// This file covers the 11 tools_gtd.go handlers that had zero direct test
// coverage before the handler-seam migration (ADR 0001):
// list_projects, create_project, update_project, list_goals, create_goal,
// update_project_status, get_project, log_activity, task_checklist_add_item,
// task_checklist_toggle, task_checklist_complete.

// ---- callXxx helpers ----

func callListProjects(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "list_projects", args, s.handleListProjects)
}

func callCreateProject(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "create_project", args, s.handleCreateProject)
}

func callUpdateProject(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "update_project", args, s.handleUpdateProject)
}

func callListGoals(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "list_goals", args, s.handleListGoals)
}

func callCreateGoal(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "create_goal", args, s.handleCreateGoal)
}

func callUpdateProjectStatus(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "update_project_status", args, s.handleUpdateProjectStatus)
}

func callGetProject(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "get_project", args, s.handleGetProject)
}

func callLogActivity(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "log_activity", args, s.handleLogActivity)
}

func callChecklistAddItem(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "task_checklist_add_item", args, s.handleChecklistAddItem)
}

func callChecklistToggle(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "task_checklist_toggle", args, s.handleChecklistToggle)
}

func callChecklistComplete(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "task_checklist_complete", args, s.handleChecklistComplete)
}

// seedProject creates a project via the store and returns it.
func seedProject(t *testing.T, s *Server, name string) uuid.UUID {
	t.Helper()
	p, err := s.gtd.CreateProject(context.Background(), gtd.CreateProjectParams{
		Name:  name,
		Title: "title-" + name,
		Area:  "engineering",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p.ID
}

// ---- list_projects ----

func TestListProjects_EmptyDB(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListProjects(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("empty DB should succeed, got: %s", resultText(r))
	}
	// [F170-04] list_projects returns a page object now, not a bare array.
	var page struct {
		Projects []json.RawMessage `json:"projects"`
		HasMore  bool              `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &page); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(page.Projects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(page.Projects))
	}
	if page.HasMore {
		t.Error("has_more true on an empty database")
	}
}

// TestListProjects_EmptyDB_ReturnsEmptyArrayNotNull covers the nil-guard
// added for GTD c282cc04 item #3. Asserts on the raw JSON text — json.Unmarshal
// into a slice cannot distinguish "null" from "[]" (both decode to a
// zero-length nil slice), so TestListProjects_EmptyDB above does NOT catch a
// regression here; only a string-level check does.
//
// [F170-04] The response is a page object now, so the check moved from "the
// whole body is []" to "the projects field is [] and never null". The property
// under test is unchanged.
func TestListProjects_EmptyDB_ReturnsEmptyArrayNotNull(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListProjects(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("empty DB should succeed, got: %s", resultText(r))
	}
	got := strings.TrimSpace(resultText(r))
	if !strings.Contains(got, `"projects":[]`) {
		t.Errorf("raw result = %q, want it to contain %q", got, `"projects":[]`)
	}
	if strings.Contains(got, `"projects":null`) {
		t.Errorf("raw result = %q — a nil slice reached the wire as JSON null", got)
	}
}

func TestListProjects_ReturnsSeeded(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r := callListProjects(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), id.String()) {
		t.Errorf("seeded project %s not found in response", id)
	}
}

// TestListProjects_DescriptionTruncatedFlag pins [F0930-14]: list_projects'
// description is a second, list-view-only clip (listDescriptionMaxRunes=500)
// on top of the U13 read-time bound (gtdBodyMaxRunes=20,000) — a row whose
// stored Description exceeds 500 runes must come back cut, and
// description_truncated must say so, so a caller never silently writes a
// truncated value back via update_project.
func TestListProjects_DescriptionTruncatedFlag(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	longDesc := strings.Repeat("測", 1000) // > listDescriptionMaxRunes (500)
	proj, err := s.gtd.CreateProject(ctx, gtd.CreateProjectParams{
		Name:        "proj-" + uuid.NewString()[:8],
		Title:       "Long description project",
		Area:        "engineering",
		Description: longDesc,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	r := callListProjects(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	var out struct {
		Projects []struct {
			ID                   string `json:"id"`
			Description          string `json:"description"`
			DescriptionTruncated bool   `json:"description_truncated"`
		} `json:"projects"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, resultText(r))
	}
	var found bool
	for _, p := range out.Projects {
		if p.ID != proj.ID.String() {
			continue
		}
		found = true
		if !p.DescriptionTruncated {
			t.Error("description_truncated = false for a 1,000-rune description against a 500-rune list cap")
		}
		// +1: clipRunes (tools_context.go) appends a single-rune safetext.ClipMarker
		// ("…") when it truncates, so a clipped field's rune count is
		// maxRunes+1, not maxRunes — same convention every other
		// clipSafe'd field in this codebase follows.
		if runes := utf8.RuneCountInString(p.Description); runes > listDescriptionMaxRunes+1 {
			t.Errorf("description is %d runes, want at most %d (%d cap + safetext.ClipMarker)",
				runes, listDescriptionMaxRunes+1, listDescriptionMaxRunes)
		}
	}
	if !found {
		t.Fatalf("seeded project %s not found in list_projects response: %s", proj.ID, resultText(r))
	}
}

// ---- create_project ----

func TestCreateProject_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	name := "proj-" + uuid.NewString()[:8]
	r := callCreateProject(t, s, map[string]any{
		"name":  name,
		"title": "Title",
		"area":  "engineering",
	})
	if r.IsError {
		t.Fatalf("valid create_project should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), name) {
		t.Errorf("response should contain project name, got: %s", resultText(r))
	}
}

func TestCreateProject_MissingRequiredFields(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	cases := []map[string]any{
		{"title": "t", "area": "a"},
		{"name": "n", "area": "a"},
		{"name": "n", "title": "t"},
	}
	for _, args := range cases {
		r := callCreateProject(t, s, args)
		if !r.IsError {
			t.Fatalf("missing required field must error, args=%v", args)
		}
		want := "name, title and area are required"
		if !strings.HasPrefix(resultText(r), want) {
			t.Errorf("message = %q, want %q", resultText(r), want)
		}
	}
}

func TestCreateProject_InvalidRepoName(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateProject(t, s, map[string]any{
		"name": "proj-" + uuid.NewString()[:8], "title": "t", "area": "a",
		"repo_name": "bad repo name!",
	})
	if !r.IsError {
		t.Fatalf("invalid repo_name must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "repo_name must be") {
		t.Errorf("error should mention repo_name format, got: %s", resultText(r))
	}
}

func TestCreateProject_DuplicateName(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	name := "proj-" + uuid.NewString()[:8]
	first := callCreateProject(t, s, map[string]any{"name": name, "title": "t", "area": "a"})
	if first.IsError {
		t.Fatalf("first create must succeed, got: %s", resultText(first))
	}
	second := callCreateProject(t, s, map[string]any{"name": name, "title": "t2", "area": "a"})
	if !second.IsError {
		t.Fatalf("duplicate name must error, got: %s", resultText(second))
	}
	if resultText(second) != "project name already exists" {
		t.Errorf("message = %q, want %q", resultText(second), "project name already exists")
	}
}

func TestCreateProject_InvalidGoalIDUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateProject(t, s, map[string]any{
		"name": "proj-" + uuid.NewString()[:8], "title": "t", "area": "a",
		"goal_id": "not-a-uuid",
	})
	if !r.IsError {
		t.Fatalf("invalid goal_id must error, got: %s", resultText(r))
	}
	if resultText(r) != "invalid goal_id UUID" {
		t.Errorf("message = %q, want %q", resultText(r), "invalid goal_id UUID")
	}
}

// ---- update_project ----

func TestUpdateProject_HappyPath_PartialUpdate(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])

	r := callUpdateProject(t, s, map[string]any{
		"project_id": id.String(),
		"title":      "new title",
	})
	if r.IsError {
		t.Fatalf("update should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "new title") {
		t.Errorf("updated title not in response, got: %s", resultText(r))
	}
	// area was omitted — must be preserved (still "engineering" from seedProject).
	if !strings.Contains(resultText(r), "engineering") {
		t.Errorf("preserved area not in response, got: %s", resultText(r))
	}
}

func TestUpdateProject_MissingProjectID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callUpdateProject(t, s, map[string]any{"title": "x"})
	if !r.IsError {
		t.Fatalf("missing project_id must error, got: %s", resultText(r))
	}
	if !strings.HasPrefix(resultText(r), "project_id is required") {
		t.Errorf("message = %q, want %q", resultText(r), "project_id is required")
	}
}

func TestUpdateProject_InvalidUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callUpdateProject(t, s, map[string]any{"project_id": "not-a-uuid"})
	if !r.IsError {
		t.Fatalf("invalid UUID must error, got: %s", resultText(r))
	}
	if resultText(r) != errMsgInvalidProjectIDUUID {
		t.Errorf("message = %q, want %q", resultText(r), errMsgInvalidProjectIDUUID)
	}
}

func TestUpdateProject_NotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callUpdateProject(t, s, map[string]any{"project_id": uuid.New().String(), "title": "x"})
	if !r.IsError {
		t.Fatalf("nonexistent project must error, got: %s", resultText(r))
	}
	if resultText(r) != "project not found" {
		t.Errorf("message = %q, want %q", resultText(r), "project not found")
	}
}

// wantProjectStatusEnumMsg is the spec's required rejection text for an
// invalid update_project / update_project_status status value — a literal
// the test owns independently of production's errMsgInvalidProjectStatus, so
// a typo in that production constant still fails these tests instead of the
// assertion validating itself against whatever the handler happens to emit.
const wantProjectStatusEnumMsg = "status must be one of: active, completed, archived, on_hold"

func TestUpdateProject_InvalidStatusEnum(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r := callUpdateProject(t, s, map[string]any{"project_id": id.String(), "status": "bogus"})
	if !r.IsError {
		t.Fatalf("invalid status must error, got: %s", resultText(r))
	}
	want := wantProjectStatusEnumMsg
	if resultText(r) != want {
		t.Errorf("message = %q, want %q", resultText(r), want)
	}
}

func TestUpdateProject_TitleExceedsMaxLength(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r := callUpdateProject(t, s, map[string]any{
		"project_id": id.String(),
		"title":      strings.Repeat("a", 501),
	})
	if !r.IsError {
		t.Fatalf("title over 500 chars must error, got: %s", resultText(r))
	}
	if resultText(r) != "title exceeds 500 characters" {
		t.Errorf("message = %q, want %q", resultText(r), "title exceeds 500 characters")
	}
}

func TestUpdateProject_RepoNameClearedOnExplicitEmpty(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	// Set repo_name first.
	set := callUpdateProject(t, s, map[string]any{"project_id": id.String(), "repo_name": "wayneblacktea"})
	if set.IsError {
		t.Fatalf("setting repo_name should succeed, got: %s", resultText(set))
	}
	// Explicit empty clears it.
	clear := callUpdateProject(t, s, map[string]any{"project_id": id.String(), "repo_name": ""})
	if clear.IsError {
		t.Fatalf("clearing repo_name should succeed, got: %s", resultText(clear))
	}
	got, err := s.gtd.GetProjectByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetProjectByID: %v", err)
	}
	if got.RepoName.Valid && got.RepoName.String != "" {
		t.Errorf("repo_name should be cleared, got: %+v", got.RepoName)
	}
}

// ---- list_goals ----

func TestListGoals_EmptyDB(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListGoals(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("empty DB should succeed, got: %s", resultText(r))
	}
	// [F170-05] list_goals returns a page object now, not a bare array.
	var page struct {
		Goals   []json.RawMessage `json:"goals"`
		HasMore bool              `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &page); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(page.Goals) != 0 {
		t.Errorf("expected 0 goals, got %d", len(page.Goals))
	}
	if page.HasMore {
		t.Error("has_more true on an empty database")
	}
}

// TestListGoals_EmptyDB_ReturnsEmptyArrayNotNull covers the nil-guard added
// for GTD c282cc04 item #3 — see TestListProjects_EmptyDB_ReturnsEmptyArrayNotNull
// doc comment for why this must be a raw-string check, not json.Unmarshal.
func TestListGoals_EmptyDB_ReturnsEmptyArrayNotNull(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListGoals(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("empty DB should succeed, got: %s", resultText(r))
	}
	got := strings.TrimSpace(resultText(r))
	if !strings.Contains(got, `"goals":[]`) { // [F170-05] page object, see list_projects twin
		t.Errorf("raw result = %q, want it to contain %q", got, `"goals":[]`)
	}
	if strings.Contains(got, `"goals":null`) {
		t.Errorf("raw result = %q — a nil slice reached the wire as JSON null", got)
	}
}

func TestListGoals_ReturnsSeeded(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateGoal(t, s, map[string]any{"title": "goal-1", "area": "career"})
	if r.IsError {
		t.Fatalf("create_goal should succeed, got: %s", resultText(r))
	}
	list := callListGoals(t, s, map[string]any{})
	if list.IsError {
		t.Fatalf("list_goals should succeed, got: %s", resultText(list))
	}
	if !strings.Contains(resultText(list), "goal-1") {
		t.Errorf("seeded goal not found, got: %s", resultText(list))
	}
}

// TestListGoals_DescriptionTruncatedFlag is [F0930-14]'s list_goals half of
// TestListProjects_DescriptionTruncatedFlag above — same 500-rune list-view
// clip, same description_truncated contract. list_goals has no single-goal
// read tool today (no get_goal), so this list projection is currently the
// ONLY way to read a goal's description at all.
func TestListGoals_DescriptionTruncatedFlag(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	longDesc := strings.Repeat("測", 1000) // > listDescriptionMaxRunes (500)
	goal, err := s.gtd.CreateGoal(ctx, gtd.CreateGoalParams{
		Title:       "Long description goal",
		Area:        "career",
		Description: longDesc,
	})
	if err != nil {
		t.Fatalf("CreateGoal: %v", err)
	}

	r := callListGoals(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	var out struct {
		Goals []struct {
			ID                   string `json:"id"`
			Description          string `json:"description"`
			DescriptionTruncated bool   `json:"description_truncated"`
		} `json:"goals"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, resultText(r))
	}
	var found bool
	for _, g := range out.Goals {
		if g.ID != goal.ID.String() {
			continue
		}
		found = true
		if !g.DescriptionTruncated {
			t.Error("description_truncated = false for a 1,000-rune description against a 500-rune list cap")
		}
		// +1: see TestListProjects_DescriptionTruncatedFlag's comment above —
		// clipRunes appends a single-rune safetext.ClipMarker on truncation.
		if runes := utf8.RuneCountInString(g.Description); runes > listDescriptionMaxRunes+1 {
			t.Errorf("description is %d runes, want at most %d (%d cap + safetext.ClipMarker)",
				runes, listDescriptionMaxRunes+1, listDescriptionMaxRunes)
		}
	}
	if !found {
		t.Fatalf("seeded goal %s not found in list_goals response: %s", goal.ID, resultText(r))
	}
}

// ---- create_goal ----

func TestCreateGoal_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateGoal(t, s, map[string]any{"title": "ship v2", "area": "career"})
	if r.IsError {
		t.Fatalf("valid create_goal should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "ship v2") {
		t.Errorf("title not in response, got: %s", resultText(r))
	}
}

func TestCreateGoal_MissingRequiredFields(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	cases := []map[string]any{
		{"area": "career"},
		{"title": "t"},
	}
	for _, args := range cases {
		r := callCreateGoal(t, s, args)
		if !r.IsError {
			t.Fatalf("missing required field must error, args=%v", args)
		}
		want := "title and area are required"
		if !strings.HasPrefix(resultText(r), want) {
			t.Errorf("message = %q, want %q", resultText(r), want)
		}
	}
}

func TestCreateGoal_InvalidDueDate(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateGoal(t, s, map[string]any{"title": "t", "area": "a", "due_date": "not-a-date"})
	if !r.IsError {
		t.Fatalf("invalid due_date must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "RFC3339") {
		t.Errorf("error should mention RFC3339, got: %s", resultText(r))
	}
}

func TestCreateGoal_ValidDueDate(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callCreateGoal(t, s, map[string]any{"title": "t", "area": "a", "due_date": "2026-12-31T00:00:00Z"})
	if r.IsError {
		t.Fatalf("valid due_date should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "2026-12-31") {
		t.Errorf("due_date not in response, got: %s", resultText(r))
	}
}

// ---- update_project_status ----

func TestUpdateProjectStatus_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r := callUpdateProjectStatus(t, s, map[string]any{"project_id": id.String(), "status": "completed"})
	if r.IsError {
		t.Fatalf("valid status update should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), `"completed"`) {
		t.Errorf("status not updated in response, got: %s", resultText(r))
	}
}

func TestUpdateProjectStatus_MissingFields(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])

	r := callUpdateProjectStatus(t, s, map[string]any{"status": "completed"})
	if !r.IsError || !strings.HasPrefix(resultText(r), "project_id is required") {
		t.Errorf("missing project_id: got %q, want %q", resultText(r), "project_id is required")
	}

	r = callUpdateProjectStatus(t, s, map[string]any{"project_id": id.String()})
	if !r.IsError || !strings.HasPrefix(resultText(r), "status is required") {
		t.Errorf("missing status: got %q, want %q", resultText(r), "status is required")
	}
}

func TestUpdateProjectStatus_InvalidEnum(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r := callUpdateProjectStatus(t, s, map[string]any{"project_id": id.String(), "status": "bogus"})
	if !r.IsError {
		t.Fatalf("invalid status must error, got: %s", resultText(r))
	}
	want := wantProjectStatusEnumMsg
	if resultText(r) != want {
		t.Errorf("message = %q, want %q", resultText(r), want)
	}
}

func TestUpdateProjectStatus_NotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callUpdateProjectStatus(t, s, map[string]any{"project_id": uuid.New().String(), "status": "completed"})
	if !r.IsError || resultText(r) != "project not found" {
		t.Errorf("got %q, want %q", resultText(r), "project not found")
	}
}

// TestUpdateProjectStatus_SchemaDeclaresEnum is [F1003-01]'s schema-level
// proof: update_project_status's registered InputSchema must now advertise
// the same enum update_project's status field already carries
// (tools_gtd.go:190). Before the fix, "enum" was absent from this field's
// schema entirely — this failed red on main.
func TestUpdateProjectStatus_SchemaDeclaresEnum(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	tool := ms.GetTool("update_project_status")
	if tool == nil {
		t.Fatal("update_project_status not registered on MCPServer()")
	}
	prop, ok := tool.Tool.InputSchema.Properties["status"].(map[string]any)
	if !ok {
		t.Fatalf("status property = %#v, want map[string]any", tool.Tool.InputSchema.Properties["status"])
	}
	got, ok := prop["enum"].([]string)
	if !ok {
		t.Fatalf("status enum = %#v, want []string", prop["enum"])
	}
	want := []string{"active", "completed", "archived", "on_hold"}
	if len(got) != len(want) {
		t.Fatalf("status enum = %v, want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("status enum[%d] = %q, want %q", i, got[i], v)
		}
	}
}

// TestUpdateProjectStatus_HandlerRejectsInvalidStatusDirectly is [F1003-01]'s
// defence-in-depth proof: handleUpdateProjectStatus's own switch-default must
// still reject an invalid status when called directly, bypassing the seam's
// new Enum check entirely (unlike TestUpdateProjectStatus_InvalidEnum above,
// which now gets intercepted one layer earlier by validateConstraints). The
// error text is byte-identical to the seam's, matching the spec's
// no-caller-visible-change requirement.
func TestUpdateProjectStatus_HandlerRejectsInvalidStatusDirectly(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedProject(t, s, "proj-"+uuid.NewString()[:8])
	r, err := s.handleUpdateProjectStatus(context.Background(), UpdateProjectStatusArgs{
		ProjectID: id,
		Status:    "bogus",
	})
	if err != nil {
		t.Fatalf("handleUpdateProjectStatus error: %v", err)
	}
	if !r.IsError {
		t.Fatalf("handler's own switch-default must still reject an invalid status, got: %s", resultText(r))
	}
	want := wantProjectStatusEnumMsg
	if resultText(r) != want {
		t.Errorf("message = %q, want %q", resultText(r), want)
	}
}

// ---- get_project ----

func TestGetProject_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	name := "proj-" + uuid.NewString()[:8]
	seedProject(t, s, name)
	r := callGetProject(t, s, map[string]any{"name": name})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), name) {
		t.Errorf("project name not in response, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "recent_decisions") {
		t.Errorf("response should include recent_decisions envelope, got: %s", resultText(r))
	}
}

// TestGetProject_NoDecisions_ReturnsEmptyArrayNotNull covers the nil-guard
// on the embedded recent_decisions field (GTD c282cc04 item #3). A project
// with zero logged decisions must serialize "recent_decisions":[] — a
// string-level check because json.Unmarshal into a slice cannot distinguish
// "null" from "[]" on the wire.
func TestGetProject_NoDecisions_ReturnsEmptyArrayNotNull(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	name := "proj-" + uuid.NewString()[:8]
	seedProject(t, s, name)
	r := callGetProject(t, s, map[string]any{"name": name})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	// jsonText marshals compact, so the wire format has no space after the
	// colon — match that shape.
	if !strings.Contains(resultText(r), `"recent_decisions":[]`) {
		t.Errorf(`expected raw JSON to contain "recent_decisions":[], got: %s`, resultText(r))
	}
	if strings.Contains(resultText(r), `"recent_decisions":null`) {
		t.Errorf(`recent_decisions must never serialize as null, got: %s`, resultText(r))
	}
}

func TestGetProject_MissingName(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callGetProject(t, s, map[string]any{})
	if !r.IsError || !strings.HasPrefix(resultText(r), "name is required") {
		t.Errorf("got %q, want %q", resultText(r), "name is required")
	}
}

func TestGetProject_NotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callGetProject(t, s, map[string]any{"name": "does-not-exist"})
	if !r.IsError {
		t.Fatalf("nonexistent project must error, got: %s", resultText(r))
	}
	want := `project "does-not-exist" not found`
	if resultText(r) != want {
		t.Errorf("message = %q, want %q", resultText(r), want)
	}
}

// ---- log_activity ----

func TestLogActivity_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callLogActivity(t, s, map[string]any{"actor": "claude-code", "action": "did something"})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if resultText(r) != "activity logged" {
		t.Errorf("message = %q, want %q", resultText(r), "activity logged")
	}
}

func TestLogActivity_MissingRequiredFields(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	cases := []map[string]any{
		{"action": "did something"},
		{"actor": "claude-code"},
	}
	for _, args := range cases {
		r := callLogActivity(t, s, args)
		want := "actor and action are required"
		if !r.IsError || !strings.HasPrefix(resultText(r), want) {
			t.Errorf("args=%v: got %q, want %q", args, resultText(r), want)
		}
	}
}

func TestLogActivity_InvalidProjectIDUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callLogActivity(t, s, map[string]any{
		"actor": "claude-code", "action": "did something", "project_id": "not-a-uuid",
	})
	if !r.IsError || resultText(r) != errMsgInvalidProjectIDUUID {
		t.Errorf("got %q, want %q", resultText(r), errMsgInvalidProjectIDUUID)
	}
}

// TestLogActivityTool_ReservedActionIsRefused is SEC-PR191-02's MCP-surface
// half: log_activity must refuse to write a row whose action names one of
// the three values only the delete/restore transactions themselves may
// produce, including case/whitespace variants — the message must say why
// (contain "reserved") without echoing back the caller's own notes, and no
// row may reach activity_log.
func TestLogActivityTool_ReservedActionIsRefused(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)

	cases := []string{
		"project_deleted", "task_deleted", "project_restored",
		"Project_Deleted", " project_deleted ", "TASK_DELETED",
	}
	forgedNotesPayload := "forged-audit-row-payload-should-not-echo"
	for _, action := range cases {
		t.Run(action, func(t *testing.T) {
			r := callLogActivity(t, s, map[string]any{
				"actor": "claude-code", "action": action, "notes": forgedNotesPayload,
			})
			if !r.IsError {
				t.Fatalf("action %q: expected an error result, got success: %s", action, resultText(r))
			}
			got := resultText(r)
			if !strings.Contains(got, "reserved") {
				t.Errorf("action %q: message = %q, want it to contain %q", action, got, "reserved")
			}
			if strings.Contains(got, forgedNotesPayload) {
				t.Errorf("action %q: message echoed the caller's notes: %q", action, got)
			}
		})
	}
}

// ---- task_checklist_add_item ----

func TestChecklistAddItem_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s)
	r := callChecklistAddItem(t, s, map[string]any{"task_id": id.String(), "title": "step one"})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "step one") {
		t.Errorf("item title not in response, got: %s", resultText(r))
	}
}

func TestChecklistAddItem_MissingTaskID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callChecklistAddItem(t, s, map[string]any{"title": "step one"})
	if !r.IsError || !strings.HasPrefix(resultText(r), "task_id is required") {
		t.Errorf("got %q, want %q", resultText(r), "task_id is required")
	}
}

func TestChecklistAddItem_MissingTitle(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s)
	r := callChecklistAddItem(t, s, map[string]any{"task_id": id.String()})
	if !r.IsError || !strings.HasPrefix(resultText(r), wantTitleRequired) {
		t.Errorf("got %q, want %q", resultText(r), wantTitleRequired)
	}
}

func TestChecklistAddItem_TitleExceedsMaxLength(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s)
	r := callChecklistAddItem(t, s, map[string]any{
		"task_id": id.String(), "title": strings.Repeat("a", 501),
	})
	if !r.IsError || resultText(r) != "title exceeds 500 characters" {
		t.Errorf("got %q, want %q", resultText(r), "title exceeds 500 characters")
	}
}

func TestChecklistAddItem_FileRefAndNotesExceedMaxLength(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s)

	r := callChecklistAddItem(t, s, map[string]any{
		"task_id": id.String(), "title": "x", "file_ref": strings.Repeat("a", 2001),
	})
	if !r.IsError || resultText(r) != "file_ref exceeds 2000 characters" {
		t.Errorf("file_ref: got %q, want %q", resultText(r), "file_ref exceeds 2000 characters")
	}

	r = callChecklistAddItem(t, s, map[string]any{
		"task_id": id.String(), "title": "x", "notes": strings.Repeat("a", 2001),
	})
	if !r.IsError || resultText(r) != "notes exceeds 2000 characters" {
		t.Errorf("notes: got %q, want %q", resultText(r), "notes exceeds 2000 characters")
	}
}

// TestChecklistAddItem_TitleAllControlChars_BlankAfterSanitisation verifies a
// title made entirely of control characters passes the seam's raw-value
// required/maxLength checks (non-empty, under the cap) but is still rejected
// once sanitised down to an empty string — business logic the seam cannot
// express (it only sees the pre-sanitised value).
func TestChecklistAddItem_TitleAllControlChars_BlankAfterSanitisation(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s)
	r := callChecklistAddItem(t, s, map[string]any{"task_id": id.String(), "title": "\x01\x02\x03"})
	if !r.IsError || resultText(r) != "title must not be blank after sanitisation" {
		t.Errorf("got %q, want %q", resultText(r), "title must not be blank after sanitisation")
	}
}

func TestChecklistAddItem_TaskNotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callChecklistAddItem(t, s, map[string]any{"task_id": uuid.New().String(), "title": "x"})
	if !r.IsError || resultText(r) != "task not found" {
		t.Errorf("got %q, want %q", resultText(r), "task not found")
	}
}

// ---- task_checklist_toggle ----

func seedChecklistItem(t *testing.T, s *Server, taskID uuid.UUID) uuid.UUID {
	t.Helper()
	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	item := gtd.ChecklistItem{ID: uuid.New(), Title: "item"}
	items, err := s.gtd.AddChecklistItem(context.Background(), taskID, wsID, item)
	if err != nil {
		t.Fatalf("AddChecklistItem: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("expected at least one checklist item after AddChecklistItem")
	}
	return items[len(items)-1].ID
}

func TestChecklistToggle_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	itemID := seedChecklistItem(t, s, taskID)

	r := callChecklistToggle(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": itemID.String(), "done": true,
	})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), `"done":true`) {
		t.Errorf("item should be marked done, got: %s", resultText(r))
	}
}

func TestChecklistToggle_MissingDone(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	itemID := seedChecklistItem(t, s, taskID)
	r := callChecklistToggle(t, s, map[string]any{"task_id": taskID.String(), "item_id": itemID.String()})
	if !r.IsError || !strings.HasPrefix(resultText(r), "done is required") {
		t.Errorf("got %q, want %q", resultText(r), "done is required")
	}
}

func TestChecklistToggle_TaskOrItemNotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	r := callChecklistToggle(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": uuid.New().String(), "done": true,
	})
	if !r.IsError || resultText(r) != "task or item not found" {
		t.Errorf("got %q, want %q", resultText(r), "task or item not found")
	}
}

func TestChecklistToggle_EvidenceURLExceedsMaxLength(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	itemID := seedChecklistItem(t, s, taskID)
	r := callChecklistToggle(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": itemID.String(), "done": true,
		"evidence_url": strings.Repeat("a", 2001),
	})
	if !r.IsError || resultText(r) != "evidence_url exceeds 2000 characters" {
		t.Errorf("got %q, want %q", resultText(r), "evidence_url exceeds 2000 characters")
	}
}

func TestChecklistToggle_InvalidItemIDUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	r := callChecklistToggle(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": "not-a-uuid", "done": true,
	})
	if !r.IsError || resultText(r) != "invalid item_id UUID" {
		t.Errorf("got %q, want %q", resultText(r), "invalid item_id UUID")
	}
}

// ---- task_checklist_complete ----

func TestChecklistComplete_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	itemID := seedChecklistItem(t, s, taskID)

	r := callChecklistComplete(t, s, map[string]any{"task_id": taskID.String(), "item_id": itemID.String()})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), `"done":true`) {
		t.Errorf("item should be marked done, got: %s", resultText(r))
	}
}

func TestChecklistComplete_MissingItemID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	r := callChecklistComplete(t, s, map[string]any{"task_id": taskID.String()})
	if !r.IsError || !strings.HasPrefix(resultText(r), "item_id is required") {
		t.Errorf("got %q, want %q", resultText(r), "item_id is required")
	}
}

func TestChecklistComplete_TaskOrItemNotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	r := callChecklistComplete(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": uuid.New().String(),
	})
	if !r.IsError || resultText(r) != "task or item not found" {
		t.Errorf("got %q, want %q", resultText(r), "task or item not found")
	}
}

// checklistItemJSON mirrors gtd.ChecklistItem's JSON shape for parsing
// task_checklist_complete/task_checklist_toggle responses in tests below.
type checklistItemJSON struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Done        bool    `json:"done"`
	EvidenceURL string  `json:"evidence_url,omitempty"`
	CompletedAt *string `json:"completed_at,omitempty"`
}

// findChecklistItem returns the entry matching id, failing the test if absent.
func findChecklistItem(t *testing.T, items []checklistItemJSON, id string) checklistItemJSON {
	t.Helper()
	for _, it := range items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("item %s not found in response: %+v", id, items)
	return checklistItemJSON{}
}

// TestChecklistComplete_MatchesToggleEquivalence is H2's (F0929-61)
// successor-equivalence proof: task_checklist_complete(task_id, item_id) and
// task_checklist_toggle(task_id, item_id, done=true) (no evidence_url) must
// produce byte-identical per-item shape — done=true, completed_at set, no
// evidence_url — confirming the DEPRECATED description change carries no
// behavior change.
func TestChecklistComplete_MatchesToggleEquivalence(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	taskID := seedTask(t, s)
	itemA := seedChecklistItem(t, s, taskID)
	itemB := seedChecklistItem(t, s, taskID)

	completeRes := callChecklistComplete(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": itemA.String(),
	})
	if completeRes.IsError {
		t.Fatalf("task_checklist_complete should succeed, got: %s", resultText(completeRes))
	}
	var completeItems []checklistItemJSON
	if err := json.Unmarshal([]byte(resultText(completeRes)), &completeItems); err != nil {
		t.Fatalf("unmarshal task_checklist_complete response: %v\nraw=%s", err, resultText(completeRes))
	}
	gotA := findChecklistItem(t, completeItems, itemA.String())

	toggleRes := callChecklistToggle(t, s, map[string]any{
		"task_id": taskID.String(), "item_id": itemB.String(), "done": true,
	})
	if toggleRes.IsError {
		t.Fatalf("task_checklist_toggle should succeed, got: %s", resultText(toggleRes))
	}
	var toggleItems []checklistItemJSON
	if err := json.Unmarshal([]byte(resultText(toggleRes)), &toggleItems); err != nil {
		t.Fatalf("unmarshal task_checklist_toggle response: %v\nraw=%s", err, resultText(toggleRes))
	}
	gotB := findChecklistItem(t, toggleItems, itemB.String())

	if gotA.Done != true || gotB.Done != true {
		t.Errorf("both items must be done=true, got A.Done=%v B.Done=%v", gotA.Done, gotB.Done)
	}
	if gotA.CompletedAt == nil || *gotA.CompletedAt == "" {
		t.Error("task_checklist_complete's item must have completed_at set")
	}
	if gotB.CompletedAt == nil || *gotB.CompletedAt == "" {
		t.Error("task_checklist_toggle(done=true)'s item must have completed_at set")
	}
	if gotA.EvidenceURL != "" || gotB.EvidenceURL != "" {
		t.Errorf("neither call supplied evidence_url, both must be empty, got A=%q B=%q",
			gotA.EvidenceURL, gotB.EvidenceURL)
	}
}

// TestChecklistComplete_DescriptionIsDeprecated is H2's (F0929-61)
// description-prefix proof: the registered tool's description must start
// with "DEPRECATED:" and name task_checklist_toggle as successor.
func TestChecklistComplete_DescriptionIsDeprecated(t *testing.T) {
	t.Parallel()
	ms := server.NewMCPServer("test", "0.0.0")
	(&Server{}).registerGTDTools(ms)

	entry, ok := ms.ListTools()["task_checklist_complete"]
	if !ok {
		t.Fatal("task_checklist_complete is not registered")
	}
	desc := entry.Tool.Description
	if !strings.HasPrefix(desc, "DEPRECATED:") {
		t.Errorf("description does not start with DEPRECATED:, got %q", desc)
	}
	if !strings.Contains(desc, "task_checklist_toggle") {
		t.Errorf("description does not name successor task_checklist_toggle, got %q", desc)
	}
}
