package policy

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// [F1224-40] Bad input and an expiry that is not in the future never become a token.
func TestNewApprovalToken_RejectsInvalidInput(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	good := ApprovalBinding{
		Capability: "repo.write", CapabilityVersion: "1", TargetHash: "sha256:ab",
		PrincipalKind: KindHuman, PrincipalID: "id-a",
	}
	long := strings.Repeat("a", 256)
	type tc struct {
		name    string
		binding ApprovalBinding
		expires time.Time
		wantErr bool
	}
	cases := []tc{
		{"ordinary", good, now.Add(time.Minute), false},
		{"every field at 256 bytes", ApprovalBinding{long, long, long, long, long}, now.Add(time.Minute), false},
		{"expiry equals now", good, now, true},
		{"expiry before now", good, now.Add(-time.Second), true},
		{"expiry within the same millisecond", good, now.Add(time.Microsecond), true},
	}
	fields := map[string]func(*ApprovalBinding) *string{
		"capability":         func(b *ApprovalBinding) *string { return &b.Capability },
		"capability_version": func(b *ApprovalBinding) *string { return &b.CapabilityVersion },
		"target_hash":        func(b *ApprovalBinding) *string { return &b.TargetHash },
		"principal_kind":     func(b *ApprovalBinding) *string { return &b.PrincipalKind },
		"principal_id":       func(b *ApprovalBinding) *string { return &b.PrincipalID },
	}
	bad := map[string]string{"empty": "", "NUL": "a\x00b", "bad UTF-8": "a\xffb", "257 bytes": long + "a"}
	for field, ptr := range fields {
		for kind, value := range bad {
			b := good
			*ptr(&b) = value
			cases = append(cases, tc{field + " " + kind, b, now.Add(time.Minute), true})
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tok, err := NewApprovalToken(c.binding, c.expires, now)
			if c.wantErr {
				if !errors.Is(err, ErrInvalidApproval) {
					t.Fatalf("err = %v, want ErrInvalidApproval", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if tok.ID == uuid.Nil || tok.ApprovalBinding != c.binding || tok.ConsumedAt != nil {
				t.Errorf("token = %+v, want a fresh id, the same binding, unconsumed", tok)
			}
			if !tok.ExpiresAt.Equal(c.expires) || !tok.CreatedAt.Equal(now) {
				t.Errorf("times = %v / %v, want %v / %v", tok.ExpiresAt, tok.CreatedAt, c.expires, now)
			}
		})
	}
}

// [F1224-50] The hash format is fixed; the value is SHA-256 of empty input.
func TestTargetHash_Format(t *testing.T) {
	const want = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := TargetHash([]byte{}); got != want {
		t.Errorf("TargetHash(empty) = %q, want %q", got, want)
	}
}
