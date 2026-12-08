package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	mcpmsg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// stdioSessionID matches mcp-go's real stdio transport (vendored
// server/stdio.go:127-129: `func (s *stdioSession) SessionID() string {
// return "stdio" }`) — [F1003-03]'s silence proof needs a session shaped
// like production stdio, not an arbitrary non-empty ID.
const stdioSessionID = "stdio"

// fakeSession is a minimal server.ClientSession so tests can drive the
// per-session tool filter without standing up an HTTP transport.
type fakeSession struct {
	id            string
	notifications chan mcpmsg.JSONRPCNotification
	initialized   bool
}

func newFakeSession(id string) *fakeSession {
	return &fakeSession{
		id:            id,
		notifications: make(chan mcpmsg.JSONRPCNotification, 8),
		initialized:   true,
	}
}

func (f *fakeSession) Initialize()       { f.initialized = true }
func (f *fakeSession) Initialized() bool { return f.initialized }
func (f *fakeSession) NotificationChannel() chan<- mcpmsg.JSONRPCNotification {
	return f.notifications
}
func (f *fakeSession) SessionID() string { return f.id }

// rpcListedTools issues a real tools/list over the JSON-RPC entry point and
// returns the advertised tool names.
func rpcListedTools(t *testing.T, ms *server.MCPServer, ctx context.Context) []string {
	t.Helper()
	resp := ms.HandleMessage(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal tools/list response: %v", err)
	}
	var decoded struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode tools/list response: %v", err)
	}
	if decoded.Error != nil {
		t.Fatalf("tools/list returned error: %s", decoded.Error.Message)
	}
	names := make([]string, 0, len(decoded.Result.Tools))
	for _, tool := range decoded.Result.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// rpcCallTool issues a real tools/call and returns the JSON-RPC level error
// message (empty when the call was routed to a handler, whatever that handler
// then decided).
func rpcCallTool(t *testing.T, ms *server.MCPServer, ctx context.Context, name string, args string) string {
	t.Helper()
	if args == "" {
		args = "{}"
	}
	req := fmt.Sprintf(
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":%q,"arguments":%s}}`,
		name, args,
	)
	resp := ms.HandleMessage(ctx, json.RawMessage(req))
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal tools/call response for %s: %v", name, err)
	}
	var decoded struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode tools/call response for %s: %v", name, err)
	}
	if decoded.Error == nil {
		return ""
	}
	return decoded.Error.Message
}

// rpcCallToolText runs a tools/call and returns the text content of a successful
// tool result. Fails the test if the call errored at either level.
func rpcCallToolText(t *testing.T, ms *server.MCPServer, ctx context.Context, name, args string) string {
	t.Helper()
	if args == "" {
		args = "{}"
	}
	req := fmt.Sprintf(
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":%q,"arguments":%s}}`,
		name, args,
	)
	resp := ms.HandleMessage(ctx, json.RawMessage(req))
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal %s response: %v", name, err)
	}
	var decoded struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode %s response: %v", name, err)
	}
	if decoded.Error != nil {
		t.Fatalf("%s returned JSON-RPC error: %s", name, decoded.Error.Message)
	}
	if len(decoded.Result.Content) == 0 {
		t.Fatalf("%s returned no content", name)
	}
	if decoded.Result.IsError {
		t.Fatalf("%s returned tool error: %s", name, decoded.Result.Content[0].Text)
	}
	return decoded.Result.Content[0].Text
}

// TestZeroExpansionSession_ListsOnlyCore is the visible half of the feature.
func TestZeroExpansionSession_ListsOnlyCore(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	ctx := ms.WithContext(context.Background(), newFakeSession("sess-core"))

	got := rpcListedTools(t, ms, ctx)
	want := append([]string(nil), coreToolNames...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tools/list on a fresh session returned\n  %v\nwant\n  %v", got, want)
	}
	t.Logf("fresh session sees %d of %d registered tools", len(got), len(ms.ListTools()))
}

// TestAllTools_CallableWhenHidden is the acceptance condition the whole design
// rests on: mcp-go applies tool filters ONLY in handleListTools, so every tool
// the filter hides is still reachable through tools/call. If mcp-go ever
// changed that, this test breaks loudly instead of the feature silently
// amputating 74 tools.
func TestAllTools_CallableWhenHidden(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	ctx := ms.WithContext(context.Background(), newFakeSession("sess-hidden"))

	registered := ms.ListTools()
	visible := map[string]bool{}
	for _, name := range rpcListedTools(t, ms, ctx) {
		visible[name] = true
	}

	names := make([]string, 0, len(registered))
	for name := range registered {
		names = append(names, name)
	}
	sort.Strings(names)

	hidden := 0
	for _, name := range names {
		if !visible[name] {
			hidden++
		}
		// Arguments are deliberately empty: we are asserting ROUTING, not
		// business logic. A required-argument failure comes back as a tool
		// result, not as a JSON-RPC "tool not found" error.
		if msg := rpcCallTool(t, ms, ctx, name, "{}"); strings.Contains(msg, "not found") {
			t.Errorf("tool %q was not routable while hidden from tools/list: %s", name, msg)
		}
	}
	if hidden == 0 {
		t.Fatal("no tool was hidden — the filter did not run, so this test proved nothing")
	}
	t.Logf("all %d registered tools stayed callable; %d of them were hidden from tools/list",
		len(names), hidden)
}

func TestFilterToolsForSession_FailsOpenWithoutSession(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)

	// No client session in context — the stdio/in-process case.
	got := rpcListedTools(t, ms, context.Background())
	if len(got) != len(ms.ListTools()) {
		t.Errorf("without a client session tools/list returned %d tools, want all %d (fail open)",
			len(got), len(ms.ListTools()))
	}

	// A session with an empty ID is equally unkeyable.
	ctx := ms.WithContext(context.Background(), newFakeSession(""))
	if got := rpcListedTools(t, ms, ctx); len(got) != len(ms.ListTools()) {
		t.Errorf("with an empty session ID tools/list returned %d tools, want all %d",
			len(got), len(ms.ListTools()))
	}
}

// TestFilterToolsForSession_WarnsOnlyOnFailOpen is [F1003-03]'s acceptance
// proof: the fail-open branch (sess == nil or SessionID() == "") must now log
// a slog.Warn naming filterToolsForSession, while a session shaped like the
// REAL production stdio transport (SessionID() == "stdio") stays silent —
// stdio is the normal path, not a rare edge (stdio.go:127-129,526-544: a
// non-nil, non-empty session is registered before the read loop ever starts),
// so a Warn firing there would mean this fix regressed into logging on every
// stdio tools/list call instead of only the real anomaly.
func TestFilterToolsForSession_WarnsOnlyOnFailOpen(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default() for a capture logger;
	// a parallel test would write into the captured buffer too.
	srv, ms := newTestMCPServer(t)
	tools := []mcpmsg.Tool{{Name: "add_task"}}

	buf := bufferLogger(t)
	srv.filterToolsForSession(context.Background(), tools)
	if !strings.Contains(buf.String(), "filterToolsForSession") {
		t.Errorf("sess == nil must log a Warn naming filterToolsForSession, got: %q", buf.String())
	}

	buf = bufferLogger(t)
	ctx := ms.WithContext(context.Background(), newFakeSession(""))
	srv.filterToolsForSession(ctx, tools)
	if !strings.Contains(buf.String(), "filterToolsForSession") {
		t.Errorf("empty SessionID() must log a Warn naming filterToolsForSession, got: %q", buf.String())
	}

	buf = bufferLogger(t)
	ctx = ms.WithContext(context.Background(), newFakeSession(stdioSessionID))
	srv.filterToolsForSession(ctx, tools)
	if buf.String() != "" {
		t.Errorf("a stdio-shaped session (SessionID()=%q) must NOT log — got: %q", stdioSessionID, buf.String())
	}
}

func TestExpandTools_CatalogueIsReadOnly(t *testing.T) {
	t.Parallel()
	srv, ms := newTestMCPServer(t)
	sess := newFakeSession("sess-catalogue")
	ctx := ms.WithContext(context.Background(), sess)

	text := rpcCallToolText(t, ms, ctx, expandToolsName, "{}")
	var got expandCatalogueResponse
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode catalogue: %v", err)
	}
	if got.Mode != "catalogue" {
		t.Errorf("mode = %q, want catalogue", got.Mode)
	}
	if len(got.Groups) != len(toolGroups) {
		t.Errorf("catalogue listed %d groups, want %d", len(got.Groups), len(toolGroups))
	}
	total := 0
	for _, g := range got.Groups {
		if g.ToolCount != len(g.Tools) {
			t.Errorf("group %q reports %d tools but lists %d", g.Name, g.ToolCount, len(g.Tools))
		}
		total += g.ToolCount
	}
	if total != len(ms.ListTools())-1 {
		t.Errorf("catalogue covers %d tools, server registers %d besides expand_tools",
			total, len(ms.ListTools())-1)
	}
	if len(got.ExpandedGroups) != 0 {
		t.Errorf("fresh session reports expanded groups %v", got.ExpandedGroups)
	}

	// Zero state change: nothing recorded, nothing notified, list unchanged.
	if n := srv.toolExpansions().size(); n != 0 {
		t.Errorf("catalogue call recorded %d sessions, want 0", n)
	}
	if len(sess.notifications) != 0 {
		t.Errorf("catalogue call sent %d notifications, want 0", len(sess.notifications))
	}
	if got := rpcListedTools(t, ms, ctx); len(got) != len(coreToolNames) {
		t.Errorf("catalogue call changed tools/list to %d tools", len(got))
	}
}

// decodeRevealedNames decodes revealed_tools element by element as raw JSON so
// a non-string element (an object carrying a schema) fails the test instead of
// being silently coerced.
func decodeRevealedNames(t *testing.T, text string) []string {
	t.Helper()
	var envelope struct {
		Revealed []json.RawMessage `json:"revealed_tools"`
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		t.Fatalf("decode revealed_tools raw: %v", err)
	}
	out := make([]string, 0, len(envelope.Revealed))
	for i, raw := range envelope.Revealed {
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			t.Errorf("revealed_tools[%d] is not a JSON string: %s", i, raw)
			name = ""
		}
		out = append(out, name)
	}
	return out
}

// [F1208-83] TestExpandTools_RevealsGroupNamesOnly replaces
// TestExpandTools_RevealsGroupWithSchemas: revealed_tools is a list of tool
// names, and the response carries no schema.
func TestExpandTools_RevealsGroupNamesOnly(t *testing.T) {
	t.Parallel()
	srv, ms := newTestMCPServer(t)
	sess := newFakeSession("sess-expand")
	ctx := ms.WithContext(context.Background(), sess)

	text := rpcCallToolText(t, ms, ctx, expandToolsName, `{"group":"procedural"}`)
	var got expandResultResponse
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode expand result: %v", err)
	}
	if got.Mode != "expanded" || got.Group != "procedural" {
		t.Errorf("mode/group = %q/%q, want expanded/procedural", got.Mode, got.Group)
	}
	wantRevealed := toolGroupIndex["procedural"]
	if len(got.RevealedTools) != len(wantRevealed) {
		t.Fatalf("revealed %d tools, want %d", len(got.RevealedTools), len(wantRevealed))
	}
	// procedural has no core tools, so everything in it is newly revealed.
	wantNames := append([]string(nil), wantRevealed...)
	sort.Strings(wantNames)
	gotNames := decodeRevealedNames(t, text)
	if len(gotNames) != len(wantNames) {
		t.Fatalf("revealed_tools has %d elements, want %d", len(gotNames), len(wantNames))
	}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Errorf("revealed_tools[%d] = %q, want %q", i, gotNames[i], wantNames[i])
		}
	}
	if strings.Contains(text, "inputSchema") {
		t.Errorf("expand_tools response still carries a schema (inputSchema): %s", text)
	}

	if len(sess.notifications) != 1 {
		t.Fatalf("expected exactly 1 tools/list_changed notification, got %d", len(sess.notifications))
	}
	if n := <-sess.notifications; n.Method != mcpmsg.MethodNotificationToolsListChanged {
		t.Errorf("notification method = %q, want %q", n.Method, mcpmsg.MethodNotificationToolsListChanged)
	}

	visible := rpcListedTools(t, ms, ctx)
	if len(visible) != len(coreToolNames)+len(wantRevealed) {
		t.Errorf("after expanding procedural tools/list has %d tools, want %d",
			len(visible), len(coreToolNames)+len(wantRevealed))
	}

	// Idempotent: expanding the same group again reveals nothing new.
	text = rpcCallToolText(t, ms, ctx, expandToolsName, `{"group":"procedural"}`)
	var again expandResultResponse
	if err := json.Unmarshal([]byte(text), &again); err != nil {
		t.Fatalf("decode second expand: %v", err)
	}
	if len(again.RevealedTools) != 0 {
		t.Errorf("re-expanding revealed %d tools, want 0", len(again.RevealedTools))
	}
	if n := srv.toolExpansions().size(); n != 1 {
		t.Errorf("store holds %d sessions after two calls from one session, want 1", n)
	}
}

// TestExpandTools_OutcomeGroupRevealsEvaluateOutcome walks the path
// mcpInstructions now gives for evaluate_outcome (hidden since F1208-81):
// expand_tools {"group":"outcome"} through the real handler must reveal it.
// Table membership alone (toolgroups_test.go) cannot catch a handler that
// fails to resolve the group.
func TestExpandTools_OutcomeGroupRevealsEvaluateOutcome(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	sess := newFakeSession("sess-expand-outcome")
	ctx := ms.WithContext(context.Background(), sess)

	text := rpcCallToolText(t, ms, ctx, expandToolsName, `{"group":"outcome"}`)
	var got expandResultResponse
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode expand result: %v", err)
	}
	if got.Mode != "expanded" || got.Group != "outcome" {
		t.Errorf("mode/group = %q/%q, want expanded/outcome", got.Mode, got.Group)
	}
	if !slices.Contains(got.RevealedTools, "evaluate_outcome") {
		t.Errorf("expand_tools outcome revealed %v, want it to include evaluate_outcome", got.RevealedTools)
	}
}

func TestExpandTools_SessionIsolation(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	ctxA := ms.WithContext(context.Background(), newFakeSession("sess-a"))
	ctxB := ms.WithContext(context.Background(), newFakeSession("sess-b"))

	rpcCallToolText(t, ms, ctxA, expandToolsName, `{"group":"watchdog"}`)

	visibleA := rpcListedTools(t, ms, ctxA)
	if len(visibleA) != len(coreToolNames)+len(toolGroupIndex["watchdog"]) {
		t.Errorf("session A sees %d tools after expanding watchdog", len(visibleA))
	}
	if got := rpcListedTools(t, ms, ctxB); len(got) != len(coreToolNames) {
		t.Errorf("session B sees %d tools, want the untouched core set of %d",
			len(got), len(coreToolNames))
	}
}

func TestExpandTools_AllThenReset(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	sess := newFakeSession("sess-all")
	ctx := ms.WithContext(context.Background(), sess)
	registered := len(ms.ListTools())

	text := rpcCallToolText(t, ms, ctx, expandToolsName, `{"group":"all"}`)
	var all expandResultResponse
	if err := json.Unmarshal([]byte(text), &all); err != nil {
		t.Fatalf("decode all: %v", err)
	}
	if len(all.RevealedTools) != registered-len(coreToolNames) {
		t.Errorf(`group="all" revealed %d tools, want %d`,
			len(all.RevealedTools), registered-len(coreToolNames))
	}
	if got := rpcListedTools(t, ms, ctx); len(got) != registered {
		t.Errorf(`after group="all" tools/list has %d tools, want %d`, len(got), registered)
	}

	text = rpcCallToolText(t, ms, ctx, expandToolsName, `{"group":"reset"}`)
	var reset expandResultResponse
	if err := json.Unmarshal([]byte(text), &reset); err != nil {
		t.Fatalf("decode reset: %v", err)
	}
	if reset.Mode != "reset" || len(reset.ExpandedGroups) != 0 {
		t.Errorf("reset returned mode=%q expanded=%v", reset.Mode, reset.ExpandedGroups)
	}
	if got := rpcListedTools(t, ms, ctx); len(got) != len(coreToolNames) {
		t.Errorf("after reset tools/list has %d tools, want the core %d", len(got), len(coreToolNames))
	}
}

func TestExpandTools_ArgumentErrors(t *testing.T) {
	t.Parallel()
	_, ms := newTestMCPServer(t)
	ctx := ms.WithContext(context.Background(), newFakeSession("sess-bad"))

	tests := []struct {
		name    string
		args    string
		wantSub string
	}{
		{"unknown group rejected by the derived enum", `{"group":"nope"}`, "must be one of"},
		{"reserved-looking but unregistered group", `{"group":"ALL"}`, "must be one of"},
		{"wrong JSON type", `{"group":123}`, "must be a string"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := fmt.Sprintf(
				`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"expand_tools","arguments":%s}}`,
				tc.args,
			)
			resp := ms.HandleMessage(ctx, json.RawMessage(req))
			raw, err := json.Marshal(resp)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if !strings.Contains(string(raw), tc.wantSub) {
				t.Errorf("expected %q in response, got: %s", tc.wantSub, raw)
			}
		})
	}
}

// TestExpandTools_WithoutSessionExplainsItself covers the fail-open branch on
// the WRITE path: with no session there is nothing to key state by, so the
// call must say so rather than silently pretend it stored something.
func TestExpandTools_WithoutSession(t *testing.T) {
	t.Parallel()
	srv, ms := newTestMCPServer(t)
	req := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":` +
		`{"name":"expand_tools","arguments":{"group":"gtd"}}}`
	resp := ms.HandleMessage(context.Background(), json.RawMessage(req))
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), "needs a client session") {
		t.Errorf("expected the no-session explanation, got: %s", raw)
	}
	if n := srv.toolExpansions().size(); n != 0 {
		t.Errorf("a session-less expand recorded %d entries, want 0", n)
	}
}

func TestProgressiveDisclosureEnabled(t *testing.T) {
	// Not parallel: uses t.Setenv(WBT_DISABLE_PROGRESSIVE_DISCLOSURE), which panics in parallel tests.
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{"unset stays on", "", true},
		{"1 disables", "1", false},
		{"true disables", "true", false},
		{"TRUE disables case-insensitively", "TRUE", false},
		{"on disables", "on", false},
		{"0 leaves it on", "0", true},
		{"unrecognised value leaves it on", "maybe", true},
		{"whitespace around a truthy value still disables", "  yes  ", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(disableProgressiveDisclosureEnvVar, tc.value)
			if got := progressiveDisclosureEnabled(); got != tc.want {
				t.Errorf("progressiveDisclosureEnabled() = %v, want %v (env %q)",
					got, tc.want, tc.value)
			}
		})
	}
}

func TestMCPServer_KillSwitchSkipsFilter(t *testing.T) {
	// Not parallel: uses t.Setenv(WBT_DISABLE_PROGRESSIVE_DISCLOSURE), which panics in parallel tests.
	t.Setenv(disableProgressiveDisclosureEnvVar, "1")
	_, ms := newTestMCPServer(t)
	ctx := ms.WithContext(context.Background(), newFakeSession("sess-killswitch"))

	got := rpcListedTools(t, ms, ctx)
	if len(got) != len(ms.ListTools()) {
		t.Errorf("with the kill switch on tools/list returned %d tools, want all %d",
			len(got), len(ms.ListTools()))
	}
	// expand_tools stays registered so the tool inventory does not depend on
	// the environment.
	if _, ok := ms.ListTools()[expandToolsName]; !ok {
		t.Error("expand_tools must stay registered even with the kill switch on")
	}
}

func TestExpansionStore_TTLExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st := newExpansionStore(8, time.Hour, clock)

	st.expand("s1", "gtd")
	if got := st.groupsFor("s1"); !got["gtd"] {
		t.Fatal("expected gtd expanded immediately after the write")
	}

	now = now.Add(2 * time.Hour)
	if got := st.groupsFor("s1"); len(got) != 0 {
		t.Errorf("expired entry still readable: %v", got)
	}
	if st.size() != 1 {
		t.Errorf("read path swept the map (size %d) — sweeping must stay on the write path", st.size())
	}

	// The next write sweeps.
	st.expand("s2", "vision")
	if st.size() != 1 {
		t.Errorf("after a write sweep the store holds %d entries, want 1", st.size())
	}
	if got := st.groupsFor("s2"); !got["vision"] {
		t.Error("the surviving entry lost its group")
	}
}

func TestExpansionStore_EvictsLeastRecentlyExpandedAtCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st := newExpansionStore(3, 24*time.Hour, clock)

	for i := range 3 {
		st.expand(fmt.Sprintf("s%d", i), "gtd")
		now = now.Add(time.Minute)
	}
	if st.size() != 3 {
		t.Fatalf("store holds %d entries, want the cap of 3", st.size())
	}

	st.expand("s-new", "vision")
	if st.size() != 3 {
		t.Errorf("store grew past the cap to %d entries", st.size())
	}
	if got := st.groupsFor("s0"); len(got) != 0 {
		t.Errorf("oldest session s0 survived eviction with %v", got)
	}
	if got := st.groupsFor("s-new"); !got["vision"] {
		t.Error("newest session was not stored")
	}
	if got := st.groupsFor("s2"); !got["gtd"] {
		t.Error("a recently-used session was evicted instead of the oldest")
	}
}

func TestExpansionStore_ConcurrentAccessIsSafe(t *testing.T) {
	t.Parallel()
	st := newExpansionStore(64, time.Hour, time.Now)
	done := make(chan struct{})
	for i := range 8 {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			id := fmt.Sprintf("sess-%d", i)
			for range 50 {
				st.expand(id, "gtd")
				_ = st.groupsFor(id)
				_ = st.size()
			}
			st.reset(id)
		}(i)
	}
	for range 8 {
		<-done
	}
	if st.size() != 0 {
		t.Errorf("all sessions reset but %d entries remain", st.size())
	}
}

// [F1126-08] TestHiddenToolWording_MatchesClaudeCodeFlow: the four places that
// explain hidden tools must describe the real Claude Code flow (expand, load
// the schema with ToolSearch, retry next turn) and must not promise that a
// hidden tool is simply callable at any time.
func TestHiddenToolWording_MatchesClaudeCodeFlow(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	tool := s.MCPServer().GetTool(expandToolsName)
	if tool == nil {
		t.Fatal("expand_tools not registered")
	}
	places := map[string]string{
		"mcpInstructions":          mcpInstructions,
		"expandToolsNote":          expandToolsNote,
		"expand_tools description": tool.Tool.Description,
		"onboarding appendix":      mcpProtocolAppendix,
	}
	banned := []string{
		"ALWAYS callable",
		"callable by name at any time",
		"stay callable by name",
		"remain fully callable by name",
	}
	for name, text := range places {
		if !strings.Contains(text, "ToolSearch") {
			t.Errorf("%s does not mention ToolSearch", name)
		}
		for _, b := range banned {
			if strings.Contains(text, b) {
				t.Errorf("%s still contains %q", name, b)
			}
		}
	}
	for _, name := range []string{"mcpInstructions", "expandToolsNote", "onboarding appendix"} {
		if !strings.Contains(places[name], "retry next turn") {
			t.Errorf("%s does not say to retry next turn", name)
		}
	}
	// [SEC211-01] The always-on protocol may only ask for a retry when the
	// tool was not found (freshly expanded, schema not loaded yet), never for
	// any failure: a blanket retry re-sends a failed non-idempotent write.
	// [SEC211-02] Pin the whole clause up to its full stop, so a suffix such
	// as "or fails" breaks it, and allow one "retry" in total.
	// [SEC211-03] Also reject "fail", "error" and "again", so a separate
	// sentence such as "If any call fails, try again" turns this red.
	// [SEC214-01] "again" is allowed only when an "s" follows, so
	// "against" does not trip it.
	// [SEC214-03] There is no leading boundary on purpose:
	// identifiers such as isError, is_error, tryAgain and tryAgainLater must
	// trip it too, and the cost is that words such as "terror" trip it as well.
	// An identifier such as tryAgainStop is a known gap.
	// [SEC214-02] These checks catch those shapes only. A rewording that
	// avoids all of them can still slip through, and it can sit
	// anywhere in mcpInstructions, not just in the retry sentence,
	// so read any change to mcpInstructions.
	if !strings.Contains(mcpInstructions, "retry next turn if the tool is not found. ") {
		t.Error("mcpInstructions does not scope its retry to a tool that is not found")
	}
	lower := strings.ToLower(mcpInstructions)
	if n := strings.Count(lower, "retry"); n != 1 {
		t.Errorf("mcpInstructions mentions retry %d times, want exactly 1", n)
	}
	retryWords := regexp.MustCompile(`fail|error|again([^s]|$)`)
	for _, m := range retryWords.FindAllString(lower, -1) {
		t.Errorf("mcpInstructions contains %q, which can widen the retry instruction", m)
	}
	// [R1-S2] Only Claude Code needs expand_tools and ToolSearch before a
	// hidden tool; the server itself accepts hidden tools by name, so the
	// protocol must not state the step as a requirement for every client.
	if strings.Contains(mcpInstructions, "hidden tools need expand_tools") {
		t.Error("mcpInstructions states expand_tools as a requirement for every client")
	}
	if !strings.Contains(mcpInstructions, "in Claude Code, a hidden tool needs expand_tools") {
		t.Error("mcpInstructions does not scope the expand_tools step to Claude Code")
	}
}
