// Package auth provides the compile-time capability token for authenticated requests.
package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// sessionTokenWindow is the maximum age of a wbt_session token we will accept.
const sessionTokenWindow = 24 * time.Hour

// Authorized is an opaque capability token proving a request passed auth.
// The unexported field prevents external construction — only Authenticate()
// can produce one, so any handler that receives Authorized is guaranteed
// to have gone through the auth middleware.
//
// Compile-time guarantee: auth.Authorized{} OUTSIDE this package is a compile
// error because the unnamed field _ is unexported. External callers MUST obtain
// an Authorized value via Authenticate() or FromContext().
type Authorized struct {
	_ struct{}
}

// ContextKey is the Echo context key used to store/retrieve the Authorized token.
const ContextKey = "wbt_authorized"

// ErrUnauthorized is returned by Authenticate when no valid credential is found.
var ErrUnauthorized = errors.New("unauthorized")

// ErrSessionStore wraps a failed session lookup. The caller cannot tell whether
// the cookie is valid, so it must answer 503, never 401. [F1224-255]
var ErrSessionStore = errors.New("session store unavailable")

// SessionCookieName is the name of the browser session cookie.
const SessionCookieName = "wbt_session"

// Authenticate validates the X-API-Key header value (MCP / CLI / curl) and
// returns an Authorized token.
//
// apiKey is the expected API key (configured at startup); rawKey is the header
// value. Returns Authorized{} on success, ErrUnauthorized on failure.
func Authenticate(apiKey, rawKey string) (Authorized, error) {
	if rawKey != "" && subtle.ConstantTimeCompare([]byte(rawKey), []byte(apiKey)) == 1 {
		return Authorized{}, nil
	}
	return Authorized{}, ErrUnauthorized
}

// SessionLookup is the read half of websession.Store.
type SessionLookup interface {
	Lookup(ctx context.Context, tokenHash, fingerprint string, now time.Time) (websession.Session, bool, error)
}

// AuthenticateSession validates a wbt_session cookie value against the store
// (browser SPA). It only reads. The token is compared by its SHA-256, so what
// the database holds cannot be presented as a credential. [F1224-250] [F1224-261]
func AuthenticateSession(
	ctx context.Context, sessions SessionLookup, apiKey, token string, now time.Time,
) (Authorized, websession.Session, error) {
	if token == "" {
		return Authorized{}, websession.Session{}, ErrUnauthorized
	}
	sess, ok, err := sessions.Lookup(ctx, websession.HashToken(token), websession.Fingerprint(apiKey), now)
	if err != nil {
		return Authorized{}, websession.Session{}, fmt.Errorf("%w: %w", ErrSessionStore, err)
	}
	if !ok {
		return Authorized{}, websession.Session{}, ErrUnauthorized
	}
	return Authorized{}, sess, nil
}

type sessionIDKey struct{}

// WithSessionID records which web session authorised the request.
func WithSessionID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, sessionIDKey{}, id)
}

// SessionID returns the web session that authorised the request. ok is false
// for X-API-Key requests.
func SessionID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(sessionIDKey{}).(uuid.UUID)
	return id, ok
}

// SessionCookie is the one definition of the wbt_session cookie, used at login,
// on every re-send and at logout (maxAge < 0 clears it). [F1224-264]
//
// Secure=true when APP_ENV=production (set by Railway operator config) or when
// the connection itself is TLS. We deliberately do NOT read X-Forwarded-Proto:
// that header is client-controllable when no trusted-proxy CIDR is configured,
// so an attacker on plain HTTP could spoof "https" (M-4).
func SessionCookie(value string, maxAge int, tls bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   os.Getenv("APP_ENV") == "production" || tls,
		SameSite: http.SameSiteStrictMode,
	}
}

// FromContext retrieves the Authorized token from an Echo context.
// Returns (Authorized{}, false) if the context does not carry a valid token —
// this provides runtime type-safe enforcement: even if a malicious caller
// stores a non-Authorized value at ContextKey, the type assertion fails safely.
func FromContext(c echo.Context) (Authorized, bool) {
	v := c.Get(ContextKey)
	if v == nil {
		return Authorized{}, false
	}
	a, ok := v.(Authorized)
	return a, ok
}

// SessionExpiresAt returns when a session token issued by IssueSession stops
// being accepted: its issue time plus sessionTokenWindow. It only parses the
// issue time and does NOT check the signature, so call it only for a token
// that has already passed Authenticate. A long-lived connection opened with
// the token uses it to end no later than the credential. [SE229-02]
func SessionExpiresAt(token string) (time.Time, bool) {
	ts, _, ok := strings.Cut(token, ".")
	if !ok || ts == "" {
		return time.Time{}, false
	}
	unixSec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(unixSec, 0).Add(sessionTokenWindow), true
}
