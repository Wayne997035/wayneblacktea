package mcp

// Pre-migration golden tests for confirm_proposal / confirm_proposals (accept).
//
// These pin what the accept path answers TODAY (SQLite backend; the Postgres
// half is tools_proposal_baseline_pg_test.go) so the A1-seam migration cannot
// drift an external behaviour silently. A golden that a later sub-task is
// allowed to change carries a comment naming the decision and the sub-task that
// updates it (A1 -> S2d, A2 -> S2b, A3/A4 -> S2a onward, A6 -> S3, A7 -> S2c/S2d).
//
// SQLite is single-connection: fixture reads go through the second handle
// returned by newTestWorkSessionServerWithDB, never through s.* while an accept
// is in flight.

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

const (
	baselineActionAccept = "accept"
	baselineStatusPend   = "pending"
	baselineStatusAccept = "accepted"
	baselineSessionA     = "S0-A"
)

// baselineSeed inserts a pending proposal of the given type with a raw payload.
func baselineSeed(t *testing.T, s *Server, typ proposal.Type, payload string) uuid.UUID {
	t.Helper()
	row, err := s.proposal.Create(context.Background(), proposal.CreateParams{
		Type:       typ,
		Payload:    []byte(payload),
		ProposedBy: "baseline-test",
	})
	if err != nil {
		t.Fatalf("seed %s proposal: %v", typ, err)
	}
	return row.ID
}

// baselineConfirm calls confirm_proposal with ctx and fails only on a Go error.
func baselineConfirm(ctx context.Context, t *testing.T, s *Server, id string, action string) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"proposal_id": id, "action": action}
	res, err := s.handleConfirmProposal(ctx, req)
	if err != nil {
		t.Fatalf("handleConfirmProposal Go error: %v", err)
	}
	return res
}

// baselineCreated decodes the success body and returns the "created" object.
func baselineCreated(t *testing.T, r *mcpmsg.CallToolResult) map[string]any {
	t.Helper()
	if r.IsError {
		t.Fatalf("expected success, got tool error: %s", resultText(r))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(resultText(r)), &body); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, resultText(r))
	}
	created, ok := body["created"].(map[string]any)
	if !ok {
		t.Fatalf("response has no created object: %s", resultText(r))
	}
	return created
}

func baselineKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// baselineWantKeys fails unless the key set of m is EXACTLY want.
func baselineWantKeys(t *testing.T, label string, m map[string]any, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := baselineKeys(m); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: created key set = %v, want exactly %v", label, got, want)
	}
}

// baselineCountQueries is the closed set of row-count queries the tests run;
// a table name that is not a key here fails the test instead of being spliced
// into SQL.
var baselineCountQueries = map[string]string{
	"goals":           `SELECT COUNT(*) FROM goals`,
	"projects":        `SELECT COUNT(*) FROM projects`,
	"concepts":        `SELECT COUNT(*) FROM concepts`,
	"decisions":       `SELECT COUNT(*) FROM decisions`,
	"tasks":           `SELECT COUNT(*) FROM tasks`,
	"knowledge_items": `SELECT COUNT(*) FROM knowledge_items`,
	"playbooks":       `SELECT COUNT(*) FROM playbooks`,
}

func baselineCount(t *testing.T, fix *wbtsqlite.DB, table string) int {
	t.Helper()
	q, ok := baselineCountQueries[table]
	if !ok {
		t.Fatalf("baselineCount: unknown table %q", table)
	}
	var n int
	if err := fix.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func baselineStatus(t *testing.T, s *Server, id uuid.UUID) string {
	t.Helper()
	p, err := s.proposal.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("proposal.Get: %v", err)
	}
	return p.Status
}

func baselineWantPending(t *testing.T, s *Server, id uuid.UUID) {
	t.Helper()
	if got := baselineStatus(t, s, id); got != baselineStatusPend {
		t.Errorf("proposal status = %q, want %q (a failed accept must leave it pending)", got, baselineStatusPend)
	}
}

// [F1208-110] SQLite goal / project accept: exact created key sets plus the
// missing-title negative.
func TestBaseline_Accept_SQLite_GoalProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("goal created keys are id,title", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeGoal, `{"title":"Baseline goal","area":"engineering"}`)
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		created := baselineCreated(t, r)
		baselineWantKeys(t, "goal", created, "id", "title") // M1 target
		if created["title"] != "Baseline goal" {
			t.Errorf("created title = %v, want %q", created["title"], "Baseline goal")
		}
		if got := baselineStatus(t, s, id); got != baselineStatusAccept {
			t.Errorf("status = %q, want accepted", got)
		}
		if n := baselineCount(t, fix, "goals"); n != 1 {
			t.Errorf("goals rows = %d, want 1", n)
		}
	})

	t.Run("project created keys are id,name,title", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeProject,
			`{"name":"baseline-proj","title":"Baseline project","area":"engineering"}`)
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		created := baselineCreated(t, r)
		baselineWantKeys(t, "project", created, "id", "name", "title")
		if got := baselineStatus(t, s, id); got != baselineStatusAccept {
			t.Errorf("status = %q, want accepted", got)
		}
		if n := baselineCount(t, fix, "projects"); n != 1 {
			t.Errorf("projects rows = %d, want 1", n)
		}
	})

	t.Run("goal without title is rejected, nothing written", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeGoal, `{"title":"","area":"engineering"}`)
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		if !r.IsError || resultText(r) != "goal payload missing title" {
			t.Errorf("result = error:%v %q, want tool error %q", r.IsError, resultText(r), "goal payload missing title")
		}
		baselineWantPending(t, s, id)
		if n := baselineCount(t, fix, "goals"); n != 0 {
			t.Errorf("goals rows = %d, want 0", n)
		}
	})
}

// [F1208-111] SQLite concept / decision accept. The {id,title} created shape of
// concept and decision is the A2 golden (S2b updates it). decision
// actor_session_id comes from the calling MCP session, falling back to the
// per-Server random s.sessionID.
func TestBaseline_Accept_SQLite_ConceptDecision(t *testing.T) {
	t.Parallel()
	const decisionPayload = `{"title":"Baseline decision","decision":"do it","rationale":"because",` +
		`"session_id":"orig","trigger_tool":"t"}`

	t.Run("concept created keys are id,title", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeConcept, `{"title":"Baseline concept","content":"body"}`)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		// A2 (decision 2ea6f828): the full concept object, same keys as Postgres.
		baselineWantKeys(t, "concept", baselineCreated(t, r), baselinePgConceptKeys...)
		if got := baselineStatus(t, s, id); got != baselineStatusAccept {
			t.Errorf("status = %q, want accepted", got)
		}
		if n := baselineCount(t, fix, "concepts"); n != 1 {
			t.Errorf("concepts rows = %d, want 1", n)
		}
	})

	t.Run("decision with session ctx records that session as actor", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		ctx := s.MCPServer().WithContext(context.Background(), fakeClientSession{id: baselineSessionA})
		id := baselineSeed(t, s, proposal.TypeDecision, decisionPayload)
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		// A2 (decision 2ea6f828): the full decision object, same keys as Postgres.
		baselineWantKeys(t, "decision", baselineCreated(t, r), baselinePgDecisionKeys...)
		var actor sql.NullString
		if err := fix.QueryRowContext(context.Background(),
			`SELECT actor_session_id FROM decisions WHERE title = ?`, "Baseline decision").Scan(&actor); err != nil {
			t.Fatalf("read actor_session_id: %v", err)
		}
		if actor.String != baselineSessionA { // M2 target
			t.Errorf("actor_session_id = %q, want %q", actor.String, baselineSessionA)
		}
	})

	t.Run("decision without session ctx records the per-server fallback", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		if s.sessionID == "" {
			t.Fatal("s.sessionID is empty; the fallback assertion would be vacuous")
		}
		id := baselineSeed(t, s, proposal.TypeDecision, decisionPayload)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		if r.IsError {
			t.Fatalf("accept failed: %s", resultText(r))
		}
		var actor sql.NullString
		if err := fix.QueryRowContext(context.Background(),
			`SELECT actor_session_id FROM decisions WHERE title = ?`, "Baseline decision").Scan(&actor); err != nil {
			t.Fatalf("read actor_session_id: %v", err)
		}
		if actor.String != s.sessionID { // M2 target
			t.Errorf("actor_session_id = %q, want s.sessionID %q", actor.String, s.sessionID)
		}
	})

	t.Run("decision title with a closing tag is rejected, nothing written", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeDecision,
			`{"title":"Use X</decision>","decision":"do it","rationale":"because","session_id":"o","trigger_tool":"t"}`)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		if !r.IsError {
			t.Fatalf("expected tool error, got success: %s", resultText(r))
		}
		if !strings.Contains(resultText(r), `near "`) {
			t.Errorf("error text = %q, want it to contain %q", resultText(r), `near "`)
		}
		baselineWantPending(t, s, id)
		if n := baselineCount(t, fix, "decisions"); n != 0 {
			t.Errorf("decisions rows = %d, want 0", n)
		}
	})
}

// [F1208-112] SQLite task accept in warn and strict mode. The task row is
// written after commit via materializeTaskIface (tools_proposal.go:1111).
// Not parallel: t.Setenv.
func TestBaseline_Accept_SQLite_Task(t *testing.T) {
	const bogusKind = `{"title":"Baseline task","source_tool":"t","suggested_kind":"bogus",` +
		`"description":"Fix kind coercion at internal/handler/proposal_handler.go:240"}`
	const cleanKind = `{"title":"Baseline clean task","source_tool":"t",` +
		`"description":"Fix kind coercion at internal/handler/proposal_handler.go:240"}`

	t.Run("warn mode created keys are task,warnings", func(t *testing.T) {
		t.Setenv("WBT_STRICT_VAGUENESS", "false")
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeTask, bogusKind)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		baselineWantKeys(t, "task warn", baselineCreated(t, r), "task", "warnings") // M6 target
		if n := baselineCount(t, fix, "tasks"); n != 1 {
			t.Errorf("tasks rows = %d, want 1", n)
		}
	})

	t.Run("no warnings created is the bare task object", func(t *testing.T) {
		t.Setenv("WBT_STRICT_VAGUENESS", "false")
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeTask, cleanKind)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		created := baselineCreated(t, r)
		// Bare task, not the {task,warnings} wrapper: "task" must not be a key.
		if _, wrapped := created["task"]; wrapped {
			t.Errorf("created is wrapped (%v), want the bare task object", baselineKeys(created))
		}
		baselineWantKeys(t, "task bare", created, baselineTaskKeys...)
		if n := baselineCount(t, fix, "tasks"); n != 1 {
			t.Errorf("tasks rows = %d, want 1", n)
		}
	})

	t.Run("strict mode rejects with the vagueness prefix", func(t *testing.T) {
		t.Setenv("WBT_STRICT_VAGUENESS", "true")
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeTask, bogusKind)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		if !r.IsError || !strings.HasPrefix(resultText(r), "vagueness check failed:") {
			t.Errorf("result = error:%v %q, want tool error with prefix %q",
				r.IsError, resultText(r), "vagueness check failed:")
		}
		baselineWantPending(t, s, id)
		if n := baselineCount(t, fix, "tasks"); n != 0 {
			t.Errorf("tasks rows = %d, want 0", n)
		}
	})
}

// baselineTaskKeys is the observed JSON key set of a bare *db.Task in the
// created field (observed at 39d4d13 with `go test -short`).
var baselineTaskKeys = []string{
	"area", "artifact", "assignee", "branch_name", "checklist", "commit_shas", "completed_at", "context",
	"created_at", "description", "due_date", "id", "importance", "kind", "pr_url", "priority", "project_id",
	"status", "title", "updated_at", "vision_item_id", "workspace_id",
}

// [F1208-113] SQLite knowledge accept. Fan-out row count is the A1 golden
// (S2d updates it). The URL-duplicate negative is NOT pinned: the accept
// payload (proposal.KnowledgePayload) has no URL field and the knowledge write
// happens after commit where a failure is only slog.Warn'd
// (tools_proposal.go:810-821), so SQLite cannot be made to fail AddItem. That
// row is zero-coverage by design (A1/A7 golden, S2d updates).
func TestBaseline_Accept_SQLite_Knowledge(t *testing.T) {
	t.Parallel()

	t.Run("two headings fan out into children", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeKnowledge,
			`{"title":"Baseline knowledge","content":"# Alpha\nalpha body\n\n## Beta\nbeta body\n"}`)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		baselineWantKeys(t, "knowledge", baselineCreated(t, r), baselineKnowledgeKeys...)
		if got := baselineStatus(t, s, id); got != baselineStatusAccept {
			t.Errorf("status = %q, want accepted", got)
		}
		// A1 golden, S2d updates: 1 root + one child per heading section.
		if n := baselineCount(t, fix, "knowledge_items"); n != baselineFanOutRows { // M3 target
			t.Errorf("knowledge_items rows = %d, want %d", n, baselineFanOutRows)
		}
	})

	t.Run("no heading yields exactly one row", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		id := baselineSeed(t, s, proposal.TypeKnowledge,
			`{"title":"Baseline flat knowledge","content":"just a paragraph, no heading"}`)
		r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
		if r.IsError {
			t.Fatalf("accept failed: %s", resultText(r))
		}
		if n := baselineCount(t, fix, "knowledge_items"); n != 1 {
			t.Errorf("knowledge_items rows = %d, want 1", n)
		}
	})
}

// baselineKnowledgeKeys / baselineFanOutRows are observed at 39d4d13.
var baselineKnowledgeKeys = []string{
	"archived_at", "base_lambda", "content", "created_at", "decision_id", "embedding", "heading_level",
	"heading_path", "id", "importance", "last_recalled_at", "learning_value", "parent_id", "project_id",
	"recall_count", "source", "tags", "task_id", "title", "type", "updated_at", "url", "workspace_id",
}

// baselineFanOutRows = 1 root + 2 heading sections (observed: 3).
const baselineFanOutRows = 3

// [F1208-114] SQLite playbook accept. The playbook store writes through the
// pool's only connection while the accept tx holds it, so the observed result
// is pinned below. The 5 s ctx timeout exists only so a deadlock cannot hang
// the gate.
func TestBaseline_Accept_SQLite_Playbook(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
	id := baselineSeed(t, s, proposal.TypePlaybook,
		`{"trigger_pattern":"when X happens","action_template":"do Y"}`)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
	elapsed := time.Since(start)

	// Observed at 39d4d13: TIMEOUT. s.playbook.Create needs the pool's only
	// connection, which the open accept tx holds, so it waits until ctx expires
	// (A6 golden, S3 updates: after the migration this is expected to succeed).
	if elapsed >= 30*time.Second {
		t.Fatalf("playbook accept took %s, want < 30s", elapsed)
	}
	re := regexp.MustCompile(`creating playbook failed \(ref [0-9a-f]{8}\)`)
	if !r.IsError || !re.MatchString(resultText(r)) {
		t.Errorf("result = error:%v %q, want tool error matching %s", r.IsError, resultText(r), re)
	}
	baselineWantPending(t, s, id)
	if n := baselineCount(t, fix, "playbooks"); n != 0 {
		t.Errorf("playbooks rows = %d, want 0", n)
	}
	t.Logf("playbook accept timed out as pinned after %s", elapsed)
}

// [F1208-116] Error texts of the accept path.
func TestBaseline_Accept_ErrorTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("unknown id", func(t *testing.T) {
		t.Parallel()
		s := newTestWorkSessionServer(t)
		r := baselineConfirm(ctx, t, s, uuid.New().String(), baselineActionAccept)
		if !r.IsError || resultText(r) != "proposal not found" {
			t.Errorf("result = error:%v %q, want %q", r.IsError, resultText(r), "proposal not found")
		}
	})

	t.Run("already accepted", func(t *testing.T) {
		t.Parallel()
		s := newTestWorkSessionServer(t)
		id := baselineSeed(t, s, proposal.TypeGoal, `{"title":"Twice","area":"engineering"}`)
		if first := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept); first.IsError {
			t.Fatalf("first accept failed: %s", resultText(first))
		}
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		if !r.IsError || resultText(r) != "proposal already accepted" { // M5 target
			t.Errorf("result = error:%v %q, want %q", r.IsError, resultText(r), "proposal already accepted")
		}
	})

	// A payload that is not JSON: every type answers "decoding <type> payload
	// failed (ref <8 hex>)" and leaves the proposal pending. The playbook decode
	// runs before any store call, so it cannot reach the single-connection
	// deadlock pinned in TestBaseline_Accept_SQLite_Playbook.
	for _, typ := range []proposal.Type{
		proposal.TypeGoal, proposal.TypeProject, proposal.TypeConcept, proposal.TypeDecision,
		proposal.TypeKnowledge, proposal.TypeTask, proposal.TypePlaybook,
	} {
		t.Run("decode failure "+string(typ), func(t *testing.T) {
			t.Parallel()
			s := newTestWorkSessionServer(t)
			payload := `{not valid json`
			if typ == proposal.TypeTask {
				// The task row is dedup-checked by a SQLite JSON trigger at
				// insert, so malformed JSON cannot be seeded; a wrongly typed
				// field still fails json.Unmarshal in decodeTaskProposalParams.
				payload = `{"title":5}`
			}
			id := baselineSeed(t, s, typ, payload)
			r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
			re := regexp.MustCompile(`^decoding ` + string(typ) + ` payload failed \(ref [0-9a-f]{8}\)$`) // M4 target
			if !r.IsError || !re.MatchString(resultText(r)) {
				t.Errorf("result = error:%v %q, want match %s", r.IsError, resultText(r), re)
			}
			baselineWantPending(t, s, id)
		})
	}
}

// baselineBatchAccept calls confirm_proposals(accept) for ids and decodes the
// BatchConfirmResult body.
func baselineBatchAccept(t *testing.T, s *Server, ids ...uuid.UUID) proposal.BatchConfirmResult {
	t.Helper()
	raw := make([]any, len(ids))
	for i, id := range ids {
		raw[i] = id.String()
	}
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"ids": raw, "action": baselineActionAccept}
	res, err := s.handleConfirmProposals(context.Background(), req)
	if err != nil {
		t.Fatalf("handleConfirmProposals Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("batch call failed as a whole: %s", resultText(res))
	}
	var out proposal.BatchConfirmResult
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("batch body is not BatchConfirmResult JSON: %v: %s", err, resultText(res))
	}
	return out
}

// [F1208-117] confirm_proposals accept: one bad + one good, and the
// both-good positive control (proves the failed count is not a constant).
func TestBaseline_ConfirmProposals_Mixed(t *testing.T) {
	t.Parallel()
	t.Run("one bad one good", baselineBatchOneBadOneGood)
	t.Run("both good", baselineBatchBothGood)
}

func baselineBatchOneBadOneGood(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestWorkSessionServer(t)
	bad := baselineSeed(t, s, proposal.TypeGoal, `{"title":"","area":"engineering"}`)
	good := baselineSeed(t, s, proposal.TypeGoal, `{"title":"Batch good","area":"engineering"}`)
	// The single-call text of an identical bad payload is what the batch must
	// carry verbatim (resultErrorText).
	bad2 := baselineSeed(t, s, proposal.TypeGoal, `{"title":"","area":"engineering"}`)
	single := baselineConfirm(ctx, t, s, bad2.String(), baselineActionAccept)
	if !single.IsError || resultText(single) == "" {
		t.Fatalf("single bad accept = error:%v %q, want a non-empty tool error", single.IsError, resultText(single))
	}

	out := baselineBatchAccept(t, s, bad, good)
	if len(out.Results) != 2 || out.Accepted != 1 || out.Failed != 1 {
		t.Fatalf("results=%d accepted=%d failed=%d, want 2/1/1", len(out.Results), out.Accepted, out.Failed)
	}
	if out.Results[0].ID != bad.String() || out.Results[0].OK {
		t.Errorf("results[0] = %+v, want the bad id with ok=false", out.Results[0])
	}
	if out.Results[0].ErrMsg != resultText(single) { // M7 target
		t.Errorf("results[0].error = %q, want %q", out.Results[0].ErrMsg, resultText(single))
	}
	if out.Results[1].ID != good.String() || !out.Results[1].OK || out.Results[1].ErrMsg != "" {
		t.Errorf("results[1] = %+v, want the good id with ok=true and no error", out.Results[1])
	}
}

func baselineBatchBothGood(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	a := baselineSeed(t, s, proposal.TypeGoal, `{"title":"Batch A","area":"engineering"}`)
	b := baselineSeed(t, s, proposal.TypeGoal, `{"title":"Batch B","area":"engineering"}`)
	out := baselineBatchAccept(t, s, a, b)
	if len(out.Results) != 2 || out.Accepted != 2 || out.Failed != 0 {
		t.Errorf("results=%d accepted=%d failed=%d, want 2/2/0", len(out.Results), out.Accepted, out.Failed)
	}
	for i, r := range out.Results {
		if !r.OK || r.ErrMsg != "" {
			t.Errorf("results[%d] = %+v, want ok=true and no error", i, r)
		}
	}
}
