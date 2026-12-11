package mcp

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// newMinimalPlanServer creates a Server with a GTD store only (no work session),
// backed by the full in-memory SQLite test helper from tools_worksession_test.go.
// It re-uses newTestWorkSessionServer because confirm_plan needs at least gtd.
func newMinimalPlanServer(t *testing.T) *Server {
	t.Helper()
	return newTestWorkSessionServer(t)
}

func callConfirmPlan(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	result, err := s.handleConfirmPlan(context.Background(), req)
	if err != nil {
		t.Fatalf("handleConfirmPlan error: %v", err)
	}
	return result
}

// ---- input validation ----

func TestHandleConfirmPlan_MissingPhases(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{})
	if !r.IsError {
		t.Error("expected error for missing phases")
	}
	if !strings.Contains(resultText(r), "phases") {
		t.Errorf("error should mention 'phases', got: %s", resultText(r))
	}
}

func TestHandleConfirmPlan_InvalidPhasesJSON(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": "{not-valid-json}",
	})
	if !r.IsError {
		t.Error("expected error for invalid phases JSON")
	}
}

func TestHandleConfirmPlan_EmptyPhasesArray(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": "[]",
	})
	if !r.IsError {
		t.Error("expected error for empty phases array")
	}
}

func TestHandleConfirmPlan_InvalidProjectIDUUID(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":     `[{"title":"T","description":"D","priority":2}]`,
		"project_id": "not-a-uuid",
	})
	if !r.IsError {
		t.Error("expected error for invalid project_id UUID")
	}
}

func TestHandleConfirmPlan_InvalidDecisionsJSON(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"T","description":"D","priority":2}]`,
		"decisions": "{bad-json}",
	})
	if !r.IsError {
		t.Error("expected error for invalid decisions JSON")
	}
}

// ---- happy path: task creation ----

func TestHandleConfirmPlan_SinglePhase(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[{"title":"Implement auth","description":"JWT auth","priority":1}]`,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Plan confirmed") {
		t.Errorf("response missing 'Plan confirmed': %s", text)
	}
	if !strings.Contains(text, "Tasks created (1)") {
		t.Errorf("response missing 'Tasks created (1)': %s", text)
	}
	if !strings.Contains(text, "Implement auth") {
		t.Errorf("response missing task title 'Implement auth': %s", text)
	}
}

func TestHandleConfirmPlan_MultiplePhases(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[
			{"title":"Phase 1","description":"First","priority":1},
			{"title":"Phase 2","description":"Second","priority":2},
			{"title":"Phase 3","description":"Third","priority":3}
		]`,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Tasks created (3)") {
		t.Errorf("response missing 'Tasks created (3)': %s", text)
	}
	for _, title := range []string{"Phase 1", "Phase 2", "Phase 3"} {
		if !strings.Contains(text, title) {
			t.Errorf("response missing phase title %q: %s", title, text)
		}
	}
}

// ---- decisions logging ----

func TestHandleConfirmPlan_WithDecisions(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	decisions := `[{"title":"Use Echo","context":"HTTP framework","decision":"Echo","rationale":"Fast"}]`
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Build API","description":"REST API","priority":2}]`,
		"decisions": decisions,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Decisions logged (1)") {
		t.Errorf("response missing 'Decisions logged (1)': %s", text)
	}
	if !strings.Contains(text, "Use Echo") {
		t.Errorf("response missing decision title 'Use Echo': %s", text)
	}
}

func TestHandleConfirmPlan_DecisionMissingTitle_Skipped(t *testing.T) {
	t.Parallel()
	// A decision with empty title should be skipped (not logged).
	s := newMinimalPlanServer(t)
	decisions := `[{"title":"","context":"x","decision":"y","rationale":"z"}]`
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Do something","description":"x","priority":2}]`,
		"decisions": decisions,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	// No "Decisions logged" since the one decision has empty title → skipped.
	if strings.Contains(text, "Decisions logged") {
		t.Errorf("empty-title decision should be skipped; got: %s", text)
	}
}

// ---- no-work-session guard: confirm_plan works without workSession store ----

func TestHandleConfirmPlan_NoWorkSessionStore(t *testing.T) {
	t.Parallel()
	// Explicitly create a server without workSession set — confirm_plan must
	// still succeed (best-effort: missing work session store is not fatal).
	s := newTestWorkSessionServer(t)
	s.workSession = nil // remove work session store

	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"No-session phase","description":"x","priority":2}]`,
		"repo_name": "test-repo",
	})
	if r.IsError {
		t.Fatalf("expected success even without workSession store, got: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Plan confirmed") {
		t.Errorf("response missing 'Plan confirmed': %s", text)
	}
	// No session started (workSession is nil).
	if strings.Contains(text, "Work session started") {
		t.Errorf("should not report session when workSession=nil, got: %s", text)
	}
}

// ---- no repo_name: no session created ----

func TestHandleConfirmPlan_NoRepoName_NoSession(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[{"title":"Anon phase","description":"x","priority":2}]`,
		// no repo_name
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	// No repo_name → createWorkSessionForPlan skips silently.
	if strings.Contains(text, "Work session started") {
		t.Errorf("should not create session without repo_name, got: %s", text)
	}
}

// ---- phase title with empty string is skipped ----

func TestHandleConfirmPlan_EmptyPhaseTitleSkipped(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	// 3 phases but one has an empty title — should produce 2 tasks.
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[
			{"title":"Do A","description":"A","priority":1},
			{"title":"","description":"skip","priority":2},
			{"title":"Do C","description":"C","priority":3}
		]`,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Tasks created (2)") {
		t.Errorf("empty-title phase should be skipped; expected 2 tasks: %s", text)
	}
}

// ---- P6.8: assignee gate on confirm_plan's created work session ----

// TestHandleConfirmPlan_RejectsInvalidAssignee verifies confirm_plan's
// assignee argument is validated through gtd.NormalizeActor's whitelist
// before it can reach worksession.CreateParams.Assignee.
func TestHandleConfirmPlan_RejectsInvalidAssignee(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Do A","description":"A","priority":1}]`,
		"repo_name": "invalid-assignee-plan-repo",
		"assignee":  "gemini",
	})
	if !r.IsError {
		t.Fatal("expected error for unrecognized assignee")
	}
	if !strings.Contains(resultText(r), "recognized actor") {
		t.Errorf("error should mention the allowlist, got: %s", resultText(r))
	}
}

// TestHandleConfirmPlan_StampsAssigneeOntoPhaseTask is the end-to-end (MCP
// request → handler → store) regression test for the P6.8 gate on
// confirm_plan: the phase task created and linked into the work session has
// no assignee at creation time (createPhaseTasksWithIDs does not set one), so
// it must be stamped with confirm_plan's assignee argument when the session
// flips it to in_progress.
func TestHandleConfirmPlan_StampsAssigneeOntoPhaseTask(t *testing.T) {
	t.Parallel()
	s, db := newTestWorkSessionServerWithDB(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Do A","description":"A","priority":1}]`,
		"repo_name": "stamp-assignee-plan-repo",
		"assignee":  "human",
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Work session started") {
		t.Fatalf("expected a work session to be created: %s", text)
	}

	var taskID string
	row := db.QueryRowContext(context.Background(), `SELECT id FROM tasks WHERE title = ?1`, "Do A")
	if err := row.Scan(&taskID); err != nil {
		t.Fatalf("query created task: %v", err)
	}

	if got := queryMCPTaskStatus(t, db, taskID); got != taskStatusInProgress {
		t.Errorf("phase task status: got %q, want in_progress", got)
	}
	if got := queryMCPTaskAssignee(t, db, taskID); got != "human" {
		t.Errorf("phase task assignee: got %q, want stamped \"human\"", got)
	}
}

// ---- P-atomicity-honesty: sequential-fallback path still surfaces partials ----
//
// The tests below force materializePlan's non-atomic fallback branch (see
// its doc comment) by nil-ing s.sqliteGTD after construction — this is NOT a
// real deployment shape (storage.NewServerStores always wires one backend or
// the other), but it is the only way to exercise materializePlanSequential
// through the full handler instead of calling createPhaseTasksWithIDs /
// logPlanDecisions directly. The real-backend atomicity tests (PG and
// SQLite transactions actually rolling back) are
// TestHandleConfirmPlan_SQLite_AtomicRollbackOnMidPhaseFailure below and
// TestHandleConfirmPlan_Postgres_AtomicRollbackOnMidPhaseFailure in
// tools_plan_pg_test.go.

// failingDecisionStore is a minimal decision.StoreIface stub used to force a
// deterministic mid-loop Log failure. confirm_plan hardcodes
// Source=SourceManual on every decision it logs, so there is no
// confirm_plan-reachable input that makes either backend's REAL decision
// store fail on one specific item in a multi-decision call (SQLite's Log
// only validates Source; Postgres's Log additionally runs
// sanitize.ValidateNoTagNoise, but that's not backend-selectable from a
// SQLite-backed test). A hand-rolled stub of the 7-method StoreIface is the
// direct way to exercise this contract; it substitutes only Log, so calls to
// any other embedded (nil) method would panic — none of the paths under test
// reach them.
type failingDecisionStore struct {
	decision.StoreIface
	failAfter int
	calls     int
}

func (f *failingDecisionStore) Log(_ context.Context, p decision.LogParams) (*db.Decision, error) {
	f.calls++
	if f.calls > f.failAfter {
		// [F1213-56] the stub error must not carry the title: the tests below
		// assert the title is absent from the log.
		return nil, fmt.Errorf("stub failure (call %d)", f.calls)
	}
	return &db.Decision{Title: p.Title}, nil
}

func TestHandleConfirmPlan_SequentialFallback_PartialTaskFailure_CreatedTasksSurfaced(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	s.sqliteGTD = nil // force materializePlanSequential (see block comment above)
	// priority=99 violates the `priority BETWEEN 1 AND 5` CHECK constraint
	// (migrations/sqlite/000012_sqlite_baseline.up.sql) on the SECOND phase,
	// forcing a real mid-loop store failure after the first phase succeeded.
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[
			{"title":"Do A","description":"A","priority":1},
			{"title":"Do B","description":"B","priority":99}
		]`,
	})
	if !r.IsError {
		t.Fatalf("expected error for out-of-range priority, got success: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Do A") {
		t.Errorf("already-created task title must be surfaced on partial failure, got: %s", text)
	}
	// [F0930-15] id must be present even on the partial-failure branch — the
	// task was actually created (materializePlanSequential preserves
	// whatever was written before the mid-loop failure), so the caller needs
	// its id the same as on the success path, not just its title.
	if !regexp.MustCompile(`Do A \(id: [0-9a-fA-F-]{36}\)`).MatchString(text) {
		t.Errorf("partial-failure response must include Do A's id, got: %s", text)
	}
	// U14 moved this count out of the wrapped store error and into the
	// response body. materializePlan's error used to be rendered verbatim
	// ("creating task \"Do B\" (1 already created): sqlite CreateTask: CHECK
	// constraint failed: priority BETWEEN 1 AND 5"), which carried the count
	// but also the backend, the table constraint and its SQL text. The count
	// is the part the caller can act on, so planResultText states it directly.
	if !strings.Contains(text, "tasks (1)") {
		t.Errorf("error should note exactly 1 task was already created before the failure, got: %s", text)
	}
	if strings.Contains(text, "CHECK constraint") || strings.Contains(text, "sqlite") {
		t.Errorf("backend constraint detail reached the client: %s", text)
	}
}

func TestLogPlanDecisions_PartialFailure_ReturnsAlreadyLogged(t *testing.T) {
	t.Parallel()
	s := &Server{decision: &failingDecisionStore{failAfter: 1}}
	decisions := []decisionInput{
		{Title: "Decision 1", Decision: "Use X"},
		{Title: "Decision 2", Decision: "Use Y"},
	}
	logged, ids, err := s.logPlanDecisions(context.Background(), decisions, nil, "")
	if err == nil {
		t.Fatal("expected error on second decision")
	}
	if len(logged) != 1 || logged[0] != "Decision 1" {
		t.Errorf("expected first decision preserved in partial result, got: %v", logged)
	}
	if len(ids) != 1 {
		t.Errorf("expected 1 decision id preserved in partial result (parallel-indexed to logged), got: %v", ids)
	}
	if !strings.Contains(err.Error(), "1 already logged") {
		t.Errorf("error should note 1 decision was already logged before the failure, got: %v", err)
	}
}

func TestHandleConfirmPlan_SequentialFallback_PartialDecisionFailure_TasksAndPriorDecisionsSurfaced(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	s.sqliteGTD = nil // force materializePlanSequential (see block comment above)
	s.decision = &failingDecisionStore{failAfter: 1}

	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Do A","description":"A","priority":1}]`,
		"decisions": `[{"title":"Decision 1","decision":"Use X"},{"title":"Decision 2","decision":"Use Y"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected error from stub decision failure, got success: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Do A") {
		t.Errorf("task created before the decision failure must still be reported, got: %s", text)
	}
	if !strings.Contains(text, "Decision 1") {
		t.Errorf("decision logged before the failure must still be reported, got: %s", text)
	}
	if strings.Contains(text, "• Decision 2") {
		t.Errorf("decision that failed to log must not appear in the logged-decisions list, got: %s", text)
	}
}

// [F1213-50] confirm_plan's task-creation error names the phase position and
// the title length, never the title: the error is logged by logToolError.
// Not parallel: swaps slog.Default() for a capture logger.
func TestConfirmPlan_TaskFailureLogHasPhaseNoTitle(t *testing.T) {
	buf := bufferLogger(t)
	s := newMinimalPlanServer(t)
	s.sqliteGTD = nil // force materializePlanSequential
	// priority=99 violates the priority CHECK on the THIRD entry; the empty
	// title in the middle is skipped but still occupies position 2.
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[{"title":"Do A","priority":1},{"title":""},{"title":"SECRET-PHASE-B","priority":99}]`,
	})
	if !r.IsError {
		t.Fatalf("expected an error for the out-of-range priority, got: %s", resultText(r))
	}
	out := buf.String()
	if !strings.Contains(out, "creating task (phase 3, title_len=14) (1 already created)") {
		t.Errorf("log lacks the phase/title_len wrap, got: %s", out)
	}
	if strings.Contains(out, "SECRET-PHASE-B") {
		t.Errorf("log leaks the phase title, got: %s", out)
	}
	text := resultText(r)
	if !regexp.MustCompile(`Do A \(id: [0-9a-fA-F-]{36}\)`).MatchString(text) || !strings.Contains(text, "tasks (1)") {
		t.Errorf("the caller-facing partial-progress listing changed, got: %s", text)
	}
}

// [F1213-56] the decision-logging error names the decision position and the
// title length, never the title. Position 2 is skipped (empty title) and still
// counts. Not parallel: swaps slog.Default().
func TestConfirmPlan_DecisionFailureLogHasIndexNoTitle(t *testing.T) {
	buf := bufferLogger(t)
	s := newMinimalPlanServer(t)
	s.sqliteGTD = nil // force materializePlanSequential
	s.decision = &failingDecisionStore{failAfter: 1}
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[{"title":"Do A","priority":1}]`,
		"decisions": `[{"title":"Decision 1","decision":"Use X"},` +
			`{"title":"","decision":"x"},{"title":"SECRET-DEC-B","decision":"Use Y"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected the stub decision failure, got: %s", resultText(r))
	}
	out := buf.String()
	if !strings.Contains(out, "logging decision (decision 3, title_len=12) (1 already logged)") {
		t.Errorf("log lacks the decision/title_len wrap, got: %s", out)
	}
	if strings.Contains(out, "SECRET-DEC-B") {
		t.Errorf("log leaks the decision title, got: %s", out)
	}
}

// [F1213-56] on a tag-noise rejection the caller sees WHICH decision (by
// position) was rejected, plus the bounded near "..." excerpt.
func TestConfirmPlan_TagNoiseNamesDecisionIndex(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"T","description":"d","priority":1}]`,
		"decisions": `[{"title":"T1","decision":"Use X"},{"title":"T2","decision":"Use Y</decision>"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected tag-noise rejection, got success: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "decision 2, title_len=2") {
		t.Errorf("error should name decision 2 and the title length, got: %s", text)
	}
	if !strings.Contains(text, `near "`) {
		t.Errorf("error should keep the bounded excerpt, got: %s", text)
	}
}

// intLit reports whether e is the integer literal want.
func intLit(e ast.Expr, want string) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == want
}

// isIPlusOne reports whether e is exactly the expression `i + 1`. Only a
// BinaryExpr check would let len(created)+1 through, which shifts the number
// off the caller's array position.
func isIPlusOne(e ast.Expr) bool {
	bin, ok := e.(*ast.BinaryExpr)
	if !ok || bin.Op != token.ADD {
		return false
	}
	left, ok := bin.X.(*ast.Ident)
	return ok && left.Name == "i" && intLit(bin.Y, "1")
}

// isLenOfTitle reports whether e is len(<x>.Title).
func isLenOfTitle(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || fn.Name != "len" {
		return false
	}
	sel, ok := call.Args[0].(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Title"
}

// TestPlanWrapsUseIndexAndTitleLen pins [F1213-50] and [F1213-56] on the
// source shape, because the Postgres transaction wraps do not run under
// `go test -short`: exactly three `creating task (` and three
// `logging decision (` wraps, each with title_len=%d, the caller's array
// position as `i+1` (second argument) and len(<x>.Title) (third argument).
// The plural "logging decisions (...not wired)" wrap takes no arguments and is
// not counted.
func TestPlanWrapsUseIndexAndTitleLen(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tools_plan.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing tools_plan.go: %v", err)
	}
	var taskWraps, decisionWraps int
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		format, isErrorf := errorfFormat(call)
		if !isErrorf {
			return true
		}
		var posVerb string
		switch {
		case strings.Contains(format, "creating task ("):
			taskWraps++
			posVerb = "phase %d"
		case strings.Contains(format, "logging decision ("):
			decisionWraps++
			posVerb = "decision %d"
		default:
			return true
		}
		checkPlanWrap(t, fset.Position(call.Pos()).Line, call, format, posVerb)
		return true
	})
	if taskWraps != 3 || decisionWraps != 3 {
		t.Errorf("found %d task wraps and %d decision wraps in tools_plan.go, want 3 and 3", taskWraps, decisionWraps)
	}
}

// errorfFormat returns the unquoted format string of a fmt.Errorf call whose
// first argument is a string literal.
func errorfFormat(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Errorf" || len(call.Args) < 1 {
		return "", false
	}
	if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != "fmt" {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	format, err := strconv.Unquote(lit.Value)
	return format, err == nil
}

// checkPlanWrap asserts one confirm_plan wrap carries title_len=%d, the
// position verb, `i+1` as the position and len(<x>.Title) as the length.
func checkPlanWrap(t *testing.T, line int, call *ast.CallExpr, format, posVerb string) {
	t.Helper()
	if !strings.Contains(format, "title_len=%d") || !strings.Contains(format, posVerb) {
		t.Errorf("tools_plan.go:%d: wrap format %q must carry %q and title_len=%%d", line, format, posVerb)
	}
	if len(call.Args) < 3 || !isIPlusOne(call.Args[1]) {
		t.Errorf("tools_plan.go:%d: the position argument must be exactly i+1", line)
	}
	if len(call.Args) < 3 || !isLenOfTitle(call.Args[2]) {
		t.Errorf("tools_plan.go:%d: the length argument must be len(<x>.Title)", line)
	}
}

// ---- SQLite real-transaction atomicity (materializePlanSQLite) ----

// TestHandleConfirmPlan_SQLite_AtomicRollbackOnMidPhaseFailure is the SQLite
// half of confirm_plan's atomicity guarantee: when a later phase fails, an
// EARLIER phase task created in the same call MUST NOT persist. Uses the
// default (unmodified) newTestWorkSessionServerWithDB server, so this goes
// through the real materializePlanSQLite tx path, not a stub.
//
// Mutation-tested: see the engineer report for the before/after output of
// temporarily disabling the rollback.
func TestHandleConfirmPlan_SQLite_AtomicRollbackOnMidPhaseFailure(t *testing.T) {
	t.Parallel()
	s, sdb := newTestWorkSessionServerWithDB(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[
			{"title":"SQLite Atomic A","description":"A","priority":1},
			{"title":"SQLite Atomic B","description":"B","priority":99}
		]`,
	})
	if !r.IsError {
		t.Fatalf("expected error for out-of-range priority, got success: %s", resultText(r))
	}
	text := resultText(r)
	if strings.Contains(text, "SQLite Atomic A") {
		t.Errorf("rolled-back task must not be reported as created, got: %s", text)
	}

	var count int
	row := sdb.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM tasks WHERE title IN ('SQLite Atomic A','SQLite Atomic B')`)
	if err := row.Scan(&count); err != nil {
		t.Fatalf("querying tasks: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 tasks after rollback, got %d — transaction did not roll back", count)
	}
}

// TestHandleConfirmPlan_SQLite_AtomicRollbackAcrossTaskAndDecision proves the
// SQLite transaction spans BOTH loops: a task that succeeds is still rolled
// back when a LATER decision in the same call fails.
func TestHandleConfirmPlan_SQLite_AtomicRollbackAcrossTaskAndDecision(t *testing.T) {
	t.Parallel()
	s, sdb := newTestWorkSessionServerWithDB(t)
	// F0911-08: since F0911-04, sqlite decision.Log/LogTx also validates
	// tag-noise, so a confirm_plan-reachable input CAN now fail a specific
	// decision through the real SQLite store — see
	// TestConfirmPlan_TagNoiseReportsField / TestConfirmPlan_TagNoiseSurvivesLongTitle
	// below for that path. This test instead exercises a DIFFERENT
	// cross-loop failure: the "sqlite decision store not wired" case. Swap
	// in a decision-failing stub while keeping the real sqliteGTD wired, so
	// the task loop hits the real store and the decision loop hits the stub
	// inside the SAME real *sql.Tx.
	s.sqliteDecision = nil // force the "sqlite decision store not wired" error path
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"SQLite Atomic Cross A","description":"A","priority":1}]`,
		"decisions": `[{"title":"Cross Decision","decision":"Use X"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected error from unwired sqliteDecision, got success: %s", resultText(r))
	}
	text := resultText(r)
	if strings.Contains(text, "SQLite Atomic Cross A") {
		t.Errorf("task rolled back by the later decision failure must not be reported as created, got: %s", text)
	}

	var count int
	row := sdb.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM tasks WHERE title = 'SQLite Atomic Cross A'`)
	if err := row.Scan(&count); err != nil {
		t.Fatalf("querying tasks: %v", err)
	}
	if count != 0 {
		t.Errorf("expected task to be rolled back by the decision-loop failure, got %d rows", count)
	}
}

// ---- F0911-02 / F0911-07: tag-noise message path (AC-10, AC-11, AC-13) ----

// TestConfirmPlan_TagNoiseReportsField pins AC-10: confirm_plan has zero
// front-gate calls (no CheckField/checkDecisionNoise anywhere in
// tools_plan.go), so the errors.Is(err, sanitize.ErrTagNoise) branch added
// in handleConfirmPlan is the ONLY thing standing between a tag-noise
// decision field and the r1 defect this round exists to close — a caller
// told only "Plan confirmation failed." with no way to learn which field.
func TestConfirmPlan_TagNoiseReportsField(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"T","description":"d","priority":1}]`,
		"decisions": `[{"title":"T","decision":"Use Y</decision>"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected tag-noise rejection, got success: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "decision") {
		t.Errorf("error should name the field, got: %s", text)
	}
	if !strings.Contains(text, `near "`) {
		t.Errorf("error should include the bounded excerpt, got: %s", text)
	}
}

// TestConfirmPlan_TagNoise_NonNoiseFailureStaysOpaque is AC-10's negative
// case: a confirm_plan failure that is NOT tag-noise — forcing
// s.sqliteDecision = nil reaches the ":314-316" guard, which runs BEFORE the
// LogTx loop so F0911-04's new SQLite checks cannot pre-empt it — must still
// produce text with no err content (U14 unchanged for every other failure
// class). Both createdTasks and loggedDecisions come back empty on this
// path (materializePlanSQLite returns nil/nil/nil), so planResultText
// collapses to the bare headline with nothing appended.
func TestConfirmPlan_TagNoise_NonNoiseFailureStaysOpaque(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	s.sqliteDecision = nil // force "sqlite decision store not wired", not tag-noise
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"T","description":"d","priority":1}]`,
		"decisions": `[{"title":"T","decision":"Use Y"}]`,
	})
	if !r.IsError {
		t.Fatalf("expected failure from unwired sqliteDecision, got success: %s", resultText(r))
	}
	if text := resultText(r); text != planFailedHeadline {
		t.Errorf("non-tag-noise failure must carry no err content, got: %q, want %q", text, planFailedHeadline)
	}
}

// TestConfirmPlan_TagNoiseSurvivesLongTitle pins AC-11: clipSafe at
// tools_plan.go:333 (materializePlanSQLite's decision-loop wrap) clips ONLY
// d.Title — the %w chain that follows it is untouched — so a 5000-rune
// caller-supplied title cannot push the field name + excerpt for a
// genuinely tag-noisy decision out of the response. An earlier round of
// this spec applied an upper bound to the WHOLE message instead, which
// truncated the diagnostic away rather than the harmless title; asserting
// ONLY the length bound (without also asserting the diagnostic survives)
// is how that defect would recur unnoticed.
func TestConfirmPlan_TagNoiseSurvivesLongTitle(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	longTitle := strings.Repeat("A", 5000)
	decisionsJSON := fmt.Sprintf(`[{"title":%q,"decision":"Use Y</decision>"}]`, longTitle)
	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"T","description":"d","priority":1}]`,
		"decisions": decisionsJSON,
	})
	if !r.IsError {
		t.Fatalf("expected tag-noise rejection, got success (len=%d)", len(resultText(r)))
	}
	text := resultText(r)
	if !strings.Contains(text, "decision") {
		t.Errorf("error should name the field even with a 5000-rune title, got %d runes, prefix: %.200q",
			utf8.RuneCountInString(text), text)
	}
	if !strings.Contains(text, `near "`) {
		t.Errorf("error should include the bounded excerpt even with a 5000-rune title, got %d runes, prefix: %.200q",
			utf8.RuneCountInString(text), text)
	}
	if n := utf8.RuneCountInString(text); n >= 5000 {
		t.Errorf("response text is %d runes, want < 5000 — the 5000-rune title must not survive unclipped", n)
	}
}

// ---- [F0930-15] confirm_plan response carries task/decision ids ----

// TestHandleConfirmPlan_ResponseIncludesTaskAndDecisionIDs is [F0930-15]'s
// primary acceptance test: every created task and logged decision bullet
// line carries "(id: <uuid>)", and each id actually resolves to the row it
// claims to — not just a well-formed UUID shape. Runs through
// newTestWorkSessionServerWithDB (materializePlanSQLite, the real
// transactional path), not the sequential-fallback stub other tests in this
// file use for partial-failure coverage.
func TestHandleConfirmPlan_ResponseIncludesTaskAndDecisionIDs(t *testing.T) {
	t.Parallel()
	s, sdb := newTestWorkSessionServerWithDB(t)
	r := callConfirmPlan(t, s, map[string]any{
		"phases": `[
			{"title":"ID Phase A","description":"A","priority":1},
			{"title":"ID Phase B","description":"B","priority":2}
		]`,
		"decisions": `[{"title":"ID Decision 1","context":"ctx","decision":"dec","rationale":"rat"}]`,
	})
	if r.IsError {
		t.Fatalf("expected success, got error: %s", resultText(r))
	}
	text := resultText(r)

	extractID := func(title string) string {
		t.Helper()
		re := regexp.MustCompile(regexp.QuoteMeta(title) + ` \(id: ([0-9a-fA-F-]{36})\)`)
		m := re.FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("no id found for %q in response: %s", title, text)
		}
		return m[1]
	}

	taskAID := extractID("ID Phase A")
	taskBID := extractID("ID Phase B")
	decID := extractID("ID Decision 1")
	for _, id := range []string{taskAID, taskBID, decID} {
		if _, err := uuid.Parse(id); err != nil {
			t.Errorf("id %q does not parse as a UUID: %v", id, err)
		}
	}

	ctx := context.Background()
	var gotTitle string
	if err := sdb.QueryRowContext(ctx, `SELECT title FROM tasks WHERE id = ?1`, taskAID).Scan(&gotTitle); err != nil {
		t.Fatalf("query task A by response id: %v", err)
	}
	if gotTitle != "ID Phase A" {
		t.Errorf("task A id %s resolves to title %q, want %q", taskAID, gotTitle, "ID Phase A")
	}
	if err := sdb.QueryRowContext(ctx, `SELECT title FROM tasks WHERE id = ?1`, taskBID).Scan(&gotTitle); err != nil {
		t.Fatalf("query task B by response id: %v", err)
	}
	if gotTitle != "ID Phase B" {
		t.Errorf("task B id %s resolves to title %q, want %q", taskBID, gotTitle, "ID Phase B")
	}
	if err := sdb.QueryRowContext(ctx, `SELECT title FROM decisions WHERE id = ?1`, decID).Scan(&gotTitle); err != nil {
		t.Fatalf("query decision by response id: %v", err)
	}
	if gotTitle != "ID Decision 1" {
		t.Errorf("decision id %s resolves to title %q, want %q", decID, gotTitle, "ID Decision 1")
	}
}

// ---- [F0930-16] confirm_plan surfaces an attempted-and-failed work session ----

// failingWorkSessionStore is a minimal worksession.StoreIface stub used to
// force a deterministic Create failure that is NOT worksession.ErrAlreadyActive
// — [F0930-16]. Embeds the nil interface so only Create needs implementing;
// no code path under test calls any other method (mirrors
// failingDecisionStore's embedding pattern above).
type failingWorkSessionStore struct {
	worksession.StoreIface
	err error
}

func (f *failingWorkSessionStore) Create(_ context.Context, _ worksession.CreateParams) (*worksession.Session, error) {
	return nil, f.err
}

// TestHandleConfirmPlan_WorkSessionCreateError_ReportsNotStarted pins the
// "any error, not just ErrAlreadyActive" half of [F0930-16]: an arbitrary
// store failure from worksession.Store.Create must surface as a
// "Work session not started" line, and the raw error text must NOT leak into
// the caller-facing response (U14) — createWorkSessionForPlan's own
// sanitizeWorkSessionErrorReason collapses anything that isn't
// ErrAlreadyActive to a generic reason.
func TestHandleConfirmPlan_WorkSessionCreateError_ReportsNotStarted(t *testing.T) {
	t.Parallel()
	s := newMinimalPlanServer(t)
	s.workSession = &failingWorkSessionStore{err: errors.New("unexpected failure: connection reset by peer")}

	r := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Do A","description":"A","priority":1}]`,
		"repo_name": "work-session-error-repo",
	})
	if r.IsError {
		t.Fatalf("confirm_plan's overall success must not be blocked by a work-session failure, got error: %s", resultText(r))
	}
	text := resultText(r)
	if !strings.Contains(text, "Plan confirmed") || !strings.Contains(text, "Do A") {
		t.Errorf("the task itself was created and must still be reported: %s", text)
	}
	if !strings.Contains(text, "Work session not started") {
		t.Errorf("an attempted-and-failed Create must be surfaced, not silent (the pre-F0930-16 defect): %s", text)
	}
	if strings.Contains(text, "connection reset by peer") {
		t.Errorf("raw store error text must not leak into the caller-facing response (U14): %s", text)
	}
}

// TestHandleConfirmPlan_WorkSessionAlreadyActive_ReportsNotStarted is
// [F0930-16]'s ErrAlreadyActive-specific case, forced through two real,
// sequential confirm_plan calls against the same repo_name (not a stub) —
// the second Create genuinely collides with the first call's still-active
// session. Also pins the DB-observable consequence: the second call's task
// stays pending, not in_progress, since its work session was never created.
func TestHandleConfirmPlan_WorkSessionAlreadyActive_ReportsNotStarted(t *testing.T) {
	t.Parallel()
	s, sdb := newTestWorkSessionServerWithDB(t)
	const repo = "already-active-plan-repo"

	first := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"First Session Task","description":"A","priority":1}]`,
		"repo_name": repo,
		"assignee":  "human",
	})
	if first.IsError {
		t.Fatalf("first call should succeed, got: %s", resultText(first))
	}
	if !strings.Contains(resultText(first), "Work session started") {
		t.Fatalf("first call must create the work session: %s", resultText(first))
	}

	second := callConfirmPlan(t, s, map[string]any{
		"phases":    `[{"title":"Second Session Task","description":"B","priority":1}]`,
		"repo_name": repo,
		"assignee":  "human",
	})
	if second.IsError {
		t.Fatalf("second call's task creation succeeded independently of the work session and must "+
			"still report overall success, got: %s", resultText(second))
	}
	text := resultText(second)
	if !strings.Contains(text, "Second Session Task") {
		t.Errorf("second call's task must still be reported as created: %s", text)
	}
	if !strings.Contains(text, "Work session not started") {
		t.Errorf("ErrAlreadyActive must be surfaced as an attempted-and-failed case, not silent "+
			"like the two legitimate skips: %s", text)
	}
	if strings.Contains(text, "\nWork session started") {
		t.Errorf("second call must not also claim a session started: %s", text)
	}

	var taskID string
	row := sdb.QueryRowContext(context.Background(), `SELECT id FROM tasks WHERE title = ?1`, "Second Session Task")
	if err := row.Scan(&taskID); err != nil {
		t.Fatalf("query second task: %v", err)
	}
	if got := queryMCPTaskStatus(t, sdb, taskID); got != taskStatusPending {
		t.Errorf("second call's task status: got %q, want pending — its work session was never "+
			"created, so P6.8's in_progress stamp never ran", got)
	}
}

// countRowsMCP returns SELECT count(*) for one of two fixed tables through the
// second handle opened on the same SQLite file, so the number comes from the
// rows themselves and not from anything the handler said.
func countRowsMCP(t *testing.T, db *wbtsqlite.DB, table string) int {
	t.Helper()
	var q string
	switch table {
	case "tasks":
		q = `SELECT count(*) FROM tasks`
	case "decisions":
		q = `SELECT count(*) FROM decisions`
	default:
		t.Fatalf("countRowsMCP: unsupported table %q", table)
	}
	var n int
	if err := db.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// TestHandleConfirmPlan_UnknownProject_WritesNothing: confirm_plan with a
// project_id that names no project answers "project not found" and writes no
// task and no decision, on the SQLite transaction backend and on the sequential
// fallback (s.sqliteGTD = nil). The last row has phases that are all untitled, so
// no CreateTask is ever called and the store's own guard cannot fire: only the
// handler's pre-check keeps the decision from being logged against the missing
// project.
func TestHandleConfirmPlan_UnknownProject_WritesNothing(t *testing.T) {
	t.Parallel()
	const twoPhases = `[{"title":"Plan A","description":"A","priority":1},{"title":"Plan B","description":"B","priority":2}]`
	const oneDecision = `[{"title":"Plan decision","context":"c","decision":"d","rationale":"r"}]`

	backends := []struct {
		name       string
		sequential bool
	}{
		{"sqlite transaction", false},
		{"sequential", true},
	}
	for _, be := range backends {
		t.Run(be.name+"/unknown project writes nothing", func(t *testing.T) {
			s, db := newTestWorkSessionServerWithDB(t)
			if be.sequential {
				s.sqliteGTD = nil // force materializePlanSequential (see block comment above)
			}
			missing := uuid.New().String()
			r := callConfirmPlan(t, s, map[string]any{
				"phases": twoPhases, "decisions": oneDecision, "project_id": missing, // [F1203-68]
			})
			if !r.IsError {
				t.Fatalf("expected error, got success: %s", resultText(r))
			}
			if got := resultText(r); got != projectNotFoundText {
				t.Errorf("text = %q, want exactly %q", got, projectNotFoundText)
			}
			if got := resultText(r); strings.Contains(got, missing) {
				t.Errorf("text %q echoes the caller's project_id", got)
			}
			if n := countRowsMCP(t, db, "tasks"); n != 0 {
				t.Errorf("tasks = %d, want 0", n)
			}
			if n := countRowsMCP(t, db, "decisions"); n != 0 {
				t.Errorf("decisions = %d, want 0", n)
			}
		})

		t.Run(be.name+"/untitled phases skip every CreateTask", func(t *testing.T) {
			s, db := newTestWorkSessionServerWithDB(t)
			if be.sequential {
				s.sqliteGTD = nil
			}
			r := callConfirmPlan(t, s, map[string]any{
				"phases": `[{"title":""}]`, "decisions": oneDecision, "project_id": uuid.New().String(), // [F1203-68]
			})
			if !r.IsError || resultText(r) != projectNotFoundText {
				t.Errorf("IsError = %v, text = %q, want an error with exactly %q", r.IsError, resultText(r), projectNotFoundText)
			}
			if n := countRowsMCP(t, db, "decisions"); n != 0 {
				t.Errorf("decisions = %d, want 0 (the plan's decision must not be logged against a missing project)", n)
			}
		})

		t.Run(be.name+"/existing project creates both tasks", func(t *testing.T) {
			s, db := newTestWorkSessionServerWithDB(t)
			if be.sequential {
				s.sqliteGTD = nil
			}
			proj := probeProject(t, s)
			r := callConfirmPlan(t, s, map[string]any{"phases": twoPhases, "project_id": proj.String()})
			if r.IsError {
				t.Fatalf("expected success, got error: %s", resultText(r))
			}
			if n := countRowsMCP(t, db, "tasks"); n != 2 {
				t.Errorf("tasks = %d, want 2", n)
			}
		})
	}
}
