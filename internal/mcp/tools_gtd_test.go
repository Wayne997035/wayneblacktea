package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// outcomeResultUnknown is the draft result complete_task auto-seeds. Declared
// in this file (which carries the same build constraints as its only user) so
// it stays available under every build tag combination.
const outcomeResultUnknown = "unknown"

// spyOutcomeStore is a test-local spy implementing all 10 methods of
// outcome.StoreIface. It counts total calls across every method so a test can
// assert "the outcome layer was never touched" with a single check. Values
// returned are minimal fixtures — callers of this spy only exercise control
// flow, not outcome data itself.
type spyOutcomeStore struct {
	calls int
}

func (sp *spyOutcomeStore) CreateOutcome(_ context.Context, _ outcome.CreateOutcomeParams) (outcome.Outcome, error) {
	sp.calls++
	return outcome.Outcome{ID: uuid.New()}, nil
}

func (sp *spyOutcomeStore) GetOutcomeByID(_ context.Context, id uuid.UUID, _ *uuid.UUID) (outcome.Outcome, error) {
	sp.calls++
	return outcome.Outcome{ID: id}, nil
}

func (sp *spyOutcomeStore) ListRecentOutcomes(_ context.Context, _ *uuid.UUID, _ string, _ int) ([]outcome.Outcome, error) {
	sp.calls++
	return nil, nil
}

func (sp *spyOutcomeStore) CreateEvaluation(_ context.Context, _ outcome.CreateEvaluationParams) (outcome.Evaluation, error) {
	sp.calls++
	return outcome.Evaluation{ID: uuid.New()}, nil
}

func (sp *spyOutcomeStore) ListEvaluationsByOutcomeID(_ context.Context, _ uuid.UUID, _ *uuid.UUID) ([]outcome.Evaluation, error) {
	sp.calls++
	return nil, nil
}

func (sp *spyOutcomeStore) ListFailedOutcomes(_ context.Context, _ *uuid.UUID, _ int) ([]outcome.Outcome, error) {
	sp.calls++
	return nil, nil
}

func (sp *spyOutcomeStore) PruneOlderThan(_ context.Context, _ time.Time) (int64, error) {
	sp.calls++
	return 0, nil
}

func (sp *spyOutcomeStore) ExistsForEntity(_ context.Context, _ *uuid.UUID, _ string, _ uuid.UUID) (bool, error) {
	sp.calls++
	return false, nil
}

func (sp *spyOutcomeStore) GetLatestForEntity(_ context.Context, _ *uuid.UUID, _ string, _ uuid.UUID) (outcome.Outcome, error) {
	sp.calls++
	return outcome.Outcome{}, outcome.ErrNotFound
}

func (sp *spyOutcomeStore) FinalizeDraft(_ context.Context, id uuid.UUID, _ outcome.CreateOutcomeParams) (outcome.Outcome, error) {
	sp.calls++
	return outcome.Outcome{ID: id}, nil
}

func (sp *spyOutcomeStore) SeedDraft(_ context.Context, _ *uuid.UUID, _ string, _ uuid.UUID) (outcome.Outcome, bool, error) {
	sp.calls++
	return outcome.Outcome{ID: uuid.New()}, true, nil
}

// Compile-time guarantee that the spy satisfies the full interface.
var _ outcome.StoreIface = (*spyOutcomeStore)(nil)

// TestStrictVagueness_ParseBool verifies that validator.StrictModeEnabled
// (the single-source gate every MCP tool now reads) accepts the canonical
// strconv.ParseBool truthy/falsy set ("1", "t", "true", "True", "TRUE", "T"
// → true; "0", "false", "f", empty, anything not in the truthy set → false).
//
// Round-1 follow-up GTD 6cda1ce2: tightens the previous exact-"true" match
// so operators don't get caught out by `WBT_STRICT_VAGUENESS=1` silently
// running in warn mode. Dedup follow-up: this package no longer owns its own
// copy of the reader — see internal/validator/task_input.go.
func TestStrictVagueness_ParseBool(t *testing.T) {
	// Not parallel: uses t.Setenv(WBT_STRICT_VAGUENESS), which panics in parallel tests.
	cases := []struct {
		name string
		env  string
		want bool
	}{
		{"truthy_1", "1", true},
		{"truthy_lower_t", "t", true},
		{"truthy_upper_T", "T", true},
		{"truthy_true", "true", true},
		{"truthy_True", "True", true},
		{"truthy_TRUE", "TRUE", true},
		{"falsy_0", "0", false},
		{"falsy_false", "false", false},
		{"falsy_empty", "", false},
		{"invalid_garbage_falsy", "yes", false},
		{"invalid_two_falsy", "2", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WBT_STRICT_VAGUENESS", tc.env)
			if got := validator.StrictModeEnabled(); got != tc.want {
				t.Errorf("StrictModeEnabled() with env=%q = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

// ---- helpers ----

// callTool routes args through the full seam (validate + decode) for
// toolName before invoking fn, exactly as MCPServer() wires the real tool.
// Used by every callXxx helper below so tests exercise the same validation
// path a real MCP client hits, not just the handler's business logic.
//
// s MUST be the same *Server whose handler method fn is bound to — seam()'s
// task_id-prefix pass-0 (F0930-18) resolves against s.gtd, so passing the
// wrong Server here would validate against one database and run fn against
// another.
func callTool[T any](
	t *testing.T, s *Server, toolName string, args map[string]any,
	fn func(context.Context, T) (*mcpmsg.CallToolResult, error),
) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	res, err := seam(s, toolName, fn)(context.Background(), req)
	if err != nil {
		t.Fatalf("%s error: %v", toolName, err)
	}
	return res
}

// callListTasks invokes list_tasks (seam + handleListTasks) with the given args.
func callListTasks(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "list_tasks", args, s.handleListTasks)
}

// callGetTask invokes get_task (seam + handleGetTask) with the given args.
func callGetTask(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "get_task", args, s.handleGetTask)
}

// callSetTaskStatus invokes set_task_status (seam + handleSetTaskStatus) with the given args.
func callSetTaskStatus(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "set_task_status", args, s.handleSetTaskStatus)
}

// callCompleteTask invokes complete_task (seam + handleCompleteTask) with the given args.
func callCompleteTask(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	return callTool(t, s, "complete_task", args, s.handleCompleteTask)
}

// seedTaskWithDueDate creates a task via the store (bypasses MCP handler due_date check).
// Assignee is always set to a canonical actor because some callers transition
// the seeded task to in_progress, which the P6.7 domain-layer gate requires
// an owner for; tests that specifically exercise the no-assignee case use
// seedTask (tools_gtd_delete_test.go) instead.
func seedTaskWithDueDate(t *testing.T, s *Server, status string) uuid.UUID {
	t.Helper()
	due := time.Now().Add(24 * time.Hour)
	p := gtd.CreateTaskParams{
		Title:    "task-" + uuid.NewString(),
		DueDate:  &due,
		Assignee: "claude",
	}
	task, err := s.gtd.CreateTask(context.Background(), p)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if status != "" && status != taskStatusPending {
		_, err = s.gtd.UpdateTaskStatus(context.Background(), task.ID, gtd.TaskStatus(status))
		if err != nil {
			t.Fatalf("UpdateTaskStatus to %q: %v", status, err)
		}
	}
	return task.ID
}

// ---- handleListTasks tests ----

func TestListTasks_InvalidStatus(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{"status": "unknown"})
	if !r.IsError {
		t.Fatalf("invalid status must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "status must be") {
		t.Errorf("error should mention valid statuses, got: %s", resultText(r))
	}
}

func TestListTasks_EmptyDB_ReturnsEmptySlice(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("empty DB should succeed, got: %s", resultText(r))
	}
	var out struct {
		Tasks    []any `json:"tasks"`
		Returned int   `json:"returned"`
		HasMore  bool  `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Returned != 0 || out.HasMore {
		t.Errorf("empty DB: returned=%d has_more=%v, want 0/false", out.Returned, out.HasMore)
	}
}

// [F1208-70] default page size is 10.
func TestListTasks_LimitZeroDefaultsTo10(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	// Just verify the call succeeds — limit defaulting is internal.
	r := callListTasks(t, s, map[string]any{"limit": float64(0)})
	if r.IsError {
		t.Fatalf("limit=0 should succeed (defaulted to 10), got: %s", resultText(r))
	}
	var out struct {
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Limit != 10 {
		t.Errorf("limit=0 should default to 10, got %d", out.Limit)
	}
}

// [F1208-70] default page size is 10.
func TestListTasks_LimitNegativeDefaultsTo10(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{"limit": float64(-5)})
	if r.IsError {
		t.Fatalf("limit=-5 should succeed, got: %s", resultText(r))
	}
	var out struct {
		Limit int `json:"limit"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if out.Limit != 10 {
		t.Errorf("limit<0 should default to 10, got %d", out.Limit)
	}
}

// TestListTasks_LimitClampedTo100 replaces TestListTasks_LimitClampsTo200 —
// [F0930-12] tightened list_tasks' max from 200 to 100 (D5); the old test
// asserted the exact value this dispatch changes, so it is renamed and its
// assertion updated rather than kept alongside a second, contradictory test.
func TestListTasks_LimitClampedTo100(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{"limit": float64(999)})
	if r.IsError {
		t.Fatalf("limit=999 should succeed (clamped), got: %s", resultText(r))
	}
	var out struct {
		Limit int `json:"limit"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if out.Limit != 100 {
		t.Errorf("limit=999 should clamp to 100, got %d", out.Limit)
	}
}

func TestListTasks_OffsetPastEnd_EmptyHasMoreFalse(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	seedTaskWithDueDate(t, s, "")
	r := callListTasks(t, s, map[string]any{"offset": float64(1000)})
	if r.IsError {
		t.Fatalf("offset past end should succeed, got: %s", resultText(r))
	}
	var out struct {
		Returned int  `json:"returned"`
		HasMore  bool `json:"has_more"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if out.Returned != 0 || out.HasMore {
		t.Errorf("offset past end: returned=%d has_more=%v, want 0/false", out.Returned, out.HasMore)
	}
}

// TestListTasks_RuneBudgetCJKWorstCase is [F0930-11]'s named CJK worst-case
// acceptance test: a full page of gtdTitleMaxRunes-length CJK titles (1 rune
// per glyph, up to 3 UTF-8 bytes each) must be cut by the shared
// listRuneBudget well before the row-count clamp (100, post-[F0930-12])
// would otherwise stop it — this is the exact failure mode previously
// measured (list_tasks limit=200 returning 51,765 chars
// and getting silently dropped whole by the calling client).
func TestListTasks_RuneBudgetCJKWorstCase(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	cjkTitle := strings.Repeat("測", gtdTitleMaxRunes) // every row at the title cap
	for i := 0; i < 100; i++ {
		if _, err := s.gtd.CreateTask(ctx, gtd.CreateTaskParams{Title: cjkTitle, Assignee: "claude"}); err != nil {
			t.Fatalf("CreateTask %d: %v", i, err)
		}
	}

	r := callListTasks(t, s, map[string]any{"limit": float64(100)})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	var out struct {
		Tasks             json.RawMessage `json:"tasks"`
		Returned          int             `json:"returned"`
		HasMore           bool            `json:"has_more"`
		TruncatedByBudget bool            `json:"truncated_by_budget"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, resultText(r))
	}
	if out.Returned >= 100 {
		t.Errorf("returned = %d, want fewer than the requested 100 — a 100-row page of "+
			"%d-rune CJK titles must not fit in the %d-rune budget", out.Returned, gtdTitleMaxRunes, listRuneBudget)
	}
	if !out.HasMore {
		t.Error("has_more = false — 100 rows were seeded, fewer must have been returned")
	}
	if !out.TruncatedByBudget {
		t.Error("truncated_by_budget = false — a page smaller than the row-count clamp must say why")
	}
	if runes := utf8.RuneCountInString(string(out.Tasks)); runes > listRuneBudget {
		t.Errorf("tasks array is %d runes, want at most the %d-rune budget "+
			"(mutation: remove the budget check and this goes red)", runes, listRuneBudget)
	}
}

// TestListTasks_SingleRowExceedsBudget is F197-L2's list_tasks acceptance:
// the first (and only) row is always kept even when it alone exceeds
// listRuneBudget — a page MUST make forward progress rather than returning
// empty forever. Nothing was dropped, so has_more and truncated_by_budget
// must both be false, and the oversized field must come back at its full
// gtdBodyMaxRunes length, not further shortened.
//
// [F1210-05] clips description/context to 500 runes in this view, so the
// oversized row is driven by artifact instead: complete_task's artifact has
// no schema max and wrapUntrustedTask clips it only to gtdBodyMaxRunes, so a
// completed task with a long artifact note is the real path to this edge.
func TestListTasks_SingleRowExceedsBudget(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	task, err := s.gtd.CreateTask(ctx, gtd.CreateTaskParams{
		Title:    "single oversized row",
		Assignee: "claude",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	hugeArtifact := strings.Repeat("測", gtdBodyMaxRunes) // alone exceeds listRuneBudget
	if _, err := s.gtd.CompleteTask(ctx, task.ID, &hugeArtifact); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	r := callListTasks(t, s, map[string]any{"status": "completed", "summary": false, "limit": float64(100)})
	if r.IsError {
		t.Fatalf("a single oversized row must still be a successful page, got error: %s", resultText(r))
	}
	var out struct {
		Tasks             []json.RawMessage `json:"tasks"`
		Returned          int               `json:"returned"`
		HasMore           bool              `json:"has_more"`
		TruncatedByBudget bool              `json:"truncated_by_budget"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, resultText(r))
	}
	if out.Returned != 1 || len(out.Tasks) != 1 {
		t.Fatalf("returned = %d (tasks len %d), want 1 — the first row must always be kept, "+
			"even over budget, so offset+returned pagination can advance", out.Returned, len(out.Tasks))
	}
	var row struct {
		Artifact string `json:"artifact"`
	}
	if err := json.Unmarshal(out.Tasks[0], &row); err != nil {
		t.Fatalf("unmarshal task: %v (%s)", err, out.Tasks[0])
	}
	if gotLen := utf8.RuneCountInString(row.Artifact); gotLen != gtdBodyMaxRunes {
		t.Errorf("artifact rune length = %d, want %d — the row must be returned as-is, not further truncated", gotLen, gtdBodyMaxRunes)
	}
	if out.HasMore {
		t.Error("has_more = true, want false — the only row was returned, nothing is left")
	}
	if out.TruncatedByBudget {
		t.Error("truncated_by_budget = true, want false — the only row was kept, nothing was dropped")
	}
}

func TestListTasks_StatusCompleted_ReturnsThem(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "completed")
	r := callListTasks(t, s, map[string]any{"status": "completed"})
	if r.IsError {
		t.Fatalf("status=completed should succeed, got: %s", resultText(r))
	}
	var out struct {
		Tasks   []json.RawMessage `json:"tasks"`
		Summary bool              `json:"summary"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if len(out.Tasks) == 0 {
		t.Fatal("expected at least one completed task")
	}
	// Verify the ID appears in the output.
	if !strings.Contains(resultText(r), id.String()) {
		t.Errorf("completed task ID %s not found in response", id)
	}
}

func TestListTasks_StatusCancelled_ReturnsThem(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "cancelled")
	r := callListTasks(t, s, map[string]any{"status": "cancelled"})
	if r.IsError {
		t.Fatalf("status=cancelled should succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), id.String()) {
		t.Errorf("cancelled task %s not found in response", id)
	}
}

func TestListTasks_StatusAll_ReturnsOpenAndTerminal(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	pendingID := seedTaskWithDueDate(t, s, "")
	completedID := seedTaskWithDueDate(t, s, "completed")
	cancelledID := seedTaskWithDueDate(t, s, "cancelled")
	r := callListTasks(t, s, map[string]any{"status": "all"})
	if r.IsError {
		t.Fatalf("status=all should succeed, got: %s", resultText(r))
	}
	for _, id := range []uuid.UUID{pendingID, completedID, cancelledID} {
		if !strings.Contains(resultText(r), id.String()) {
			t.Errorf("status=all response missing task %s: %s", id, resultText(r))
		}
	}
}

func TestListTasks_SummaryFalse_FullObjects(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	seedTaskWithDueDate(t, s, "")
	r := callListTasks(t, s, map[string]any{"summary": false})
	if r.IsError {
		t.Fatalf("summary=false should succeed, got: %s", resultText(r))
	}
	var out struct {
		Summary bool `json:"summary"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if out.Summary {
		t.Error("summary field should be false in response")
	}
	// Full objects have a 'description' field that compact summaries omit.
	if !strings.Contains(resultText(r), `"description"`) {
		t.Errorf("summary=false should include full task with description field, got: %s", resultText(r))
	}
}

// TestListTasks_SummaryFalse_EmptyDB_ReturnsEmptyArrayNotNull covers the
// summary=false branch's nil-guard (GTD c282cc04 item #3). Asserts the raw
// JSON string contains "tasks":[] and NOT "tasks":null — json.Unmarshal into
// a slice cannot distinguish these two on the wire (both decode to a
// zero-length nil slice), so a string-level check is the only test that can
// actually catch a regression here.
func TestListTasks_SummaryFalse_EmptyDB_ReturnsEmptyArrayNotNull(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{"summary": false})
	if r.IsError {
		t.Fatalf("summary=false on empty DB should succeed, got: %s", resultText(r))
	}
	// jsonText marshals compact, so the wire format has no space after the
	// colon — match that shape.
	if !strings.Contains(resultText(r), `"tasks":[]`) {
		t.Errorf(`expected raw JSON to contain "tasks":[], got: %s`, resultText(r))
	}
	if strings.Contains(resultText(r), `"tasks":null`) {
		t.Errorf(`tasks must never serialize as null, got: %s`, resultText(r))
	}
}

func TestListTasks_HasMore_LimitPlusOneDetection(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	// Seed 3 tasks; request limit=2 — has_more must be true.
	for i := 0; i < 3; i++ {
		seedTaskWithDueDate(t, s, "")
	}
	r := callListTasks(t, s, map[string]any{"limit": float64(2)})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	var out struct {
		Returned int  `json:"returned"`
		HasMore  bool `json:"has_more"`
	}
	_ = json.Unmarshal([]byte(resultText(r)), &out)
	if out.Returned != 2 {
		t.Errorf("returned=%d, want 2", out.Returned)
	}
	if !out.HasMore {
		t.Error("has_more should be true when more rows exist")
	}
}

func TestListTasks_ProjectIDAndStatusCombo(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	// Seed a task under a project and one without.
	proj, err := s.gtd.CreateProject(context.Background(), gtd.CreateProjectParams{
		Name:  "proj-" + uuid.NewString()[:8],
		Title: "proj",
		Area:  "eng",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	due := time.Now().Add(24 * time.Hour)
	projTask, err := s.gtd.CreateTask(context.Background(), gtd.CreateTaskParams{
		Title:     "project-task",
		ProjectID: &proj.ID,
		DueDate:   &due,
	})
	if err != nil {
		t.Fatalf("CreateTask (project): %v", err)
	}
	// Seed another task without a project.
	seedTaskWithDueDate(t, s, "")

	r := callListTasks(t, s, map[string]any{
		"project_id": proj.ID.String(),
		"status":     "active",
	})
	if r.IsError {
		t.Fatalf("project_id+status combo should succeed, got: %s", resultText(r))
	}
	// Only the project-scoped task should appear.
	if !strings.Contains(resultText(r), projTask.ID.String()) {
		t.Errorf("project task %s not found", projTask.ID)
	}
}

// assertKeyPresence checks each key in keys against task and reports an error
// through t when its presence doesn't match wantPresent.
func assertKeyPresence(t *testing.T, task map[string]any, keys []string, wantPresent bool, label string) {
	t.Helper()
	for _, key := range keys {
		_, present := task[key]
		if present == wantPresent {
			continue
		}
		if wantPresent {
			t.Errorf("%s: must contain key %q, got: %+v", label, key, task)
		} else {
			t.Errorf("%s: must NOT contain key %q, got value: %v", label, key, task[key])
		}
	}
}

// firstListedTask unmarshals a list_tasks CallToolResult and returns the
// first task as a generic map (for presence/absence field assertions).
func firstListedTask(t *testing.T, r *mcpmsg.CallToolResult, label string) map[string]any {
	t.Helper()
	if r.IsError {
		t.Fatalf("%s: list_tasks should succeed, got: %s", label, resultText(r))
	}
	var out struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("%s: unmarshal: %v", label, err)
	}
	if len(out.Tasks) == 0 {
		t.Fatalf("%s: expected at least one task in response", label)
	}
	return out.Tasks[0]
}

// TestListTasks_DefaultSummary_OmitsHeavyFields pins the compact default shape
// of handleListTasks: with no "summary" key present, heavy fields (description,
// context, checklist, commit_shas, pr_url, artifact) MUST be entirely absent
// from the wire object (not present-but-null), while compact fields remain.
// A companion "summary": false call on the SAME task proves the fields were
// genuinely populated (i.e. the default-path assertion isn't a false negative
// caused by a seeding bug).
func TestListTasks_DefaultSummary_OmitsHeavyFields(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	due := time.Now().Add(24 * time.Hour)
	prURL := "https://github.com/example/repo/pull/42"

	task, err := s.gtd.CreateTask(ctx, gtd.CreateTaskParams{
		Title:       "heavy-field-task",
		Description: "a full description",
		Context:     "some background context",
		PRUrl:       &prURL,
		DueDate:     &due,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	sha := "abc1234"
	if _, err := s.gtd.UpdateTask(ctx, task.ID, gtd.UpdateTaskParams{
		AppendCommitSHA: &sha,
	}); err != nil {
		t.Fatalf("UpdateTask (commit_shas): %v", err)
	}

	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	checklistItem := gtd.ChecklistItem{
		ID:        uuid.New(),
		Title:     "step one",
		CreatedAt: time.Now().UTC(),
	}
	if _, err := s.gtd.AddChecklistItem(ctx, task.ID, wsID, checklistItem); err != nil {
		t.Fatalf("AddChecklistItem: %v", err)
	}

	artifact := prURL
	if _, err := s.gtd.CompleteTask(ctx, task.ID, &artifact); err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}

	heavyFieldKeys := []string{"description", "context", "checklist", "commit_shas", "pr_url", "artifact"}
	compactFieldKeys := []string{"id", "title", "status", "priority", "kind"}

	// Default path: no "summary" key at all. status=all so the now-completed
	// task is still returned (default status filter is active-only).
	r := callListTasks(t, s, map[string]any{"status": "all"})
	defaultTask := firstListedTask(t, r, "default")
	assertKeyPresence(t, defaultTask, heavyFieldKeys, false, "default (summary)")
	assertKeyPresence(t, defaultTask, compactFieldKeys, true, "default (summary)")

	// Companion call: "summary": false on the SAME task must include the heavy
	// fields — proves the absence above reflects real data, not a seeding bug.
	r2 := callListTasks(t, s, map[string]any{"status": "all", "summary": false})
	fullTask := firstListedTask(t, r2, "summary=false")
	// checklist is the one heavy field a list row never carries; get_task is
	// its full-content path. [F1224-102]
	fullRowKeys := []string{"description", "context", "commit_shas", "pr_url", "artifact"}
	assertKeyPresence(t, fullTask, fullRowKeys, true, "summary=false")
	assertKeyPresence(t, fullTask, []string{"checklist"}, false, "summary=false")
}

// TestListTasks_SummaryDropsUpdatedAtAndTrimsDueDate pins the R4 summary row
// shape: no updated_at key, due_date as a bare YYYY-MM-DD, the other fields
// untouched; summary=false keeps the full record (updated_at present, RFC3339
// due_date). [F1208-71]
func TestListTasks_SummaryDropsUpdatedAtAndTrimsDueDate(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	seedTaskWithDueDate(t, s, "")

	dateOnly := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	rfc3339 := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T`)

	r := callListTasks(t, s, map[string]any{})
	row := firstListedTask(t, r, "summary")
	if _, ok := row["updated_at"]; ok {
		t.Errorf("summary row must not carry updated_at, got keys %v", row)
	}
	due, _ := row["due_date"].(string)
	if !dateOnly.MatchString(due) {
		t.Errorf("summary due_date = %q, want YYYY-MM-DD", due)
	}
	for _, k := range []string{"id", "title", "status", "priority", "kind", "assignee"} {
		if _, ok := row[k]; !ok {
			t.Errorf("summary row lost key %q: %v", k, row)
		}
	}

	rFull := callListTasks(t, s, map[string]any{"summary": false})
	full := firstListedTask(t, rFull, "summary=false")
	if _, ok := full["updated_at"]; !ok {
		t.Errorf("summary=false must keep updated_at, got keys %v", full)
	}
	fullDue, _ := full["due_date"].(string)
	if !rfc3339.MatchString(fullDue) {
		t.Errorf("summary=false due_date = %q, want RFC3339", fullDue)
	}
}

func TestListTasks_InvalidProjectIDUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callListTasks(t, s, map[string]any{"project_id": "not-a-uuid"})
	if !r.IsError {
		t.Fatalf("invalid project_id UUID must error, got: %s", resultText(r))
	}
}

// ---- handleGetTask tests ----

func TestGetTask_HappyPath(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "")
	r := callGetTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("get_task happy path error: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), id.String()) {
		t.Errorf("task ID %s not found in response", id)
	}
}

func TestGetTask_CompletedTaskRetrievable(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "completed")
	r := callGetTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("get_task for completed task must succeed, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), `"completed"`) {
		t.Errorf("task status should be completed, got: %s", resultText(r))
	}
}

func TestGetTask_CancelledTaskRetrievable(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "cancelled")
	r := callGetTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("get_task for cancelled task must succeed, got: %s", resultText(r))
	}
}

func TestGetTask_NotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callGetTask(t, s, map[string]any{"task_id": uuid.New().String()})
	if !r.IsError {
		t.Fatalf("non-existent task must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "not found") {
		t.Errorf("error should say 'not found', got: %s", resultText(r))
	}
}

func TestGetTask_MissingTaskID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callGetTask(t, s, map[string]any{})
	if !r.IsError {
		t.Fatalf("missing task_id must error, got: %s", resultText(r))
	}
}

func TestGetTask_InvalidUUID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callGetTask(t, s, map[string]any{"task_id": "bad-uuid"})
	if !r.IsError {
		t.Fatalf("invalid UUID must error, got: %s", resultText(r))
	}
}

// ---- handleSetTaskStatus tests ----

func TestSetTaskStatus_SameToSame_NoOp(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "pending")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "pending"})
	if r.IsError {
		t.Fatalf("same→same no-op must succeed, got: %s", resultText(r))
	}
	// Task must still be pending.
	task, err := s.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Status != "pending" {
		t.Errorf("status changed on no-op: %s", task.Status)
	}
}

func TestSetTaskStatus_PendingToInProgress(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "in_progress"})
	if r.IsError {
		t.Fatalf("pending→in_progress must succeed, got: %s", resultText(r))
	}
	task, _ := s.gtd.GetTaskByID(context.Background(), id)
	if task.Status != statusInProgress {
		t.Errorf("status = %q, want in_progress", task.Status)
	}
}

// TestSetTaskStatus_PendingToInProgress_RequiresAssignee verifies the p6-7
// domain-layer gate reaches set_task_status even though this MCP tool has no
// assignee-specific handling of its own (unlike update_task's
// requireAssigneeForInProgress) — the guarantee is enforced by
// gtd.UpdateTaskStatus itself, so any caller is covered.
func TestSetTaskStatus_PendingToInProgress_RequiresAssignee(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTask(t, s) // no assignee set
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "in_progress"})
	if !r.IsError {
		t.Fatalf("set_task_status pending→in_progress on an unowned task must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "assignee") {
		t.Errorf("error should mention assignee, got: %s", resultText(r))
	}
	task, err := s.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Status != taskStatusPending {
		t.Errorf("status changed to %q despite rejected transition", task.Status)
	}
}

// TestSetTaskStatus_PendingToInProgress_ExistingAssigneeNotBlocked verifies a
// task that already has an assignee transitions cleanly via set_task_status
// with no extra argument needed.
func TestSetTaskStatus_PendingToInProgress_ExistingAssigneeNotBlocked(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithAssignee(t, s, "claude")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "in_progress"})
	if r.IsError {
		t.Fatalf("set_task_status pending→in_progress on an owned task must succeed, got: %s", resultText(r))
	}
	task, err := s.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Status != statusInProgress {
		t.Errorf("status = %q, want in_progress", task.Status)
	}
}

func TestSetTaskStatus_CompletedToCancelled(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "completed")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "cancelled"})
	if r.IsError {
		t.Fatalf("completed→cancelled must succeed, got: %s", resultText(r))
	}
}

func TestSetTaskStatus_CancelledToCompleted(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "cancelled")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "completed"})
	if r.IsError {
		t.Fatalf("cancelled→completed (reopen) must succeed, got: %s", resultText(r))
	}
}

// TestSetTaskStatus_ReopenAndRedo_NoOutcomeWritten verifies reopen→re-complete
// via set_task_status does NOT touch the outcome store at all — a spy wired
// onto s.outcome must have a zero call count after both transitions. A
// companion control assertion calls the real record_outcome handler with the
// same spy wired, proving the spy actually detects calls when they occur
// (otherwise a spy that never fires isn't a meaningful assertion).
func TestSetTaskStatus_ReopenAndRedo_NoOutcomeWritten(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	spy := &spyOutcomeStore{}
	s.outcome = spy

	id := seedTaskWithDueDate(t, s, "completed")
	// Reopen.
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "pending"})
	if r.IsError {
		t.Fatalf("reopen must succeed, got: %s", resultText(r))
	}
	// Re-complete via set_task_status (NOT complete_task, which has side effects).
	r = callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "completed"})
	if r.IsError {
		t.Fatalf("re-complete must succeed, got: %s", resultText(r))
	}
	if spy.calls != 0 {
		t.Errorf("set_task_status reopen+re-complete must not touch the outcome store, got %d call(s)", spy.calls)
	}

	// Control assertion: record_outcome IS a genuine outcome writer. Calling
	// it directly with the same spy wired must increment the counter — this
	// proves the zero-count assertion above is meaningful, not a spy that
	// silently never fires regardless of what's called.
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{
		"entity_type": "task",
		"entity_id":   id.String(),
		"result":      "success",
	}
	recRes, err := s.handleRecordOutcome(context.Background(), req)
	if err != nil {
		t.Fatalf("handleRecordOutcome error: %v", err)
	}
	if recRes.IsError {
		t.Fatalf("record_outcome control call must succeed, got: %s", resultText(recRes))
	}
	if spy.calls == 0 {
		t.Fatal("control assertion failed: spy did not detect record_outcome's CreateOutcome call — spy is not meaningful")
	}
}

func TestSetTaskStatus_NotFound(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callSetTaskStatus(t, s, map[string]any{"task_id": uuid.New().String(), "status": "in_progress"})
	if !r.IsError {
		t.Fatalf("non-existent task must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "not found") {
		t.Errorf("error should say 'not found', got: %s", resultText(r))
	}
}

func TestSetTaskStatus_InvalidStatus(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "")
	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "done"})
	if !r.IsError {
		t.Fatalf("invalid status must error, got: %s", resultText(r))
	}
}

func TestSetTaskStatus_MissingTaskID(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callSetTaskStatus(t, s, map[string]any{"status": "pending"})
	if !r.IsError {
		t.Fatalf("missing task_id must error, got: %s", resultText(r))
	}
}

// raceInjectingGTDStore wraps a real gtd.StoreIface and runs a hook
// immediately after GetTaskByID returns, so a test can simulate a
// concurrent writer racing between handleSetTaskStatus's internal read and
// its guarded write — exactly the TOCTOU window F0929-58 closes.
type raceInjectingGTDStore struct {
	gtd.StoreIface
	afterGetTaskByID func()
}

func (r *raceInjectingGTDStore) GetTaskByID(ctx context.Context, id uuid.UUID) (*db.Task, error) {
	task, err := r.StoreIface.GetTaskByID(ctx, id)
	if r.afterGetTaskByID != nil {
		r.afterGetTaskByID()
	}
	return task, err
}

// TestSetTaskStatus_ConcurrentChangeReturnsConflictError is F0929-58's
// MCP-layer acceptance row: a concurrent status change in the window between
// handleSetTaskStatus's read and its guarded write must surface as a
// distinct error naming the concurrency — NOT the bare "task not found" the
// store layer's ErrNotFound path already produces for a genuinely-missing
// id. Simulation technique: a store wrapper fires the concurrent write from
// inside GetTaskByID's own return path, which is the exact point
// handleSetTaskStatus's real read-then-write gap sits around.
func TestSetTaskStatus_ConcurrentChangeReturnsConflictError(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "pending")

	real := s.gtd
	s.gtd = &raceInjectingGTDStore{
		StoreIface: real,
		afterGetTaskByID: func() {
			// Concurrent writer flips the task to cancelled between
			// handleSetTaskStatus's read (sees "pending") and its guarded
			// write (still expecting "pending").
			if _, err := real.UpdateTaskStatus(context.Background(), id, gtd.TaskStatusCancelled); err != nil {
				t.Fatalf("simulated concurrent UpdateTaskStatus: %v", err)
			}
		},
	}

	r := callSetTaskStatus(t, s, map[string]any{"task_id": id.String(), "status": "completed"})
	if !r.IsError {
		t.Fatalf("concurrent status change must be rejected, got success: %s", resultText(r))
	}
	if strings.Contains(resultText(r), "task not found") {
		t.Errorf("error collapsed to bare 'task not found' — the concurrency distinction was thrown away, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "changed since it was read") {
		t.Errorf("error should name the concurrent change, got: %s", resultText(r))
	}

	// The concurrent writer's outcome ("cancelled") must be intact — the
	// rejected write must not have overwritten it.
	task, err := real.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Status != "cancelled" {
		t.Errorf("status = %q, want %q (the concurrent writer's value, untouched by the rejected write)", task.Status, "cancelled")
	}
}

// ---- handleCompleteTask draft-outcome seeding tests ----

// TestHandleCompleteTask_SeedsOutcome verifies complete_task on a pending
// task with no outcome auto-seeds exactly one result="unknown" outcome row,
// while leaving the response shape (task JSON, not outcome JSON) unchanged.
func TestHandleCompleteTask_SeedsOutcome(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	id := seedTaskWithDueDate(t, s, "")

	r := callCompleteTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("complete_task should succeed, got: %s", resultText(r))
	}
	var task struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	if task.Status != taskStatusCompleted {
		t.Errorf("task.Status = %q, want completed", task.Status)
	}
	if task.ID != id.String() {
		t.Errorf("response shape must still be the task, got id=%q want %q", task.ID, id.String())
	}

	outcomes, err := s.outcome.ListRecentOutcomes(ctx, nil, "task", 10)
	if err != nil {
		t.Fatalf("ListRecentOutcomes: %v", err)
	}
	var matches []outcome.Outcome
	for _, o := range outcomes {
		if o.EntityID == id {
			matches = append(matches, o)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected exactly 1 seeded outcome for task %s, got %d", id, len(matches))
	}
	if matches[0].Result != outcomeResultUnknown {
		t.Errorf("seeded outcome Result = %q, want unknown", matches[0].Result)
	}
	if matches[0].EntityType != "task" {
		t.Errorf("seeded outcome EntityType = %q, want task", matches[0].EntityType)
	}
}

// TestHandleCompleteTask_SeedsOutcome_Idempotent verifies calling
// complete_task twice on the same task_id (gtd.CompleteTask itself is
// idempotent — see sql/queries/gtd.sql CompleteTask, unconditional UPDATE)
// only ever produces one seeded outcome row, guarded by
// outcome.StoreIface.SeedDraft's atomic INSERT ... ON CONFLICT DO NOTHING
// against the partial unique index idx_outcomes_one_open_draft (migration
// 000074) — see TestSeedDraftOutcome_ConcurrentCompleteTask_NoDuplicateDraft
// in tools_outcome_lifecycle_test.go for the race-safety proof.
func TestHandleCompleteTask_SeedsOutcome_Idempotent(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	ctx := context.Background()
	id := seedTaskWithDueDate(t, s, "")

	r1 := callCompleteTask(t, s, map[string]any{"task_id": id.String()})
	if r1.IsError {
		t.Fatalf("first complete_task should succeed, got: %s", resultText(r1))
	}
	r2 := callCompleteTask(t, s, map[string]any{"task_id": id.String()})
	if r2.IsError {
		t.Fatalf("second complete_task should succeed, got: %s", resultText(r2))
	}

	outcomes, err := s.outcome.ListRecentOutcomes(ctx, nil, "task", 10)
	if err != nil {
		t.Fatalf("ListRecentOutcomes: %v", err)
	}
	count := 0
	for _, o := range outcomes {
		if o.EntityID == id {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 outcome after 2 complete_task calls, got %d", count)
	}
}

// TestHandleCompleteTask_NotFound_NoOutcomeSeeded verifies a non-existent
// task_id returns "task not found" and never reaches the outcome-seeding
// step (spy detects zero calls).
func TestHandleCompleteTask_NotFound_NoOutcomeSeeded(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	spy := &spyOutcomeStore{}
	s.outcome = spy

	r := callCompleteTask(t, s, map[string]any{"task_id": uuid.New().String()})
	if !r.IsError {
		t.Fatalf("non-existent task_id must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "not found") {
		t.Errorf("error should say 'not found', got: %s", resultText(r))
	}
	if spy.calls != 0 {
		t.Errorf("outcome store must not be touched when task is not found, got %d call(s)", spy.calls)
	}
}

// TestHandleCompleteTask_SeedFailure_TaskStillSucceeds verifies that when the
// outcome store errors during seeding, complete_task still returns the
// completed task successfully (best-effort, log-and-swallow per
// applyArtifactSideEffects' established pattern in this file).
func TestHandleCompleteTask_SeedFailure_TaskStillSucceeds(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	id := seedTaskWithDueDate(t, s, "")
	s.outcome = &stubOutcomeStore{returnErr: errors.New("outcome store unavailable")}

	r := callCompleteTask(t, s, map[string]any{"task_id": id.String()})
	if r.IsError {
		t.Fatalf("complete_task must still succeed when outcome seeding fails, got: %s", resultText(r))
	}
	var task struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	if task.Status != taskStatusCompleted {
		t.Errorf("task.Status = %q, want completed", task.Status)
	}
}

// ---- handleAddTask due_date HARD-REQUIRE tests ----

func TestAddTask_MissingDueDate_HardError(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callAddTask(t, s, map[string]any{
		"title": "no due date task",
	})
	if !r.IsError {
		t.Fatalf("missing due_date must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "due_date") {
		t.Errorf("error should mention due_date, got: %s", resultText(r))
	}
}

func TestAddTask_InvalidDueDateFormat_HardError(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callAddTask(t, s, map[string]any{
		"title":    "bad due date",
		"due_date": "2026-12-31", // not RFC3339
	})
	if !r.IsError {
		t.Fatalf("invalid due_date format must error, got: %s", resultText(r))
	}
	if !strings.Contains(resultText(r), "RFC3339") {
		t.Errorf("error should mention RFC3339, got: %s", resultText(r))
	}
}

func TestAddTask_ValidDueDate_TaskCreated(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callAddTask(t, s, map[string]any{
		"title":       "task with due date",
		"description": "this description is deliberately long enough to pass the vagueness check",
		"due_date":    "2026-12-31T00:00:00Z",
	})
	if r.IsError {
		t.Fatalf("valid due_date should create task, got: %s", resultText(r))
	}
	// [F1208-72] add_task answers with a slim ack that no longer echoes the
	// caller's title / due_date, so the proof that the task was created with
	// that due date is read back from the store through the id in the ack.
	var ack struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &ack); err != nil {
		t.Fatalf("unmarshal ack: %v (%s)", err, resultText(r))
	}
	id, err := uuid.Parse(ack.ID)
	if err != nil {
		t.Fatalf("ack id %q is not a uuid: %v", ack.ID, err)
	}
	got, err := s.gtd.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("TaskByID: %v", err)
	}
	if got.Title != "task with due date" {
		t.Errorf("stored title = %q, want %q", got.Title, "task with due date")
	}
	if !got.DueDate.Valid || got.DueDate.Time.UTC().Format("2006-01-02") != "2026-12-31" {
		t.Errorf("stored due_date = %+v, want 2026-12-31", got.DueDate)
	}
}

// redactBFailingCreateGTD fails CreateTask and delegates everything else to
// the embedded real store.
type redactBFailingCreateGTD struct {
	gtd.StoreIface
	err error
}

func (f redactBFailingCreateGTD) CreateTask(context.Context, gtd.CreateTaskParams) (*db.Task, error) {
	return nil, f.err
}

// TestAddTask_CreateFailureLogsNoTitle pins F1213-45: the add_task failure
// log carries the title length and the reason, never the caller's title.
func TestAddTask_CreateFailureLogsNoTitle(t *testing.T) {
	// Not parallel: swaps slog.Default() for a capture logger.
	buf := bufferLogger(t)
	s := newTestWorkSessionServer(t)
	s.gtd = redactBFailingCreateGTD{StoreIface: s.gtd, err: errors.New("creating task: db down")}

	r := callAddTask(t, s, map[string]any{
		"title":       "SECRET-ADD-TITLE",
		"description": "this description is deliberately long enough to pass the vagueness check",
		"due_date":    "2026-12-31T00:00:00Z",
	})
	if !r.IsError {
		t.Fatalf("a failing CreateTask must surface as a tool error, got: %s", resultText(r))
	}
	out := buf.String()
	// Judge the add_task line itself: the same failure also reaches the
	// storeErrorResult line, which would mask a missing "err" on this one.
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "add_task: CreateTask failed") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no add_task: CreateTask failed line in the log, got: %s", out)
	}
	if !strings.Contains(line, "title_len=16") {
		t.Errorf("add_task line missing title_len=16, got: %s", line)
	}
	if !strings.Contains(line, "db down") {
		t.Errorf("add_task line lost the failure reason, got: %s", line)
	}
	if strings.Contains(out, "SECRET-ADD-TITLE") {
		t.Errorf("log leaks the task title, got: %s", out)
	}
	if strings.Contains(resultText(r), "SECRET-ADD-TITLE") {
		t.Errorf("tool result leaks the task title: %s", resultText(r))
	}

	// A successful create must not emit the failure warning.
	ok := bufferLogger(t)
	s2 := newTestWorkSessionServer(t)
	r2 := callAddTask(t, s2, map[string]any{
		"title":       "fine task",
		"description": "this description is deliberately long enough to pass the vagueness check",
		"due_date":    "2026-12-31T00:00:00Z",
	})
	if r2.IsError {
		t.Fatalf("clean add_task failed: %s", resultText(r2))
	}
	if strings.Contains(ok.String(), "add_task: CreateTask failed") {
		t.Errorf("successful create logged a failure: %s", ok.String())
	}
}

// addTaskAckKeys is the exact key set add_task answers with. [F1208-72]
var addTaskAckKeys = []string{"assignee", "id", "kind", "priority", "status"}

func rawKeys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestAddTask_ReturnsDedicatedAck pins the R5 answer shape: exactly
// {id,status,kind,assignee,priority} with the server-normalised values, and
// nothing the caller just sent. With warnings the same ack nests under "task".
// [F1208-72]
func TestAddTask_ReturnsDedicatedAck(t *testing.T) {
	t.Parallel()

	t.Run("plain", func(t *testing.T) {
		s := newTestWorkSessionServer(t)
		r := callAddTask(t, s, map[string]any{
			"title": "ack shape task", "description": "this description is deliberately long enough to pass the vagueness check",
			"due_date": "2027-01-01T00:00:00Z",
		})
		if r.IsError {
			t.Fatalf("add_task error: %s", resultText(r))
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(resultText(r)), &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if keys := rawKeys(got); !reflect.DeepEqual(keys, addTaskAckKeys) {
			t.Errorf("ack keys = %v, want %v", keys, addTaskAckKeys)
		}
		if string(got["kind"]) != `"`+wantKindGeneral+`"` {
			t.Errorf("kind = %s, want the server default %q", got["kind"], wantKindGeneral)
		}
		if string(got["priority"]) != "3" {
			t.Errorf("priority = %s, want the server default 3", got["priority"])
		}
		if string(got["status"]) != `"pending"` {
			t.Errorf("status = %s, want \"pending\"", got["status"])
		}
	})

	t.Run("with_warnings", func(t *testing.T) {
		s := newTestWorkSessionServer(t)
		r := callAddTask(t, s, map[string]any{
			"title": "ack shape task", "description": "TODO", "due_date": "2027-01-01T00:00:00Z",
		})
		if r.IsError {
			t.Fatalf("add_task error: %s", resultText(r))
		}
		var outer map[string]json.RawMessage
		if err := json.Unmarshal([]byte(resultText(r)), &outer); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, ok := outer["warnings"]; !ok {
			t.Fatalf("expected the warnings-embedded branch, got: %s", resultText(r))
		}
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(outer["task"], &inner); err != nil {
			t.Fatalf("unmarshal task: %v", err)
		}
		if keys := rawKeys(inner); !reflect.DeepEqual(keys, addTaskAckKeys) {
			t.Errorf("nested ack keys = %v, want %v", keys, addTaskAckKeys)
		}
	})
}

func TestAddTask_EmptyDueDate_HardError(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callAddTask(t, s, map[string]any{
		"title":    "empty due date",
		"due_date": "",
	})
	if !r.IsError {
		t.Fatalf("empty due_date must error, got: %s", resultText(r))
	}
}

// TestF160_03_WrapUntrustedGoalsReturnsNonNilOnNilInput pins wrapUntrustedGoals'
// non-nil-return guarantee directly at the unit level — the guarantee
// dashboard/overview (resources.go) relies on to keep its wire shape `[]`
// rather than `null`. A regression here (e.g. someone "optimising" the
// function to `if goals == nil { return nil }`) would silently flip the
// resource's wire shape without this test catching it at the Go level.
func TestF160_03_WrapUntrustedGoalsReturnsNonNilOnNilInput(t *testing.T) {
	t.Parallel()
	got := wrapUntrustedGoals(nil)
	if got == nil {
		t.Fatal("wrapUntrustedGoals(nil) returned nil, want a non-nil, zero-length slice")
	}
	if len(got) != 0 {
		t.Errorf("wrapUntrustedGoals(nil) returned %d element(s), want 0", len(got))
	}

	// Positive control: a real, non-empty input still round-trips with its
	// content intact — a version that returns non-nil by discarding the input
	// entirely would pass the check above and still be a regression.
	in := []db.Goal{{Title: "real goal"}}
	got = wrapUntrustedGoals(in)
	if len(got) != 1 || got[0].Title != "real goal" {
		t.Errorf("wrapUntrustedGoals(%+v) = %+v, want the single real goal preserved", in, got)
	}
}

// TestF1207_02_ListTasksDefaultLimit10 pins list_tasks' default page size:
// with 25 tasks seeded and no limit given, exactly 10 come back and has_more
// is true. [F1207-02] [F1208-70]
func TestF1207_02_ListTasksDefaultLimit10(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	for i := 0; i < 25; i++ {
		seedTaskWithDueDate(t, s, "")
	}
	r := callListTasks(t, s, map[string]any{})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	var out struct {
		Returned int  `json:"returned"`
		Limit    int  `json:"limit"`
		HasMore  bool `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Returned != 10 || out.Limit != 10 {
		t.Errorf("returned=%d limit=%d for 25 seeded tasks and no limit, want 10/10", out.Returned, out.Limit)
	}
	if !out.HasMore {
		t.Error("has_more should be true with 15 rows left behind the 10-row page")
	}
}

// TestListTasks_ExplicitLimitAbove10IsHonoured: an explicit limit=20 is not
// truncated by the new default of 10. [F1208-70]
func TestListTasks_ExplicitLimitAbove10IsHonoured(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	for i := 0; i < 25; i++ {
		seedTaskWithDueDate(t, s, "")
	}
	r := callListTasks(t, s, map[string]any{"limit": float64(20)})
	if r.IsError {
		t.Fatalf("should succeed, got: %s", resultText(r))
	}
	var out struct {
		Returned int  `json:"returned"`
		Limit    int  `json:"limit"`
		HasMore  bool `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(r)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Returned != 20 || out.Limit != 20 || !out.HasMore {
		t.Errorf("returned=%d limit=%d has_more=%v for explicit limit=20 over 25 tasks, want 20/20/true", out.Returned, out.Limit, out.HasMore)
	}
}
