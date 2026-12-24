package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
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

// eventsTwoTurns is the write order of a run with two turns: spans last.
const eventsTwoTurns = "run,turn1,turn2,spans"

// recStore is a StoreIface that records every write in order. Safe for
// concurrent use.
type recStore struct {
	mu      sync.Mutex
	events  []string
	runs    []Run
	turns   []Turn
	usage   map[uuid.UUID]map[int]string // run id -> sequence -> usageJSON
	ctxErrs []error
	runErr  error
	turnErr error
	spanErr error
}

func (s *recStore) PersistRun(ctx context.Context, r Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "run")
	s.runs = append(s.runs, r)
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	return s.runErr
}

func (s *recStore) PersistTurn(ctx context.Context, t Turn, usageJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, fmt.Sprintf("turn%d", t.Sequence))
	s.turns = append(s.turns, t)
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	if s.usage == nil {
		s.usage = map[uuid.UUID]map[int]string{}
	}
	if s.usage[t.RunID] == nil {
		s.usage[t.RunID] = map[int]string{}
	}
	s.usage[t.RunID][t.Sequence] = usageJSON
	return s.turnErr
}

func (s *recStore) InsertSpans(ctx context.Context, _ []trace.Span) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, "spans")
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	return s.spanErr
}

func (s *recStore) GetByID(context.Context, uuid.UUID) (*Run, error) {
	return nil, errors.New("unused")
}

func (s *recStore) PruneOlderThan(context.Context, time.Time) (int64, error) { return 0, nil }

func (s *recStore) ListTurnsByRun(context.Context, uuid.UUID) ([]TurnRecord, error) {
	return nil, errors.New("unused")
}

func (s *recStore) eventLog() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.events, ",")
}

func parseUsage(t *testing.T, raw string) turnUsage {
	t.Helper()
	if err := ValidateUsageJSON(raw); err != nil {
		t.Fatalf("usageJSON %q rejected by ValidateUsageJSON: %v", raw, err)
	}
	var u turnUsage
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatalf("usageJSON %q: %v", raw, err)
	}
	return u
}

func runnerParams() RunParams {
	return RunParams{
		Trigger:   Trigger{Type: "user_intent", Ref: "r1"},
		Principal: Principal{Kind: "user", ID: "u1"},
		Budget:    Budget{MaxTurns: 12, MaxDuration: 120 * time.Second},
		Objective: "obj",
	}
}

// usageTwoTurnCaller answers turn 1 without a stop reason and turn 2 with one; both
// report 100/50 tokens and 300 micro-USD.
func usageTwoTurnCaller(output string) *funcCaller {
	return &funcCaller{fn: func(_ context.Context, call int, _ GenerateRequest) (GenerateResponse, error) {
		resp := GenerateResponse{
			Output: fmt.Sprintf("%s-%d", output, call), InputTokens: 100, OutputTokens: 50, CostMicroUSD: 300,
			Provider: provOpenRouter, Model: "m1",
		}
		if call == 2 {
			resp.FinishReason = finishReasonStopFallback
		}
		return resp, nil
	}}
}

// [F1209-26] One PersistRun first, then one PersistTurn per successful turn,
// each carrying that turn's own usage.
func TestRunner_PersistsRunAndTurns_WithUsage(t *testing.T) {
	t.Run("two turns", persistTwoTurns)
	t.Run("first call fails: run written, no turns", persistFirstCallFails)
	t.Run("negative cost is stored as 0", persistNegativeCostZero)
}

func persistTwoTurns(t *testing.T) {
	st := &recStore{}
	r := NewRunner(usageTwoTurnCaller("o"), LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	run, err := r.Run(context.Background(), runnerParams())
	if err != nil || run.Status != StatusCompleted || len(run.Turns) != 2 {
		t.Fatalf("err=%v status=%q turns=%d", err, run.Status, len(run.Turns))
	}
	if got := st.eventLog(); got != eventsTwoTurns {
		t.Fatalf("write order = %q, want %s", got, eventsTwoTurns)
	}
	if st.runs[0].ID != run.ID {
		t.Errorf("persisted run id %s, want %s", st.runs[0].ID, run.ID)
	}
	for seq := 1; seq <= 2; seq++ {
		u := parseUsage(t, st.usage[run.ID][seq])
		if u.InputTokens != 100 || u.OutputTokens != 50 || u.CostMicroUSD != 300 {
			t.Errorf("turn %d usage = %+v, want 100/50/300", seq, u)
		}
	}
	if st.turns[0].ModelProvider != provOpenRouter || st.turns[0].ModelID != "m1" {
		t.Errorf("turn provider/model = %q/%q", st.turns[0].ModelProvider, st.turns[0].ModelID)
	}
}

func persistFirstCallFails(t *testing.T) {
	st := &recStore{}
	caller := &countingCaller{t: t, err: errors.New("boom")}
	r := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	run, err := r.Run(context.Background(), runnerParams())
	if err == nil || run.Status != StatusFailed {
		t.Fatalf("err=%v status=%q, want a failed run", err, run.Status)
	}
	if got := st.eventLog(); got != "run,spans" {
		t.Errorf("write order = %q, want run,spans", got)
	}
}

func persistNegativeCostZero(t *testing.T) {
	st := &recStore{}
	caller := fixedResponseModelCaller{Response: GenerateResponse{Output: "x", FinishReason: finishReasonStopFallback, CostMicroUSD: -9}}
	r := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	run, err := r.Run(context.Background(), runnerParams())
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if u := parseUsage(t, st.usage[run.ID][1]); u.CostMicroUSD != 0 {
		t.Errorf("cost_micro_usd = %d, want 0", u.CostMicroUSD)
	}
}

// [F1209-26] Write-back errors change nothing the caller sees and never put the
// answer into the log.
func TestRunner_PersistFailure_StillReturnsResult(t *testing.T) {
	buf := captureSlog(t)
	st := &recStore{runErr: errors.New("db down"), turnErr: errors.New("db down")}
	r := NewRunner(usageTwoTurnCaller("SECRET-OUT"), LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	p := runnerParams()
	p.Objective = "SECRET-IN"
	run, err := r.Run(context.Background(), p)
	if err != nil || run.Status != StatusCompleted || run.FinalOutput != "SECRET-OUT-2" {
		t.Fatalf("err=%v status=%q out=%q, want completed with the model output", err, run.Status, run.FinalOutput)
	}
	if got := st.eventLog(); got != eventsTwoTurns {
		t.Errorf("write order = %q, want PersistRun failure to still write both turns", got)
	}
	logs := buf.String()
	if !strings.Contains(logs, run.ID.String()) || !strings.Contains(logs, "level=WARN") {
		t.Errorf("want a WARN carrying the run id, got %q", logs)
	}
	if strings.Contains(logs, "SECRET") {
		t.Errorf("log leaks answer or input text: %q", logs)
	}
}

// [F1209-26] nil store is fine; a start-up rejection (Run{}) is never written,
// spans included [F1223-43].
func TestRunner_NilStore_And_StartupRejection_NoPersist(t *testing.T) {
	t.Run("nil store", func(t *testing.T) {
		r := NewRunner(usageTwoTurnCaller("o"), LoopOptions{ContextAssembler: newFakeAssembler(t)}, nil)
		run, err := r.Run(context.Background(), runnerParams())
		if err != nil || run.Status != StatusCompleted {
			t.Fatalf("err=%v status=%q", err, run.Status)
		}
	})
	t.Run("invalid budget returns Run{} and writes nothing", func(t *testing.T) {
		st := &recStore{}
		p := runnerParams()
		p.Budget.MaxTurns = 0
		run, err := NewRunner(&countingCaller{t: t}, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st).Run(context.Background(), p)
		if !errors.Is(err, ErrInvalidBudget) || run.ID != uuid.Nil || st.eventLog() != "" {
			t.Fatalf("err=%v id=%s writes=%q", err, run.ID, st.eventLog())
		}
	})
	t.Run("invalid history returns Run{} and writes nothing", func(t *testing.T) {
		st := &recStore{}
		p := runnerParams()
		p.History = []ChatMessage{{Role: "system", Content: "x"}}
		run, err := NewRunner(&countingCaller{t: t}, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st).Run(context.Background(), p)
		if !errors.Is(err, ErrInvalidHistory) || run.ID != uuid.Nil || st.eventLog() != "" {
			t.Fatalf("err=%v id=%s writes=%q", err, run.ID, st.eventLog())
		}
	})
	t.Run("run that failed before any turn is still written", func(t *testing.T) {
		st := &recStore{}
		run, err := NewRunner(&countingCaller{t: t}, LoopOptions{}, st).Run(context.Background(), runnerParams())
		if !errors.Is(err, ErrContextAssemblerRequired) || run.ID == uuid.Nil || st.eventLog() != "run,spans" {
			t.Fatalf("err=%v id=%s writes=%q, want a created failed run written once", err, run.ID, st.eventLog())
		}
	})
}

// [F1209-26] Five runs share one Runner; every run's persisted usage is its
// own. The barrier keeps all five in flight together.
func TestRunner_ConcurrentRuns_NoUsageCrossTalk(t *testing.T) {
	const n = 5
	var barrier sync.WaitGroup
	barrier.Add(n)
	shared := modelCallerFunc(func(_ context.Context, req GenerateRequest) (GenerateResponse, error) {
		var idx int
		if _, err := fmt.Sscanf(req.ContextPack.Objective, "run-%d", &idx); err != nil {
			return GenerateResponse{}, err
		}
		barrier.Done()
		barrier.Wait()
		return GenerateResponse{
			Output: "o", FinishReason: finishReasonStopFallback, InputTokens: 1000 + idx, OutputTokens: 2000 + idx, CostMicroUSD: int64(3000 + idx),
		}, nil
	})
	st := &recStore{}
	r := NewRunner(shared, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st)
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := runnerParams()
			p.Objective = fmt.Sprintf("run-%d", i)
			run, err := r.Run(context.Background(), p)
			if err != nil {
				t.Errorf("run %d err = %v", i, err)
			}
			ids[i] = run.ID
		}()
	}
	wg.Wait()
	for i, id := range ids {
		u := parseUsage(t, st.usage[id][1])
		if u.InputTokens != 1000+i || u.OutputTokens != 2000+i || u.CostMicroUSD != int64(3000+i) {
			t.Errorf("run %d usage = %+v, want %d/%d/%d", i, u, 1000+i, 2000+i, 3000+i)
		}
	}
}

// modelCallerFunc adapts a function to ModelCaller without call counting.
type modelCallerFunc func(ctx context.Context, req GenerateRequest) (GenerateResponse, error)

func (f modelCallerFunc) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	return f(ctx, req)
}

// [F1209-26] The write-back survives a caller whose context is already dead:
// the cancelled run is still recorded and its return value is unchanged.
func TestRunner_PersistsAfterCallerCtxCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	caller := modelCallerFunc(func(_ context.Context, _ GenerateRequest) (GenerateResponse, error) {
		cancel() // the user hangs up after turn 1 has been answered
		return GenerateResponse{Output: "partial", InputTokens: 7, OutputTokens: 8, CostMicroUSD: 9}, nil
	})
	st := &recStore{}
	run, err := NewRunner(caller, LoopOptions{ContextAssembler: newFakeAssembler(t)}, st).Run(ctx, runnerParams())
	if !errors.Is(err, context.Canceled) || run.Status != StatusCancelled || len(run.Turns) != 1 {
		t.Fatalf("err=%v status=%q turns=%d, want a cancelled run with 1 turn", err, run.Status, len(run.Turns))
	}
	if got := st.eventLog(); got != "run,turn1,spans" {
		t.Fatalf("write order = %q, want run,turn1,spans despite the dead caller ctx", got)
	}
	for i, ce := range st.ctxErrs {
		if ce != nil {
			t.Errorf("write %d saw a dead context: %v", i, ce)
		}
	}
}

var (
	runnerPgOnce sync.Once
	runnerPgPool *pgxpool.Pool
	runnerPgErr  error
)

func startRunnerPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_runner"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// [F1224-21] PruneOlderThan also reads runtime_actions.
	for _, f := range []string{
		"000089_runtime_runs.up.sql", "000090_runtime_turns.up.sql", "000092_trace_spans.up.sql",
		"000093_runtime_actions.up.sql",
	} {
		body, err := migrationfs.FS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

// [F1209-26] End to end against a real Postgres Store (testcontainers). Skips
// with the reason when Docker or -short rules it out; the rule matches
// store_postgres_test.go (this file is package runtime, so it cannot reuse that
// package's helper and starts its own container).
func TestRunner_PersistsToPostgresStore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	runnerPgOnce.Do(func() { runnerPgPool, runnerPgErr = startRunnerPostgres() })
	if runnerPgErr != nil {
		t.Skipf("SKIP: cannot start the Postgres test container (Docker unavailable?): %v", runnerPgErr)
	}
	store := NewStore(runnerPgPool)
	r := NewRunner(usageTwoTurnCaller("o"), LoopOptions{ContextAssembler: newFakeAssembler(t)}, store)
	run, err := r.Run(context.Background(), runnerParams())
	if err != nil || run.Status != StatusCompleted {
		t.Fatalf("err=%v status=%q", err, run.Status)
	}
	ctx := context.Background()
	got, err := store.GetByID(ctx, run.ID)
	if err != nil || got == nil || got.ID != run.ID || got.Status != StatusCompleted {
		t.Fatalf("GetByID = %+v err=%v", got, err)
	}
	turns, err := store.ListTurnsByRun(ctx, run.ID)
	if err != nil || len(turns) != 2 {
		t.Fatalf("ListTurnsByRun len=%d err=%v", len(turns), err)
	}
	for i, tr := range turns {
		checkPersistedTurn(t, i, tr)
	}
	checkPersistedSpans(t, runnerPgPool, run.ID) // [F1223-48]
}

// checkPersistedSpans asserts the trace of a two-turn run read from Postgres.
func checkPersistedSpans(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) {
	t.Helper()
	spans, err := trace.NewStore(pool).ListByRunID(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListByRunID: %v", err)
	}
	var got []string
	for _, s := range spans {
		got = append(got, fmt.Sprintf("%d:%s", s.Sequence, s.Type))
	}
	want := "0:trigger,1:context_compile,2:model_call,3:model_call,4:result"
	if strings.Join(got, ",") != want {
		t.Errorf("spans = %q, want %q", strings.Join(got, ","), want)
	}
}

// checkPersistedTurn asserts one turn read back from Postgres equals what
// usageTwoTurnCaller produced.
func checkPersistedTurn(t *testing.T, i int, tr TurnRecord) {
	t.Helper()
	if tr.Sequence != i+1 || tr.ModelProvider != provOpenRouter || tr.ModelID != "m1" {
		t.Errorf("turn %d = seq %d %q/%q", i, tr.Sequence, tr.ModelProvider, tr.ModelID)
	}
	if u := parseUsage(t, tr.UsageJSON); u.InputTokens != 100 || u.OutputTokens != 50 || u.CostMicroUSD != 300 {
		t.Errorf("turn %d usage = %+v", i, u)
	}
}

// personaFake is a PersonaStore that counts reads.
type personaFake struct {
	mu       sync.Mutex
	settings PersonaSettings
	reads    int
	err      error
	deadline time.Time
	bounded  bool
}

func (f *personaFake) GetPersona(ctx context.Context) (PersonaSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.deadline, f.bounded = ctx.Deadline()
	return f.settings, f.err
}

func (f *personaFake) UpsertPersona(_ context.Context, s PersonaSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings = s
	return nil
}

// runPersona runs once, with caps as the tools, and returns the Persona of every
// request.
func runPersona(
	t *testing.T, store PersonaStore, caps CapabilityInvoker,
	caller func(context.Context, GenerateRequest) (GenerateResponse, error),
) []*PersonaSettings {
	t.Helper()
	var seen []*PersonaSettings
	r := NewRunner(modelCallerFunc(func(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
		seen = append(seen, req.Persona)
		return caller(ctx, req)
	}), LoopOptions{ContextAssembler: newFakeAssembler(t), Capabilities: caps}, nil).WithPersonaStore(store)
	params := runnerParams()
	params.Principal = Principal{Kind: policy.KindHuman, ID: "u1"} // allowed to use tools
	run, err := r.Run(context.Background(), params)
	if err != nil || run.Status != StatusCompleted {
		t.Fatalf("err=%v status=%q", err, run.Status)
	}
	return seen
}

func stopCaller(context.Context, GenerateRequest) (GenerateResponse, error) {
	return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
}

// [F1224-374] A saved change is used by the next run.
func TestRunner_PersonaReadPerRun(t *testing.T) {
	first, second := customPersona("execution"), customPersona("incident")
	store := &personaFake{settings: first}
	for i, want := range []PersonaSettings{first, second} {
		if err := store.UpsertPersona(context.Background(), want); err != nil {
			t.Fatal(err)
		}
		seen := runPersona(t, store, nil, stopCaller)
		if len(seen) != 1 || seen[0] == nil || *seen[0] != want {
			t.Fatalf("run %d: persona = %+v, want %+v", i+1, seen, want)
		}
	}
}

// [F1224-374] One run reads once and every call of it gets the same values,
// even when the settings change in between.
func TestRunner_PersonaSameForAllTurns(t *testing.T) {
	first := customPersona("execution")
	store := &personaFake{settings: first}
	calls := 0
	gateway, executed := probeGateway(t)
	seen := runPersona(t, store, gateway, func(context.Context, GenerateRequest) (GenerateResponse, error) {
		calls++
		if calls == 1 {
			if err := store.UpsertPersona(context.Background(), customPersona("incident")); err != nil {
				return GenerateResponse{}, err
			}
			return wants("", `{}`), nil
		}
		return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
	})
	if len(seen) != 2 || store.reads != 1 || *executed != 1 {
		t.Fatalf("calls=%d reads=%d tools run=%d, want 2 calls, 1 read, 1 tool", len(seen), store.reads, *executed)
	}
	for i, p := range seen {
		if p == nil || *p != first {
			t.Errorf("call %d persona = %+v, want %+v", i+1, p, first)
		}
	}
}

// [F1224-374] An unreadable or invalid setting never fails the run, and the
// read is bounded even when the caller set no deadline.
func TestRunner_PersonaLoadFailure_FallsBackToDefault(t *testing.T) {
	invalid := customPersona("execution")
	invalid.Profile.Verbosity = "secret free text"
	for name, store := range map[string]*personaFake{
		"read error": {settings: customPersona("incident"), err: errors.New("boom")},
		"timeout":    {err: context.DeadlineExceeded},
		"invalid":    {settings: invalid},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureSlog(t)
			seen := runPersona(t, store, nil, stopCaller)
			if len(seen) != 1 || seen[0] == nil || *seen[0] != DefaultPersonaSettings() {
				t.Fatalf("persona = %+v, want the defaults", seen)
			}
			if got := BuildSystemPrompt("", seen[0], true); !strings.HasSuffix(got, wantInvariants) {
				t.Errorf("system = %q", got)
			}
			if !store.bounded || time.Until(store.deadline) > 5*time.Second {
				t.Errorf("read deadline = %v (set %v), want at most 5s", store.deadline, store.bounded)
			}
			if out := logs.String(); !strings.Contains(out, "persona") || strings.Contains(out, "secret free text") {
				t.Errorf("log = %q", out)
			}
		})
	}
}
