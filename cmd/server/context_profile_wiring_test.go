package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/session"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
)

// keptMarkers are what a compact context carries; droppedMarker is only in the
// full one.
var keptMarkers = []string{"KEEP-KNOWLEDGE", "KEEP-ATOM", "KEEP-DECISION", "KEEP-HANDOFF"}

const droppedMarker = "DROP-OUTCOME"

// seedContextStores writes one row per marker.
func seedContextStores(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	ctx := context.Background()
	_, knowledgeErr := stores.Knowledge().AddItem(ctx, knowledge.AddItemParams{
		Type: "til", Title: "hello KEEP-KNOWLEDGE", Content: "note",
	})
	_, atomErr := stores.Atom().AddAtom(ctx, atom.AddAtomParams{
		ParentTable: "knowledge_items", ParentID: uuid.New(), Content: "hello KEEP-ATOM",
	})
	_, decisionErr := stores.Decision().Log(ctx, decision.LogParams{
		Title: "KEEP-DECISION", Context: "c", Decision: "d", Rationale: "r", Source: decision.SourceManual,
	})
	_, handoffErr := stores.Session().SetHandoff(ctx, session.HandoffParams{Intent: "KEEP-HANDOFF"})
	_, outcomeErr := stores.Outcome().CreateOutcome(ctx, outcome.CreateOutcomeParams{
		EntityType: "task", EntityID: uuid.New(), Result: "failure", Notes: droppedMarker,
	})
	for name, err := range map[string]error{
		"knowledge": knowledgeErr, "atom": atomErr, "decision": decisionErr,
		"handoff": handoffErr, "outcome": outcomeErr,
	} {
		if err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
}

func assertContextMarkers(t *testing.T, what, prompt string, wantDropped bool) {
	t.Helper()
	for _, m := range keptMarkers {
		if !strings.Contains(prompt, m) {
			t.Errorf("%s: prompt misses %s:\n%s", what, m, prompt)
		}
	}
	if got := strings.Contains(prompt, droppedMarker); got != wantDropped {
		t.Errorf("%s: prompt contains %s = %v, want %v:\n%s", what, droppedMarker, got, wantDropped, prompt)
	}
}

// [F1224-557] A sentence typed into the conversation reaches the model with
// the compact context; a deep analysis run over the same rows is full.
func TestWiring_ChatTurnSendsCompactContext(t *testing.T) {
	stores := wiringStores(t)
	seedContextStores(t, stores)
	cand := &proposeCand{}
	a := reanswerApp(t, stores, []llm.GenerateClient{cand})
	conn := dialReanswer(t, a, a.login(t))
	if got := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"}); got["status"] != string(wbtruntime.StatusCompleted) {
		t.Fatalf("turn = %v", got)
	}
	prompts := cand.seen()
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	assertContextMarkers(t, "chat turn", prompts[0], false)

	runner := wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores))
	if runner == nil {
		t.Fatal("no runner")
	}
	if _, err := runner.Run(context.Background(), wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "deep_analysis_delegation"},
		Principal: wbtruntime.Principal{Kind: policy.KindHuman, ID: "u"},
		Budget:    wbtruntime.NewInteractiveBudget(),
		Objective: "hello",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	prompts = cand.seen()
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d, want 2", len(prompts))
	}
	assertContextMarkers(t, "deep analysis", prompts[1], true)
}

// [F1224-558] Pressing re-answer sends the stronger model the full context.
func TestWiring_ReanswerSendsFullContext(t *testing.T) {
	const text = `{"id":"m","type":"message","role":"assistant","model":"claude-sonnet-5-6",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":10,"output_tokens":10}}`
	stores := wiringStores(t)
	seedContextStores(t, stores)
	stub := useClaudeStub(t, http.StatusOK, text)
	a := reanswerApp(t, stores, []llm.GenerateClient{&proposeCand{}})
	conn := dialReanswer(t, a, a.login(t))
	first := frameResultOf(t, conn, "user.text", map[string]any{"text": "hello"})
	got := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
	reqs := stub.requests()
	if got["status"] != string(wbtruntime.StatusCompleted) || len(reqs) != 1 {
		t.Fatalf("retry = %v, requests = %d", got, len(reqs))
	}
	messages, err := json.Marshal(reqs[0]["messages"])
	if err != nil {
		t.Fatalf("marshal messages: %v", err)
	}
	assertContextMarkers(t, "re-answer", string(messages), true)
}
