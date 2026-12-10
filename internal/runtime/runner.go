package runtime

import (
	"context"
	"encoding/json"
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

// Runner runs a conversation through RunLoop and records the run. It holds no
// mutable per-run state: every Run wraps the caller in its own
// usageRecordingCaller, so one Runner is safe for concurrent use. [F1209-17]
// [F1209-26]
type Runner struct {
	caller ModelCaller
	opts   LoopOptions
	store  StoreIface
}

// NewRunner builds a Runner. A nil store means runs are not persisted.
// [F1209-17]
func NewRunner(caller ModelCaller, opts LoopOptions, store StoreIface) *Runner {
	return &Runner{caller: caller, opts: opts, store: store}
}

// Run executes one run through RunLoop and then, when a store is set and the
// run was actually created (run.ID != uuid.Nil; a start-up rejection returns
// Run{}), writes the run and its turns. The write-back is best-effort and
// synchronous: any error is logged and never changes the returned (Run,
// error). [F1209-26]
func (r *Runner) Run(ctx context.Context, p RunParams) (Run, error) {
	rec := &usageRecordingCaller{inner: r.caller}
	run, err := RunLoop(ctx, rec, p, r.opts)
	if r.store != nil && run.ID != uuid.Nil {
		r.persist(ctx, run, rec.snapshot())
	}
	return run, err
}

// persist writes the run, then each turn with its usage. PersistRun failing
// does not stop the turns: there is no FK between the two tables, so each row
// stands alone. Logs carry run_id and sequence only, never answer or history
// text.
func (r *Runner) persist(ctx context.Context, run Run, usages []turnUsage) {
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

// usageRecordingCaller wraps a ModelCaller and remembers the usage of each
// successful call, in call order: the Nth success belongs to Turn.Sequence N,
// because the loop appends exactly one Turn per successful Generate. Created
// per Run; never shared. [F1209-26]
type usageRecordingCaller struct {
	inner ModelCaller
	mu    sync.Mutex
	usage []turnUsage
}

func (c *usageRecordingCaller) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	resp, err := c.inner.Generate(ctx, req)
	if err != nil {
		return resp, fmt.Errorf("runtime: model call: %w", err)
	}
	c.mu.Lock()
	c.usage = append(c.usage, turnUsage{
		InputTokens:  max(resp.InputTokens, 0),
		OutputTokens: max(resp.OutputTokens, 0),
		CostMicroUSD: max(resp.CostMicroUSD, 0),
	})
	c.mu.Unlock()
	return resp, nil
}

func (c *usageRecordingCaller) snapshot() []turnUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]turnUsage(nil), c.usage...)
}
