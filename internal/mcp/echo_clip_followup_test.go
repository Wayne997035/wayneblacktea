//go:build !integration

package mcp

import (
	"encoding/json"
	"testing"

	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

// [F1224-130] Twelve more places that echo a caller's value into a tool error
// clip it and neutralise forged boundary markers. Each test drives the real
// handler; legit_unchanged pins the whole message for a short value.

type echoClipCase struct {
	call  func(t *testing.T, value string) *mcpmsg.CallToolResult
	short string
	want  string
}

func runEchoClipCase(t *testing.T, c echoClipCase) {
	t.Helper()
	t.Run("hostile", func(t *testing.T) {
		t.Parallel()
		assertEchoClipped(t, c.call(t, echoClipHostile()))
	})
	t.Run("legit_unchanged", func(t *testing.T) {
		t.Parallel()
		r := c.call(t, c.short)
		if !r.IsError {
			t.Fatalf("expected IsError result, got: %s", resultText(r))
		}
		if got := resultText(r); got != c.want {
			t.Errorf("text = %q, want %q", got, c.want)
		}
	})
}

func echoClipJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func echoClipRecordOutcome(t *testing.T, override map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	args := map[string]any{
		"entity_type": "decision",
		"entity_id":   "00000000-0000-0000-0000-000000000001",
		"result":      "success",
	}
	for k, v := range override {
		args[k] = v
	}
	return callRecordOutcome(t, newOutcomeServer(&stubOutcomeStore{}), args)
}

func echoClipFinishWork(t *testing.T, override map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	args := map[string]any{
		"session_id": "00000000-0000-0000-0000-000000000001",
		"summary":    "done",
	}
	for k, v := range override {
		args[k] = v
	}
	return callFinishWork(t, newTestWorkSessionServer(t), args)
}

func TestEchoClip_BehaviorSourceType(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return callProposeBehaviorRule(t, newBehaviorRuleServer(&stubBehaviorRuleStore{}), map[string]any{
				"condition": "c", "action": "a", "source_type": v,
			})
		},
		short: "bogus",
		want:  `invalid source_type "bogus"; must be one of: reflection, outcome, manual`,
	})
}

func TestEchoClip_BehaviorStatus(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return callListBehaviorRules(t, newBehaviorRuleServer(&stubBehaviorRuleStore{}), map[string]any{"status": v})
		},
		short: "bogus",
		want:  `invalid status "bogus"; must be one of: proposed, active, rejected, deprecated`,
	})
}

func TestEchoClip_RelatedRuleID(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipRecordOutcome(t, map[string]any{"related_rule_ids": echoClipJSON(t, []string{v})})
		},
		short: "nope",
		want:  `invalid UUID in related_rule_ids "nope": invalid UUID length: 4`,
	})
}

func TestEchoClip_RecordEntityType(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipRecordOutcome(t, map[string]any{"entity_type": v})
		},
		short: "bogus",
		want:  `invalid entity_type "bogus": must be one of task, decision, sprint, project`,
	})
}

func TestEchoClip_RecordResult(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipRecordOutcome(t, map[string]any{"result": v})
		},
		short: "bogus",
		want:  `invalid result "bogus": must be one of success, failure, partial, unknown, regressed`,
	})
}

func TestEchoClip_ListEntityType(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return callListRecentOutcomes(t, newOutcomeServer(&stubOutcomeStore{}), map[string]any{"entity_type": v})
		},
		short: "bogus",
		want:  `invalid entity_type "bogus": must be one of task, decision, sprint, project`,
	})
}

func TestEchoClip_TaskIDElement(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipFinishWork(t, map[string]any{"completed_task_ids": echoClipJSON(t, []string{v})})
		},
		short: "nope",
		want:  `invalid UUID in completed_task_ids "nope": invalid UUID length: 4`,
	})
}

func TestEchoClip_StartWorkSource(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return callStartWork(t, newTestWorkSessionServer(t), map[string]any{
				"repo_name": "repo", "title": "t", "goal": "g", "source": v,
			})
		},
		short: "bogus",
		want:  `invalid source "bogus": must be one of manual, confirm_plan, hook, other`,
	})
}

func TestEchoClip_VerificationStatus(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipFinishWork(t, map[string]any{"verification_status": v})
		},
		short: "bogus",
		want:  `invalid verification_status "bogus": must be one of not_run, passed, failed, unknown`,
	})
}

func TestEchoClip_FinalResult(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipFinishWork(t, map[string]any{"final_result": v})
		},
		short: "bogus",
		want:  `invalid final_result "bogus": must be one of success, failure, partial, unknown, regressed`,
	})
}

func TestEchoClip_EvidenceType(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipFinishWork(t, map[string]any{
				"evidence": echoClipJSON(t, []map[string]string{{"evidence_type": v, "status": "passed"}}),
			})
		},
		short: "bogus",
		want:  `evidence[0]: invalid evidence_type "bogus": must be one of command, pr, ci, railway, manual_note`,
	})
}

func TestEchoClip_EvidenceStatus(t *testing.T) {
	t.Parallel()
	runEchoClipCase(t, echoClipCase{
		call: func(t *testing.T, v string) *mcpmsg.CallToolResult {
			t.Helper()
			return echoClipFinishWork(t, map[string]any{
				"evidence": echoClipJSON(t, []map[string]string{{"evidence_type": "command", "status": v}}),
			})
		},
		short: "bogus",
		want:  `evidence[0]: invalid status "bogus": must be one of passed, failed, unknown`,
	})
}
