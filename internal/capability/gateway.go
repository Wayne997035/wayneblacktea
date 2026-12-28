package capability

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/risk"
	"github.com/google/uuid"
)

// Error codes written to Outcome and the audit row.
const (
	errCodeUnknownCapability = "unknown_capability"
	errCodeInvalidArguments  = "invalid_arguments"
	errCodePolicyDenied      = "policy_denied"
	errCodeAuditUnavailable  = "audit_unavailable"
	errCodeExecution         = "execution_error"
	errCodeTimeout           = "timeout"
)

// Fixed texts the model sees. None carries anything the model sent.
const (
	evidenceUnknown          = "capability is not available"
	evidenceInvalidArguments = "arguments are not valid for this capability"
	evidenceDenied           = "denied by policy"
	evidenceFailed           = "the capability failed"
	evidenceTimedOut         = "the capability timed out"
	evidenceAuditUnavailable = "the action could not be recorded"
)

// invalidName replaces a proposed name that breaks nameRule. [F1224-13]
const invalidName = "invalid_name"

// auditTimeout bounds each audit write, which outlives the caller's context.
const auditTimeout = 2 * time.Second

// Gateway is the only way to execute a capability: the model proposes, the
// Gateway decides, runs and records.
type Gateway struct {
	reg   *Registry
	store ActionStore

	// Set by WithApprovals. Without a ledger every write is refused.
	ledger ApprovalLedger
	ttl    time.Duration
	now    func() time.Time
}

// NewGateway returns a Gateway over reg that audits into store.
func NewGateway(reg *Registry, store ActionStore) (*Gateway, error) {
	if reg == nil || store == nil {
		return nil, errors.New("capability gateway: registry and store are required")
	}
	return &Gateway{reg: reg, store: store}, nil
}

// Declarations lists what the model may ask for.
func (g *Gateway) Declarations() []Declaration { return g.reg.Declarations() }

// call is one proposal travelling through the pipeline.
type call struct {
	inv      Invocation
	entry    entry
	args     json.RawMessage // Normalize's output, nil until it succeeds
	out      Outcome
	recorded bool // the audit row exists
}

func (c *call) denied() bool { return c.out.Status == StatusDenied }

func (c *call) deny(code, evidence string) {
	c.out.Decision, c.out.Status, c.out.ErrorCode, c.out.Evidence = policy.Deny, StatusDenied, code, evidence
}

// Invoke runs one proposal through the pipeline. Every result, including a
// refusal, is in the Outcome. Every proposal is recorded before it is
// authorized, including the ones already refused.
func (g *Gateway) Invoke(ctx context.Context, inv Invocation) Outcome {
	c := g.resolve(inv)
	g.normalizeArgs(c)
	g.classify(c)
	g.openAudit(ctx, c)
	g.authorize(ctx, c)
	g.reserveIdempotency(c)
	g.execute(ctx, c)
	g.reconcile(c)
	g.verify(c)
	g.record(ctx, c)
	return c.out
}

// resolve looks the name up. An unknown one is refused at the highest risk and
// effect. [F1224-12] [F1224-13]
func (g *Gateway) resolve(inv Invocation) *call {
	c := &call{inv: inv, out: Outcome{
		ActionID: uuid.New(), Status: StatusPending, StartedAt: time.Now().UTC().Truncate(time.Millisecond),
	}}
	e, ok := g.reg.entries[inv.Name]
	if ok {
		c.entry, c.out.Capability, c.out.Version = e, e.spec.Name, e.spec.Version
		return c
	}
	c.out.Capability = invalidName
	if nameRule.MatchString(inv.Name) {
		c.out.Capability = inv.Name
	}
	c.out.RiskTier, c.out.EffectClass = risk.T7, policy.EffectDestructive
	c.deny(errCodeUnknownCapability, evidenceUnknown)
	return c
}

// normalizeArgs validates the model's arguments. The error is dropped because
// it can quote them. [F1224-15]
func (g *Gateway) normalizeArgs(c *call) {
	if c.denied() {
		return
	}
	args, err := c.entry.reg.Normalize(c.inv.Args)
	if err != nil {
		c.deny(errCodeInvalidArguments, evidenceInvalidArguments)
		return
	}
	c.args, c.out.NormalizedArgs = args, string(args)
}

// classify copies the registered effect and risk; resolve already classified
// an unknown name.
func (g *Gateway) classify(c *call) {
	if c.entry.reg.Capability == nil {
		return
	}
	c.out.EffectClass, c.out.RiskTier = c.entry.spec.EffectClass, c.entry.spec.RiskTier
}

// openAudit writes the pending row. If it cannot, only a read may go on.
// [F1224-11] [F1224-16] [F1224-17]
func (g *Gateway) openAudit(ctx context.Context, c *call) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	err := g.store.Create(auditCtx, Action{
		ID:                c.out.ActionID,
		RunID:             c.inv.RunID,
		TurnID:            c.inv.TurnID,
		Capability:        c.out.Capability,
		CapabilityVersion: c.out.Version,
		EffectClass:       c.out.EffectClass,
		RiskTier:          c.out.RiskTier,
		Status:            StatusPending,
		StartedAt:         c.out.StartedAt,
	})
	if err == nil {
		c.recorded = true
		return
	}
	slog.Warn("capability audit: create failed",
		"run_id", c.inv.RunID, "capability", c.out.Capability, "error", err)
	if !c.denied() && c.out.EffectClass != policy.EffectRead {
		c.deny(errCodeAuditUnavailable, evidenceAuditUnavailable)
	}
}

// authorize asks the policy. Only a read runs on ALLOW; a reversible write that
// needs confirmation is proposed to the user; everything else is refused,
// errors included. [F1224-290] [F1224-292]
func (g *Gateway) authorize(ctx context.Context, c *call) {
	if c.denied() {
		return
	}
	decision, err := policy.Authorize(ctx, policy.Request{
		Principal: c.inv.Principal, Effect: c.out.EffectClass, RiskTier: c.out.RiskTier,
	})
	switch {
	case err == nil && decision == policy.Allow && c.out.EffectClass == policy.EffectRead:
		c.out.Decision = policy.Allow
	case err == nil && decision == policy.RequireConfirmation && c.out.EffectClass == policy.EffectWriteReversible:
		g.propose(ctx, c)
	default:
		c.deny(errCodePolicyDenied, evidenceDenied)
	}
}

// propose stores the write for the user to approve. Nothing runs. A capability
// that cannot be approved, or a Gateway without a ledger, is a refusal, and so
// is a proposal that cannot be stored. [F1224-291] [F1224-298]
func (g *Gateway) propose(ctx context.Context, c *call) {
	capa, ok := c.entry.reg.Capability.(Approvable)
	if !ok || g.ledger == nil {
		c.deny(errCodePolicyDenied, evidenceDenied)
		return
	}
	now := g.clock()
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	err := g.ledger.Propose(pctx, NewApproval{
		ActionID:          c.out.ActionID,
		PresenceSessionID: c.inv.PresenceSessionID,
		Capability:        c.out.Capability,
		CapabilityVersion: c.out.Version,
		ArgsJSON:          c.args,
		Binding: policy.ApprovalBinding{
			Capability:        c.out.Capability,
			CapabilityVersion: c.out.Version,
			TargetHash:        policy.TargetHash(c.args),
			PrincipalKind:     c.inv.Principal.Kind,
			PrincipalID:       c.inv.Principal.ID,
		},
		CreatedAt: now,
		ExpiresAt: now.Add(g.ttl),
	})
	if err != nil {
		slog.Warn("capability approval: propose failed",
			"run_id", c.inv.RunID, "action_id", c.out.ActionID, "capability", c.out.Capability, "error", err)
		c.deny(errCodeAuditUnavailable, evidenceAuditUnavailable)
		return
	}
	c.out.Decision, c.out.Evidence = policy.RequireConfirmation, proposalSentence(capa, c.args)
}

// reserveIdempotency passes through: reads need no idempotency key.
func (g *Gateway) reserveIdempotency(*call) {}

// execute runs an allowed capability under its own timeout. The error text
// goes to the log only. Running out of that timeout has its own code; a caller
// that gave up first does not count. [F1224-10] [F1224-23] [F1224-454]
func (g *Gateway) execute(ctx context.Context, c *call) {
	if c.denied() || c.out.Decision != policy.Allow {
		return
	}
	execCtx, cancel := context.WithTimeout(ctx, c.entry.spec.Timeout)
	defer cancel()
	res, err := c.entry.reg.Capability.Execute(execCtx, Request{RunID: c.inv.RunID, TurnID: c.inv.TurnID, Args: c.args})
	if err != nil {
		code, evidence := errCodeExecution, evidenceFailed
		if ctx.Err() == nil && errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			code, evidence = errCodeTimeout, evidenceTimedOut
		}
		slog.Warn("capability execution failed",
			"run_id", c.inv.RunID, "capability", c.out.Capability, "code", code, "error", err)
		c.out.Status, c.out.ErrorCode, c.out.Evidence = StatusFailed, code, evidence
		return
	}
	c.out.Status, c.out.Evidence = StatusExecuted, res.Evidence
}

// reconcile passes through: a read that timed out left nothing to reconcile.
func (g *Gateway) reconcile(*call) {}

// verify passes through: the only verification mode is none.
func (g *Gateway) verify(*call) {}

// record closes the audit row, also when the caller has gone away. A failure
// here does not change the Outcome. A proposal waiting for the user stays
// pending. [F1224-16] [F1224-17] [F1224-291]
func (g *Gateway) record(ctx context.Context, c *call) {
	c.out.FinishedAt = time.Now().UTC().Truncate(time.Millisecond)
	if !c.recorded || c.out.Decision == policy.RequireConfirmation {
		return
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := g.store.Finish(auditCtx, c.out.ActionID, c.out.Status, c.out.ErrorCode, c.out.FinishedAt); err != nil {
		slog.Warn("capability audit: finish failed",
			"run_id", c.inv.RunID, "capability", c.out.Capability, "code", c.out.ErrorCode, "error", err)
	}
}
