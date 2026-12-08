package mcp

import (
	"context"
	"strings"
	"testing"

	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

func TestHandleInitialInstructions_ReturnsProtocol(t *testing.T) {
	t.Parallel()
	s := &Server{}
	result, err := s.handleInitialInstructions(context.Background(), mcpmsg.CallToolRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if result.IsError {
		t.Fatal("expected success result, got error")
	}
	if len(result.Content) == 0 {
		t.Fatal("expected at least one content item")
	}

	textContent, ok := result.Content[0].(mcpmsg.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", result.Content[0])
	}
	if textContent.Text == "" {
		t.Fatal("expected non-empty instructions text")
	}

	// [F1208-82] initial_instructions now returns the appendix only.
	if textContent.Text != mcpProtocolAppendix {
		t.Error("initial_instructions must return mcpProtocolAppendix verbatim")
	}
	if strings.HasPrefix(textContent.Text, mcpInstructions) {
		t.Error("initial_instructions must not repeat mcpInstructions (already injected at initialize)")
	}

	// Verify key sections are present.
	requiredSections := []string{
		"log_decision",
		"complete_task",
		"set_session_handoff",
		"confirm_plan",
		"add_task",
		"auto-log",
	}
	for _, section := range requiredSections {
		if !strings.Contains(textContent.Text, section) {
			t.Errorf("instructions missing expected section %q", section)
		}
	}
}

// [F1208-82] TestHandleInitialInstructions_ReturnsAppendixOnly pins that the
// tool returns exactly the appendix and no copy of the injected protocol. It
// replaces TestHandleInitialInstructions_ReturnsProtocolFull, which pinned the
// (now removed) concatenation mcpInstructions + appendix.
func TestHandleInitialInstructions_ReturnsAppendixOnly(t *testing.T) {
	t.Parallel()
	s := &Server{}
	result, err := s.handleInitialInstructions(context.Background(), mcpmsg.CallToolRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	textContent, ok := result.Content[0].(mcpmsg.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", result.Content[0])
	}
	if textContent.Text != mcpProtocolAppendix {
		t.Error("initial_instructions must return mcpProtocolAppendix verbatim")
	}
	if strings.Contains(textContent.Text, mcpInstructions) {
		t.Error("initial_instructions repeats mcpInstructions, which is already injected at initialize")
	}
	if strings.Contains(textContent.Text, "WAYNEBLACKTEA PERSONAL OS — CORE PROTOCOL") {
		t.Error("initial_instructions carries the core protocol header")
	}
}

// TestMCPProtocolAppendix_KeepsDetailMovedOutOfDescriptions pins the content
// that was cut from the injected protocol and from the four fattest core tool
// descriptions. Trimming for byte budget is only legitimate if the detail
// survives somewhere the client can still fetch it.
func TestMCPProtocolAppendix_KeepsDetailMovedOutOfDescriptions(t *testing.T) {
	t.Parallel()
	moved := []struct {
		source   string
		fragment string
	}{
		{"routing table: playbooks", "list_playbooks"},
		{"routing table: add_procedural", "add_procedural"},
		{"routing table: query_procedural", "query_procedural"},
		{"routing table: mark_procedural_used", "mark_procedural_used"},
		{"routing table: recall", "recall with query"},
		{"routing table: scope change", "log_decision + update_task + set_session_handoff"},
		{"update_task triggers section", "## update_task triggers"},
		{"confirm_plan trigger vocabulary", "\"衝\" \"開工\""},
		{"complete_task trigger vocabulary", "\"搞定\""},
		{"add_vision_item trigger vocabulary", "\"等 X 完成才能做\""},
		{"confirm_plan: work_session carve-out", "best-effort, AFTER the transaction commits"},
		{"confirm_plan: phases field shape", `{"title":"...","description":"...","priority":2}`},
		{"confirm_plan: assignee gate", "P6.8 assignee gate"},
		{"record_outcome: notes accumulation", "notes_truncated=true"},
		{"record_outcome: rule id accumulation", "related_rule_ids_truncated=true"},
		{"record_outcome: session link", "SetOutcomeLink"},
		{"add_task: priority vs importance", "DIFFERENT axis"},
		{"add_task: kind values", "general (default), fix-pr, feature, refactor, research, chore"},
		{"update_task: clearing convention", "empty string to clear the field"},
		// [F1011-15] project_id joined the clear-with-empty-string family, and unlike
		// branch_name / pr_url it has a must-exist rule that only the appendix states.
		{"update_task: project_id clears", "branch_name, pr_url and project_id accept an empty string to clear the field"},
		{"update_task: project_id must exist", "project_id otherwise must be the UUID of an existing project in this workspace."},
		{"complete_task: artifact detection", "40-character hex SHA"},
		// [F1208-80] R1 removed the auto-log line from mcpInstructions; the rule lives here now.
		{"auto-log is a safety net, not a replacement", "safety net, not a replacement"},
	}
	for _, tc := range moved {
		t.Run(tc.source, func(t *testing.T) {
			if !strings.Contains(mcpProtocolAppendix, tc.fragment) {
				t.Errorf("appendix lost %q (moved out of %s but never landed)", tc.fragment, tc.source)
			}
		})
	}
}

// TestInitialInstructions_NotMandatoryLanguage is U11's acceptance criterion
// (Category Σ decision 1): initial_instructions
// moves from mandatory-every-session to on-demand, triggered ONLY by a tool's
// own description pointing here — never "once per session" / "at session
// start" ambient framing, which contradicted the code's own design-intent
// comment (server.go's mcpInstructions doc comment: "served on demand").
//
// (2) depends on Lane A's tools_gtd.go edit (add_task/update_task's
// "See initial_instructions (Per-tool detail) for X" pointer sentences,
// exact wording locked in the dispatch spec) landing in the same merged PR
// — this lane produces the protocol text only, per the dispatch's file
// ownership split.
func TestInitialInstructions_NotMandatoryLanguage(t *testing.T) {
	t.Parallel()
	old := []string{"once per session", "at session start"}
	for _, phrase := range old {
		if strings.Contains(mcpInstructions, phrase) {
			t.Errorf("mcpInstructions still contains the old mandatory-language phrase %q", phrase)
		}
	}

	_, ms := newTestMCPServer(t)
	registered := ms.ListTools()

	initialInstructionsTool, ok := registered["initial_instructions"]
	if !ok {
		t.Fatal("initial_instructions is not registered on the server")
	}
	for _, phrase := range old {
		if strings.Contains(initialInstructionsTool.Tool.Description, phrase) {
			t.Errorf("initial_instructions' registered description still contains %q: %q",
				phrase, initialInstructionsTool.Tool.Description)
		}
	}

	for _, toolName := range []string{"add_task", "update_task"} {
		tool, ok := registered[toolName]
		if !ok {
			t.Fatalf("%s is not registered on the server", toolName)
		}
		if !strings.Contains(tool.Tool.Description, "See initial_instructions") {
			t.Errorf("%s's description does not point to initial_instructions — U11's trigger "+
				"condition requires every tool whose appendix-only content lacks an in-description "+
				"pointer to carry one. Got: %q", toolName, tool.Tool.Description)
		}
	}
}

func TestMCPInstructions_NotEmpty(t *testing.T) {
	t.Parallel()
	if mcpInstructions == "" {
		t.Fatal("mcpInstructions constant must not be empty")
	}
	if len(mcpInstructions) < 200 {
		t.Errorf("mcpInstructions seems too short (%d chars), expected at least 200", len(mcpInstructions))
	}
}
