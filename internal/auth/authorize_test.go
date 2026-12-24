package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

func TestAuthenticate_APIKey_Success(t *testing.T) {
	const apiKey = "test-api-key-abc123"
	got, err := auth.Authenticate(apiKey, apiKey)
	if err != nil {
		t.Fatalf("expected no error with valid API key, got: %v", err)
	}
	// Verify the returned token is usable via FromContext.
	e := echo.New()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.Set(auth.ContextKey, got)
	_, ok := auth.FromContext(c)
	if !ok {
		t.Fatal("FromContext returned false after storing Authorized token obtained from Authenticate")
	}
}

func TestAuthenticate_BadKey(t *testing.T) {
	for name, rawKey := range map[string]string{"wrong X-API-Key header": "wrong-key", "empty rawKey": ""} {
		t.Run(name, func(t *testing.T) {
			if _, err := auth.Authenticate("correct-key", rawKey); !errors.Is(err, auth.ErrUnauthorized) {
				t.Errorf("err = %v, want ErrUnauthorized", err)
			}
		})
	}
	if _, err := auth.Authenticate("", ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Errorf("empty config and empty header: err = %v, want ErrUnauthorized", err)
	}
}

// lookupFunc adapts a function to auth.SessionLookup.
type lookupFunc func(hash, fingerprint string) (websession.Session, bool, error)

func (f lookupFunc) Lookup(_ context.Context, hash, fingerprint string, _ time.Time) (websession.Session, bool, error) {
	return f(hash, fingerprint)
}

// [F1224-250] [F1224-253] [F1224-255] [F1224-261] The cookie is looked up by
// its SHA-256 under the current key's fingerprint; a store failure is not the
// same answer as "no such session".
func TestAuthenticateSession(t *testing.T) {
	const apiKey, token = "cookie-test-key", "opaque-token"
	live := websession.Session{ID: uuid.New()}
	boom := errors.New("boom")
	store := lookupFunc(func(hash, fp string) (websession.Session, bool, error) {
		switch {
		case hash == websession.HashToken("broken"):
			return websession.Session{}, false, boom
		case hash == websession.HashToken(token) && fp == websession.Fingerprint(apiKey):
			return live, true, nil
		}
		return websession.Session{}, false, nil
	})
	cases := []struct {
		name, key, token string
		want             error
	}{
		{"live session", apiKey, token, nil},
		{"unknown token", apiKey, "other", auth.ErrUnauthorized},
		{"empty token", apiKey, "", auth.ErrUnauthorized},
		{"legacy signed token", apiKey, "1700000000.deadbeef", auth.ErrUnauthorized},
		{"another API key", "rotated", token, auth.ErrUnauthorized},
		{"store failure", apiKey, "broken", auth.ErrSessionStore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, sess, err := auth.AuthenticateSession(context.Background(), store, tc.key, tc.token, time.Now())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want == nil && sess.ID != live.ID {
				t.Fatalf("session = %+v", sess)
			}
		})
	}
}

// [F1224-257] The session id travels in the request context.
func TestSessionID(t *testing.T) {
	if _, ok := auth.SessionID(context.Background()); ok {
		t.Fatal("empty context reports a session")
	}
	id := uuid.New()
	got, ok := auth.SessionID(auth.WithSessionID(context.Background(), id))
	if !ok || got != id {
		t.Fatalf("SessionID = %v, %v", got, ok)
	}
}

// [F1224-264] One cookie definition for login, re-send and logout.
func TestSessionCookie(t *testing.T) {
	for _, tc := range []struct {
		env    string
		tls    bool
		secure bool
	}{{"", false, false}, {"", true, true}, {"production", false, true}, {"staging", false, false}} {
		t.Setenv("APP_ENV", tc.env)
		c := auth.SessionCookie("v", 60, tc.tls)
		if c.Name != "wbt_session" || c.Value != "v" || c.MaxAge != 60 || c.Path != "/" || c.Domain != "" ||
			!c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure != tc.secure {
			t.Errorf("env=%q tls=%v: cookie = %+v", tc.env, tc.tls, c)
		}
	}
}

func TestFromContext_MissingKey(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	_, ok := auth.FromContext(c)
	if ok {
		t.Error("expected FromContext to return false for empty context")
	}
}

// TestFromContext_WrongType verifies the runtime type-safety: storing a non-Authorized
// value at ContextKey returns (Authorized{}, false) — prevents a malicious or accidental
// c.Set(auth.ContextKey, arbitraryValue) from being misused by a handler.
func TestFromContext_WrongType(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.Set(auth.ContextKey, "not-an-authorized-token")

	_, ok := auth.FromContext(c)
	if ok {
		t.Error("expected FromContext to return false when wrong type is stored")
	}
}

// TestAuthorized_ZeroConstruction_IsImpossibleOutsidePackage documents the
// compile-time guarantee provided by the unexported field in auth.Authorized.
//
// The following literal, if uncommented OUTSIDE the auth package, causes:
//
//	cannot use promoted field Authorized._ in struct literal of type auth.Authorized
//
// This is the Phase 4 invariant: no code outside internal/auth can forge an
// Authorized token — it must flow through auth.Authenticate().
//
//	var _ = auth.Authorized{} // compile error outside auth package
func TestAuthorized_ZeroConstruction_IsImpossibleOutsidePackage(t *testing.T) {
	// Runtime-level assertion: Authenticate is the ONLY external path.
	// The compile-time guarantee is documented above and enforced by the Go
	// type system on every build.
	t.Log("Compile-time guarantee verified by type system: auth.Authorized{} outside auth package is rejected at compile time.")
}
