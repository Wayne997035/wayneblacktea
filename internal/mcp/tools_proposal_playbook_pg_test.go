package mcp

// Postgres half of the playbook accept test; uses newBaselinePgServer's fresh
// workspace and skips under -short.

import (
	"context"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

// [F1223-60]
func TestAcceptProposal_Playbook_PG(t *testing.T) {
	t.Parallel()
	s, wsID := newBaselinePgServer(t)
	forbidSeam(t, s)
	id := baselineSeed(t, s, proposal.TypePlaybook, playbookPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "pg playbook", baselineCreated(t, r), baselinePgPlaybookKeys...)
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselinePgCount(t, "playbooks", wsID); n != 1 {
		t.Errorf("playbooks rows = %d, want 1", n)
	}
}
