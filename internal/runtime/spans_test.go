package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	"github.com/google/uuid"
)

// [F1223-43] A compile failure is practically unreachable through RunLoop
// (Assemble never fails), so the builder is driven directly.
func TestBuildSpans_CompileError(t *testing.T) {
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	finished := started.Add(time.Second)
	run := Run{
		ID: uuid.New(), Trigger: Trigger{Type: "user_intent", Ref: "r1"},
		Status: StatusFailed, FinishReason: FinishReasonContextCompilerUnavailable,
		StartedAt: started, ContextCompiledAt: finished, FinishedAt: &finished,
	}
	spans := buildSpans(RunParams{}, run, nil)
	if len(spans) != 3 {
		t.Fatalf("spans = %d, want 3", len(spans))
	}
	for i, want := range []trace.SpanType{trace.SpanTrigger, trace.SpanContextCompile, trace.SpanResult} {
		if spans[i].Type != want || spans[i].Sequence != i || spans[i].RunID != run.ID {
			t.Errorf("span %d = %s seq %d, want %s", i, spans[i].Type, spans[i].Sequence, want)
		}
	}
	if c := spans[1]; c.Metadata.Status != "error" || c.Summary != "context compile error" ||
		!c.StartedAt.Equal(started) || !c.FinishedAt.Equal(finished) {
		t.Errorf("context_compile span = %+v", c)
	}
	if spans[0].InputDigest != "" || spans[2].OutputDigest != "" {
		t.Errorf("empty text must give empty digests: %q %q", spans[0].InputDigest, spans[2].OutputDigest)
	}
}

// [F1223-44] A failed span write changes nothing the caller sees, leaves the
// run and turns written, and logs a WARN without any conversation text.
func TestRunner_SpanPersistFailure_StillReturnsResult(t *testing.T) {
	buf := captureSlog(t)
	st := &recStore{spanErr: errors.New("trace table gone")}
	r := NewRunner(usageTwoTurnCaller("SECRET-OUT"), LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	p := runnerParams()
	p.Objective = "SECRET-IN"
	run, err := r.Run(context.Background(), p)
	if err != nil || run.Status != StatusCompleted || run.FinalOutput != "SECRET-OUT-2" {
		t.Fatalf("err=%v status=%q out=%q, want completed with the model output", err, run.Status, run.FinalOutput)
	}
	if got := st.eventLog(); got != eventsTwoTurns {
		t.Errorf("write order = %q, want %s", got, eventsTwoTurns)
	}
	logs := buf.String()
	for _, want := range []string{"level=WARN", "persist spans failed", run.ID.String(), "count=5"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q: %q", want, logs)
		}
	}
	if strings.Contains(logs, "SECRET") {
		t.Errorf("log leaks answer or input text: %q", logs)
	}
}
