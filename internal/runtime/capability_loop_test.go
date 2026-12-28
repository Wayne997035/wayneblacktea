package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/risk"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
)

const evidenceSentinel = "EVIDENCE-SENTINEL-41c"

// memActions is an in-memory capability.ActionStore. This package's own tests
// cannot import the SQLite one: it imports runtime.
type memActions struct {
	mu   sync.Mutex
	rows []capability.Action
}

func (m *memActions) Create(_ context.Context, a capability.Action) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, a)
	return nil
}

func (m *memActions) Finish(
	_ context.Context, id uuid.UUID, status capability.Status, code string, _ time.Time,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		if m.rows[i].ID == id {
			m.rows[i].Status, m.rows[i].ErrorCode = status, code
		}
	}
	return nil
}

func (m *memActions) ListByRun(context.Context, uuid.UUID) ([]capability.Action, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]capability.Action(nil), m.rows...), nil
}

// countingCap is a read capability that counts how often it ran.
type countingCap struct{ n *int }

func (countingCap) Spec() capability.Spec {
	return capability.Spec{
		Name: "probe", Version: "1", EffectClass: policy.EffectRead, RiskTier: risk.T0, Timeout: time.Second,
	}
}

func (c countingCap) Execute(context.Context, capability.Request) (capability.Result, error) {
	*c.n++
	return capability.Result{Evidence: evidenceSentinel}, nil
}

func gatewayOver(t *testing.T, reg capability.Registration) (*capability.Gateway, *memActions) {
	t.Helper()
	r, err := capability.NewRegistry(reg)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	store := &memActions{}
	g, err := capability.NewGateway(r, store)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g, store
}

func probeGateway(t *testing.T) (*capability.Gateway, *int) {
	t.Helper()
	n := new(int)
	g, _ := gatewayOver(t, capability.Registration{
		Capability: countingCap{n: n},
		Normalize:  func(raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
	})
	return g, n
}

// stepCaller answers turn n with fn and keeps every request.
type stepCaller struct {
	reqs []GenerateRequest
	fn   func(n int, req GenerateRequest) (GenerateResponse, error)
}

func (c *stepCaller) Generate(_ context.Context, req GenerateRequest) (GenerateResponse, error) {
	c.reqs = append(c.reqs, req)
	return c.fn(len(c.reqs), req)
}

func wants(output string, args ...string) GenerateResponse {
	resp := GenerateResponse{Output: output}
	for _, a := range args {
		resp.Intents = append(resp.Intents, Intent{Name: "probe", Args: json.RawMessage(a)})
	}
	return resp
}

func says(text string) GenerateResponse { return GenerateResponse{Output: text, FinishReason: "stop"} }

func runWith(
	t *testing.T, caller ModelCaller, caps CapabilityInvoker, maxTurns, threshold int,
) (Run, error) {
	t.Helper()
	return RunLoop(context.Background(), caller, RunParams{
		Principal: Principal{Kind: policy.KindHuman, ID: "u1"},
		Budget:    Budget{MaxTurns: maxTurns, MaxDuration: 10 * time.Second},
		Objective: "obj",
	}, LoopOptions{
		ContextAssembler: newFakeAssembler(t), Capabilities: caps, DuplicateCallThreshold: threshold,
	})
}

// scriptedClaude returns a tool call with firstText, then plain text.
func scriptedClaude(firstText string) *toolGen {
	return &toolGen{
		name: provClaude, tools: true, log: &callLog{},
		fn: func(_ context.Context, n int, _ llm.GenerateRequest) (llm.GenerateResult, error) {
			if n == 1 {
				return llm.GenerateResult{
					Text: firstText, StopReason: "tool_use", Model: modelHaiku,
					ToolCalls: []llm.ToolCallResult{{ID: "t1", Name: "probe", Input: json.RawMessage(`{}`)}},
				}, nil
			}
			return okResult("final answer", modelHaiku), nil
		},
	}
}

// assertFenced fails unless sentinel sits between a stored-context start and end.
func assertFenced(t *testing.T, prompt, sentinel string) {
	t.Helper()
	at := strings.Index(prompt, sentinel)
	if at < 0 {
		t.Fatalf("prompt lacks %q:\n%s", sentinel, prompt)
	}
	start := strings.LastIndex(prompt[:at], safetext.StoredContextMarkerStart)
	closed := strings.LastIndex(prompt[:at], safetext.StoredContextMarkerEnd)
	if start < 0 || closed > start || !strings.Contains(prompt[at:], safetext.StoredContextMarkerEnd) {
		t.Errorf("%q is outside the fence:\n%s", sentinel, prompt)
	}
}

// [F1224-25] A tool_use turn does not end the run; the next turn answers.
func TestRouterModelCaller_ToolUse_ContinuesLoop(t *testing.T) {
	for name, firstText := range map[string]string{"empty text": "", "with text": "let me look"} {
		t.Run(name, func(t *testing.T) {
			// The caller's own contract: intents, and no finish reason.
			resp, err := newCallerOver(t, scriptedClaude(firstText)).Generate(context.Background(), toolReq())
			if err != nil || resp.FinishReason != "" || len(resp.Intents) != 1 || resp.Intents[0].Name != "probe" {
				t.Fatalf("resp=%+v err=%v, want one intent and no finish reason", resp, err)
			}
			claude := scriptedClaude(firstText)
			caps, n := probeGateway(t)
			run, err := runWith(t, newCallerOver(t, claude), caps, 4, 0)
			if err != nil || run.Status != StatusCompleted || run.FinalOutput != "final answer" || *n != 1 {
				t.Fatalf("status=%q output=%q execs=%d err=%v", run.Status, run.FinalOutput, *n, err)
			}
			if len(run.Turns) != 2 || run.Turns[0].FinishReason != "tool_use" ||
				run.Turns[1].FinishReason != finishReasonStopFallback {
				t.Errorf("turns = %+v, want tool_use then stop", run.Turns)
			}
			assertFenced(t, claude.requests()[1].User, evidenceSentinel)
		})
	}
}

// [F1224-25] An intent turn never becomes the user-visible answer.
func TestRuntimeLoop_IntentTurnKeepsFinalOutput(t *testing.T) {
	caps, _ := probeGateway(t)
	caller := &stepCaller{fn: func(n int, _ GenerateRequest) (GenerateResponse, error) {
		if n == 1 {
			return wants("thinking aloud", `{}`), nil
		}
		return GenerateResponse{}, errors.New("boom")
	}}
	run, err := runWith(t, caller, caps, 4, 0)
	if err == nil || run.FinalOutput != "" {
		t.Errorf("output=%q err=%v, want an error and no output", run.FinalOutput, err)
	}
}

// [F1224-25] The result goes back to the model inside the next user message.
func TestRouterModelCaller_ToolResultFedBackAsText(t *testing.T) {
	claude := scriptedClaude("")
	caps, _ := probeGateway(t)
	if _, err := runWith(t, newCallerOver(t, claude), caps, 4, 0); err != nil {
		t.Fatalf("err = %v", err)
	}
	reqs := claude.requests()
	if strings.Contains(reqs[0].User, "Tool results") {
		t.Errorf("first prompt already has tool results:\n%s", reqs[0].User)
	}
	for _, want := range []string{
		"Tool results (these tools have already run):\n" + safetext.StoredContextMarkerStart + "\n" +
			safetext.StoredDataNotice + "\n- [probe executed] " + evidenceSentinel + "\n" +
			safetext.StoredContextMarkerEnd + "\n\nCurrent message: obj",
	} {
		if !strings.Contains(reqs[1].User, want) {
			t.Errorf("second prompt lacks %q:\n%s", want, reqs[1].User)
		}
	}
}

// [F1224-26] [F1224-239] A model that asks for the call it just got the result
// of (reordered keys included) does not run it again: it is asked once more
// without tools, and the run ends with its answer.
func TestRuntimeLoop_RepeatedCapabilityCall_AnswersWithoutTools(t *testing.T) {
	variants := []string{
		`{"a":"ARG-SENTINEL","b":2}`, `{"b":2,"a":"ARG-SENTINEL"}`, `{ "a" : "ARG-SENTINEL", "b" : 2 }`,
	}
	caps, n := probeGateway(t)
	caller := &stepCaller{fn: func(turn int, req GenerateRequest) (GenerateResponse, error) {
		if len(req.Tools) == 0 {
			return says("answer from the result"), nil
		}
		return wants(strings.Repeat("x", turn), variants[turn%3]), nil
	}}
	run, err := runWith(t, caller, caps, 8, 3)
	if err != nil || run.Status != StatusCompleted || run.FinalOutput != "answer from the result" {
		t.Fatalf("status=%q output=%q err=%v, want a completed answer", run.Status, run.FinalOutput, err)
	}
	if *n != 1 {
		t.Errorf("executed %d times, want 1", *n)
	}
	if len(caller.reqs) != 3 {
		t.Fatalf("model called %d times, want 3", len(caller.reqs))
	}
	last := caller.reqs[2]
	if len(last.Tools) != 0 || len(last.Observations) != 1 || last.Observations[0].Text != evidenceSentinel {
		t.Errorf("last request tools=%d observations=%+v, want no tools and the one result", len(last.Tools), last.Observations)
	}
}

// [F1224-26] Different calls are never mistaken for repeats.
func TestRuntimeLoop_DistinctCapabilityCalls_NotDuplicate(t *testing.T) {
	cases := []struct {
		name  string
		turns []GenerateResponse
		execs int
	}{
		{"empty output, different args", []GenerateResponse{
			wants("", `{"a":1}`), wants("", `{"a":2}`), wants("", `{"a":3}`),
		}, 3},
		{"large integers", []GenerateResponse{
			wants("one", `{"limit":9007199254740993}`), wants("two", `{"limit":9007199254740992}`),
		}, 2},
		{"same broken json", []GenerateResponse{wants("one", `{"limit":`), wants("two", `{"limit":`)}, 1},
		{"text equal to an intent key", []GenerateResponse{
			wants("", `{}`), {Output: "intent\x00probe\x00{}"},
		}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			caps, n := probeGateway(t)
			caller := &stepCaller{fn: func(turn int, _ GenerateRequest) (GenerateResponse, error) {
				if turn > len(c.turns) {
					return says("done"), nil
				}
				return c.turns[turn-1], nil
			}}
			run, err := runWith(t, caller, caps, 8, 2)
			if err != nil || run.FinalOutput != "done" {
				t.Fatalf("finish=%q output=%q err=%v, want done", run.FinishReason, run.FinalOutput, err)
			}
			if *n != c.execs {
				t.Errorf("executed %d times, want %d", *n, c.execs)
			}
		})
	}
}

// [F1224-29] Only the first of several calls runs; the rest are just counted.
func TestRuntimeLoop_MultipleToolCalls_OnlyFirstExecuted(t *testing.T) {
	caps, n := probeGateway(t)
	caller := &stepCaller{fn: func(turn int, _ GenerateRequest) (GenerateResponse, error) {
		if turn == 1 {
			resp := wants("", `{}`)
			// The second is a registered call, so running it would count.
			resp.Intents = append(resp.Intents,
				Intent{Name: "probe", Args: json.RawMessage(`{"q":"second_secret"}`)}, Intent{Name: "third_secret"})
			return resp, nil
		}
		return says("done"), nil
	}}
	if _, err := runWith(t, caller, caps, 4, 0); err != nil {
		t.Fatalf("err = %v", err)
	}
	prompt := renderUserPrompt(caller.reqs[1])
	if *n != 1 || !strings.Contains(prompt, "- [not_run] 2 more tool call(s) were not run") {
		t.Errorf("execs=%d prompt:\n%s", *n, prompt)
	}
	if strings.Contains(prompt, "second_secret") || strings.Contains(prompt, "third_secret") {
		t.Errorf("prompt names a call that was not run:\n%s", prompt)
	}
}

// [F1224-29] The last allowed turn offers no tools, so the model answers.
func TestRuntimeLoop_LastTurnOffersNoTools(t *testing.T) {
	for _, maxTurns := range []int{3, 1} {
		caps, _ := probeGateway(t)
		caller := &stepCaller{fn: func(turn int, req GenerateRequest) (GenerateResponse, error) {
			if len(req.Tools) > 0 {
				return wants("", `{"a":`+strings.Repeat("1", turn)+`}`), nil
			}
			return says("done"), nil
		}}
		run, err := runWith(t, caller, caps, maxTurns, 0)
		if err != nil || run.Status != StatusCompleted || len(caller.reqs) != maxTurns {
			t.Fatalf("max=%d status=%q requests=%d err=%v", maxTurns, run.Status, len(caller.reqs), err)
		}
		for i, req := range caller.reqs {
			if offered, want := len(req.Tools) > 0, i < maxTurns-1; offered != want {
				t.Errorf("max=%d turn %d offered tools = %v, want %v", maxTurns, i+1, offered, want)
			}
		}
	}
}

// countingDecisions counts the reads of the decision store.
type countingDecisions struct {
	decision.StoreIface
	n int
}

func (c *countingDecisions) All(context.Context, int32) ([]db.Decision, error) {
	c.n++
	return nil, nil
}

// [F1224-29] Truncated arguments are refused and the conversation goes on.
func TestRuntimeLoop_GroqBadToolArguments_DeniedAndContinues(t *testing.T) {
	src := &countingDecisions{}
	caps, store := gatewayOver(t, capability.NewListRecentDecisions(src))
	groq := &toolGen{
		name: provGroq, tools: true, log: &callLog{},
		fn: func(_ context.Context, n int, _ llm.GenerateRequest) (llm.GenerateResult, error) {
			if n == 1 {
				return llm.GenerateResult{ToolCalls: []llm.ToolCallResult{
					{Name: "list_recent_decisions", Input: json.RawMessage(`{"limit":`)},
				}}, nil
			}
			return okResult("sorry", "m"), nil
		},
	}
	run, err := runWith(t, newCallerOver(t, groq), caps, 4, 0)
	if err != nil || run.Status != StatusCompleted || run.FinalOutput != "sorry" {
		t.Fatalf("status=%q output=%q err=%v", run.Status, run.FinalOutput, err)
	}
	if src.n != 0 {
		t.Errorf("decision store read %d times, want 0", src.n)
	}
	if len(store.rows) != 1 || store.rows[0].Status != capability.StatusDenied ||
		store.rows[0].ErrorCode != "invalid_arguments" {
		t.Errorf("audit rows = %+v, want one denied invalid_arguments", store.rows)
	}
}

// fixedInvoker is a CapabilityInvoker that returns one outcome.
type fixedInvoker struct {
	out         capability.Outcome
	inv         capability.Invocation
	hasDeadline bool
}

func (f *fixedInvoker) Declarations() []capability.Declaration {
	return []capability.Declaration{{Name: "probe"}}
}

func (f *fixedInvoker) Invoke(ctx context.Context, inv capability.Invocation) capability.Outcome {
	f.inv = inv
	_, f.hasDeadline = ctx.Deadline()
	return f.out
}

func oneCall() *stepCaller {
	return &stepCaller{fn: func(turn int, _ GenerateRequest) (GenerateResponse, error) {
		if turn == 1 {
			return wants("", `{}`), nil
		}
		return says("done"), nil
	}}
}

// [F1224-233] Only a non-read that executed counts as a write.
func TestRuntimeLoop_CapabilityWriteFlag(t *testing.T) {
	cases := []struct {
		name   string
		effect policy.Effect
		status capability.Status
		want   bool
	}{
		{"read executed", policy.EffectRead, capability.StatusExecuted, false},
		{"write executed", policy.EffectWriteReversible, capability.StatusExecuted, true},
		{"write denied", policy.EffectWriteReversible, capability.StatusDenied, false},
		{"write failed", policy.EffectWriteReversible, capability.StatusFailed, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			inv := &fixedInvoker{out: capability.Outcome{EffectClass: c.effect, Status: c.status}}
			run, err := runWith(t, oneCall(), inv, 4, 0)
			if err != nil || run.HadCapabilityWrite != c.want {
				t.Errorf("HadCapabilityWrite=%v err=%v, want %v", run.HadCapabilityWrite, err, c.want)
			}
		})
	}
}

// [F1224-233] The invocation carries the run, turn, principal and run deadline.
func TestRuntimeLoop_InvocationCarriesIdentity(t *testing.T) {
	inv := &fixedInvoker{}
	run, err := runWith(t, oneCall(), inv, 4, 0)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if inv.inv.RunID != run.ID || inv.inv.TurnID == nil || *inv.inv.TurnID != run.Turns[0].ID {
		t.Errorf("invocation = %+v, want run %s turn %s", inv.inv, run.ID, run.Turns[0].ID)
	}
	if want := (policy.Principal{Kind: policy.KindHuman, ID: "u1"}); inv.inv.Principal != want {
		t.Errorf("principal = %+v, want %+v", inv.inv.Principal, want)
	}
	if !inv.hasDeadline {
		t.Error("Invoke ctx has no deadline, want the run's")
	}
}

// [F1224-239] Only a turn without tools tells the model to answer now, outside
// the fence that marks the results as data.
func TestRenderUserPrompt_NoToolsLeft_AsksForAnswer(t *testing.T) {
	const hint = "No more tool calls are possible."
	req := GenerateRequest{Observations: []Observation{{Capability: "probe", Status: "executed", Text: "r"}}}
	last := renderUserPrompt(req)
	i, fence := strings.Index(last, hint), strings.Index(last, safetext.StoredContextMarkerStart+"\n"+safetext.StoredDataNotice+"\n- [probe")
	if i < 0 || fence < 0 || i > fence {
		t.Errorf("hint at %d, results at %d, want the hint before the results:\n%s", i, fence, last)
	}
	req.Tools = []llm.ToolDef{{Name: "probe"}}
	if strings.Contains(renderUserPrompt(req), hint) {
		t.Error("a turn that still offers tools must not carry the hint")
	}
	if strings.Contains(renderUserPrompt(GenerateRequest{}), hint) {
		t.Error("a prompt without results must not carry the hint")
	}
}

// A caller that stopped the run while the model was asking for a tool gets no
// tool call. [F1224-502]
func TestRunLoop_CancelBeforeInvoke(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	caller := &stepCaller{fn: func(int, GenerateRequest) (GenerateResponse, error) {
		cancel()
		return wants("", `{}`), nil
	}}
	gateway := &fixedInvoker{}
	run, err := RunLoop(ctx, caller, RunParams{
		Principal: Principal{Kind: policy.KindHuman, ID: "u1"},
		Budget:    Budget{MaxTurns: 3, MaxDuration: 10 * time.Second},
		Objective: "obj",
	}, LoopOptions{ContextAssembler: newFakeAssembler(t), Capabilities: gateway})

	if gateway.inv.Name != "" {
		t.Errorf("capability %q invoked after the cancel", gateway.inv.Name)
	}
	if run.Status != StatusCancelled || run.FinishReason != FinishReasonCancelled {
		t.Errorf("status=%s reason=%s, want cancelled", run.Status, run.FinishReason)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if len(run.Turns) != 1 {
		t.Errorf("turns = %d, want the model turn kept", len(run.Turns))
	}
}
