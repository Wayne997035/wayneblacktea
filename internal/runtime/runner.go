package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

// persistTimeout bounds the whole write-back of one run. The write-back uses
// context.WithoutCancel so a caller that hung up still gets its run recorded,
// and this bound keeps a slow database from holding the reply longer. [F1209-26]
const persistTimeout = 5 * time.Second

// personaLoadTimeout bounds the persona read of one run, so a slow database
// does not hold the reply. [F1224-374]
const personaLoadTimeout = 5 * time.Second

// Runner runs a conversation through RunLoop and records the run. It holds no
// mutable per-run state: every Run wraps the caller in its own
// usageRecordingCaller, so one Runner is safe for concurrent use. [F1209-17]
// [F1209-26]
type Runner struct {
	caller ModelCaller
	opts   LoopOptions
	store  StoreIface
	// persona, when set, is read once per run. [F1224-374]
	persona PersonaStore
}

// NewRunner builds a Runner. A nil store means runs are not persisted.
// [F1209-17]
func NewRunner(caller ModelCaller, opts LoopOptions, store StoreIface) *Runner {
	return &Runner{caller: caller, opts: opts, store: store}
}

// WithPersonaStore sets the store every run reads the persona from once; a
// change is picked up by the next run. Call it while wiring, before the first
// Run. [F1224-374]
func (r *Runner) WithPersonaStore(s PersonaStore) *Runner {
	r.persona = s
	return r
}

// loadPersona returns the persona of one run: nil without a store, the defaults
// when the stored one cannot be read or is invalid. The log carries neither the
// values nor the error text, which may quote a stored value. [F1224-374]
func (r *Runner) loadPersona(ctx context.Context) *PersonaSettings {
	if r.persona == nil {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, personaLoadTimeout)
	defer cancel()
	s, err := r.persona.GetPersona(lctx)
	if err == nil {
		err = s.Validate()
	}
	if err != nil {
		slog.Warn("runtime: persona not loaded, using the defaults",
			"invalid", errors.Is(err, ErrInvalidPersona),
			"timeout", errors.Is(err, context.DeadlineExceeded))
		s = DefaultPersonaSettings()
	}
	return &s
}

// Run executes one run through RunLoop and then, when a store is set and the
// run was actually created (run.ID != uuid.Nil; a start-up rejection returns
// Run{}), writes the run, its turns and its trace spans. The write-back is
// best-effort and synchronous: any error is logged and never changes the
// returned (Run, error). [F1209-26]
func (r *Runner) Run(ctx context.Context, p RunParams) (Run, error) {
	rec := &usageRecordingCaller{inner: r.caller, persona: r.loadPersona(ctx)}
	run, err := RunLoop(ctx, rec, p, r.opts)
	if r.store != nil && run.ID != uuid.Nil {
		r.persist(ctx, p, run, rec)
	}
	return run, err
}

// persist writes the run, then each turn with its usage, then the trace spans.
// A failed write does not stop the later ones: there is no FK between the
// tables, so each row stands alone. All three share persistTimeout. Logs carry
// run_id, sequence and span count only, never answer or history text.
func (r *Runner) persist(ctx context.Context, p RunParams, run Run, rec *usageRecordingCaller) {
	usages := rec.snapshot()
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()

	if err := r.store.PersistRun(pctx, run); err != nil {
		slog.Warn("runtime: persist run failed", "run_id", run.ID, "error", err)
	}
	for _, t := range run.Turns {
		var u turnUsage
		if t.Sequence >= 1 && t.Sequence <= len(usages) {
			u = usages[t.Sequence-1]
		}
		if err := r.store.PersistTurn(pctx, t, u.json()); err != nil {
			slog.Warn("runtime: persist turn failed",
				"run_id", run.ID, "sequence", t.Sequence, "error", err)
		}
	}
	// [F1223-44] Last: the trace is the least important of the three writes.
	spans := buildSpans(p, run, rec.callRecords())
	if err := r.store.InsertSpans(pctx, spans); err != nil {
		slog.Warn("runtime: persist spans failed",
			"run_id", run.ID, "count", len(spans), "error", err)
	}
}

// turnUsage is what one successful model call spent.
type turnUsage struct {
	InputTokens  int   `json:"input_tokens"`
	OutputTokens int   `json:"output_tokens"`
	CostMicroUSD int64 `json:"cost_micro_usd"`
}

// json renders the usage_json column value. Three integers cannot fail to
// marshal; an unreachable failure falls back to "" (stored as "{}").
func (u turnUsage) json() string {
	b, err := json.Marshal(u)
	if err != nil {
		return ""
	}
	return string(b)
}

// callRecord is one model call as the trace sees it, failed calls included (a
// failed call produces no Turn). output stays in memory: only its digest is
// stored. [F1223-45]
type callRecord struct {
	started, finished time.Time
	ok                bool
	provider, model   string
	finishReason      FinishReason
	output            string
	usage             turnUsage
}

// usageRecordingCaller wraps a ModelCaller and remembers the usage of each
// successful call, in call order: the Nth success belongs to Turn.Sequence N,
// because the loop appends exactly one Turn per successful Generate. calls
// additionally keeps every call, successful or not. Created per Run; never
// shared. [F1209-26]
type usageRecordingCaller struct {
	inner ModelCaller
	// persona goes on every request of this run. [F1224-374]
	persona *PersonaSettings
	mu      sync.Mutex
	usage   []turnUsage
	calls   []callRecord
}

func (c *usageRecordingCaller) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	if c.persona != nil {
		req.Persona = c.persona
	}
	started := time.Now()
	resp, err := c.inner.Generate(ctx, req)
	call := callRecord{
		started: started, finished: time.Now(), ok: err == nil,
		provider: resp.Provider, model: resp.Model,
	}
	if err == nil {
		call.finishReason, call.output = resp.FinishReason, resp.Output
		if len(resp.Intents) > 0 { // [F1224-231]
			call.finishReason = FinishReasonToolUse
		}
		call.usage = turnUsage{
			InputTokens:  max(resp.InputTokens, 0),
			OutputTokens: max(resp.OutputTokens, 0),
			CostMicroUSD: max(resp.CostMicroUSD, 0),
		}
	}
	c.mu.Lock()
	c.calls = append(c.calls, call) // [F1223-45] failures too
	if err == nil {
		c.usage = append(c.usage, call.usage)
	}
	c.mu.Unlock()
	if err != nil {
		return resp, fmt.Errorf("runtime: model call: %w", err)
	}
	return resp, nil
}

func (c *usageRecordingCaller) callRecords() []callRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]callRecord(nil), c.calls...)
}

func (c *usageRecordingCaller) snapshot() []turnUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]turnUsage(nil), c.usage...)
}
