package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/trace"
	"github.com/google/uuid"
)

// recordStore keeps what RecordRun wrote. The writes it does not override panic.
type recordStore struct {
	StoreIface
	persistErr error
	runs       []Run
	spans      []trace.Span
	spanCalls  int
}

func (s *recordStore) PersistRun(ctx context.Context, r Run) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.persistErr != nil {
		return s.persistErr
	}
	s.runs = append(s.runs, r)
	return nil
}

func (s *recordStore) InsertSpans(ctx context.Context, spans []trace.Span) error {
	s.spanCalls++
	if err := ctx.Err(); err != nil {
		return err
	}
	s.spans = append(s.spans, spans...)
	return nil
}

// recordFixture is a failed run with three calls, the second one failed, and
// two capabilities after the first.
func recordFixture() (Run, []RecordedCall) {
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	call := func(code string, in, out int, cost int64) RecordedCall {
		return RecordedCall{
			StartedAt: at, FinishedAt: at.Add(time.Second), ErrorCode: code,
			Provider: "claude", Model: "claude-haiku-5-5", InputTokens: in, OutputTokens: out, CostMicroUSD: cost,
		}
	}
	outcome := CapabilityRecord{Turn: 1, Outcome: capability.Outcome{
		Capability: "propose_knowledge", Status: capability.StatusExecuted, StartedAt: at, FinishedAt: at,
	}}
	finished := at.Add(time.Minute)
	run := Run{
		ID: uuid.New(), Status: StatusFailed, StartedAt: at, FinishedAt: &finished,
		FinishReason: FinishReasonMaxCost, ErrorCode: string(FinishReasonMaxCost),
		Capabilities: []CapabilityRecord{outcome, outcome},
	}
	return run, []RecordedCall{call("", 11, 12, 13), call(errorCodeModel, 21, 22, 23), call("", 31, 32, 33)}
}

func checkSpanOrder(t *testing.T, spans []trace.Span, runID uuid.UUID) {
	t.Helper()
	want := []trace.SpanType{
		trace.SpanTrigger, trace.SpanModelCall, trace.SpanCapability, trace.SpanCapability,
		trace.SpanModelCall, trace.SpanModelCall, trace.SpanResult,
	}
	if len(spans) != len(want) {
		t.Fatalf("got %d spans, want %d", len(spans), len(want))
	}
	for i, s := range spans {
		if s.Type != want[i] || s.Sequence != i || s.RunID != runID {
			t.Errorf("span %d = %s seq %d, want %s", i, s.Type, s.Sequence, want[i])
		}
	}
}

func checkCallSpans(t *testing.T, spans []trace.Span, calls []RecordedCall) {
	t.Helper()
	for i, at := range []int{1, 4, 5} {
		m, c := spans[at].Metadata, calls[i]
		got := RecordedCall{
			StartedAt: spans[at].StartedAt, FinishedAt: spans[at].FinishedAt, ErrorCode: m.ErrorCode,
			Provider: m.Provider, Model: m.Model, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
			CostMicroUSD: m.CostMicroUSD,
		}
		if got != c || m.Turn != i+1 {
			t.Errorf("model_call %d = %+v turn %d, want %+v", i+1, got, m.Turn, c)
		}
	}
}

// TestRecordRun_SpansPerCall covers [F1224-598].
func TestRecordRun_SpansPerCall(t *testing.T) {
	run, calls := recordFixture()
	store := &recordStore{}
	if err := RecordRun(context.Background(), store, run, calls); err != nil {
		t.Fatalf("RecordRun: %v", err)
	}
	if len(store.runs) != 1 || store.runs[0].ID != run.ID {
		t.Fatalf("runs = %+v, want the one run", store.runs)
	}
	checkSpanOrder(t, store.spans, run.ID)
	checkCallSpans(t, store.spans, calls)
	if m := store.spans[4].Metadata; m.FinishReason != "" || m.Status != spanStatusError {
		t.Errorf("failed call = finish %q status %q, want no finish reason", m.FinishReason, m.Status)
	}
	if m := store.spans[1].Metadata; m.Status != spanStatusOK {
		t.Errorf("successful call status = %q", m.Status)
	}
	if m := store.spans[6].Metadata; m.ErrorCode != run.ErrorCode {
		t.Errorf("result code = %q, want the run's", m.ErrorCode)
	}
	t.Run("persist failure writes no spans", checkPersistFailure)
	t.Run("cancelled context still writes", checkCancelledContext)
}

func checkPersistFailure(t *testing.T) {
	run, calls := recordFixture()
	boom := errors.New("boom")
	store := &recordStore{persistErr: boom}
	if err := RecordRun(context.Background(), store, run, calls); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if store.spanCalls != 0 {
		t.Errorf("InsertSpans called %d times, want 0", store.spanCalls)
	}
}

func checkCancelledContext(t *testing.T) {
	run, calls := recordFixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := &recordStore{}
	if err := RecordRun(ctx, store, run, calls); err != nil {
		t.Fatalf("RecordRun: %v", err)
	}
	if len(store.runs) != 1 || len(store.spans) == 0 {
		t.Errorf("runs %d spans %d, want both written", len(store.runs), len(store.spans))
	}
}
