package policy

// Approval tokens: server-side, single-use grants. The functions here are pure;
// the single-use guarantee itself is held by one UPDATE in each ApprovalStore
// (approval_store.go and internal/storage/sqlite/action_approval.go).

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// maxBindingBytes caps each ApprovalBinding field.
const maxBindingBytes = 256

// ApprovalBinding is what an approval is good for: one capability at one
// version, one argument hash, one principal.
type ApprovalBinding struct{ Capability, CapabilityVersion, TargetHash, PrincipalKind, PrincipalID string }

// ApprovalToken is one server-side grant.
type ApprovalToken struct {
	ID uuid.UUID
	ApprovalBinding
	ExpiresAt  time.Time
	ConsumedAt *time.Time
	CreatedAt  time.Time
}

var (
	// ErrInvalidApproval reports bad input to Create.
	ErrInvalidApproval = errors.New("policy: invalid approval")
	// ErrApprovalRejected reports that Validate or Consume did not hold. It
	// never says which condition failed.
	ErrApprovalRejected = errors.New("policy: approval rejected")
)

// Valid reports whether every field is non-empty, valid UTF-8, free of NUL and
// at most 256 bytes: values both backends can store and compare. [F1224-40]
func (b ApprovalBinding) Valid() bool {
	for _, v := range []string{b.Capability, b.CapabilityVersion, b.TargetHash, b.PrincipalKind, b.PrincipalID} {
		if v == "" || len(v) > maxBindingBytes || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return false
		}
	}
	return true
}

// TargetHash returns "sha256:" plus 64 lowercase hex digits of the canonical
// arguments. [F1224-50]
func TargetHash(canonicalArgs []byte) string {
	sum := sha256.Sum256(canonicalArgs)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// approvalTime is the stored precision of every approval timestamp.
func approvalTime(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

// NewApprovalToken builds a fresh token. An invalid binding, or an expiry not
// after now, is ErrInvalidApproval. [F1224-40]
func NewApprovalToken(b ApprovalBinding, expiresAt, now time.Time) (ApprovalToken, error) {
	expiresAt, now = approvalTime(expiresAt), approvalTime(now)
	if !b.Valid() || !expiresAt.After(now) {
		return ApprovalToken{}, ErrInvalidApproval
	}
	return ApprovalToken{ID: uuid.New(), ApprovalBinding: b, ExpiresAt: expiresAt, CreatedAt: now}, nil
}

// CheckApproval applies to a loaded token the conditions Consume puts in its
// WHERE clause. [F1224-47]
func CheckApproval(tok ApprovalToken, b ApprovalBinding, now time.Time) error {
	ok := b.Valid() &&
		tok.Capability == b.Capability &&
		tok.CapabilityVersion == b.CapabilityVersion &&
		subtle.ConstantTimeCompare([]byte(tok.TargetHash), []byte(b.TargetHash)) == 1 &&
		tok.PrincipalKind == b.PrincipalKind &&
		tok.PrincipalID == b.PrincipalID &&
		tok.ConsumedAt == nil &&
		tok.ExpiresAt.After(approvalTime(now))
	if !ok {
		return ErrApprovalRejected
	}
	return nil
}

// ApprovalStore persists approvals. Callers MUST treat every error from
// Validate and Consume as a refusal.
type ApprovalStore interface {
	Create(ctx context.Context, b ApprovalBinding, expiresAt time.Time) (ApprovalToken, error)
	Validate(ctx context.Context, id uuid.UUID, b ApprovalBinding) error
	Consume(ctx context.Context, id uuid.UUID, b ApprovalBinding) error
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}
