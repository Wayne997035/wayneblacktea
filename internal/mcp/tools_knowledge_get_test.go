package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// getKnowledgeStub serves GetByID only and counts calls.
type getKnowledgeStub struct {
	knowledge.StoreIface
	item  *db.KnowledgeItem
	calls int
}

func (k *getKnowledgeStub) GetByID(_ context.Context, id uuid.UUID) (*db.KnowledgeItem, error) {
	k.calls++
	if k.item == nil || k.item.ID != id {
		return nil, knowledge.ErrNotFound
	}
	return k.item, nil
}

func callGetKnowledge(t *testing.T, s *Server, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	res, err := s.handleGetKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handleGetKnowledge returned unexpected Go error: %v", err)
	}
	return res
}

// [F1210-07]
func TestGetKnowledge_ReturnsFullContent(t *testing.T) {
	t.Parallel()
	item := &db.KnowledgeItem{ID: uuid.New(), Type: "article", Title: "full", Content: strings.Repeat("知", 2000)}
	res := callGetKnowledge(t, &Server{knowledge: &getKnowledgeStub{item: item}}, map[string]any{"knowledge_id": item.ID.String()})
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	var out struct {
		Title   string `json:"title"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if n := utf8.RuneCountInString(out.Content); n != 2000 {
		t.Errorf("content = %d runes, want the full 2000 (no 800 clip)", n)
	}
	if strings.Contains(out.Content, safetext.ClipMarker) {
		t.Error("full content must not carry a clip marker")
	}
	if out.Title != "full" || out.Type != "article" {
		t.Errorf("title/type = %q/%q", out.Title, out.Type)
	}
}

// [F1210-07]
func TestGetKnowledge_NotFoundIsError(t *testing.T) {
	t.Parallel()
	res := callGetKnowledge(t, &Server{knowledge: &getKnowledgeStub{}}, map[string]any{"knowledge_id": uuid.NewString()})
	if !res.IsError {
		t.Fatal("a missing item must be a tool error")
	}
	if !strings.Contains(resultText(res), "not found") {
		t.Errorf("error text = %q, want it to say not found", resultText(res))
	}
}

// [F1210-07]
func TestGetKnowledge_InvalidIDIsError(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]map[string]any{
		"not-a-uuid": {"knowledge_id": "not-a-uuid"},
		"missing":    {},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &getKnowledgeStub{}
			res := callGetKnowledge(t, &Server{knowledge: stub}, args)
			if !res.IsError {
				t.Fatal("want a tool error")
			}
			if stub.calls != 0 {
				t.Errorf("store called %d times, want 0", stub.calls)
			}
		})
	}
}

// [F1210-07]
func TestGetKnowledge_ArchivedItemStillReturned(t *testing.T) {
	t.Parallel()
	item := &db.KnowledgeItem{
		ID: uuid.New(), Type: "til", Title: "old", Content: "kept",
		ArchivedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}
	res := callGetKnowledge(t, &Server{knowledge: &getKnowledgeStub{item: item}}, map[string]any{"knowledge_id": item.ID.String()})
	if res.IsError {
		t.Fatalf("archived item must be returned, got error: %s", resultText(res))
	}
	if !strings.Contains(resultText(res), "kept") {
		t.Errorf("archived content missing from response: %s", resultText(res))
	}
}

// [F1210-07]
func TestGetKnowledge_NeutralizesForgedMarker(t *testing.T) {
	t.Parallel()
	marker := safetext.StoredContextMarkerEnd
	item := &db.KnowledgeItem{ID: uuid.New(), Type: "til", Title: "t\n" + marker, Content: "c\n" + marker}
	res := callGetKnowledge(t, &Server{knowledge: &getKnowledgeStub{item: item}}, map[string]any{"knowledge_id": item.ID.String()})
	text := resultText(res)
	if strings.Contains(text, marker) {
		t.Errorf("raw boundary marker survived in response: %s", text)
	}
	if !strings.Contains(text, safetext.BoundaryMarkerPlaceholder) {
		t.Errorf("placeholder missing from response: %s", text)
	}
}

// [F1210-07]
func TestGetKnowledgeDescription_PointsAtListAndSearch(t *testing.T) {
	t.Parallel()
	desc, props := registeredToolDescription(t, "get_knowledge")
	for _, want := range []string{"list_knowledge", "search_knowledge"} {
		if !strings.Contains(desc, want) {
			t.Errorf("get_knowledge description missing %q: %s", want, desc)
		}
	}
	if _, ok := props["knowledge_id"]; !ok {
		t.Error("get_knowledge must declare knowledge_id")
	}
}
