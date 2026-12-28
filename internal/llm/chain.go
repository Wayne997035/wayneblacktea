package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
	"github.com/google/uuid"
)

// Chain wires multiple JSONClient providers in priority order.
// CompleteJSON tries each provider until one succeeds. A Retryable error
// from a provider triggers the next attempt; a non-Retryable error is also
// treated as a fall-through (we never block the user on one bad provider)
// but is logged at WARN with provider name + sanitised reason.
//
// When the chain is empty, CompleteJSON returns ErrNoProviders so callers can
// gracefully degrade (e.g. ActivityClassifier returns a zero-value result).
type Chain struct {
	providers []JSONClient
	// now is overridable for tests; production uses time.Now.
	now func() time.Time
	// health accumulates per-provider liveness across calls. [GTD ab472814]
	// It is the only state on Chain that outlives a single CompleteJSON, and
	// it exists because a chain that fails every call and a chain that fails
	// one call were previously indistinguishable in the log. See health.go.
	health *healthTracker
	// notifier receives health events; nil pointer = no notifications.
	notifier atomic.Pointer[Notifier]
	// cost receives one ledger entry per provider call — [F1207-08]. Injected
	// after construction (SetCostRecorder) because the recorder needs the
	// storage layer, which is built after the chain.
	cost atomic.Pointer[costSink]
	// cooldownMu guards cooldown. [F1207-36] It is NEVER held across a provider
	// call, c.health, c.dispatch or c.recordCost: every critical section is a
	// map read/write plus a clock read.
	cooldownMu sync.Mutex
	// cooldown maps a provider name to the instant its 429 retry hint expires.
	// [F1207-33] Created lazily by armCooldown; reading a nil map is safe.
	cooldown map[string]time.Time
}

// costSink pairs a recorder with the workspace its rows are attributed to.
type costSink struct {
	rec         aicost.Recorder
	workspaceID *uuid.UUID
}

// chainCostCaller is the ledger caller used when JSONRequest.Task is empty.
const chainCostCaller = "llm.chain"

// SetCostRecorder injects the cost-ledger recorder and the workspace the rows
// are attributed to — [F1207-08]. nil or aicost.NopRecorder disables
// recording. Safe to call concurrently with CompleteJSON.
func (c *Chain) SetCostRecorder(rec aicost.Recorder, workspaceID *uuid.UUID) {
	if rec == nil {
		c.cost.Store(nil)
		return
	}
	if _, isNop := rec.(aicost.NopRecorder); isNop {
		c.cost.Store(nil)
		return
	}
	c.cost.Store(&costSink{rec: rec, workspaceID: workspaceID})
}

// recordCost writes one ledger entry for a single provider call, success or
// failure. Tokens are whatever the provider reported (zero on failure or when
// the provider reports no usage). Record is fire-and-forget and never returns
// an error, so a ledger failure cannot affect the LLM result.
func (c *Chain) recordCost(ctx context.Context, p JSONClient, req JSONRequest, usage Usage) {
	sink := c.cost.Load()
	if sink == nil {
		return
	}
	caller := req.Task
	if caller == "" {
		caller = chainCostCaller
	}
	model := modelOf(p)
	if model == "" {
		model = p.Name()
	}
	sink.rec.Record(ctx, sink.workspaceID, aicost.RecordParams{
		Caller: caller,
		Model:  model,
		// [F1207-49] clamped here once more: this is the single choke point
		// for Claude and any future UsageReporter.
		InputTokens:  int64(clampInt(usage.InputTokens)),
		OutputTokens: int64(clampInt(usage.OutputTokens)),
	})
}

// providerCall is one provider attempt's outcome. The error is carried in a
// struct (not returned) because the chain classifies it as-is via errors.As —
// it must not be wrapped on the way through.
type providerCall struct {
	out   string
	usage Usage
	err   error
}

// completeWithUsage calls the provider, using its UsageReporter side when it
// has one. A provider without it reports zero usage.
func completeWithUsage(ctx context.Context, p JSONClient, req JSONRequest) providerCall {
	var r providerCall
	if ur, ok := p.(UsageReporter); ok {
		r.out, r.usage, r.err = ur.CompleteJSONUsage(ctx, req)
		return r
	}
	r.out, r.err = p.CompleteJSON(ctx, req)
	return r
}

// reasonHTTP400 is the Retryable.Reason a provider tags a 400 response with
// (GroqClient formats it as "http_<status>").
const reasonHTTP400 = "http_400"

// reasonCoolingDown labels a FailedAttempt for a provider the chain skipped
// because it answered 429 with a retry time. [F1207-33]
const reasonCoolingDown = "cooling_down"

// maxProviderCooldown caps how long a provider's retry hint can silence it, so
// a hostile or wrong header can stop one provider for at most this long.
// [F1207-31]
const maxProviderCooldown = 30 * time.Minute

// ErrNoProviders is returned by CompleteJSON when the chain has no providers
// configured. Callers should treat this the same as "all providers failed":
// log a warn and degrade gracefully.
var ErrNoProviders = errors.New("llm: no providers configured")

// ErrAllProvidersFailed wraps the final provider's error after every provider
// in the chain has been tried and rejected.
type ErrAllProvidersFailed struct {
	// Attempts records each provider's name + sanitised reason for failure.
	Attempts []FailedAttempt
}

// FailedAttempt is one provider's failure record, suitable for ERROR logging
// after the entire chain has been exhausted.
type FailedAttempt struct {
	Provider string
	Reason   string
	Err      error
}

// Error returns "all providers failed: provider1=reason1; provider2=reason2; ..."
func (e *ErrAllProvidersFailed) Error() string {
	if len(e.Attempts) == 0 {
		return "all providers failed: chain empty"
	}
	out := "all providers failed:"
	for i, a := range e.Attempts {
		if i > 0 {
			out += ";"
		}
		out += " " + a.Provider + "=" + a.Reason
	}
	return out
}

// NewChain returns a Chain over the given providers. nil entries are dropped
// silently — this lets callers do
//
//	NewChain(maybeClaude(env), maybeOpenRouter(env), maybeGroq(env))
//
// without nil-checking each constructor at the call site.
func NewChain(providers ...JSONClient) *Chain {
	c := &Chain{now: time.Now, health: newHealthTracker()}
	for _, p := range providers {
		if p != nil {
			c.providers = append(c.providers, p)
		}
	}
	return c
}

// Len returns the number of active providers in the chain. Useful for tests
// and for the "memory-only" gate in callers.
func (c *Chain) Len() int { return len(c.providers) }

// Names returns the ordered provider names. Used by tests to assert chain
// composition.
func (c *Chain) Names() []string {
	out := make([]string, 0, len(c.providers))
	for _, p := range c.providers {
		out = append(out, p.Name())
	}
	return out
}

// Name implements JSONClient so a Chain itself can be used wherever a single
// provider is expected. It returns "chain" because the underlying provider
// changes per call.
func (c *Chain) Name() string { return "chain" }

// CompleteJSON tries each provider in order. On Retryable failure (timeout,
// network, 429, 5xx, empty, invalid JSON) it logs WARN and continues. On the
// first success it logs INFO and returns. If every provider fails, it logs
// ERROR with the full attempt list and returns ErrAllProvidersFailed.
//
// Missing-key providers MUST be filtered out by the constructor (BuildChainFromEnv
// or the caller). They are not retry attempts; they never reach this function.
func (c *Chain) CompleteJSON(ctx context.Context, req JSONRequest) (string, error) {
	if len(c.providers) == 0 {
		return "", ErrNoProviders
	}
	attempts := make([]FailedAttempt, 0, len(c.providers))
	for idx, p := range c.providers {
		// [F1207-33] A provider that answered 429 with a retry time is skipped
		// until that time. [F1207-34] A skip is not a call and not a failure:
		// no health record, no ledger row, no INFO/WARN/ERROR, and it does not
		// run the ctx check below (nothing was attempted, nothing is lost).
		if skipped, ok := c.skipIfCooling(req.Task, p.Name()); ok {
			attempts = append(attempts, skipped)
			continue
		}
		// [F1209-10] A non-last provider gets the outer deadline minus the
		// reserve, so a slow one cannot eat the time the last provider needs.
		// [F1209-11] With <= reserve left it is skipped instead.
		turnCtx, endTurn, reserved, isReserved := c.reserveForLast(ctx, idx, req.Task, p.Name())
		if isReserved {
			attempts = append(attempts, reserved)
			continue
		}
		retried := false
		for {
			start := c.now()
			call := completeWithUsage(turnCtx, p, req)
			out, usage, err := call.out, call.usage, call.err
			latency := c.now().Sub(start)
			// [F1207-08] every provider call is recorded — failures and the
			// http_400 retry included — so the ledger shows what was spent.
			c.recordCost(ctx, p, req, usage)
			if err == nil {
				endTurn()
				c.dispatch(ctx, c.health.recordSuccess(p.Name(), modelOf(p), c.now()))
				slog.Info(
					"llm: provider ok",
					"task", req.Task,
					"provider", p.Name(),
					"latency_ms", latency.Milliseconds(),
				)
				return out, nil
			}
			reason := classifyChainErr(p.Name(), err)
			// [F1203-51] events are published after h.mu is released, off-goroutine.
			c.dispatch(ctx, c.health.recordFailure(p.Name(), modelOf(p), reason, c.now()))
			// [F1203-55] Carry the provider-layer detail (already truncated to
			// 256 bytes and Bearer-redacted in the provider) into the log so a
			// repeating failure has a readable cause.
			warnArgs := []any{
				"task", req.Task,
				"provider", p.Name(),
				"reason", reason,
				"latency_ms", latency.Milliseconds(),
			}
			var retry *Retryable
			if errors.As(err, &retry) && retry.Err != nil {
				// [F1207-39] the log sink redacts again: build_request and
				// read_body errors are not redacted at provider level.
				// [F1207-51] and cuts to redactErrMax before the regex runs.
				warnArgs = append(warnArgs, "detail", redactBounded(retry.Err.Error(), redactErrMax))
			}
			slog.Warn("llm: provider failed, falling through", warnArgs...)
			// [F1207-33] Arm AFTER the failure was recorded and logged, so the
			// arming call is still exactly 1 failure, 1 WARN, 1 ledger row.
			// retry.Reason (not the chain's label) decides: Claude's 429 has no
			// RetryAfter and never arms.
			c.armFromErr(req.Task, p.Name(), err)
			// [F1203-57] http_400 is retried once against the SAME provider
			// with the same request (json_object mode kept). Every failed
			// attempt above was already counted, so the retry cannot hide the
			// failure rate. Other reasons are never retried. [F1224-654] Once
			// this provider's own turn has expired the retry could only fail.
			if reason == reasonHTTP400 && !retried && turnCtx.Err() == nil {
				retried = true
				continue
			}
			attempts = append(attempts, FailedAttempt{Provider: p.Name(), Reason: reason, Err: err})
			break
		}
		endTurn()
		if ctxErr := ctx.Err(); ctxErr != nil {
			// Caller cancelled / deadline exceeded — stop trying to be helpful.
			return "", fmt.Errorf("llm chain aborted: %w", ctxErr)
		}
	}
	// [F1207-35] Every provider cooling (or cancelled ctx + all cooling) ends
	// here too: an *ErrAllProvidersFailed whose attempts are all cooling_down.
	finalErr := &ErrAllProvidersFailed{Attempts: attempts}
	// [F1207-48] When EVERY attempt was a skip, nothing failed in this call:
	// the arming WARN + INFO already announced the outage, so an ERROR per call
	// inside the window would recreate the noise this cooldown removes. Any real
	// failure keeps ERROR.
	level := slog.LevelError
	if allCoolingDown(attempts) {
		level = slog.LevelDebug
	}
	slog.Log(
		ctx, level,
		"llm: all providers failed",
		"task", req.Task,
		"attempts", len(attempts),
		"detail", finalErr.Error(),
	)
	return "", finalErr
}

// lastProviderReserve is the slice of the caller's deadline kept back for the
// last provider in the chain. [F1209-10] Groq's slowest drafter call in
// production took 4531ms (96 samples), so 6s is that bound plus margin.
const lastProviderReserve = 6 * time.Second

// reasonDeadlineReserved labels a FailedAttempt for a non-last provider the
// chain skipped because the caller's remaining time was within the reserve.
// [F1209-11]
const reasonDeadlineReserved = "deadline_reserved"

// reserveForLast returns the ctx to run provider idx under, plus the cancel
// that ends its turn (never nil; call it exactly when the turn is over). The
// last provider, a single-provider chain and a ctx without a deadline get the
// outer ctx untouched. [F1209-10] Any other provider gets a sub ctx due at
// outer deadline - lastProviderReserve, shared by its same-provider http_400
// retry; the caller still checks the OUTER ctx, so a sub-deadline timeout
// falls through to the next provider. [F1209-11] When the remaining time is
// <= the reserve the provider is skipped (reported as the bool): a sub
// deadline that has already passed would fail instantly and cost a WARN, a
// health failure and a ledger row for nothing. The skip, like the cooldown
// skip, is one Debug line and nothing else.
func (c *Chain) reserveForLast(
	ctx context.Context, idx int, task, name string,
) (context.Context, context.CancelFunc, FailedAttempt, bool) {
	noop := func() {}
	dl, hasDL := ctx.Deadline()
	if idx >= len(c.providers)-1 || !hasDL {
		return ctx, noop, FailedAttempt{}, false
	}
	remaining := dl.Sub(c.now())
	if remaining <= lastProviderReserve {
		slog.Debug(
			"llm: provider skipped, deadline reserved for the last provider",
			"task", task,
			"provider", name,
			"remaining_ms", remaining.Milliseconds(),
		)
		return ctx, noop, FailedAttempt{
			Provider: name,
			Reason:   reasonDeadlineReserved,
			Err:      &Retryable{Provider: name, Reason: reasonDeadlineReserved},
		}, true
	}
	sub, cancel := context.WithDeadline(ctx, dl.Add(-lastProviderReserve))
	return sub, cancel, FailedAttempt{}, false
}

// allCoolingDown reports whether every attempt was a cooldown skip.
func allCoolingDown(attempts []FailedAttempt) bool {
	if len(attempts) == 0 {
		return false
	}
	for _, a := range attempts {
		if a.Reason != reasonCoolingDown {
			return false
		}
	}
	return true
}

// coolingRemaining reports whether name is still cooling down and for how
// long. [F1207-33] An expired entry is deleted inside the same lock hold, so
// the map does not grow and a stale entry cannot linger; exactly now == until
// is allowed through.
func (c *Chain) coolingRemaining(name string) (time.Duration, bool) {
	c.cooldownMu.Lock()
	defer c.cooldownMu.Unlock()
	until, ok := c.cooldown[name]
	if !ok {
		return 0, false
	}
	now := c.now()
	if now.Before(until) {
		return until.Sub(now), true
	}
	delete(c.cooldown, name)
	return 0, false
}

// skipIfCooling returns the FailedAttempt for a provider that is still cooling
// down, after logging exactly one Debug line. [F1207-34] It records nothing
// else: no health, no ledger row, no INFO/WARN/ERROR.
func (c *Chain) skipIfCooling(task, name string) (FailedAttempt, bool) {
	remaining, cooling := c.coolingRemaining(name)
	if !cooling {
		return FailedAttempt{}, false
	}
	slog.Debug(
		"llm: provider skipped, cooling down",
		"task", task,
		"provider", name,
		"remaining_ms", remaining.Milliseconds(),
	)
	return FailedAttempt{
		Provider: name,
		Reason:   reasonCoolingDown,
		Err:      &Retryable{Provider: name, Reason: reasonCoolingDown},
	}, true
}

// armFromErr arms the cooldown when err is a 429 Retryable carrying a retry
// time; anything else (no hint, other status, plain error) never arms.
// [F1207-33]
func (c *Chain) armFromErr(task, name string, err error) {
	var retry *Retryable
	if errors.As(err, &retry) && retry.Reason == reasonHTTP429 && retry.RetryAfter > 0 {
		c.armCooldown(task, name, retry.RetryAfter)
	}
}

// armCooldown silences name for d, never longer than maxProviderCooldown.
// [F1207-53] The chain caps again here: it must not trust a provider to have
// capped Retryable.RetryAfter, or one hostile Retry-After silences a provider
// for days.
// [F1207-33] The stored instant only moves forward (max of old and new), and
// the INFO line is logged only when the stored value was newly set or
// extended, so 50 concurrent 429s log it once. [F1207-36] The lock is released
// before logging. The INFO line carries no error text.
func (c *Chain) armCooldown(task, name string, d time.Duration) {
	if d > maxProviderCooldown {
		d = maxProviderCooldown
	}
	until := c.now().Add(d)
	c.cooldownMu.Lock()
	existing, ok := c.cooldown[name]
	changed := !ok || until.After(existing)
	if changed {
		if c.cooldown == nil {
			c.cooldown = make(map[string]time.Time)
		}
		c.cooldown[name] = until
	}
	c.cooldownMu.Unlock()
	if changed {
		slog.Info(
			"llm: provider cooling down",
			"task", task,
			"provider", name,
			"retry_after_ms", d.Milliseconds(),
		)
	}
}

// classifyChainErr returns a short reason label suitable for the chain log.
// It prefers the Retryable.Reason when the provider tagged it, else a generic
// "provider_error" label. The provider's full Error() is logged separately.
func classifyChainErr(_ string, err error) string {
	var retry *Retryable
	if errors.As(err, &retry) {
		if retry.Reason != "" {
			return retry.Reason
		}
		return "retryable"
	}
	return reasonProviderErr
}
