package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// stubKnowledgeStore is a no-op implementation of knowledge.StoreIface used
// to build a minimal Server for UUID validation path tests. UUID checks happen
// before AddItem is ever called, so all methods can be no-ops.
type stubKnowledgeStore struct{}

func (s *stubKnowledgeStore) AddItem(_ context.Context, _ knowledge.AddItemParams) (*db.KnowledgeItem, error) {
	return &db.KnowledgeItem{ID: uuid.New()}, nil
}

func (s *stubKnowledgeStore) Search(_ context.Context, _ string, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) SearchReadOnly(_ context.Context, _ string, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) SearchCoarse(_ context.Context, _ string, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) List(_ context.Context, _, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) GetByID(_ context.Context, _ uuid.UUID) (*db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) UpdateLearningValue(_ context.Context, _ uuid.UUID, _ int) error {
	return nil
}

func (s *stubKnowledgeStore) SearchByCosine(_ context.Context, _ []float32, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) ListChildren(_ context.Context, _ uuid.UUID) ([]*db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) ListRoots(_ context.Context) ([]*db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) ListByProjectID(_ context.Context, _ uuid.UUID, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

func (s *stubKnowledgeStore) ListByTaskID(_ context.Context, _ uuid.UUID, _ int) ([]db.KnowledgeItem, error) {
	return nil, nil
}

// Compile-time assertion: stubKnowledgeStore implements knowledge.StoreIface.
var _ knowledge.StoreIface = (*stubKnowledgeStore)(nil)

// callAddKnowledge invokes handleAddKnowledge with the given args.
func callAddKnowledge(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	result, err := s.handleAddKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handleAddKnowledge returned unexpected Go error: %v", err)
	}
	return result
}

// TestHandleAddKnowledge_InvalidProjectIDUUID verifies that a malformed
// project_id UUID value causes handleAddKnowledge to return a tool-level
// error result (IsError=true) rather than a Go error, matching the MCP
// contract.
func TestHandleAddKnowledge_InvalidProjectIDUUID(t *testing.T) {
	t.Parallel()
	s := &Server{knowledge: &stubKnowledgeStore{}}

	r := callAddKnowledge(t, s, map[string]any{
		"type":       "til",
		"title":      "Test item",
		"project_id": "not-a-valid-uuid",
	})
	if !r.IsError {
		t.Fatalf("expected IsError=true for invalid project_id UUID, got result: %s", resultText(r))
	}
	if txt := resultText(r); txt != errMsgInvalidProjectIDUUID {
		t.Errorf("unexpected error message: %q", txt)
	}
}

// TestHandleAddKnowledge_InvalidTaskIDUUID verifies that a malformed task_id
// UUID value causes handleAddKnowledge to return a tool-level error result.
func TestHandleAddKnowledge_InvalidTaskIDUUID(t *testing.T) {
	t.Parallel()
	s := &Server{knowledge: &stubKnowledgeStore{}}

	r := callAddKnowledge(t, s, map[string]any{
		"type":    "article",
		"title":   "Test item",
		"task_id": "bad-uuid-value",
	})
	if !r.IsError {
		t.Fatalf("expected IsError=true for invalid task_id UUID, got result: %s", resultText(r))
	}
	if txt := resultText(r); txt != errMsgInvalidTaskIDUUID {
		t.Errorf("unexpected error message: %q", txt)
	}
}

// limitHonoringKnowledgeStub returns up to `limit` copies of rows[0]-style
// rows so a test can see how many the handler asked the store for.
type limitHonoringKnowledgeStub struct {
	knowledge.StoreIface
	rows      []db.KnowledgeItem
	lastLimit int
}

func (k *limitHonoringKnowledgeStub) Search(_ context.Context, _ string, limit int) ([]db.KnowledgeItem, error) {
	k.lastLimit = limit
	if limit < len(k.rows) {
		return k.rows[:limit], nil
	}
	return k.rows, nil
}

// List honours limit and offset like a real store and records the limit it
// was asked for. [F1210-06]
func (k *limitHonoringKnowledgeStub) List(_ context.Context, limit, offset int) ([]db.KnowledgeItem, error) {
	k.lastLimit = limit
	if offset >= len(k.rows) {
		return nil, nil
	}
	end := offset + limit
	if end > len(k.rows) {
		end = len(k.rows)
	}
	return k.rows[offset:end], nil
}

type listKnowledgeEnvelope struct {
	Items []struct {
		Content string `json:"content"`
	} `json:"items"`
	Returned          int  `json:"returned"`
	Limit             int  `json:"limit"`
	Offset            int  `json:"offset"`
	HasMore           bool `json:"has_more"`
	TruncatedByBudget bool `json:"truncated_by_budget"`
}

func callListKnowledgeEnvelope(t *testing.T, s *Server, args map[string]any) listKnowledgeEnvelope {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	res, err := s.handleListKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handleListKnowledge returned unexpected Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(res))
	}
	var out listKnowledgeEnvelope
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("list_knowledge must return an object envelope: %v (%.200s)", err, resultText(res))
	}
	return out
}

func knowledgeRows(n, runes int) []db.KnowledgeItem {
	rows := make([]db.KnowledgeItem, n)
	for i := range rows {
		rows[i] = db.KnowledgeItem{ID: uuid.New(), Type: "article", Title: "t", Content: strings.Repeat("知", runes)}
	}
	return rows
}

// [F1210-06]
func TestListKnowledge_ClipsContentKeepsRowsInEnvelope(t *testing.T) {
	t.Parallel()
	s := &Server{knowledge: &limitHonoringKnowledgeStub{rows: knowledgeRows(5, 6000)}}
	out := callListKnowledgeEnvelope(t, s, map[string]any{})
	if len(out.Items) != 5 || out.Returned != 5 {
		t.Fatalf("got %d items (returned=%d), want all 5", len(out.Items), out.Returned)
	}
	for i, it := range out.Items {
		// Literal on purpose: the requirement is an 800-rune clip + 1 marker.
		if n := utf8.RuneCountInString(it.Content); n > 801 {
			t.Errorf("row %d content is %d runes, want <= 801", i, n)
		}
		if !strings.HasSuffix(it.Content, safetext.ClipMarker) {
			t.Errorf("row %d content has no visible clip marker", i)
		}
	}
}

// [F1210-06]
func TestListKnowledge_RuneBudgetTruncates(t *testing.T) {
	t.Parallel()
	s := &Server{knowledge: &limitHonoringKnowledgeStub{rows: knowledgeRows(25, 800)}}
	out := callListKnowledgeEnvelope(t, s, map[string]any{"limit": float64(20)})
	if out.Returned >= 20 {
		t.Errorf("returned = %d, want < 20 (the 8,000-rune budget must cut the page)", out.Returned)
	}
	if !out.TruncatedByBudget || !out.HasMore {
		t.Errorf("truncated_by_budget=%v has_more=%v, want both true", out.TruncatedByBudget, out.HasMore)
	}
	raw, err := json.Marshal(out.Items)
	if err != nil {
		t.Fatalf("marshal items: %v", err)
	}
	// Items re-marshalled here carry only content, so this is a lower bound of
	// the wire size; the budget itself is enforced on the full rows.
	if n := utf8.RuneCount(raw); n > 8000 {
		t.Errorf("items array = %d runes, want <= 8000", n)
	}
}

// [F1210-06]
func TestListKnowledge_HasMoreViaLimitPlusOne(t *testing.T) {
	t.Parallel()
	stub := &limitHonoringKnowledgeStub{rows: knowledgeRows(5, 10)}
	out := callListKnowledgeEnvelope(t, &Server{knowledge: stub}, map[string]any{"limit": float64(3)})
	if stub.lastLimit != 4 {
		t.Errorf("store was asked for %d rows, want limit+1 = 4", stub.lastLimit)
	}
	if out.Returned != 3 || !out.HasMore {
		t.Errorf("returned=%d has_more=%v, want 3 and true", out.Returned, out.HasMore)
	}

	exact := &limitHonoringKnowledgeStub{rows: knowledgeRows(3, 10)}
	out = callListKnowledgeEnvelope(t, &Server{knowledge: exact}, map[string]any{"limit": float64(3)})
	if out.Returned != 3 || out.HasMore {
		t.Errorf("exactly 3 rows: returned=%d has_more=%v, want 3 and false", out.Returned, out.HasMore)
	}
}

// [F1210-06]
func TestListKnowledgeDescription_StatesClipAndEnvelope(t *testing.T) {
	t.Parallel()
	desc, _ := registeredToolDescription(t, "list_knowledge")
	for _, want := range []string{"800", "has_more", "truncated_by_budget", "get_knowledge"} {
		if !strings.Contains(desc, want) {
			t.Errorf("list_knowledge description missing %q: %s", want, desc)
		}
	}
}

func callSearchKnowledge(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	res, err := s.handleSearchKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSearchKnowledge returned unexpected Go error: %v", err)
	}
	return res
}

// TestF1207_04_SearchKnowledgeClipsContentKeepsRows: 5 items of 6000 runes
// each all come back, each content at most 800 runes plus one clip marker.
// [F1207-04]
func TestF1207_04_SearchKnowledgeClipsContentKeepsRows(t *testing.T) {
	t.Parallel()
	rows := make([]db.KnowledgeItem, 5)
	for i := range rows {
		rows[i] = db.KnowledgeItem{ID: uuid.New(), Type: "article", Title: "t", Content: strings.Repeat("知", 6000)}
	}
	s := &Server{knowledge: &limitHonoringKnowledgeStub{rows: rows}}

	res := callSearchKnowledge(t, s, map[string]any{"query": "q"})
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	var out []struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("response must stay a bare array: %v (%.200s)", err, resultText(res))
	}
	if len(out) != 5 {
		t.Fatalf("got %d rows, want all 5 (search must never drop rows)", len(out))
	}
	for i, o := range out {
		n := utf8.RuneCountInString(o.Content)
		// Literal on purpose: the requirement is an 800-rune clip (see the
		// include_atoms test below for why the constant must not be used).
		if n > 801 {
			t.Errorf("row %d content is %d runes, want <= 801 (800 + 1 clip marker)", i, n)
		}
		if !strings.HasSuffix(o.Content, safetext.ClipMarker) {
			t.Errorf("row %d content has no visible clip marker", i)
		}
	}
}

// TestF1207_04_SearchKnowledgeIncludeAtomsClipsItems: the include_atoms=true
// response clips knowledge content too — the tool description promises the
// 800-rune clip with no exception. [F1207-04] (PR #219 r1 R1-01)
func TestF1207_04_SearchKnowledgeIncludeAtomsClipsItems(t *testing.T) {
	t.Parallel()
	rows := make([]db.KnowledgeItem, 5)
	for i := range rows {
		rows[i] = db.KnowledgeItem{ID: uuid.New(), Type: "article", Title: "t", Content: strings.Repeat("知", 6000)}
	}
	s := &Server{knowledge: &limitHonoringKnowledgeStub{rows: rows}}

	res := callSearchKnowledge(t, s, map[string]any{"query": "q", "include_atoms": true})
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	var out struct {
		Items []struct {
			Content string `json:"content"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("include_atoms response must be {items, atoms}: %v (%.200s)", err, resultText(res))
	}
	if len(out.Items) != 5 {
		t.Fatalf("got %d items, want all 5 (search must never drop rows)", len(out.Items))
	}
	for i, o := range out.Items {
		n := utf8.RuneCountInString(o.Content)
		// Literal on purpose: the requirement is an 800-rune clip. Comparing with
		// searchContentMaxRunes would move with the constant and pin nothing.
		if n > 801 {
			t.Errorf("item %d content is %d runes, want <= 801 (800 + 1 clip marker)", i, n)
		}
		if !strings.HasSuffix(o.Content, safetext.ClipMarker) {
			t.Errorf("item %d content has no visible clip marker", i)
		}
	}
}

// TestF1207_04_SearchKnowledgeLimitCappedAt20: limit=50 reaches the store as
// 20 and the response has at most 20 rows. [F1207-04]
func TestF1207_04_SearchKnowledgeLimitCappedAt20(t *testing.T) {
	t.Parallel()
	rows := make([]db.KnowledgeItem, 50)
	for i := range rows {
		rows[i] = db.KnowledgeItem{ID: uuid.New(), Type: "til", Title: "t", Content: "c"}
	}
	stub := &limitHonoringKnowledgeStub{rows: rows}
	s := &Server{knowledge: stub}

	res := callSearchKnowledge(t, s, map[string]any{"query": "q", "limit": float64(50)})
	var out []json.RawMessage
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out) > 20 || stub.lastLimit != 20 {
		t.Errorf("got %d rows, store limit %d for limit=50, want <= 20 rows and store limit 20", len(out), stub.lastLimit)
	}
}

// TestF1207_04_SearchKnowledgeDescriptionStatesMax20: the silent clamp is
// disclosed in the tool description. [F1207-04]
func TestF1207_04_SearchKnowledgeDescriptionStatesMax20(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	tool, ok := ms.ListTools()["search_knowledge"]
	if !ok {
		t.Fatal("search_knowledge not registered")
	}
	if !strings.Contains(tool.Tool.Description, "20") {
		t.Errorf("search_knowledge description does not state the max 20: %q", tool.Tool.Description)
	}
}
