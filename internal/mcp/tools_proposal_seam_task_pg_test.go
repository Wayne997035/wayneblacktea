package mcp

// Postgres half of the task accept-seam tests; uses newBaselinePgServer's
// fresh workspace and skips under -short.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

// [F1223-50]
func TestAcceptProposal_Seam_Task_PG(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	for _, tc := range []struct {
		name, kind string
		warned     bool
	}{
		{"clean", "", false},
		{"warned", seamTaskKindBogus, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, wsID := newBaselinePgServer(t)
			stats := recordSeam(s, seamFault{})
			id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, "seam pg task", tc.kind))

			r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
			seamTaskCreated(t, baselineCreated(t, r), tc.warned)
			if stats.materialize != 1 {
				t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
			}
			if n := baselinePgCount(t, "tasks", wsID); n != 1 {
				t.Errorf("tasks rows = %d, want 1", n)
			}
			if got := baselineStatus(t, s, id); got != baselineStatusAccept {
				t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
			}
		})
	}
}

// [F1223-51]
func TestAcceptProposal_Seam_Task_ResolveFailureRollsBack_PG(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	s, wsID := newBaselinePgServer(t)
	stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
	id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, "rollback pg task", ""))

	text := seamAccept(context.Background(), t, s, id, true)
	if !strings.HasPrefix(text, seamGenericText) {
		t.Errorf("text = %q, want prefix %q", text, seamGenericText)
	}
	if stats.materialize != 1 || len(stats.materializeErrs) != 1 || stats.materializeErrs[0] != nil {
		t.Errorf("Materialize calls = %d errs = %v, want one successful call", stats.materialize, stats.materializeErrs)
	}
	if stats.resolve != 1 {
		t.Errorf("ResolveAccepted calls = %d, want 1", stats.resolve)
	}
	if n := baselinePgCount(t, "tasks", wsID); n != 0 {
		t.Errorf("tasks rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}
