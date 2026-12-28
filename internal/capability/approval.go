package capability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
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

// The pending list: everything still awaiting, then what was decided or ran out
// within recentWindow, up to pendingLimit. [F1224-303]
const (
	pendingLimit = 20
	recentWindow = 24 * time.Hour
)

// Error codes a decision writes to the audit row.
const (
	errCodeApprovalExpired = "approval_expired"
	errCodeTargetChanged   = "target_changed"
	errCodeUserRejected    = "user_rejected"
)

// viewExpired is ApprovalView.State of an awaiting proposal past its expiry.
const viewExpired = "expired"

// Pending lists the proposals the user should see, newest first.
func (g *Gateway) Pending(ctx context.Context) ([]ApprovalView, error) {
	if g.ledger == nil {
		return nil, ErrApprovalUnavailable
	}
	now := g.clock()
	records, err := g.ledger.List(ctx, now.Add(-recentWindow), pendingLimit)
	if err != nil {
		slog.Warn("capability approval: list failed", "error", err)
		return nil, ErrApprovalUnavailable
	}
	slices.SortStableFunc(records, func(a, b StoredApproval) int { return b.CreatedAt.Compare(a.CreatedAt) })
	views := make([]ApprovalView, 0, len(records))
	for _, r := range records {
		views = append(views, approvalView(r, now))
	}
	return views, nil
}

// Approve runs the proposal the user agreed to: the arguments they saw,
// identified by targetHash. changed is true only for the call that made the
// decision. [F1224-293] [F1224-304]
func (g *Gateway) Approve(
	ctx context.Context, id uuid.UUID, p policy.Principal, targetHash string,
) (view ApprovalView, changed bool, err error) {
	return g.decide(ctx, id, p, StateExecuted, targetHash)
}

// Reject closes the proposal without running it. changed is true only for the
// call that made the decision. [F1224-304]
func (g *Gateway) Reject(
	ctx context.Context, id uuid.UUID, p policy.Principal,
) (view ApprovalView, changed bool, err error) {
	return g.decide(ctx, id, p, StateRejected, "")
}

// verdict is the outcome of one decision. refusal is a ruling about the
// proposal: what was written to record it is committed, then it is returned.
type verdict struct {
	view    ApprovalView
	changed bool
	refusal error
}

// decide runs one decision in one transaction. Only the human may decide, and
// that is checked before anything is read. [F1224-294] [F1224-297]
// Its log lines carry ids, the decision and the reason, never the arguments:
// they are the user's text. [F1224-307]
func (g *Gateway) decide(
	ctx context.Context, id uuid.UUID, p policy.Principal, want ApprovalState, targetHash string,
) (ApprovalView, bool, error) {
	if g.ledger == nil || p.Kind != policy.KindHuman {
		return ApprovalView{}, false, ErrApprovalUnavailable
	}
	var v verdict
	err := g.ledger.WithDecisionTx(ctx, func(tx DecisionTx) error {
		var err error
		v, err = g.rule(ctx, tx, id, p, want, targetHash)
		return err
	})
	switch {
	case errors.Is(err, ErrApprovalNotFound):
		return ApprovalView{}, false, ErrApprovalNotFound
	case err != nil:
		slog.Warn("capability approval: decision rolled back", "action_id", id, "decision", string(want), "error", err)
		return ApprovalView{}, false, ErrApprovalUnavailable
	case v.refusal != nil:
		slog.Info("capability approval: refused", "action_id", id, "decision", string(want), "reason", v.refusal)
		return ApprovalView{}, false, v.refusal
	}
	slog.Info("capability approval: decided", "action_id", id, "decision", string(want), "changed", v.changed)
	return v.view, v.changed, nil
}

// rule looks at the state first and the expiry second, so a decided proposal
// answers the same however late the decision is repeated, and its audit row is
// never rewritten. [F1224-295] [F1224-305]
func (g *Gateway) rule(
	ctx context.Context, tx DecisionTx, id uuid.UUID, p policy.Principal, want ApprovalState, targetHash string,
) (verdict, error) {
	rec, err := tx.Lock(ctx, id)
	if err != nil {
		return verdict{}, fmt.Errorf("lock: %w", err)
	}
	now := g.clock()
	if rec.State != StateAwaiting {
		if rec.State != want {
			return verdict{refusal: ErrAlreadyDecided}, nil
		}
		return verdict{view: approvalView(rec, now)}, nil
	}
	// Approve gets this from the token; Reject spends none, so it checks here.
	// [F1224-304]
	if want == StateRejected && (p.Kind != rec.Binding.PrincipalKind || p.ID != rec.Binding.PrincipalID) {
		return verdict{}, errors.New("not the principal the proposal was made for")
	}
	if !now.Before(rec.ExpiresAt) {
		return refuse(ctx, tx, id, ErrApprovalExpired, StatusDenied, errCodeApprovalExpired, &now)
	}
	if want == StateRejected {
		return reject(ctx, tx, rec, now)
	}
	return g.run(ctx, tx, rec, p, targetHash, now)
}

// refuse writes why the proposal was not run; that record is committed.
func refuse(
	ctx context.Context, tx DecisionTx, id uuid.UUID, refusal error, s Status, errorCode string, finishedAt *time.Time,
) (verdict, error) {
	if err := tx.Audit(ctx, id, s, errorCode, finishedAt); err != nil {
		return verdict{}, fmt.Errorf("audit: %w", err)
	}
	return verdict{refusal: refusal}, nil
}

func reject(ctx context.Context, tx DecisionTx, rec StoredApproval, now time.Time) (verdict, error) {
	if err := tx.MarkRejected(ctx, rec.ActionID, now); err != nil {
		return verdict{}, fmt.Errorf("mark rejected: %w", err)
	}
	if err := tx.Audit(ctx, rec.ActionID, StatusDenied, errCodeUserRejected, &now); err != nil {
		return verdict{}, fmt.Errorf("audit: %w", err)
	}
	rec.State, rec.DecidedAt = StateRejected, &now
	return verdict{view: approvalView(rec, now), changed: true}, nil
}

// run re-checks what was approved, spends the token and writes, all inside tx.
// The token is bound to the principal calling now, not to the stored one.
// [F1224-296] [F1224-297]
func (g *Gateway) run(
	ctx context.Context, tx DecisionTx, rec StoredApproval, p policy.Principal, targetHash string, now time.Time,
) (verdict, error) {
	capa, ok := g.unchanged(rec, targetHash)
	if !ok {
		return refuse(ctx, tx, rec.ActionID, ErrTargetChanged, StatusPending, errCodeTargetChanged, nil)
	}
	spec := capa.Spec()
	decision, err := policy.Authorize(ctx, policy.Request{Principal: p, Effect: spec.EffectClass, RiskTier: spec.RiskTier})
	if err != nil || decision != policy.RequireConfirmation || spec.EffectClass != policy.EffectWriteReversible {
		return verdict{}, fmt.Errorf("policy does not ask for confirmation: decision=%s err=%v", decision, err)
	}
	if err := tx.Consume(ctx, rec.ApprovalID, policy.ApprovalBinding{
		Capability:        rec.Capability,
		CapabilityVersion: rec.CapabilityVersion,
		TargetHash:        policy.TargetHash(rec.ArgsJSON),
		PrincipalKind:     p.Kind,
		PrincipalID:       p.ID,
	}); err != nil {
		return verdict{}, fmt.Errorf("consume: %w", err)
	}
	// The write is bounded like Execute; running out of time rolls the whole
	// decision back, so the proposal can be approved again. [F1224-455]
	applyCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	taskID, err := capa.Apply(applyCtx, tx, Request{Args: rec.ArgsJSON})
	if err != nil {
		return verdict{}, fmt.Errorf("apply: %w", err)
	}
	if err := tx.MarkExecuted(ctx, rec.ActionID, taskID, now); err != nil {
		return verdict{}, fmt.Errorf("mark executed: %w", err)
	}
	if err := tx.Audit(ctx, rec.ActionID, StatusExecuted, "", &now); err != nil {
		return verdict{}, fmt.Errorf("audit: %w", err)
	}
	rec.State, rec.ResultID, rec.DecidedAt = StateExecuted, &taskID, &now
	return verdict{view: approvalView(rec, now), changed: true}, nil
}

// unchanged reports whether what would run now is what the user was shown: the
// capability is still registered at that version, the hash the caller saw, the
// stored hash and the stored arguments agree, and the arguments are still
// canonical. [F1224-296]
func (g *Gateway) unchanged(rec StoredApproval, targetHash string) (Approvable, bool) {
	e, ok := g.reg.entries[rec.Capability]
	if !ok || e.spec.Version != rec.CapabilityVersion {
		return nil, false
	}
	capa, ok := e.reg.Capability.(Approvable)
	if !ok || targetHash != rec.Binding.TargetHash || policy.TargetHash(rec.ArgsJSON) != rec.Binding.TargetHash {
		return nil, false
	}
	canonical, err := capa.Canonical(rec.ArgsJSON)
	if err != nil || !bytes.Equal(canonical, rec.ArgsJSON) {
		return nil, false
	}
	return capa, true
}

func approvalView(r StoredApproval, now time.Time) ApprovalView {
	state := string(r.State)
	if r.State == StateAwaiting && !now.Before(r.ExpiresAt) {
		state = viewExpired
	}
	return ApprovalView{
		PresenceSessionID: r.PresenceSessionID,
		ID:                r.ActionID,
		Capability:        r.Capability,
		CapabilityVersion: r.CapabilityVersion,
		Args:              json.RawMessage(r.ArgsJSON),
		TargetHash:        r.Binding.TargetHash,
		State:             state,
		CreatedAt:         r.CreatedAt,
		ExpiresAt:         r.ExpiresAt,
		DecidedAt:         r.DecidedAt,
		TaskID:            r.ResultID,
	}
}
