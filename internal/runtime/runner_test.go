package runtime

import (
	"context"
	"errors"
	"testing"
	"time"
)

// [F1209-17]
func TestRunner_Skeleton_DelegatesToRunLoop(t *testing.T) {
	validParams := RunParams{
		Trigger:   Trigger{Type: "user_intent", Ref: "r1"},
		Principal: Principal{Kind: "user", ID: "u1"},
		Budget:    Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
	}
	t.Run("happy path returns RunLoop result", func(t *testing.T) {
		caller := &countingCaller{t: t, resp: GenerateResponse{Output: "hello", FinishReason: "stop"}}
		r := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, nil)
		run, err := r.Run(context.Background(), validParams)
		if err != nil {
			t.Fatalf("Run err = %v", err)
		}
		if caller.calls != 1 || run.FinalOutput != "hello" || run.Status != StatusCompleted || run.ID.String() == "" || len(run.Turns) != 1 {
			t.Fatalf("not RunLoop's result: calls=%d run=%+v", caller.calls, run)
		}
	})
	t.Run("invalid budget error passes through", func(t *testing.T) {
		caller := &countingCaller{t: t}
		r := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, nil)
		run, err := r.Run(context.Background(), RunParams{})
		if !errors.Is(err, ErrInvalidBudget) || caller.calls != 0 || run.ID.String() != (Run{}).ID.String() {
			t.Fatalf("err=%v calls=%d run=%+v", err, caller.calls, run)
		}
	})
	t.Run("model error fails the run", func(t *testing.T) {
		caller := &countingCaller{t: t, err: errors.New("boom")}
		r := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, nil)
		run, _ := r.Run(context.Background(), validParams)
		if run.Status == StatusCompleted || caller.calls == 0 {
			t.Fatalf("want failed run after model error, got %+v calls=%d", run, caller.calls)
		}
	})
}

// [F1209-16]
func TestRuntimeContract_HistoryTypesAndConstants(t *testing.T) {
	msg := ChatMessage{Role: "user", Content: "hi"}
	p := RunParams{History: []ChatMessage{msg}}
	req := GenerateRequest{History: []ChatMessage{msg}, RemainingCostMicroUSD: 42}
	resp := GenerateResponse{CostMicroUSD: 7, Provider: "groq", Model: "m", InputTokens: 3, OutputTokens: 4}
	if p.History[0] != msg || req.History[0].Role != "user" || req.RemainingCostMicroUSD != 42 {
		t.Fatalf("history fields do not round-trip: %+v %+v", p, req)
	}
	if resp.CostMicroUSD != 7 || resp.Provider != "groq" || resp.Model != "m" || resp.InputTokens != 3 || resp.OutputTokens != 4 {
		t.Fatalf("response fields do not round-trip: %+v", resp)
	}
	if MaxHistoryMessages != 10 || MaxHistoryMessageRunes != 2000 || MaxHistoryTotalRunes != 8000 {
		t.Fatalf("limits = %d/%d/%d, want 10/2000/8000", MaxHistoryMessages, MaxHistoryMessageRunes, MaxHistoryTotalRunes)
	}
	if ErrInvalidHistory.Error() != "runtime: invalid history" {
		t.Fatalf("ErrInvalidHistory = %q", ErrInvalidHistory.Error())
	}
}
