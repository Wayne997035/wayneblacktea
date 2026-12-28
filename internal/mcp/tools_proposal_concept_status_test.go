package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/google/uuid"
)

const (
	csGoneReply    = "concept no longer exists; the proposal stays pending"
	csChangedReply = "concept status already changed; the proposal stays pending"
)

// seedConceptStatus creates a concept with the given status and a pending
// proposal to mark it mastered.
func seedConceptStatus(t *testing.T, s *Server, fix *wbtsqlite.DB, status string) (conceptID, proposalID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	c, err := s.learning.CreateConcept(ctx, "concept", "content", []string{"a"})
	if err != nil {
		t.Fatalf("CreateConcept: %v", err)
	}
	if err := fix.ExecContext(ctx, `UPDATE concepts SET status = ? WHERE id = ?`, status, c.ID.String()); err != nil {
		t.Fatalf("set status: %v", err)
	}
	return c.ID, baselineSeed(t, s, proposal.TypeConceptStatus,
		`{"source_entity_id":"`+c.ID.String()+`","title":"concept","new_status":"mastered","review_count":6}`)
}

// [F1224-697]
func TestConceptStatus_MCP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requireRefused := func(t *testing.T, s *Server, id uuid.UUID, want string) {
		t.Helper()
		r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
		if !r.IsError || resultText(r) != want {
			t.Errorf("result = error:%v %q, want %q", r.IsError, resultText(r), want)
		}
		baselineWantPending(t, s, id)
	}

	t.Run("accept returns the changed concept", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		conceptID, id := seedConceptStatus(t, s, fix, "active")
		created := baselineCreated(t, baselineConfirm(ctx, t, s, id.String(), baselineActionAccept))
		baselineWantKeys(t, "concept", created, baselinePgConceptKeys...)
		if created["id"] != conceptID.String() || created["status"] != "mastered" {
			t.Errorf("created = %v, want concept %s mastered", created, conceptID)
		}
		if n := baselineCount(t, fix, "concepts"); n != 1 {
			t.Errorf("concepts rows = %d, want 1", n)
		}
	})

	t.Run("concept gone", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		conceptID, id := seedConceptStatus(t, s, fix, "active")
		if err := fix.ExecContext(ctx, `DELETE FROM concepts WHERE id = ?`, conceptID.String()); err != nil {
			t.Fatalf("delete: %v", err)
		}
		requireRefused(t, s, id, csGoneReply)
	})

	t.Run("status changed", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		_, id := seedConceptStatus(t, s, fix, "not_helpful")
		requireRefused(t, s, id, csChangedReply)
	})

	t.Run("batch of two", func(t *testing.T) {
		t.Parallel()
		s, fix := newTestWorkSessionServerWithDB(t)
		_, good := seedConceptStatus(t, s, fix, "active")
		_, changed := seedConceptStatus(t, s, fix, "not_helpful")
		out := baselineBatchAccept(t, s, good, changed)
		if len(out.Results) != 2 || !out.Results[0].OK || out.Results[1].OK ||
			out.Results[1].ErrMsg != csChangedReply {
			t.Errorf("results = %+v", out.Results)
		}
	})
}

// [F1224-697] a refused concept_status proposal counts like any other.
func TestConceptStatus_WatchdogCountsRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, fix := newTestWorkSessionServerWithDB(t)
	_, id := seedConceptStatus(t, s, fix, "active")
	if _, err := s.proposal.Resolve(ctx, id, proposal.StatusRejected); err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	findings := s.detectProposalFail(ctx, nil)

	if len(findings) != 1 || !strings.Contains(string(findings[0].Detail), `"unspecified":1`) {
		t.Errorf("findings = %+v, want one counting the refusal", findings)
	}
}
