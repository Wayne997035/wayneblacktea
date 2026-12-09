package runtime

import "context"

// Runner runs a conversation through RunLoop. This is the contract skeleton:
// Run delegates straight to RunLoop. Persistence (PersistRun/PersistTurn),
// usage accounting and history normalisation arrive with E2b; store is kept
// but not used yet. [F1209-17]
type Runner struct {
	caller ModelCaller
	opts   LoopOptions
	store  StoreIface
}

// NewRunner builds a Runner. store may be nil until E2b wires persistence.
// [F1209-17]
func NewRunner(caller ModelCaller, opts LoopOptions, store StoreIface) *Runner {
	return &Runner{caller: caller, opts: opts, store: store}
}

// Run executes one run. Skeleton behaviour is exactly RunLoop's result.
// [F1209-17]
func (r *Runner) Run(ctx context.Context, p RunParams) (Run, error) {
	return RunLoop(ctx, r.caller, p, r.opts)
}
