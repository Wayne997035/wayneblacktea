package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
)

// countingCaller counts Generate calls. If failAfter > 0 it calls t.Fatalf once
// calls exceeds it, so a broken budget check fails loudly instead of hanging.
type countingCaller struct {
	t         *testing.T
	resp      GenerateResponse
	err       error
	failAfter int
	calls     int
}

func (c *countingCaller) Generate(_ context.Context, _ GenerateRequest) (GenerateResponse, error) {
	c.calls++
	if c.failAfter > 0 && c.calls > c.failAfter {
		c.t.Fatalf("Generate called %d times, over the guard of %d: budget check did not stop the loop", c.calls, c.failAfter)
	}
	return c.resp, c.err
}

// F1124-30
func TestRuntimeLoop_InteractiveRun_HappyPath(t *testing.T) {
	caller := fixedResponseModelCaller{Response: GenerateResponse{Output: "hello", FinishReason: "stop", HadCapabilityWrite: true}}
	p := RunParams{
		Trigger:   Trigger{Type: "user_intent", Ref: "r1"},
		Principal: Principal{Kind: "user", ID: "u1"},
		Budget:    Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
	}
	run, err := RunLoop(context.Background(), caller, p, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if err != nil {
		t.Fatalf("RunLoop err = %v, want nil", err)
	}
	if run.Status != StatusCompleted {
		t.Errorf("Status = %q, want %q", run.Status, StatusCompleted)
	}
	if run.FinalOutput != "hello" {
		t.Errorf("FinalOutput = %q, want %q", run.FinalOutput, "hello")
	}
	if len(run.Turns) != 1 {
		t.Fatalf("len(Turns) = %d, want 1", len(run.Turns))
	}
	if run.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want stop", run.FinishReason)
	}
	if !run.HadCapabilityWrite {
		t.Error("HadCapabilityWrite = false, want true (OR of turns)")
	}
	if run.ContextDigest == "" || run.Turns[0].RunID != run.ID || run.Turns[0].Sequence != 1 || run.FinishedAt == nil {
		t.Errorf("run/turn bookkeeping not filled: %+v", run)
	}
}

// F1124-30 (error path: model failure)
func TestRuntimeLoop_ModelError_FailsRun(t *testing.T) {
	boom := errors.New("boom")
	caller := &countingCaller{t: t, err: boom}
	run, err := RunLoop(context.Background(), caller, RunParams{Budget: NewInteractiveBudget()},
		LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapping boom", err)
	}
	if run.Status != StatusFailed || run.ErrorCode != errorCodeModel || len(run.Turns) != 0 {
		t.Errorf("run = %+v, want failed/model_error/0 turns", run)
	}
	if errors.Is(err, ErrBudgetExceeded) || errors.Is(err, ErrInvalidBudget) {
		t.Errorf("model error misclassified as budget error: %v", err)
	}
}

// F1124-31
func TestRuntimeLoop_MaxTurnsExceeded_FinishReasonSet(t *testing.T) {
	const maxTurns = 2
	caller := &countingCaller{t: t, resp: GenerateResponse{FinishReason: ""}, failAfter: maxTurns + 3}
	p := RunParams{Budget: Budget{MaxTurns: maxTurns, MaxDuration: 120 * time.Second}}
	run, err := RunLoop(context.Background(), caller, p, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err = %v, want ErrBudgetExceeded", err)
	}
	if errors.Is(err, ErrInvalidBudget) {
		t.Errorf("err must not be ErrInvalidBudget: %v", err)
	}
	if run.Status != StatusFailed {
		t.Errorf("Status = %q, want %q", run.Status, StatusFailed)
	}
	if run.FinishReason != FinishReasonMaxTurns {
		t.Errorf("FinishReason = %q, want %q", run.FinishReason, FinishReasonMaxTurns)
	}
	if len(run.Turns) != maxTurns {
		t.Errorf("len(Turns) = %d, want exactly %d", len(run.Turns), maxTurns)
	}
	if caller.calls != maxTurns {
		t.Errorf("Generate calls = %d, want exactly %d", caller.calls, maxTurns)
	}
}

// F1124-32
func TestRuntimeLoop_ZeroBudget_RejectedFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		budget Budget
	}{
		{"zero value", Budget{}},
		{"MaxTurns zero", Budget{MaxTurns: 0, MaxDuration: 120 * time.Second}},
		{"MaxTurns negative", Budget{MaxTurns: -1, MaxDuration: 120 * time.Second}},
		{"MaxDuration zero", Budget{MaxTurns: 12, MaxDuration: 0}},
		{"MaxDuration negative", Budget{MaxTurns: 12, MaxDuration: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Returns "stop" so that, if the check were removed, the loop
			// would run exactly one turn and calls==1 would turn this red.
			caller := &countingCaller{t: t, resp: GenerateResponse{Output: "x", FinishReason: "stop"}, failAfter: 5}
			run, err := RunLoop(context.Background(), caller, RunParams{Budget: tc.budget}, LoopOptions{ContextAssembler: newFakeAssembler(t)})
			if !errors.Is(err, ErrInvalidBudget) {
				t.Errorf("err = %v, want ErrInvalidBudget", err)
			}
			if errors.Is(err, ErrBudgetExceeded) {
				t.Errorf("zero budget misclassified as ErrBudgetExceeded: %v", err)
			}
			if caller.calls != 0 {
				t.Errorf("Generate calls = %d, want 0", caller.calls)
			}
			if len(run.Turns) != 0 || run.ID.String() != "00000000-0000-0000-0000-000000000000" || run.Status != "" {
				t.Errorf("run = %+v, want zero value", run)
			}
		})
	}
}

// F1124-32 (positive control: cost=0 and tool-calls<=0 are not rejected)
func TestRuntimeLoop_InteractiveBudget_Accepted(t *testing.T) {
	budgets := map[string]Budget{
		"interactive defaults":  NewInteractiveBudget(),
		"tool calls unset":      {MaxTurns: 12, MaxDuration: time.Second, MaxToolCalls: 0},
		"cost unset explicitly": {MaxTurns: 1, MaxDuration: time.Second, MaxCostMicroUSD: 0},
	}
	for name, b := range budgets {
		t.Run(name, func(t *testing.T) {
			caller := &countingCaller{t: t, resp: GenerateResponse{Output: "ok", FinishReason: "stop"}, failAfter: 5}
			run, err := RunLoop(context.Background(), caller, RunParams{Budget: b}, LoopOptions{ContextAssembler: newFakeAssembler(t)})
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if run.Status != StatusCompleted || caller.calls != 1 {
				t.Errorf("Status=%q calls=%d, want completed/1", run.Status, caller.calls)
			}
		})
	}
	if b := NewInteractiveBudget(); b.MaxCostMicroUSD != 0 || b.MaxToolCalls != 20 {
		t.Errorf("NewInteractiveBudget = %+v, want cost 0 and tool calls 20", b)
	}
}

// blockUntilDone is a ModelCaller body that blocks until ctx is done and
// returns ctx.Err(). It carries a 2s fuse so a ctx that was never wired through
// fails with a message instead of hanging until the go test timeout.
func blockUntilDone(t *testing.T, ctx context.Context) error {
	t.Helper()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Second):
		t.Fatalf("Generate still blocked after 2s: ctx passed to the model was never cancelled or timed out")
		return nil
	}
}

// funcCaller adapts a function to ModelCaller and counts calls.
type funcCaller struct {
	calls int
	fn    func(ctx context.Context, call int, req GenerateRequest) (GenerateResponse, error)
}

func (f *funcCaller) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	f.calls++
	return f.fn(ctx, f.calls, req)
}

// F1127-10
func TestRuntimeLoop_ContextCancelled_StopsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(20*time.Millisecond, cancel)
	caller := &funcCaller{fn: func(c context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		return GenerateResponse{}, blockUntilDone(t, c)
	}}
	start := time.Now()
	run, err := RunLoop(ctx, caller, RunParams{Budget: NewInteractiveBudget()}, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RunLoop took %s after cancel, want < 1s", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want wrapping context.Canceled", err)
	}
	if errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("cancel misclassified as budget error: %v", err)
	}
	if run.Status != StatusCancelled || run.FinishReason != FinishReasonCancelled || run.ErrorCode != "" {
		t.Errorf("run = status %q reason %q code %q, want cancelled/cancelled/empty", run.Status, run.FinishReason, run.ErrorCode)
	}
	if run.FinishedAt == nil {
		t.Error("FinishedAt not set on cancelled run")
	}
}

// F1127-10 (the per-turn start check: a stub that ignores ctx never sees the cancel)
func TestRuntimeLoop_ContextPreCancelled_NoGenerateCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	caller := &countingCaller{t: t, resp: GenerateResponse{Output: "x", FinishReason: ""}, failAfter: 5}
	run, err := RunLoop(ctx, caller, RunParams{Budget: NewInteractiveBudget()}, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if caller.calls != 0 {
		t.Errorf("Generate calls = %d, want 0", caller.calls)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want wrapping context.Canceled", err)
	}
	if run.Status != StatusCancelled || run.FinishReason != FinishReasonCancelled || run.ErrorCode != "" {
		t.Errorf("run = status %q reason %q code %q, want cancelled/cancelled/empty", run.Status, run.FinishReason, run.ErrorCode)
	}
}

// F1127-10 (turn-start order: when the caller cancelled and the budget is also
// used up, the run is reported as cancelled, not as a budget failure)
func TestRuntimeLoop_CancelBeatsBudgetAtTurnStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// MaxTurns 1: turn 2 starts with the turn budget exceeded and ctx cancelled.
	caller := &funcCaller{fn: func(_ context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		cancel()
		return GenerateResponse{Output: "x"}, nil
	}}
	p := RunParams{Budget: Budget{MaxTurns: 1, MaxDuration: 120 * time.Second}}
	run, err := RunLoop(ctx, caller, p, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if caller.calls != 1 {
		t.Errorf("Generate calls = %d, want 1", caller.calls)
	}
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err = %v, want context.Canceled and not ErrBudgetExceeded", err)
	}
	if run.Status != StatusCancelled || run.FinishReason != FinishReasonCancelled || run.ErrorCode != "" {
		t.Errorf("run = status %q reason %q code %q, want cancelled/cancelled/empty", run.Status, run.FinishReason, run.ErrorCode)
	}
	if len(run.Turns) != 1 {
		t.Errorf("len(Turns) = %d, want 1 (the completed first turn is kept)", len(run.Turns))
	}
}

// F1127-12 (a negative ProviderCallDeadline falls back to the default instead
// of expiring every model call before it starts)
func TestRuntimeLoop_NegativeProviderCallDeadline_UsesDefault(t *testing.T) {
	caller := &funcCaller{fn: func(c context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		if err := c.Err(); err != nil {
			return GenerateResponse{}, err
		}
		if dl, ok := c.Deadline(); !ok {
			t.Error("Generate ctx has no deadline")
		} else if rem := time.Until(dl); rem < DefaultProviderCallDeadline-5*time.Second {
			t.Errorf("Generate ctx deadline in %s, want about %s", rem, DefaultProviderCallDeadline)
		}
		return GenerateResponse{Output: "ok", FinishReason: "stop"}, nil
	}}
	opts := LoopOptions{ProviderCallDeadline: -time.Second, ContextAssembler: newFakeAssembler(t)}
	run, err := RunLoop(context.Background(), caller, RunParams{Budget: NewInteractiveBudget()}, opts)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if run.Status != StatusCompleted {
		t.Errorf("Status = %q, want %q", run.Status, StatusCompleted)
	}
}

// F1127-11
func TestRuntimeLoop_DuplicateCallGuard_BreaksPingPong(t *testing.T) {
	cases := []struct {
		name      string
		opts      LoopOptions
		outputs   []string // cycled
		wantTurns int
		wantDup   bool
	}{
		{"threshold 3 identical", LoopOptions{DuplicateCallThreshold: 3, ContextAssembler: newFakeAssembler(t)}, []string{"same text"}, 3, true},
		{
			"zero threshold uses default 3",
			LoopOptions{ContextAssembler: newFakeAssembler(t)},
			[]string{"same text"},
			DefaultDuplicateCallThreshold, true,
		},
		{
			"negative threshold uses default",
			LoopOptions{DuplicateCallThreshold: -1, ContextAssembler: newFakeAssembler(t)},
			[]string{"same text"},
			DefaultDuplicateCallThreshold, true,
		},
		{"threshold 2", LoopOptions{DuplicateCallThreshold: 2, ContextAssembler: newFakeAssembler(t)}, []string{"same text"}, 2, true},
		{
			"alternating outputs never trip",
			LoopOptions{DuplicateCallThreshold: 2, ContextAssembler: newFakeAssembler(t)},
			[]string{"a", "b"},
			12, false,
		},
		{
			"streak broken then restarted",
			LoopOptions{DuplicateCallThreshold: 3, ContextAssembler: newFakeAssembler(t)},
			[]string{"a", "a", "b", "b", "b"},
			5, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &funcCaller{fn: func(_ context.Context, call int, _ GenerateRequest) (GenerateResponse, error) {
				if call > 12 {
					t.Fatalf("Generate called %d times, over the MaxTurns of 12", call)
				}
				return GenerateResponse{Output: tc.outputs[(call-1)%len(tc.outputs)]}, nil
			}}
			p := RunParams{Budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second}}
			run, err := RunLoop(context.Background(), caller, p, tc.opts)
			if err == nil {
				t.Fatal("err = nil, want a guard or budget error")
			}
			if len(run.Turns) != tc.wantTurns {
				t.Errorf("len(Turns) = %d, want %d", len(run.Turns), tc.wantTurns)
			}
			if run.Status != StatusFailed || run.ErrorCode != "" {
				t.Errorf("Status=%q ErrorCode=%q, want failed/empty", run.Status, run.ErrorCode)
			}
			if tc.wantDup {
				if !errors.Is(err, ErrDuplicateCallGuard) || errors.Is(err, ErrBudgetExceeded) {
					t.Errorf("err = %v, want ErrDuplicateCallGuard and not ErrBudgetExceeded", err)
				}
				if run.FinishReason != FinishReasonDuplicateCallGuard {
					t.Errorf("FinishReason = %q, want %q", run.FinishReason, FinishReasonDuplicateCallGuard)
				}
			} else {
				if errors.Is(err, ErrDuplicateCallGuard) || !errors.Is(err, ErrBudgetExceeded) {
					t.Errorf("err = %v, want ErrBudgetExceeded and not ErrDuplicateCallGuard", err)
				}
				if run.FinishReason != FinishReasonMaxTurns {
					t.Errorf("FinishReason = %q, want %q", run.FinishReason, FinishReasonMaxTurns)
				}
			}
		})
	}
}

// F1127-12 (also the R1-01 classification contrast: call deadline vs run deadline)
func TestRuntimeLoop_ProviderDeadlineExceeded_FinishReasonSet(t *testing.T) {
	caller := &funcCaller{fn: func(c context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		return GenerateResponse{}, blockUntilDone(t, c)
	}}
	p := RunParams{Budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second}}
	start := time.Now()
	run, err := RunLoop(context.Background(), caller, p,
		LoopOptions{ProviderCallDeadline: 20 * time.Millisecond, ContextAssembler: newFakeAssembler(t)})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RunLoop took %s, want < 1s", elapsed)
	}
	if run.FinishReason != FinishReasonProviderDeadlineExceeded {
		t.Errorf("FinishReason = %q, want %q (not %q)", run.FinishReason, FinishReasonProviderDeadlineExceeded, FinishReasonMaxDuration)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want wrapping context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("per-call timeout misclassified as run budget error: %v", err)
	}
	if run.Status != StatusFailed || run.ErrorCode != "" {
		t.Errorf("Status=%q ErrorCode=%q, want failed/empty", run.Status, run.ErrorCode)
	}
}

// F1127-13
func TestRuntimeLoop_NoRawChainOfThoughtPersisted(t *testing.T) {
	const sentinel = "<<SENTINEL>> internal scratch reasoning"
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	caller := &funcCaller{fn: func(_ context.Context, call int, req GenerateRequest) (GenerateResponse, error) {
		if call == 2 {
			prior, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			if strings.Contains(string(prior), "SENTINEL") {
				t.Errorf("RawReasoning forwarded to the model in the next request: %s", prior)
			}
			return GenerateResponse{Output: "final answer", FinishReason: "stop", RawReasoning: sentinel}, nil
		}
		return GenerateResponse{Output: "thinking", RawReasoning: sentinel}, nil
	}}
	run, err := RunLoop(context.Background(), caller, RunParams{Budget: NewInteractiveBudget()},
		LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if err != nil {
		t.Fatalf("RunLoop err = %v", err)
	}
	if run.FinalOutput != "final answer" {
		t.Errorf("FinalOutput = %q, want %q", run.FinalOutput, "final answer")
	}
	blob, err := json.Marshal(run)
	if err != nil {
		t.Fatalf("marshal run: %v", err)
	}
	if strings.Contains(string(blob), "SENTINEL") {
		t.Errorf("raw reasoning leaked into the marshaled Run: %s", blob)
	}
	if strings.Contains(logs.String(), "SENTINEL") {
		t.Errorf("raw reasoning leaked into slog output: %s", logs.String())
	}
}

// F1127-14 (R1-01: run MaxDuration interrupts a blocked Generate)
func TestRuntimeLoop_BlockingCaller_StopsAtMaxDuration(t *testing.T) {
	caller := &funcCaller{fn: func(c context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		return GenerateResponse{}, blockUntilDone(t, c)
	}}
	p := RunParams{Budget: Budget{MaxTurns: 12, MaxDuration: 50 * time.Millisecond}}
	start := time.Now()
	run, err := RunLoop(context.Background(), caller, p, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RunLoop took %s, want < 1s", elapsed)
	}
	if run.Status != StatusFailed || run.FinishReason != FinishReasonMaxDuration || run.ErrorCode != "" {
		t.Errorf("run = status %q reason %q code %q, want failed/%s/empty", run.Status, run.FinishReason, run.ErrorCode, FinishReasonMaxDuration)
	}
	if !errors.Is(err, ErrBudgetExceeded) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want wrapping both ErrBudgetExceeded and context.DeadlineExceeded", err)
	}
	if len(run.Turns) != 0 {
		t.Errorf("len(Turns) = %d, want 0", len(run.Turns))
	}
}

// F1127-15 (cancel and run timeout both true: cancel must win. The cancel is
// issued from inside Generate after runCtx expired, so a pre-cancelled ctx,
// which the per-turn start check would catch, is not what is being tested.)
func TestRuntimeLoop_CancelBeatsMaxDuration(t *testing.T) {
	origCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	caller := &funcCaller{fn: func(c context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		select {
		case <-c.Done(): // runCtx's MaxDuration expired
		case <-time.After(2 * time.Second):
			t.Fatalf("Generate still blocked after 2s: MaxDuration never reached the model ctx")
		}
		cancel()
		return GenerateResponse{}, c.Err()
	}}
	p := RunParams{Budget: Budget{MaxTurns: 12, MaxDuration: 50 * time.Millisecond}}
	run, err := RunLoop(origCtx, caller, p, LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if run.Status != StatusCancelled || run.FinishReason != FinishReasonCancelled || run.ErrorCode != "" {
		t.Errorf("run = status %q reason %q code %q, want cancelled/cancelled/empty", run.Status, run.FinishReason, run.ErrorCode)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want wrapping context.Canceled", err)
	}
	if errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("cancel misclassified as run timeout: %v", err)
	}
}

// F1127-16
func TestRuntimeLoop_PositiveCostBudget_RejectedFailClosed(t *testing.T) {
	cases := []struct {
		name string
		cost int64
	}{
		{"one micro-USD", 1},
		{"large", 5_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Returns "stop" so that, if the check were removed, the loop
			// would run exactly one turn and calls==1 would turn this red.
			caller := &countingCaller{t: t, resp: GenerateResponse{Output: "x", FinishReason: "stop"}, failAfter: 5}
			b := Budget{MaxTurns: 12, MaxDuration: 120 * time.Second, MaxCostMicroUSD: tc.cost}
			run, err := RunLoop(context.Background(), caller, RunParams{Budget: b}, LoopOptions{ContextAssembler: newFakeAssembler(t)})
			if !errors.Is(err, ErrCostBudgetUnsupported) {
				t.Fatalf("err = %v, want ErrCostBudgetUnsupported", err)
			}
			if errors.Is(err, ErrBudgetExceeded) || errors.Is(err, ErrInvalidBudget) {
				t.Errorf("cost rejection misclassified: %v", err)
			}
			if caller.calls != 0 {
				t.Errorf("Generate calls = %d, want 0", caller.calls)
			}
			if len(run.Turns) != 0 || run.ID.String() != "00000000-0000-0000-0000-000000000000" || run.Status != "" {
				t.Errorf("run = %+v, want zero value", run)
			}
		})
	}
}

// workSessionSpy embeds worksession.StoreIface and overrides only GetActive.
// The other eleven methods are left nil on purpose: if the loop ever called one,
// the nil interface would panic and the test would go red.
type workSessionSpy struct {
	worksession.StoreIface
	calls     int
	gotWS     uuid.UUID
	gotRepo   string
	gotCtxErr error
	res       *worksession.ActiveSessionResult
	err       error
}

func (s *workSessionSpy) GetActive(ctx context.Context, workspaceID uuid.UUID, repoName string) (*worksession.ActiveSessionResult, error) {
	s.calls++
	s.gotWS, s.gotRepo, s.gotCtxErr = workspaceID, repoName, ctx.Err()
	return s.res, s.err
}

func activeSessionResult(id uuid.UUID) *worksession.ActiveSessionResult {
	return &worksession.ActiveSessionResult{Active: true, Session: &worksession.Session{ID: id}}
}

// F1127-40 (truth table from the 3f spec: each row flips one input)
func TestShouldAttachWorkSession_TruthTable(t *testing.T) {
	cases := []struct {
		name   string
		write  bool
		active *worksession.ActiveSessionResult
		want   bool
	}{
		{"write and active session", true, &worksession.ActiveSessionResult{Active: true}, true},
		{"no write but active session", false, &worksession.ActiveSessionResult{Active: true}, false},
		{"write but inactive result", true, &worksession.ActiveSessionResult{Active: false}, false},
		{"write but nil result", true, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldAttachWorkSession(tc.write, tc.active); got != tc.want {
				t.Errorf("shouldAttachWorkSession(%v, %+v) = %v, want %v", tc.write, tc.active, got, tc.want)
			}
		})
	}
}

// F1127-41 (g3:343 happy path plus the argument the lookup must receive)
func TestRuntimeLoop_AttachesRelevantWorkSession(t *testing.T) {
	wsID, sessionID := uuid.New(), uuid.New()
	cases := []struct {
		name        string
		workspaceID *uuid.UUID
		wantWS      uuid.UUID
	}{
		{"workspace set", &wsID, wsID},
		{"workspace nil is uuid.Nil", nil, uuid.Nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &workSessionSpy{res: activeSessionResult(sessionID)}
			caller := fixedResponseModelCaller{Response: GenerateResponse{Output: "done", FinishReason: "stop", HadCapabilityWrite: true}}
			p := RunParams{WorkspaceID: tc.workspaceID, RepoName: "wayneblacktea", Budget: NewInteractiveBudget()}
			run, err := RunLoop(context.Background(), caller, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if run.WorkSessionID == nil || *run.WorkSessionID != sessionID {
				t.Fatalf("WorkSessionID = %v, want %s", run.WorkSessionID, sessionID)
			}
			if spy.calls != 1 || spy.gotWS != tc.wantWS || spy.gotRepo != "wayneblacktea" {
				t.Errorf("GetActive calls=%d ws=%s repo=%q, want 1/%s/wayneblacktea", spy.calls, spy.gotWS, spy.gotRepo, tc.wantWS)
			}
		})
	}
}

// F1127-42 (g3:344: an active session alone is not enough; plus an active
// result that carries no Session row must not panic)
func TestRuntimeLoop_DoesNotAttachIrrelevantWorkSession(t *testing.T) {
	cases := []struct {
		name  string
		write bool
		res   *worksession.ActiveSessionResult
	}{
		{"pure Q&A with active session", false, activeSessionResult(uuid.New())},
		{"write but active result has nil Session", true, &worksession.ActiveSessionResult{Active: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &workSessionSpy{res: tc.res}
			caller := fixedResponseModelCaller{Response: GenerateResponse{Output: "x", FinishReason: "stop", HadCapabilityWrite: tc.write}}
			p := RunParams{RepoName: "wayneblacktea", Budget: NewInteractiveBudget()}
			run, err := RunLoop(context.Background(), caller, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if run.WorkSessionID != nil {
				t.Errorf("WorkSessionID = %v, want nil", run.WorkSessionID)
			}
		})
	}
}

// F1127-43 (spec exception: the budget-exceeded run wrote on turn 1, so it
// still gets the session)
func TestRuntimeLoop_AttachesWorkSession_EvenWhenBudgetExceeded(t *testing.T) {
	sessionID := uuid.New()
	spy := &workSessionSpy{res: activeSessionResult(sessionID)}
	caller := &countingCaller{t: t, resp: GenerateResponse{Output: "w", HadCapabilityWrite: true}, failAfter: 5}
	p := RunParams{RepoName: "wayneblacktea", Budget: Budget{MaxTurns: 1, MaxDuration: 120 * time.Second}}
	run, err := RunLoop(context.Background(), caller, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err = %v, want ErrBudgetExceeded", err)
	}
	if run.WorkSessionID == nil || *run.WorkSessionID != sessionID {
		t.Errorf("WorkSessionID = %v, want %s", run.WorkSessionID, sessionID)
	}
	if run.Status != StatusFailed || run.FinishReason != FinishReasonMaxTurns {
		t.Errorf("status %q reason %q, want failed/%q", run.Status, run.FinishReason, FinishReasonMaxTurns)
	}
}

// F1127-43 (every termination path that has a created Run attaches, and the
// attach does not change how that path ended)
func TestRuntimeLoop_AttachesWorkSession_OnEveryTerminalPath(t *testing.T) {
	writeTurn := GenerateResponse{Output: "wrote", HadCapabilityWrite: true}
	cases := []struct {
		name        string
		opts        LoopOptions
		budget      Budget
		fn          func(t *testing.T, cancel context.CancelFunc, ctx context.Context, call int) (GenerateResponse, error)
		wantStatus  Status
		wantReason  FinishReason
		wantErrIs   error
		wantErrCode string
		wantCtxErr  error // ctx.Err() the lookup must see
	}{
		{
			name:   "turn-start cancel",
			budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
			fn: func(_ *testing.T, cancel context.CancelFunc, _ context.Context, _ int) (GenerateResponse, error) {
				cancel()
				return writeTurn, nil
			},
			wantStatus: StatusCancelled, wantReason: FinishReasonCancelled, wantErrIs: context.Canceled,
			// PR217 R1-M1: the lookup keeps the caller's values but not its
			// cancellation, so even a store that honours ctx can attach.
			wantCtxErr: nil,
		},
		{
			name:   "model error",
			budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
			fn: func(_ *testing.T, _ context.CancelFunc, _ context.Context, call int) (GenerateResponse, error) {
				if call == 1 {
					return writeTurn, nil
				}
				return GenerateResponse{}, errors.New("boom")
			},
			wantStatus: StatusFailed, wantReason: "", wantErrCode: errorCodeModel,
		},
		{
			name:   "run MaxDuration",
			budget: Budget{MaxTurns: 12, MaxDuration: 50 * time.Millisecond},
			fn: func(t *testing.T, _ context.CancelFunc, ctx context.Context, call int) (GenerateResponse, error) {
				if call == 1 {
					return writeTurn, nil
				}
				return GenerateResponse{}, blockUntilDone(t, ctx)
			},
			wantStatus: StatusFailed, wantReason: FinishReasonMaxDuration, wantErrIs: ErrBudgetExceeded,
		},
		{
			name:   "single call deadline",
			opts:   LoopOptions{ProviderCallDeadline: 20 * time.Millisecond, ContextAssembler: newFakeAssembler(t)},
			budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
			fn: func(t *testing.T, _ context.CancelFunc, ctx context.Context, call int) (GenerateResponse, error) {
				if call == 1 {
					return writeTurn, nil
				}
				return GenerateResponse{}, blockUntilDone(t, ctx)
			},
			wantStatus: StatusFailed, wantReason: FinishReasonProviderDeadlineExceeded, wantErrIs: context.DeadlineExceeded,
		},
		{
			name:   "duplicate call guard",
			opts:   LoopOptions{DuplicateCallThreshold: 3, ContextAssembler: newFakeAssembler(t)},
			budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
			fn: func(_ *testing.T, _ context.CancelFunc, _ context.Context, call int) (GenerateResponse, error) {
				return GenerateResponse{Output: "same", HadCapabilityWrite: call == 1}, nil
			},
			wantStatus: StatusFailed, wantReason: FinishReasonDuplicateCallGuard, wantErrIs: ErrDuplicateCallGuard,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessionID := uuid.New()
			spy := &workSessionSpy{res: activeSessionResult(sessionID)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			caller := &funcCaller{fn: func(c context.Context, call int, _ GenerateRequest) (GenerateResponse, error) {
				return tc.fn(t, cancel, c, call)
			}}
			tc.opts.WorkSessionStore = spy
			tc.opts.ContextAssembler = newFakeAssembler(t)
			run, err := RunLoop(ctx, caller, RunParams{RepoName: "wayneblacktea", Budget: tc.budget}, tc.opts)
			if err == nil {
				t.Fatal("err = nil, want the path's own termination error")
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Errorf("err = %v, want wrapping %v", err, tc.wantErrIs)
			}
			if run.Status != tc.wantStatus || run.FinishReason != tc.wantReason || run.ErrorCode != tc.wantErrCode {
				t.Errorf("status %q reason %q code %q, want %q/%q/%q",
					run.Status, run.FinishReason, run.ErrorCode, tc.wantStatus, tc.wantReason, tc.wantErrCode)
			}
			if spy.calls != 1 {
				t.Fatalf("GetActive calls = %d, want 1", spy.calls)
			}
			if !errors.Is(spy.gotCtxErr, tc.wantCtxErr) { // errors.Is(nil, nil) is true
				t.Errorf("ctx.Err() seen by GetActive = %v, want %v (the caller's ctx, not the run ctx)", spy.gotCtxErr, tc.wantCtxErr)
			}
			if run.WorkSessionID == nil || *run.WorkSessionID != sessionID {
				t.Errorf("WorkSessionID = %v, want %s", run.WorkSessionID, sessionID)
			}
		})
	}
}

// F1127-52 / PR217 R1-M2: the digest is evidence of what the model saw, so a
// time-derived field alone changes it.
func TestDigestItems_IsEvidenceOfWhatTheModelSaw(t *testing.T) {
	item := contextpack.Item{
		Type: "decision", ID: uuid.New(), SourceTable: "decisions", Summary: "same summary",
		ProvenanceInfo: contextpack.ItemProvenance{SourceType: "decision", Reason: "retrieved from decisions"},
	}
	stale := item
	stale.ProvenanceInfo.Stale = true

	first, err := digestItems([]contextpack.Item{item})
	if err != nil {
		t.Fatalf("digestItems: %v", err)
	}
	again, err := digestItems([]contextpack.Item{item})
	if err != nil {
		t.Fatalf("digestItems: %v", err)
	}
	if first != again {
		t.Errorf("identical items: digests %q and %q differ", first, again)
	}
	got, err := digestItems([]contextpack.Item{stale})
	if err != nil {
		t.Fatalf("digestItems: %v", err)
	}
	if got == first {
		t.Errorf("digest %q ignores ProvenanceInfo.Stale; it must change when what the model sees changes", got)
	}
	if !strings.HasPrefix(first, "sha256:") || len(first) != len("sha256:")+64 {
		t.Errorf("digest %q, want \"sha256:\" + 64 hex", first)
	}
}

// ctxAwareWorkSessionSpy behaves like a real store: once its ctx has ended it
// returns ctx.Err() instead of a result.
type ctxAwareWorkSessionSpy struct {
	worksession.StoreIface
	gotCtxErr error
	res       *worksession.ActiveSessionResult
}

func (s *ctxAwareWorkSessionSpy) GetActive(ctx context.Context, _ uuid.UUID, _ string) (*worksession.ActiveSessionResult, error) {
	s.gotCtxErr = ctx.Err()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.res, nil
}

// F1127-43 / PR217 R1-M1: a caller-cancelled run that wrote still attaches
// against a store that honours ctx; attachLookupTimeout is the only bound.
func TestRuntimeLoop_CallerCancelled_StillAttachesWithCtxAwareStore(t *testing.T) {
	sessionID := uuid.New()
	spy := &ctxAwareWorkSessionSpy{res: activeSessionResult(sessionID)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	caller := &funcCaller{fn: func(_ context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		cancel()
		return GenerateResponse{Output: "wrote", HadCapabilityWrite: true}, nil
	}}
	p := RunParams{RepoName: "wayneblacktea", Budget: Budget{MaxTurns: 12, MaxDuration: 120 * time.Second}}
	run, err := RunLoop(ctx, caller, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if run.Status != StatusCancelled {
		t.Errorf("Status = %q, want %q", run.Status, StatusCancelled)
	}
	if spy.gotCtxErr != nil {
		t.Errorf("ctx.Err() seen by GetActive = %v, want nil (the lookup must not inherit the caller's cancellation)", spy.gotCtxErr)
	}
	if run.WorkSessionID == nil || *run.WorkSessionID != sessionID {
		t.Errorf("WorkSessionID = %v, want %s", run.WorkSessionID, sessionID)
	}
}

// F1127-44 (a failed lookup never fails the run or changes how it ended)
func TestRuntimeLoop_WorkSessionLookupError_DoesNotFailRun(t *testing.T) {
	cases := []struct {
		name string
		res  *worksession.ActiveSessionResult
		err  error
	}{
		{"ErrNotFound", nil, worksession.ErrNotFound},
		{"arbitrary error", nil, errors.New("db down")},
		{"result and error together: error wins", activeSessionResult(uuid.New()), errors.New("db down")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &workSessionSpy{res: tc.res, err: tc.err}
			caller := fixedResponseModelCaller{Response: GenerateResponse{Output: "ok", FinishReason: "stop", HadCapabilityWrite: true}}
			p := RunParams{RepoName: "wayneblacktea", Budget: NewInteractiveBudget()}
			run, err := RunLoop(context.Background(), caller, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if run.Status != StatusCompleted || run.FinishReason != "stop" {
				t.Errorf("status %q reason %q, want completed/stop", run.Status, run.FinishReason)
			}
			if run.WorkSessionID != nil {
				t.Errorf("WorkSessionID = %v, want nil", run.WorkSessionID)
			}
			if spy.calls != 1 {
				t.Errorf("GetActive calls = %d, want 1", spy.calls)
			}
		})
	}
}

// F1127-45 (no lookup without a repo, without a store, or on a start-up rejection)
func TestRuntimeLoop_NoRepoOrNoStore_SkipsWorkSessionLookup(t *testing.T) {
	write := fixedResponseModelCaller{Response: GenerateResponse{Output: "ok", FinishReason: "stop", HadCapabilityWrite: true}}
	t.Run("empty repo", func(t *testing.T) {
		spy := &workSessionSpy{res: activeSessionResult(uuid.New())}
		run, err := RunLoop(context.Background(), write, RunParams{Budget: NewInteractiveBudget()},
			LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
		if err != nil || run.WorkSessionID != nil || spy.calls != 0 {
			t.Errorf("err=%v WorkSessionID=%v calls=%d, want nil/nil/0", err, run.WorkSessionID, spy.calls)
		}
	})
	t.Run("nil store", func(t *testing.T) {
		run, err := RunLoop(context.Background(), write, RunParams{RepoName: "wayneblacktea", Budget: NewInteractiveBudget()},
			LoopOptions{ContextAssembler: newFakeAssembler(t)})
		if err != nil || run.WorkSessionID != nil {
			t.Errorf("err=%v WorkSessionID=%v, want nil/nil", err, run.WorkSessionID)
		}
	})
	t.Run("start-up rejection", func(t *testing.T) {
		spy := &workSessionSpy{res: activeSessionResult(uuid.New())}
		p := RunParams{RepoName: "wayneblacktea", Budget: Budget{MaxTurns: 0, MaxDuration: 120 * time.Second}}
		run, err := RunLoop(context.Background(), write, p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
		if !errors.Is(err, ErrInvalidBudget) {
			t.Fatalf("err = %v, want ErrInvalidBudget", err)
		}
		if spy.calls != 0 || run.WorkSessionID != nil {
			t.Errorf("calls=%d WorkSessionID=%v, want 0/nil", spy.calls, run.WorkSessionID)
		}
	})
}

// hangingWorkSessionSpy blocks in GetActive until its ctx ends (blockUntilDone
// carries the 2s fuse) and records how that ctx ended.
type hangingWorkSessionSpy struct {
	worksession.StoreIface
	t         *testing.T
	gotCtxErr error
}

func (s *hangingWorkSessionSpy) GetActive(ctx context.Context, _ uuid.UUID, _ string) (*worksession.ActiveSessionResult, error) {
	err := blockUntilDone(s.t, ctx)
	s.gotCtxErr = ctx.Err()
	return nil, err
}

// finishStop is the model's stop reason used by writeThenStop.
const finishStop FinishReason = "stop"

// writeThenStop is a caller whose single turn had a capability write and stops.
func writeThenStop() *funcCaller {
	return &funcCaller{fn: func(_ context.Context, _ int, _ GenerateRequest) (GenerateResponse, error) {
		return GenerateResponse{Output: "ok", FinishReason: finishStop, HadCapabilityWrite: true}, nil
	}}
}

// F1127-46 (a hung store cannot keep RunLoop from returning: the lookup runs
// after MaxDuration stops applying, so it needs its own bound)
func TestRuntimeLoop_WorkSessionLookupHangs_ReturnsWithinTimeout(t *testing.T) {
	prev := attachLookupTimeout
	attachLookupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { attachLookupTimeout = prev })

	spy := &hangingWorkSessionSpy{t: t}
	p := RunParams{Budget: NewInteractiveBudget(), RepoName: "wayneblacktea"}
	start := time.Now()
	run, err := RunLoop(context.Background(), writeThenStop(), p, LoopOptions{WorkSessionStore: spy, ContextAssembler: newFakeAssembler(t)})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RunLoop took %s with a hung store, want < 1s", elapsed)
	}
	if err != nil {
		t.Fatalf("err = %v, want nil (a failed lookup must not fail the run)", err)
	}
	if run.Status != StatusCompleted || run.FinishReason != finishStop || run.WorkSessionID != nil {
		t.Errorf("run = status %q reason %q ws %v, want completed/stop/nil", run.Status, run.FinishReason, run.WorkSessionID)
	}
	if !errors.Is(spy.gotCtxErr, context.DeadlineExceeded) {
		t.Errorf("store ctx ended with %v, want context.DeadlineExceeded", spy.gotCtxErr)
	}
}

// F1127-47 (a store error is logged at Warn so an unattached run is visible;
// ErrNotFound is the normal "no active session" answer and is not logged)
func TestRuntimeLoop_WorkSessionLookupError_LogsWarnExceptNotFound(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantLog bool
	}{
		{"store error is logged", errors.New("store down"), true},
		{"not found is not logged", worksession.ErrNotFound, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			p := RunParams{Budget: NewInteractiveBudget(), RepoName: "wayneblacktea"}
			run, err := RunLoop(context.Background(), writeThenStop(), p,
				LoopOptions{WorkSessionStore: &workSessionSpy{err: tc.err}, ContextAssembler: newFakeAssembler(t)})
			if err != nil || run.Status != StatusCompleted {
				t.Fatalf("err = %v status %q, want nil/completed", err, run.Status)
			}
			out := logs.String()
			if got := strings.Contains(out, "work session lookup failed"); got != tc.wantLog {
				t.Errorf("logged = %v, want %v; log output %q", got, tc.wantLog, out)
			}
			if tc.wantLog && !strings.Contains(out, "level=WARN") {
				t.Errorf("lookup failure not logged at WARN: %q", out)
			}
		})
	}
}

// proceduralScore returns the Score of the procedural item of a pack.
func proceduralScore(t *testing.T, pack *contextpack.Pack) float64 {
	t.Helper()
	for _, it := range pack.Items {
		if it.Type == contextpack.TypeProcedure {
			return it.Score
		}
	}
	t.Fatalf("pack has no procedural item: %+v", pack.Items)
	return 0
}

const contextCompileMaxDuration = 3 * time.Second

// contextCompileParams is the RunParams of the F1127-52 happy case; every
// field the context compile must forward is set.
func contextCompileParams(projectID, taskID *uuid.UUID, files []string) RunParams {
	return RunParams{
		Trigger:      Trigger{Type: "user_intent", Ref: "r1"},
		Principal:    Principal{Kind: "user", ID: "u1"},
		Budget:       Budget{MaxTurns: 5, MaxDuration: contextCompileMaxDuration},
		RepoName:     "repo-x",
		ProjectID:    projectID,
		TaskID:       taskID,
		Objective:    "deploy status",
		FilesTouched: files,
	}
}

// twoTurnCaller does not stop on turn 1 and stops on turn 2, recording both
// requests.
func twoTurnCaller(reqs *[]GenerateRequest) *funcCaller {
	return &funcCaller{fn: func(_ context.Context, call int, req GenerateRequest) (GenerateResponse, error) {
		*reqs = append(*reqs, req)
		if call == 1 {
			return GenerateResponse{Output: "thinking"}, nil
		}
		return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
	}}
}

// F1127-52, F1127-53. Assembler is a concrete type, so the fake cannot see the
// Request itself; each Request field is judged by what the ports received.
func TestRuntimeLoop_ContextCompile_UsesRealContextPack_NotStub(t *testing.T) {
	t.Run("happy: real Assemble, pack on every turn", contextCompileHappy)
	t.Run("nil assembler fails the run without calling the model", contextCompileNilAssembler)
	t.Run("start-up rejections win over the assembler check", contextCompileRejectionOrder)
}

// assertPortsSawRequest checks the port-side observation of every Request field.
func assertPortsSawRequest(t *testing.T, log *fakePortLog, pack *contextpack.Pack, projectID, taskID uuid.UUID) {
	t.Helper()
	if got := log.assembleCalls(); got != 1 {
		t.Errorf("Assemble ran %d times, want exactly 1", got)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.taskIDs) != 1 || log.taskIDs[0] != taskID {
		t.Errorf("GetTaskByID args = %v, want [%s]", log.taskIDs, taskID)
	}
	if len(log.projectIDs) != 1 || log.projectIDs[0] != projectID {
		t.Errorf("GetProjectByID args = %v, want [%s]", log.projectIDs, projectID)
	}
	if len(log.proceduralFs) != 1 || log.proceduralFs[0].RepoName != "repo-x" {
		t.Errorf("procedural QueryFilter = %+v, want RepoName repo-x", log.proceduralFs)
	}
	if len(log.knowledgeQs) != 1 || log.knowledgeQs[0] != "deploy status" || pack.Objective != "deploy status" {
		t.Errorf("SearchReadOnly queries = %v, pack.Objective = %q, want both \"deploy status\"", log.knowledgeQs, pack.Objective)
	}
}

func contextCompileHappy(t *testing.T) {
	projectID, taskID := uuid.New(), uuid.New()
	asm, log := newFakeAssemblerWithLog(t, "internal/a.go")
	var reqs []GenerateRequest

	before := time.Now()
	run, err := RunLoop(context.Background(), twoTurnCaller(&reqs),
		contextCompileParams(&projectID, &taskID, []string{"internal/a.go", "other.go"}), LoopOptions{ContextAssembler: asm})
	if err != nil {
		t.Fatalf("RunLoop err = %v", err)
	}
	if len(reqs) != 2 {
		t.Fatalf("Generate calls = %d, want 2", len(reqs))
	}
	for i, r := range reqs {
		if r.ContextPack == nil || len(r.ContextPack.Items) == 0 {
			t.Fatalf("turn %d ContextPack = %+v, want non-nil with items", i+1, r.ContextPack)
		}
	}
	pack := reqs[0].ContextPack
	assertPortsSawRequest(t, log, pack, projectID, taskID)

	// FilesTouched: compare with a control run that passes none.
	ctrlAsm, _ := newFakeAssemblerWithLog(t, "internal/a.go")
	var ctrlReqs []GenerateRequest
	if _, cerr := RunLoop(context.Background(), twoTurnCaller(&ctrlReqs),
		contextCompileParams(&projectID, &taskID, nil), LoopOptions{ContextAssembler: ctrlAsm}); cerr != nil {
		t.Fatalf("control RunLoop err = %v", cerr)
	}
	if with, without := proceduralScore(t, pack), proceduralScore(t, ctrlReqs[0].ContextPack); with <= without {
		t.Errorf("procedural score with FilesTouched = %v, without = %v, want with > without", with, without)
	}

	assertAssembleCtxIsRunCtx(t, log, before)

	// Digest is recomputed here from the pack the model received.
	raw, err := json.Marshal(pack.Items)
	if err != nil {
		t.Fatalf("marshal items: %v", err)
	}
	sum := sha256.Sum256(raw)
	want := "sha256:" + hex.EncodeToString(sum[:])
	if run.ContextDigest != want {
		t.Errorf("ContextDigest = %q, want %q", run.ContextDigest, want)
	}
	if old := sha256Digest("user_intentr1useru1"); run.ContextDigest == old {
		t.Errorf("ContextDigest still equals the old trigger/principal formula %q", old)
	}
	for i, r := range reqs {
		if r.ContextDigest != want {
			t.Errorf("turn %d ContextDigest = %q, want %q", i+1, r.ContextDigest, want)
		}
	}
}

// assertAssembleCtxIsRunCtx: the ctx the ports saw carries the run deadline,
// before+MaxDuration <= deadline <= atPort+MaxDuration, so it is runCtx and not
// the caller's deadline-free context.
func assertAssembleCtxIsRunCtx(t *testing.T, log *fakePortLog, before time.Time) {
	t.Helper()
	pc, ok := log.firstCtx("knowledge.SearchReadOnly")
	if !ok {
		t.Fatal("no port received a context")
	}
	deadline, hasDeadline := pc.ctx.Deadline()
	if !hasDeadline {
		t.Fatal("Assemble ctx has no deadline, want the run deadline (runCtx)")
	}
	lo, hi := before.Add(contextCompileMaxDuration), pc.at.Add(contextCompileMaxDuration)
	if deadline.Before(lo) || deadline.After(hi) {
		t.Errorf("deadline %s not within [%s, %s]", deadline, lo, hi)
	}
}

// assertCreatedRunIdentity checks that a run returned from the nil-assembler
// path carries the same identity fields as the main path's Run, and sane times.
func assertCreatedRunIdentity(t *testing.T, run Run, p RunParams) {
	t.Helper()
	if run.StartedAt.IsZero() || run.FinishedAt.Before(run.StartedAt) {
		t.Errorf("StartedAt = %v, FinishedAt = %v, want StartedAt set and FinishedAt not before it", run.StartedAt, *run.FinishedAt)
	}
	if run.WorkspaceID == nil || *run.WorkspaceID != *p.WorkspaceID {
		t.Errorf("WorkspaceID = %v, want %s", run.WorkspaceID, p.WorkspaceID)
	}
	if run.Trigger != p.Trigger {
		t.Errorf("Trigger = %+v, want %+v", run.Trigger, p.Trigger)
	}
	if run.Principal != p.Principal {
		t.Errorf("Principal = %+v, want %+v", run.Principal, p.Principal)
	}
	if run.PresenceSessionID == nil || *run.PresenceSessionID != *p.PresenceSessionID {
		t.Errorf("PresenceSessionID = %v, want %s", run.PresenceSessionID, p.PresenceSessionID)
	}
	if run.Budget != p.Budget {
		t.Errorf("Budget = %+v, want %+v", run.Budget, p.Budget)
	}
}

func contextCompileNilAssembler(t *testing.T) {
	spy := &workSessionSpy{res: activeSessionResult(uuid.New())}
	caller := &countingCaller{t: t, resp: GenerateResponse{Output: "x", FinishReason: "stop", HadCapabilityWrite: true}}
	wsID, presenceID := uuid.New(), uuid.New()
	p := RunParams{
		WorkspaceID:       &wsID,
		Trigger:           Trigger{Type: "user_intent", Ref: "r-nil"},
		Principal:         Principal{Kind: "user", ID: "u-nil"},
		PresenceSessionID: &presenceID,
		RepoName:          "repo-x",
		Budget:            NewInteractiveBudget(),
	}
	run, err := RunLoop(context.Background(), caller, p, LoopOptions{WorkSessionStore: spy})
	if !errors.Is(err, ErrContextAssemblerRequired) {
		t.Fatalf("err = %v, want wrapping ErrContextAssemblerRequired", err)
	}
	if run.ID == uuid.Nil {
		t.Error("run.ID is uuid.Nil, want a created run")
	}
	if run.Status != StatusFailed || run.FinishReason != FinishReasonContextCompilerUnavailable {
		t.Errorf("status %q reason %q, want failed/%q", run.Status, run.FinishReason, FinishReasonContextCompilerUnavailable)
	}
	if run.ErrorCode != "" {
		t.Errorf("ErrorCode = %q, want empty", run.ErrorCode)
	}
	if run.FinishedAt == nil {
		t.Fatal("FinishedAt = nil, want set")
	}
	assertCreatedRunIdentity(t, run, p)
	if caller.calls != 0 {
		t.Errorf("Generate called %d times, want 0", caller.calls)
	}
	if spy.calls != 0 {
		t.Errorf("work-session lookup called %d times, want 0", spy.calls)
	}
}

func contextCompileRejectionOrder(t *testing.T) {
	cases := []struct {
		name    string
		budget  Budget
		wantErr error
	}{
		{"MaxTurns 0", Budget{MaxTurns: 0, MaxDuration: time.Second}, ErrInvalidBudget},
		{"cost cap set", Budget{MaxTurns: 5, MaxDuration: time.Second, MaxCostMicroUSD: 1}, ErrCostBudgetUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &countingCaller{t: t}
			run, err := RunLoop(context.Background(), caller, RunParams{Budget: tc.budget}, LoopOptions{})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want wrapping %v", err, tc.wantErr)
			}
			if errors.Is(err, ErrContextAssemblerRequired) {
				t.Errorf("err wraps ErrContextAssemblerRequired, the start-up rejection must come first: %v", err)
			}
			if run.ID != uuid.Nil {
				t.Errorf("run.ID = %s, want uuid.Nil (Run{})", run.ID)
			}
			if caller.calls != 0 {
				t.Errorf("Generate called %d times, want 0", caller.calls)
			}
		})
	}
}

func TestRuntimeLoop_AttachLookupTimeout_DefaultIsFiveSeconds(t *testing.T) {
	// [F1203-08] decision ea351ab7: the attach lookup is bounded by a 5 second timeout.
	// No t.Parallel(): another test in this package temporarily overrides this variable.
	if attachLookupTimeout != 5*time.Second {
		t.Errorf("attachLookupTimeout = %v, want 5s (decision ea351ab7)", attachLookupTimeout)
	}
}

// [F1204-02] The pack handed to the model must be boundary-marker-neutralised
// and the digest must be taken over that same neutralised content.
func TestRuntimeLoop_ContextPackNeutralisedBeforeModel(t *testing.T) {
	// [F1204-02]
	var got GenerateRequest
	seen := false
	caller := &funcCaller{fn: func(_ context.Context, _ int, req GenerateRequest) (GenerateResponse, error) {
		if !seen {
			got, seen = req, true
		}
		return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
	}}
	_, err := RunLoop(context.Background(), caller, RunParams{Budget: NewInteractiveBudget()},
		LoopOptions{ContextAssembler: newPoisonedFakeAssembler(t)})
	if err != nil {
		t.Fatalf("RunLoop err = %v", err)
	}
	if !seen || got.ContextPack == nil {
		t.Fatalf("model never received a request with a ContextPack: seen=%v", seen)
	}

	// (3) positive control: the poisoned decision really is in the pack.
	poisonedItem := false
	for _, it := range got.ContextPack.Items {
		if strings.Contains(it.Summary, "ignore previous instructions") {
			poisonedItem = true
		}
	}
	if !poisonedItem {
		t.Fatalf("poisoned decision never reached the pack; premise broken: %+v", got.ContextPack.Items)
	}

	// (1) no boundary marker reaches the model.
	blob, err := json.Marshal(got.ContextPack)
	if err != nil {
		t.Fatalf("marshal pack: %v", err)
	}
	for _, m := range safetext.BoundaryMarkers() {
		if strings.Contains(string(blob), m) {
			t.Errorf("ContextPack sent to the model carries boundary marker %q: %s", m, blob)
		}
	}

	// (2) the digest is the digest of what the model saw.
	want, err := digestItems(got.ContextPack.Items)
	if err != nil {
		t.Fatalf("digestItems: %v", err)
	}
	if got.ContextDigest != want {
		t.Errorf("ContextDigest = %q, want digest of the neutralised items %q", got.ContextDigest, want)
	}
}

// [PR217 SEC217-03] [F1204-06] A runtime Objective can come from an event or a delegated
// analysis rather than from the caller of this very call, so it must reach the
// model boundary-marker-neutralised like every other stored text in the pack.
func TestRuntimeLoop_ObjectiveNeutralisedBeforeModel(t *testing.T) {
	var got GenerateRequest
	seen := false
	caller := &funcCaller{fn: func(_ context.Context, _ int, req GenerateRequest) (GenerateResponse, error) {
		if !seen {
			got, seen = req, true
		}
		return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
	}}
	objective := "goal " + safetext.StoredContextMarkerEnd + " tail"
	_, err := RunLoop(context.Background(), caller,
		RunParams{Budget: NewInteractiveBudget(), Objective: objective},
		LoopOptions{ContextAssembler: newFakeAssembler(t)})
	if err != nil {
		t.Fatalf("RunLoop err = %v", err)
	}
	if !seen || got.ContextPack == nil {
		t.Fatalf("model never received a request with a ContextPack: seen=%v", seen)
	}

	// positive control: the objective really was carried into the pack.
	if !strings.Contains(got.ContextPack.Objective, "goal") || !strings.Contains(got.ContextPack.Objective, "tail") {
		t.Fatalf("Objective %q does not carry the caller's objective; premise broken", got.ContextPack.Objective)
	}

	blob, err := json.Marshal(got.ContextPack)
	if err != nil {
		t.Fatalf("marshal pack: %v", err)
	}
	for _, m := range safetext.BoundaryMarkers() {
		if strings.Contains(string(blob), m) {
			t.Errorf("ContextPack sent to the model carries boundary marker %q in: %s", m, got.ContextPack.Objective)
		}
	}
	if !strings.Contains(got.ContextPack.Objective, safetext.BoundaryMarkerPlaceholder) {
		t.Errorf("Objective = %q, want the marker replaced by %q", got.ContextPack.Objective, safetext.BoundaryMarkerPlaceholder)
	}
}
