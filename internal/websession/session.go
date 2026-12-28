// Package websession holds browser login sessions: the random credential the
// wbt_session cookie carries, and the store contract both backends implement.
// The database only ever sees the SHA-256 of the credential. [F1224-250]
package websession

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const (
	// TTL is the idle timeout: a session expires this long after its last use.
	// There is deliberately no absolute cap (decision c65bdb45).
	TTL = 30 * 24 * time.Hour
	// TouchInterval is how stale last_seen_at must be before a use writes it.
	TouchInterval = time.Hour
	// MaxPerFingerprint caps the live sessions of one API key.
	MaxPerFingerprint = 100

	maxUserAgentRunes = 200
	tokenBytes        = 32
	fingerprintLabel  = "wbt-web-session-v1"
)

// Session is one logged-in device. It never carries the credential or its hash.
type Session struct {
	ID         uuid.UUID
	UserAgent  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
}

// NewSession is what a login stores.
type NewSession struct {
	TokenHash   string
	Fingerprint string
	UserAgent   string
}

// Store keeps web sessions. Every time is supplied by the caller; no
// implementation may use the database clock.
type Store interface {
	// Create deletes the row of replaceTokenHash (when non-empty) and the
	// expired rows of the fingerprint, applies MaxPerFingerprint and inserts,
	// all in one transaction. [F1224-263]
	Create(ctx context.Context, s NewSession, replaceTokenHash string, now time.Time) (Session, error)
	// Lookup returns the live session matching the hash and the fingerprint.
	Lookup(ctx context.Context, tokenHash, fingerprint string, now time.Time) (Session, bool, error)
	// Touch extends a live session that was last seen more than TouchInterval
	// ago. It only updates; false means nothing was written. [F1224-251] [F1224-252]
	Touch(ctx context.Context, id uuid.UUID, now time.Time) (bool, error)
	// List returns the live sessions of the fingerprint, newest use first.
	List(ctx context.Context, fingerprint string, now time.Time) ([]Session, error)
	// Delete removes one session of the fingerprint.
	Delete(ctx context.Context, id uuid.UUID, fingerprint string) (bool, error)
	// PruneOlderThan deletes sessions that expired before cutoff. [F1224-260]
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// NewToken returns a fresh cookie credential: 32 random bytes as unpadded
// base64url (43 characters). [F1224-250]
func NewToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("websession: read random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken is what the database stores and what lookups compare.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Fingerprint binds a session to the API key it was issued under, so changing
// the key hides every earlier session. [F1224-253]
func Fingerprint(apiKey string) string {
	mac := hmac.New(sha256.New, []byte(apiKey))
	_, _ = mac.Write([]byte(fingerprintLabel)) // hash.Hash never returns an error
	return hex.EncodeToString(mac.Sum(nil))
}

// SanitizeUserAgent drops invalid UTF-8 and control characters and caps the
// text at 200 runes before it is stored. [F1224-267]
func SanitizeUserAgent(ua string) string {
	out := make([]rune, 0, maxUserAgentRunes)
	for _, r := range strings.ToValidUTF8(ua, "") {
		if unicode.IsControl(r) {
			continue
		}
		if len(out) == maxUserAgentRunes {
			break
		}
		out = append(out, r)
	}
	return string(out)
}
