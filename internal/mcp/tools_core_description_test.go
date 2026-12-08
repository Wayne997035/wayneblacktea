package mcp

import (
	"strings"
	"testing"
)

// [F1208-74] token diet R7: the 9 core tools used to open (or carry) a
// "CALL ..." trigger sentence in their tool-level description. The trigger
// rules live in mcpInstructions, which every client receives at initialize,
// so repeating them in tools/list paid for the same sentence twice on every
// session. These tests pin that each of the 9 sentences is gone, one
// substring per tool (not just "does not start with CALL"), and that the
// warnings and pointer sentences that are NOT triggers survived.

// coreTriggerLeadSentences maps each core tool to the exact trigger text that
// must not come back. Every value existed in the description at 74f20ef.
var coreTriggerLeadSentences = map[string]string{
	"add_task":            "CALL immediately",
	"complete_task":       "CALL after task",
	"update_task":         "MUST call with status",
	"confirm_plan":        "CALL THIS",
	"log_decision":        "CALL when the user signals",
	"set_session_handoff": "CALL when user says",
	"upsert_project_arch": "Call after reading",
	"get_today_context":   "CALL AT SESSION START",
	"list_decisions":      "CALL BEFORE scanning",
}

// TestCoreToolDescriptions_NoTriggerLeadSentences: [F1208-74]
func TestCoreToolDescriptions_NoTriggerLeadSentences(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	registered := ms.ListTools()

	for name, banned := range coreTriggerLeadSentences {
		st, ok := registered[name]
		if !ok {
			t.Errorf("core tool %q is not registered", name)
			continue
		}
		if !coreToolSet[name] {
			t.Errorf("%q is not a core tool — this test only covers core descriptions", name)
		}
		desc := st.Tool.Description
		if strings.Contains(desc, banned) {
			t.Errorf("%s description still carries the trigger sentence %q: %q", name, banned, desc)
		}
		if strings.HasPrefix(strings.ToUpper(desc), "CALL ") {
			t.Errorf("%s description still opens with a CALL trigger: %q", name, desc)
		}
	}

	// Not triggers — must survive (spec C3).
	keep := []struct{ tool, want string }{
		{"log_decision", "no confirmation gate"},
		{"update_task", "Use complete_task, NEVER update_task"},
		{"add_task", "See initial_instructions"},
		{"update_task", "See initial_instructions"},
	}
	for _, k := range keep {
		if !strings.Contains(registered[k.tool].Tool.Description, k.want) {
			t.Errorf("%s description lost %q: %q", k.tool, k.want, registered[k.tool].Tool.Description)
		}
	}
}

// TestUpsertProjectArchDescription_Shrunk: [F1208-75] R9 — the tool-level
// description shrank from 520 B to at most 260 B and still tells the caller
// that last_commit_sha REPLACES. The field-level "always REPLACES" wording is
// pinned separately by TestUpsertProjectArchDescription_NoStaleReference.
func TestUpsertProjectArchDescription_Shrunk(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	st, ok := ms.ListTools()["upsert_project_arch"]
	if !ok {
		t.Fatal("upsert_project_arch not registered")
	}
	desc := st.Tool.Description
	if got := len(desc); got > 260 {
		t.Errorf("upsert_project_arch description = %d bytes, want <= 260: %q", got, desc)
	}
	if !strings.Contains(desc, "REPLACES") {
		t.Errorf("description must say which field REPLACES: %q", desc)
	}
}
