// Package capability is the Capability Gateway: the model only proposes which
// capability to use, and execution happens solely through Gateway.Invoke, which
// leaves an audit row for every proposal. The package must not import
// internal/runtime, internal/storage or internal/mcp.
package capability

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	"github.com/google/uuid"
)

// EffectClass is policy.Effect; there is no second enum.
type EffectClass = policy.Effect

// IdempotencyClass says whether a repeated execution is safe.
type IdempotencyClass string

// IdempotencyClass values.
const (
	IdempotencyRetrySafe IdempotencyClass = "retry_safe"
	IdempotencyNone      IdempotencyClass = "none"
)

// VerificationMode says how a result is verified after execution.
type VerificationMode string

// VerificationNone means the result is taken as is.
const VerificationNone VerificationMode = "none"

// Spec describes a capability.
type Spec struct {
	Name             string
	Version          string
	EffectClass      EffectClass
	RiskTier         risk.Tier
	Timeout          time.Duration
	Idempotency      IdempotencyClass
	RequiredScopes   []string
	VerificationMode VerificationMode
}

// Request is what a capability receives. Args is the normalised JSON.
type Request struct {
	RunID  uuid.UUID
	TurnID *uuid.UUID
	Args   json.RawMessage
}

// Result is what a capability returns. Evidence is text for the model.
type Result struct {
	Evidence string
}

// Capability is one thing the model may ask for.
type Capability interface {
	Spec() Spec
	Execute(ctx context.Context, req Request) (Result, error)
}

// Registration is a capability plus its model-facing declaration. Normalize
// validates the raw arguments and returns their canonical JSON.
type Registration struct {
	Capability  Capability
	Description string
	InputSchema json.RawMessage
	Normalize   func(raw json.RawMessage) (json.RawMessage, error)
}

// Declaration is what the model is told about a capability.
type Declaration struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// Invocation is one proposal from the model. Name and Args are untrusted.
type Invocation struct {
	RunID     uuid.UUID
	TurnID    *uuid.UUID
	Principal policy.Principal
	Name      string
	Args      json.RawMessage
	// PresenceSessionID is the conversation the proposal came from, kept with
	// an approval so the outcome can be reported back to it.
	PresenceSessionID *uuid.UUID
}

// Status is the state of an action; the values match the table CHECK.
type Status string

// Status values.
const (
	StatusPending  Status = "pending"
	StatusAllowed  Status = "allowed"
	StatusDenied   Status = "denied"
	StatusExecuted Status = "executed"
	StatusFailed   Status = "failed"
)

// Outcome is the result of Invoke.
type Outcome struct {
	ActionID       uuid.UUID
	Capability     string
	Version        string
	EffectClass    EffectClass
	RiskTier       risk.Tier
	Decision       policy.Decision
	Status         Status
	ErrorCode      string
	Evidence       string
	NormalizedArgs string
	StartedAt      time.Time
	FinishedAt     time.Time
}
