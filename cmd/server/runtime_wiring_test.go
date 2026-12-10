package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// fakeRuntimeCand is a llm.GenerateClient that answers every call.
type fakeRuntimeCand struct {
	name  string
	model string
	calls int
}

func (f *fakeRuntimeCand) Name() string                   { return f.name }
func (f *fakeRuntimeCand) Model() string                  { return f.model }
func (f *fakeRuntimeCand) Capabilities() llm.Capabilities { return llm.Capabilities{Text: true} }
func (f *fakeRuntimeCand) Generate(context.Context, llm.GenerateRequest) (llm.GenerateResult, error) {
	f.calls++
	return llm.GenerateResult{Text: "wired", StopReason: "stop", Provider: f.name, Model: f.model}, nil
}

// newRuntimeWiringStores opens a real SQLite ServerStores (the 11 accessors
// wireRuntime calls are live, unlike the nil-embedding wiringTestStores).
func newRuntimeWiringStores(t *testing.T) storage.ServerStores {
	t.Helper()
	t.Setenv("WORKSPACE_ID", uuid.NewString())
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: filepath.Join(t.TempDir(), "runtime-wiring.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	return stores
}

// [F1209-27] One candidate is enough for a Runner, and that Runner really runs
// a conversation through the candidate.
func TestWireRuntime_WithKey_ReturnsRunner(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	cand := &fakeRuntimeCand{name: "openrouter", model: "claude-haiku-4-5"}
	runner := wireRuntime(stores, []llm.GenerateClient{cand})
	if runner == nil {
		t.Fatal("wireRuntime returned nil with one candidate")
	}
	run, err := runner.Run(context.Background(), wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "user_intent", Ref: "wiring-test"},
		Principal: wbtruntime.Principal{Kind: "user", ID: "u"},
		Budget:    wbtruntime.NewInteractiveBudget(),
		Objective: "hello",
	})
	if err != nil {
		t.Fatalf("Run err = %v", err)
	}
	if run.FinalOutput != "wired" || run.Status != wbtruntime.StatusCompleted || cand.calls != 1 {
		t.Errorf("run = %+v calls=%d, want the candidate's answer from one call", run, cand.calls)
	}
}

// [F1209-27] No candidate (no provider key) means no Runner and no panic.
func TestWireRuntime_NoKeys_ReturnsNil(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	for name, cands := range map[string][]llm.GenerateClient{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			if got := wireRuntime(stores, cands); got != nil {
				t.Errorf("wireRuntime = %v, want nil", got)
			}
		})
	}
	t.Run("nil candidate entry is refused by the router, not a panic", func(t *testing.T) {
		if got := wireRuntime(stores, []llm.GenerateClient{nil}); got != nil {
			t.Errorf("wireRuntime = %v, want nil", got)
		}
	})
}

// [F1209-27] The startup log lists provider(model) only.
func TestDescribeRuntimeCandidates(t *testing.T) {
	got := describeRuntimeCandidates([]llm.GenerateClient{
		&fakeRuntimeCand{name: "openrouter", model: "a|b"},
		&fakeRuntimeCand{name: "groq", model: "g1"},
	})
	if want := "openrouter(a|b),groq(g1)"; strings.Join(got, ",") != want {
		t.Errorf("got %v, want %s", got, want)
	}
}
