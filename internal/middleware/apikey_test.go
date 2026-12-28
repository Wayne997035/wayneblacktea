package middleware_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

const (
	mwKey    = "mw-test-key"
	mwOrigin = "https://app.example"
)

// gate is the middleware over a real SQLite session store and a settable clock.
type gate struct {
	store websession.Store
	e     *echo.Echo
	now   time.Time
}

func newGate(t *testing.T, store websession.Store) *gate {
	t.Helper()
	if store == nil {
		db, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "mw.db"), "")
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		store = wbtsqlite.NewWebSessionStore(db)
	}
	g := &gate{store: store, e: echo.New(), now: time.Now().UTC().Truncate(time.Millisecond)}
	g.e.Use(apimw.APIKeyMiddleware(mwKey, store, mwOrigin, func() time.Time { return g.now }))
	g.e.Any("/test", func(c echo.Context) error { return c.String(http.StatusOK, "ok") })
	return g
}

// login stores a session last used at the given time and returns its cookie value.
func (g *gate) login(t *testing.T, at time.Time) string {
	t.Helper()
	token, err := websession.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	if _, err := g.store.Create(context.Background(), websession.NewSession{
		TokenHash: websession.HashToken(token), Fingerprint: websession.Fingerprint(mwKey),
	}, "", at); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return token
}

func (g *gate) do(method, cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, "/test", nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: cookie})
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	g.e.ServeHTTP(rec, req)
	return rec
}

func sessionCookieOf(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != apimw.WbtSessionCookie {
		t.Fatalf("Set-Cookie = %v, want exactly one wbt_session", rec.Header().Values("Set-Cookie"))
	}
	return cookies[0]
}

func (g *gate) lastSeen(t *testing.T) time.Time {
	t.Helper()
	list, err := g.store.List(context.Background(), websession.Fingerprint(mwKey), g.now)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v; want one row", list, err)
	}
	return list[0].LastSeenAt
}

func setupEchoWithMiddleware(configuredKey string) *echo.Echo {
	e := echo.New()
	e.Use(apimw.APIKeyMiddleware(configuredKey, nil, "", nil))
	e.GET("/test", func(c echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})
	return e
}

func doRequest(e *echo.Echo, headerKey string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
	if headerKey != "" {
		req.Header.Set("X-API-Key", headerKey)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyMiddleware_ValidKey(t *testing.T) {
	const key = "super-secret-key"
	e := setupEchoWithMiddleware(key)
	rec := doRequest(e, key)
	if rec.Code != http.StatusOK {
		t.Errorf("valid key: got status %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestAPIKeyMiddleware_WrongKey(t *testing.T) {
	e := setupEchoWithMiddleware("correct-key")
	rec := doRequest(e, "wrong-key")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong key: got status %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("response body not valid JSON: %v", err)
	}
	if _, ok := body["error"]; !ok {
		t.Errorf("response body missing 'error' field, got: %v", body)
	}
}

func TestAPIKeyMiddleware_EmptyKey(t *testing.T) {
	// Header not set at all — doRequest skips Set when headerKey is "".
	e := setupEchoWithMiddleware("real-key")
	rec := doRequest(e, "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("empty header: got status %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("response body not valid JSON: %v", err)
	}
	if _, ok := body["error"]; !ok {
		t.Errorf("response body missing 'error' field, got: %v", body)
	}
}

// TestAPIKeyMiddleware_EmptyConfig verifies the behaviour when both
// the configured key and the incoming header value are empty strings.
// The middleware now checks whether X-API-Key is present before comparing;
// an absent header falls through to cookie auth which also fails → 401.
// Callers MUST configure a non-empty API key at startup.
func TestAPIKeyMiddleware_EmptyConfig(t *testing.T) {
	e := setupEchoWithMiddleware("") // configured with empty string
	// Send request with no X-API-Key header and no cookie → both paths fail.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	// No valid credential supplied → 401.
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("empty config + empty header: got status %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

// [F1224-254] Every cookie-authorised response re-sends the cookie, whether or
// not the row was written, so the browser's expiry follows the database's.
func TestAPIKeyMiddleware_ResendsCookieEveryResponse(t *testing.T) {
	t.Run("seen 59m ago: not written, cookie carries what is left", func(t *testing.T) {
		g := newGate(t, nil)
		seen := g.now.Add(-59 * time.Minute)
		token := g.login(t, seen)
		rec := g.do(http.MethodGet, token, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if got := g.lastSeen(t); !got.Equal(seen) {
			t.Fatalf("last_seen_at written: %v, want %v", got, seen)
		}
		c := sessionCookieOf(t, rec)
		if want := int((websession.TTL - 59*time.Minute) / time.Second); c.MaxAge != want || c.Value != token {
			t.Fatalf("cookie = %q MaxAge %d, want the same token and %d", c.Value, c.MaxAge, want)
		}
	})
	t.Run("seen 61m ago: written, cookie carries 30 days", func(t *testing.T) {
		g := newGate(t, nil)
		token := g.login(t, g.now.Add(-61*time.Minute))
		rec := g.do(http.MethodGet, token, "")
		if got := g.lastSeen(t); !got.Equal(g.now) {
			t.Fatalf("last_seen_at = %v, want %v", got, g.now)
		}
		if c := sessionCookieOf(t, rec); c.MaxAge != int(websession.TTL/time.Second) {
			t.Fatalf("MaxAge = %d", c.MaxAge)
		}
	})
	t.Run("row extended elsewhere: the next GET carries the new expiry", func(t *testing.T) {
		g := newGate(t, nil)
		token := g.login(t, g.now.Add(-61*time.Minute))
		list, err := g.store.List(context.Background(), websession.Fingerprint(mwKey), g.now)
		if err != nil || len(list) != 1 {
			t.Fatalf("List = %v, %v", list, err)
		}
		if ok, err := g.store.Touch(context.Background(), list[0].ID, g.now); err != nil || !ok {
			t.Fatalf("Touch = %v, %v", ok, err)
		}
		if c := sessionCookieOf(t, g.do(http.MethodGet, token, "")); c.MaxAge < int(websession.TTL/time.Second)-5 {
			t.Fatalf("MaxAge = %d, want about 30 days", c.MaxAge)
		}
	})
	t.Run("used daily for 40 days, never sees the login page", useDailyForFortyDays)
}

// useDailyForFortyDays keeps the cookie the way a browser does: it is dropped
// once the last Max-Age has passed.
func useDailyForFortyDays(t *testing.T) {
	g := newGate(t, nil)
	token := g.login(t, g.now)
	expires := g.now.Add(websession.TTL)
	g.now = g.now.Add(-time.Hour)
	for day := 1; day <= 40; day++ {
		g.now = g.now.Add(24 * time.Hour)
		if !g.now.Before(expires) {
			t.Fatalf("day %d: the browser cookie expired", day)
		}
		rec := g.do(http.MethodGet, token, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("day %d: status %d", day, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			expires = g.now.Add(time.Duration(c.MaxAge) * time.Second)
		}
	}
}

// brokenStore fails every read and counts them.
type brokenStore struct {
	websession.Store
	lookups int
}

func (b *brokenStore) Lookup(context.Context, string, string, time.Time) (websession.Session, bool, error) {
	b.lookups++
	return websession.Session{}, false, errors.New("database down")
}

// [F1224-255] A failed lookup is 503, not 401, and clears nothing.
func TestAPIKeyMiddleware_StoreErrorIs503(t *testing.T) {
	store := &brokenStore{}
	g := newGate(t, store)
	rec := g.do(http.MethodGet, "some-token", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("Set-Cookie = %v, want none", got)
	}
	// X-API-Key never reads the sessions.
	store.lookups = 0
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/test", nil)
	req.Header.Set("X-API-Key", mwKey)
	keyed := httptest.NewRecorder()
	g.e.ServeHTTP(keyed, req)
	if keyed.Code != http.StatusOK || store.lookups != 0 {
		t.Fatalf("key request: status %d, lookups %d", keyed.Code, store.lookups)
	}
}

// [F1224-256] A cookie write needs an Origin equal to an allowed entry.
func TestAPIKeyMiddleware_CookieWriteNeedsAllowedOrigin(t *testing.T) {
	g := newGate(t, nil)
	token := g.login(t, g.now)
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		if rec := g.do(method, token, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s without Origin = %d, want 403", method, rec.Code)
		}
		if rec := g.do(method, token, mwOrigin); rec.Code != http.StatusOK {
			t.Errorf("%s with allowed Origin = %d, want 200", method, rec.Code)
		}
	}
	for _, origin := range []string{"https://evil.example", mwOrigin + ".evil.example", "null"} {
		rec := g.do(http.MethodPost, token, origin)
		if rec.Code != http.StatusForbidden || rec.Body.String() != "{\"error\":\"bad_origin\"}\n" {
			t.Errorf("Origin %q = %d %q, want 403 bad_origin", origin, rec.Code, rec.Body.String())
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if rec := g.do(method, token, ""); rec.Code != http.StatusOK {
			t.Errorf("%s without Origin = %d, want 200", method, rec.Code)
		}
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/test", nil)
	req.Header.Set("X-API-Key", mwKey)
	rec := httptest.NewRecorder()
	g.e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("X-API-Key POST without Origin = %d, want 200", rec.Code)
	}
}

// [F1224-261] The old "<ts>.<hmac>" cookie is refused even when its signature
// is right and fresh; so are a random value and no cookie.
func TestAPIKeyMiddleware_LegacyCookieRejected(t *testing.T) {
	g := newGate(t, nil)
	g.login(t, g.now)
	ts := strconv.FormatInt(g.now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(mwKey))
	_, _ = mac.Write([]byte(ts))
	random, err := websession.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	for name, cookie := range map[string]string{
		"no cookie": "", "random": random, "uuid": uuid.NewString(),
		"legacy signed": ts + "." + hex.EncodeToString(mac.Sum(nil)),
	} {
		if rec := g.do(http.MethodGet, cookie, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, rec.Code)
		}
	}
}

// [F1224-264] The re-sent cookie has the login cookie's attributes.
func TestAPIKeyMiddleware_ResentCookieAttributes(t *testing.T) {
	for env, secure := range map[string]bool{"production": true, "": false} {
		t.Setenv("APP_ENV", env)
		g := newGate(t, nil)
		c := sessionCookieOf(t, g.do(http.MethodGet, g.login(t, g.now), ""))
		if !c.HttpOnly {
			t.Errorf("env %q: not HttpOnly", env)
		}
		if c.SameSite != http.SameSiteStrictMode {
			t.Errorf("env %q: SameSite = %v", env, c.SameSite)
		}
		if c.Path != "/" || c.Domain != "" {
			t.Errorf("env %q: Path %q Domain %q", env, c.Path, c.Domain)
		}
		if c.Secure != secure {
			t.Errorf("env %q: Secure = %v", env, c.Secure)
		}
	}
}
