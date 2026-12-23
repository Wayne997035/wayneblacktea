package mcp

// Accept-seam tests for the task proposal type (SQLite). The recording adapter
// helpers are in tools_proposal_seam_test.go; the Postgres half is
// tools_proposal_seam_task_pg_test.go. Every test pins WBT_STRICT_VAGUENESS,
// so none of them is parallel.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

const (
	seamStrictEnv     = "WBT_STRICT_VAGUENESS"
	seamStrictOff     = "false"
	seamVaguePrefix   = "vagueness check failed:"
	seamTaskKindBogus = "bogus"
)

func seamTaskPayload(t *testing.T, title, kind string) string {
	t.Helper()
	return string(mustMarshal(t, proposal.TaskPayload{
		Title:         title,
		Description:   invalidKindTestDescription,
		SuggestedKind: kind,
	}))
}

// seamTaskCreated asserts the created shape: the bare task object, or
// {task, warnings} when the payload raised warnings.
func seamTaskCreated(t *testing.T, created map[string]any, warned bool) {
	t.Helper()
	if !warned {
		if id, _ := created["id"].(string); id == "" {
			t.Errorf("created has no task id: %v", created)
		}
		if _, ok := created["task"]; ok {
			t.Errorf("created is wrapped though there were no warnings: %v", created)
		}
		return
	}
	baselineWantKeys(t, "warned task", created, "task", "warnings")
	task, _ := created["task"].(map[string]any)
	if id, _ := task["id"].(string); id == "" {
		t.Errorf("created.task has no id: %v", created)
	}
}

// [F1223-50] A task is created and its proposal resolved through the seam, in
// both created shapes and at the title length limit.
func TestAcceptProposal_Seam_Task_SQLite(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	for _, tc := range []struct {
		name, title, kind string
		warned            bool
	}{
		{"clean", "seam task", "", false},
		{"warned", "seam warned task", seamTaskKindBogus, true},
		{"500 character title", strings.Repeat("a", 500), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fix := newTestWorkSessionServerWithDB(t)
			stats := recordSeam(s, seamFault{})
			id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, tc.title, tc.kind))

			r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
			seamTaskCreated(t, baselineCreated(t, r), tc.warned)
			if stats.materialize != 1 {
				t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
			}
			if n := baselineCount(t, fix, "tasks"); n != 1 {
				t.Errorf("tasks rows = %d, want 1", n)
			}
			if got := baselineStatus(t, s, id); got != baselineStatusAccept {
				t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
			}
		})
	}
}

// [F1223-51] A failed resolve rolls the task back and leaves the proposal
// pending.
func TestAcceptProposal_Seam_Task_ResolveFailureRollsBack_SQLite(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
	id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, "rollback task", ""))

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
	if n := baselineCount(t, fix, "tasks"); n != 0 {
		t.Errorf("tasks rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}

// [F1223-52] An undecodable task payload is rejected before any transaction
// opens.
func TestAcceptProposal_Seam_Task_PayloadGate(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	_ = bufferLogger(t)
	runSeamGateCases(t, proposal.TypeTask, "tasks", []seamGateCase{
		{"wrong type", `{"title":5}`, "decoding task payload failed (ref ", true},
		{"missing title", `{"description":"d"}`, "task payload missing title", false},
		{"long title", `{"title":"` + strings.Repeat("a", 501) + `"}`, "task title exceeds 500 characters", false},
	})
}

// [F1223-52] Strict mode rejects a vague task before any transaction opens.
func TestAcceptProposal_Seam_Task_StrictRejectsBeforeTx(t *testing.T) {
	t.Setenv(seamStrictEnv, "true")
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, "strict task", seamTaskKindBogus))

	text := seamAccept(context.Background(), t, s, id, true)
	if !strings.HasPrefix(text, seamVaguePrefix) {
		t.Errorf("text = %q, want prefix %q", text, seamVaguePrefix)
	}
	if stats.beginTx != 0 {
		t.Errorf("BeginTx calls = %d, want 0", stats.beginTx)
	}
	if n := baselineCount(t, fix, "tasks"); n != 0 {
		t.Errorf("tasks rows = %d, want 0", n)
	}
	baselineWantPending(t, s, id)
}

// beginBarrierAdapter holds BeginTx until both racing accepts have arrived, so
// both have already read the proposal as pending.
type beginBarrierAdapter struct {
	proposal.AcceptAdapter
	wait func()
}

func (a *beginBarrierAdapter) BeginTx(ctx context.Context) error {
	a.wait()
	return a.AcceptAdapter.BeginTx(ctx)
}

// [F1223-53] Two accepts of one task proposal: exactly one task, one winner.
func TestAcceptProposal_Seam_Task_ConcurrentAccept_SQLite(t *testing.T) {
	t.Setenv(seamStrictEnv, seamStrictOff)
	s, fix := newTestWorkSessionServerWithDB(t)
	id := baselineSeed(t, s, proposal.TypeTask, seamTaskPayload(t, "raced task", ""))

	var arrived atomic.Int32
	release := make(chan struct{})
	wait := func() {
		if arrived.Add(1) == 2 {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(10 * time.Second):
			t.Error("the second accept never reached BeginTx")
		}
	}
	inner := &Server{sqliteGTD: s.sqliteGTD, sqliteProposal: s.sqliteProposal}
	s.newAcceptAdapter = func(id uuid.UUID, actorSessionID string) proposal.AcceptAdapter {
		return &beginBarrierAdapter{AcceptAdapter: inner.seamAdapter(id, actorSessionID), wait: wait}
	}

	type outcome struct {
		res *mcpmsg.CallToolResult
		err error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			req := mcpmsg.CallToolRequest{}
			req.Params.Arguments = map[string]any{"proposal_id": id.String(), "action": baselineActionAccept}
			res, err := s.handleConfirmProposal(context.Background(), req)
			results <- outcome{res, err}
		}()
	}

	var won int
	var lost []string
	for range 2 {
		o := <-results
		switch {
		case o.err != nil:
			t.Fatalf("handleConfirmProposal Go error: %v", o.err)
		case o.res.IsError:
			lost = append(lost, resultText(o.res))
		default:
			won++
		}
	}
	if won != 1 || len(lost) != 1 || lost[0] != seamRaceText {
		t.Errorf("winners = %d, losers = %q, want one winner and one %q", won, lost, seamRaceText)
	}
	if n := baselineCount(t, fix, "tasks"); n != 1 {
		t.Errorf("tasks rows = %d, want 1", n)
	}
}
