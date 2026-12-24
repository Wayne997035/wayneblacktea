package capability

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/google/uuid"
)

// ApprovalTTL is how long a proposed write stays approvable. It is what the
// server passes to WithApprovals. [F1224-295]
const ApprovalTTL = 24 * time.Hour

// Approval errors. Callers match them with errors.Is.
var (
	ErrApprovalNotFound    = errors.New("capability: approval not found")
	ErrAlreadyDecided      = errors.New("capability: approval already decided")
	ErrApprovalExpired     = errors.New("capability: approval expired")
	ErrTargetChanged       = errors.New("capability: approval target changed")
	ErrApprovalUnavailable = errors.New("capability: approval unavailable")
)

// Approvable is a capability that runs only after the user approves what it
// will write. Apply writes through w, inside the decision transaction.
type Approvable interface {
	Capability
	Apply(ctx context.Context, w TxWriter, req Request) (resultID uuid.UUID, err error)
	// Canonical checks structure and characters only, never the clock. Approve
	// re-runs it and the result must equal the stored bytes.
	Canonical(args json.RawMessage) (json.RawMessage, error)
}

// TxWriter is what an approved capability may write.
type TxWriter interface {
	CreateTask(ctx context.Context, p gtd.CreateTaskParams) (uuid.UUID, error)
}

// ApprovalState is the stored state of a proposal. "expired" is derived when
// read and never stored.
type ApprovalState string

// ApprovalState values.
const (
	StateAwaiting ApprovalState = "awaiting"
	StateExecuted ApprovalState = "executed"
	StateRejected ApprovalState = "rejected"
)

// ApprovalView is one proposal as the API shows it.
type ApprovalView struct {
	PresenceSessionID *uuid.UUID      `json:"-"` // read from the ledger, server use only
	ID                uuid.UUID       `json:"id"`
	Capability        string          `json:"capability"`
	CapabilityVersion string          `json:"capability_version"`
	Args              json.RawMessage `json:"args"`
	TargetHash        string          `json:"target_hash"`
	State             string          `json:"state"` // awaiting | executed | rejected | expired
	CreatedAt         time.Time       `json:"created_at"`
	ExpiresAt         time.Time       `json:"expires_at"`
	DecidedAt         *time.Time      `json:"decided_at"`
	TaskID            *uuid.UUID      `json:"task_id"`
}

// NewApproval is one proposal to store.
type NewApproval struct {
	ActionID                      uuid.UUID
	PresenceSessionID             *uuid.UUID
	Capability, CapabilityVersion string
	ArgsJSON                      []byte
	Binding                       policy.ApprovalBinding
	CreatedAt, ExpiresAt          time.Time
}

// StoredApproval is one proposal as read back.
type StoredApproval struct {
	NewApproval
	ApprovalID uuid.UUID
	State      ApprovalState
	ResultID   *uuid.UUID
	DecidedAt  *time.Time
}

// ApprovalLedger stores proposals. PGApprovalLedger and sqlite.ApprovalLedger
// implement it; they only run SQL, every decision is made by the Gateway.
type ApprovalLedger interface {
	// Propose stores the token, the proposal and runtime_actions.approval_id in
	// one transaction.
	Propose(ctx context.Context, n NewApproval) error
	// List returns at most limit proposals: awaiting ones whose expiry is not
	// before since, and decided ones decided not before since. Awaiting ones
	// that have not expired come first, newest first.
	List(ctx context.Context, since time.Time, limit int) ([]StoredApproval, error)
	// WithDecisionTx commits only when fn returns nil.
	WithDecisionTx(ctx context.Context, fn func(DecisionTx) error) error
	// PruneOlderThan deletes proposals created before cutoff.
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// DecisionTx is the transaction one decision runs in.
type DecisionTx interface {
	TxWriter
	// Lock reads and locks the proposal; no row is ErrApprovalNotFound.
	Lock(ctx context.Context, actionID uuid.UUID) (StoredApproval, error)
	Consume(ctx context.Context, approvalID uuid.UUID, b policy.ApprovalBinding) error
	MarkExecuted(ctx context.Context, actionID, taskID uuid.UUID, at time.Time) error
	MarkRejected(ctx context.Context, actionID uuid.UUID, at time.Time) error
	// Audit updates the runtime_actions row; no row is an error.
	Audit(ctx context.Context, actionID uuid.UUID, s Status, errorCode string, finishedAt *time.Time) error
}

// WithApprovals lets the Gateway propose writes into l instead of refusing
// them. A proposal lives for ttl; now is the clock (nil means time.Now).
func (g *Gateway) WithApprovals(l ApprovalLedger, ttl time.Duration, now func() time.Time) *Gateway {
	if now == nil {
		now = time.Now
	}
	g.ledger, g.ttl, g.now = l, ttl, now
	return g
}

// describer words the sentence shown to the user instead of a model answer.
type describer interface {
	Proposed(args json.RawMessage) string
}

const genericProposal = "Proposed a change. Nothing is changed until the user approves it on screen."

func proposalSentence(c Approvable, args json.RawMessage) string {
	if d, ok := c.(describer); ok {
		return d.Proposed(args)
	}
	return genericProposal
}

// clock is the approval clock at the precision both backends store.
func (g *Gateway) clock() time.Time { return g.now().UTC().Truncate(time.Millisecond) }

// Pending lists the proposals the user should see.
func (g *Gateway) Pending(_ context.Context) ([]ApprovalView, error) {
	return nil, ErrApprovalUnavailable
}

// Approve runs the proposal the user agreed to.
func (g *Gateway) Approve(
	_ context.Context, _ uuid.UUID, _ policy.Principal, _ string,
) (view ApprovalView, changed bool, err error) {
	return ApprovalView{}, false, ErrApprovalUnavailable
}

// Reject closes the proposal without running it.
func (g *Gateway) Reject(
	_ context.Context, _ uuid.UUID, _ policy.Principal,
) (view ApprovalView, changed bool, err error) {
	return ApprovalView{}, false, ErrApprovalUnavailable
}
