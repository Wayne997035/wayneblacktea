// Package policy is the single authorization entry point (D-007). Every path
// that cannot positively establish an ALLOW resolves to DENY (fail-closed).
// Authorize is a pure function: it does not log and does not touch storage.
package policy

import (
	"context"
	"errors"
	"fmt"

	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
)

// Principal Kinds (15_POLICY_AUTHORITY.md:20).
const (
	KindHuman     = "human"
	KindPresence  = "presence"
	KindOperator  = "operator"
	KindMCPAgent  = "mcp_agent"
	KindScheduler = "scheduler"
)

// Principal identifies who asks for an action.
type Principal struct {
	Kind string
	ID   string
}

// Decision is the authorization outcome. The zero value is not a valid decision.
type Decision int

// Decision values. [F1127-60] iota starts at 1 so Decision(0) is never Allow.
const (
	Allow Decision = iota + 1
	RequireConfirmation
	Deny
)

// String returns the spec spelling.
func (d Decision) String() string {
	switch d {
	case Allow:
		return "ALLOW"
	case RequireConfirmation:
		return "REQUIRE_CONFIRMATION"
	case Deny:
		return "DENY"
	default:
		return fmt.Sprintf("Decision(%d)", int(d))
	}
}

// Effect classifies what an action does. The zero value is not a valid effect.
type Effect int

// Effect values. [F1127-60] iota starts at 1 so Effect(0) is never EffectRead.
const (
	EffectRead Effect = iota + 1
	EffectCompute
	EffectWriteReversible
	EffectWriteExternal
	EffectDestructive
)

// String returns the spec spelling.
func (e Effect) String() string {
	switch e {
	case EffectRead:
		return "READ"
	case EffectCompute:
		return "COMPUTE"
	case EffectWriteReversible:
		return "WRITE_REVERSIBLE"
	case EffectWriteExternal:
		return "WRITE_EXTERNAL"
	case EffectDestructive:
		return "DESTRUCTIVE"
	default:
		return fmt.Sprintf("Effect(%d)", int(e))
	}
}

// Request carries everything Authorize needs.
//
// The three injected failures are triggered purely by Request values:
//   - PolicyUnavailable: the policy subsystem cannot be evaluated.
//   - ApprovalLookupUnavailable: approval state cannot be read.
//   - TargetNormalizationFailed: the target could not be normalized.
//
// WithinBudget, TargetAutoAllow and ScopedGrant are the A4 matrix conditions.
type Request struct {
	Principal Principal
	Effect    Effect
	RiskTier  risk.Tier

	WithinBudget    bool
	TargetAutoAllow bool
	ScopedGrant     bool

	PolicyUnavailable         bool
	ApprovalLookupUnavailable bool
	TargetNormalizationFailed bool
}

var (
	errUnknownKind   = errors.New("policy: unknown principal kind")
	errRiskUnclass   = errors.New("policy: risk cannot be classified")
	errTargetNormal  = errors.New("policy: target normalization failed")
	errUnknownEffect = errors.New("policy: unknown effect")
	errPolicyDown    = errors.New("policy: policy unavailable")
	errApprovalDown  = errors.New("policy: approval lookup unavailable")
)

func validKind(k string) bool {
	switch k {
	case KindHuman, KindPresence, KindOperator, KindMCPAgent, KindScheduler:
		return true
	default:
		return false
	}
}

func validEffect(e Effect) bool {
	return e >= EffectRead && e <= EffectDestructive
}

// Authorize decides one request. Order: kind, risk tier, target, effect,
// READ allow, policy availability, approval availability, matrix. Every error
// path returns Deny with a non-nil error. READ is exempt only from the
// policy/approval availability failures (g5:250), not from the earlier checks.
// [F1127-60] [F1127-61] [F1127-62] [F1127-63] [F1127-64] [F1127-65] [F1127-66] [F1127-67]
func Authorize(_ context.Context, req Request) (Decision, error) {
	if !validKind(req.Principal.Kind) {
		return Deny, errUnknownKind
	}
	if req.RiskTier < risk.T0 || req.RiskTier > risk.T6 {
		return Deny, errRiskUnclass
	}
	if req.TargetNormalizationFailed {
		return Deny, errTargetNormal
	}
	if !validEffect(req.Effect) {
		return Deny, errUnknownEffect
	}
	if req.Effect == EffectRead {
		return Allow, nil
	}
	if req.PolicyUnavailable {
		return Deny, errPolicyDown
	}
	if req.ApprovalLookupUnavailable &&
		(req.Effect == EffectWriteExternal || req.Effect == EffectDestructive) {
		return Deny, errApprovalDown
	}
	return matrix(req), nil
}

// computeDecision: human and operator ALLOW within budget; everything else DENY.
func computeDecision(human, operator, withinBudget bool) Decision {
	if (human || operator) && withinBudget {
		return Allow
	}
	return Deny
}

// matrix is the A4 default matrix; anything not listed is Deny.
func matrix(req Request) Decision {
	kind := req.Principal.Kind
	human := kind == KindHuman
	operator := kind == KindOperator
	switch req.Effect {
	case EffectRead:
		return Allow
	case EffectCompute:
		return computeDecision(human, operator, req.WithinBudget)
	case EffectWriteReversible:
		if human {
			if req.TargetAutoAllow {
				return Allow
			}
			return RequireConfirmation
		}
	case EffectWriteExternal:
		if human && req.ScopedGrant {
			return Allow
		}
		if human || operator {
			return RequireConfirmation
		}
	case EffectDestructive:
		if human {
			return RequireConfirmation
		}
	}
	return Deny
}
