//go:build !integration

package mcp

// [F1213-68] Pins: add_knowledge and confirm_proposal answer a duplicate
// bookmark with the owner's own existing title (clipped and marker-neutralised
// by clipSafe), while the server log keeps only Error() (title_len, never the
// title).
//
//   - 68-a TestHandleAddKnowledge_DuplicateReturnsUserMessage
//   - 68-b TestHandleAddKnowledge_DuplicateLogHasNoTitle
//   - 68-c TestHandleAddKnowledge_DuplicateTitleIsClipSafe
//   - 68-d TestMaterializeKnowledge_DuplicateReturnsUserMessage
//
// The two repo-wide guards (TestNoRawErrorReachesToolResult,
// TestSEC_U14BypassViaErrMsgIndirection) must stay green with the new helpers;
// they are run alongside these.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/jackc/pgx/v5/pgtype"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// dupErrKnowledgeStore fails AddItem with addErr. Every other method comes from
// the embedded nil interface and would panic if reached, which is the point:
// the failing AddItem is the only call these paths make.
type dupErrKnowledgeStore struct {
	knowledge.StoreIface
	addErr error
}

func (s dupErrKnowledgeStore) AddItem(context.Context, knowledge.AddItemParams) (*db.KnowledgeItem, error) {
	return nil, s.addErr
}

func dupErrCallAdd(t *testing.T, addErr error) *mcpmsg.CallToolResult {
	t.Helper()
	s := &Server{knowledge: dupErrKnowledgeStore{addErr: addErr}}
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = map[string]any{"type": "til", "title": "caller title", "content": "caller content"}
	res, err := s.handleAddKnowledge(context.Background(), req)
	if err != nil {
		t.Fatalf("handleAddKnowledge returned a Go error: %v", err)
	}
	return res
}

func TestHandleAddKnowledge_DuplicateReturnsUserMessage(t *testing.T) {
	dup := knowledge.ErrDuplicate{ExistingTitle: "My Notes", Similarity: 0.88}
	cases := []struct {
		name       string
		err        error
		want       string
		wantPrefix string
		notContain string
	}{
		{
			name: "duplicate returns the owner message",
			err:  dup,
			want: `adding knowledge item: similar content already saved: "My Notes" (88% match)`,
		},
		{
			name: "wrapped duplicate is still recognised",
			err:  fmt.Errorf("x: %w", dup),
			want: `adding knowledge item: similar content already saved: "My Notes" (88% match)`,
		},
		{
			name:       "ordinary error keeps the generic text and hides the cause",
			err:        errors.New("boom"),
			wantPrefix: "adding knowledge item failed (ref ",
			notContain: "boom",
		},
		{
			name:       "wrapped ordinary error keeps the generic text",
			err:        fmt.Errorf("db: %w", errors.New("SQLSTATE 23505")),
			wantPrefix: "adding knowledge item failed (ref ",
			notContain: "SQLSTATE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := dupErrCallAdd(t, tc.err)
			if !res.IsError {
				t.Fatalf("IsError = false, want true; text %q", resultText(res))
			}
			got := resultText(res)
			if tc.want != "" && got != tc.want {
				t.Errorf("text = %q, want %q", got, tc.want)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(got, tc.wantPrefix) {
				t.Errorf("text = %q, want prefix %q", got, tc.wantPrefix)
			}
			if tc.notContain != "" && strings.Contains(got, tc.notContain) {
				t.Errorf("text %q must not contain %q", got, tc.notContain)
			}
		})
	}
}

func TestHandleAddKnowledge_DuplicateLogHasNoTitle(t *testing.T) {
	// Not parallel: bufferLogger swaps slog's process-global default.
	buf := bufferLogger(t)
	dupErrCallAdd(t, knowledge.ErrDuplicate{ExistingTitle: "My Notes", Similarity: 0.88})

	logged := buf.String()
	for _, want := range []string{"title_len=8", "88%", "ref="} {
		if !strings.Contains(logged, want) {
			t.Errorf("log missing %q: %s", want, logged)
		}
	}
	if strings.Contains(logged, "My Notes") {
		t.Errorf("log must not carry the existing title: %s", logged)
	}
}

func TestHandleAddKnowledge_DuplicateTitleIsClipSafe(t *testing.T) {
	// The spec text said 600 x's, but knowledgeTitleMaxRunes is 2000, so 600
	// would not be clipped at all; use cap+100 so the clip actually fires.
	longTitle := strings.Repeat("x", knowledgeTitleMaxRunes+100)
	cases := []struct {
		name     string
		title    string
		contains []string
		absent   []string
	}{
		{
			name:     "forged boundary marker is replaced",
			title:    "t\n" + storedContextMarkerEnd,
			contains: []string{boundaryMarkerPlaceholder},
			absent:   []string{storedContextMarkerEnd},
		},
		{
			name:     "over-long title is clipped to the cap plus the clip marker",
			title:    longTitle,
			contains: []string{`"` + strings.Repeat("x", knowledgeTitleMaxRunes) + `…"`},
			absent:   []string{strings.Repeat("x", knowledgeTitleMaxRunes+1)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := dupErrCallAdd(t, knowledge.ErrDuplicate{ExistingTitle: tc.title, Similarity: 0.9})
			got := resultText(res)
			for _, c := range tc.contains {
				if !strings.Contains(got, c) {
					t.Errorf("response missing %q; got %q", c, got)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(got, a) {
					t.Errorf("response must not contain %q; got %q", a, got)
				}
			}
		})
	}
}

func TestMaterializeKnowledge_DuplicateReturnsUserMessage(t *testing.T) {
	payload, err := json.Marshal(proposal.KnowledgePayload{Title: "t", Content: "c", Tags: []string{"a"}})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	prop := &db.PendingProposal{Type: "knowledge", Payload: payload, ProposedBy: pgtype.Text{String: "agent", Valid: true}}

	cases := []struct {
		name       string
		err        error
		want       string
		wantPrefix string
		notContain string
	}{
		{
			name: "duplicate returns the owner message",
			err:  knowledge.ErrDuplicate{ExistingTitle: "My Notes", Similarity: 0.88},
			want: `creating knowledge item: similar content already saved: "My Notes" (88% match)`,
		},
		{
			name:       "ordinary error keeps the generic text",
			err:        errors.New("boom"),
			wantPrefix: "creating knowledge item failed (ref ",
			notContain: "boom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := bufferLogger(t)
			s := &Server{knowledge: dupErrKnowledgeStore{addErr: tc.err}}
			item, msg := s.materializeKnowledgeIface(context.Background(), prop)
			if item != nil {
				t.Errorf("item = %v, want nil", item)
			}
			if tc.want != "" && msg != tc.want {
				t.Errorf("msg = %q, want %q", msg, tc.want)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(msg, tc.wantPrefix) {
				t.Errorf("msg = %q, want prefix %q", msg, tc.wantPrefix)
			}
			if tc.notContain != "" && strings.Contains(msg, tc.notContain) {
				t.Errorf("msg %q must not contain %q", msg, tc.notContain)
			}
			if strings.Contains(buf.String(), "My Notes") {
				t.Errorf("log must not carry the existing title: %s", buf.String())
			}
		})
	}
}
