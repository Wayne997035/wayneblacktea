package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

const sessionTestOrigin = "https://app.example"

func newSessionStore(t *testing.T) *wbtsqlite.WebSessionStore {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return wbtsqlite.NewWebSessionStore(db)
}

// seedSession stores a session last used at the given time and returns its
// cookie value.
func seedSession(t *testing.T, s websession.Store, apiKey string, at time.Time) string {
	t.Helper()
	token, err := websession.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	if _, err := s.Create(context.Background(), websession.NewSession{
		TokenHash: websession.HashToken(token), Fingerprint: websession.Fingerprint(apiKey),
	}, "", at); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return token
}

// faultyStore fails the calls whose error is set.
type faultyStore struct {
	websession.Store
	create, lookup, touch, list, del error
}

func (f *faultyStore) Create(
	ctx context.Context, n websession.NewSession, replace string, now time.Time,
) (websession.Session, error) {
	if f.create != nil {
		return websession.Session{}, f.create
	}
	return f.Store.Create(ctx, n, replace, now)
}

func (f *faultyStore) Lookup(ctx context.Context, hash, fp string, now time.Time) (websession.Session, bool, error) {
	if f.lookup != nil {
		return websession.Session{}, false, f.lookup
	}
	return f.Store.Lookup(ctx, hash, fp, now)
}

func (f *faultyStore) Touch(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	if f.touch != nil {
		return false, f.touch
	}
	return f.Store.Touch(ctx, id, now)
}

func (f *faultyStore) List(ctx context.Context, fp string, now time.Time) ([]websession.Session, error) {
	if f.list != nil {
		return nil, f.list
	}
	return f.Store.List(ctx, fp, now)
}

func (f *faultyStore) Delete(ctx context.Context, id uuid.UUID, fp string) (bool, error) {
	if f.del != nil {
		return false, f.del
	}
	return f.Store.Delete(ctx, id, fp)
}

const sessionTestKey = "test-api-key-123"

// sessionApp is the four session endpoints behind the real middleware, on a
// real SQLite store and a settable clock.
type sessionApp struct {
	e     *echo.Echo
	store *faultyStore
	now   time.Time
}

func newSessionApp(t *testing.T) *sessionApp {
	t.Helper()
	a := &sessionApp{
		e: echo.New(), store: &faultyStore{Store: newSessionStore(t)},
		now: time.Now().UTC().Truncate(time.Millisecond),
	}
	clock := func() time.Time { return a.now }
	h := handler.NewAuthSessionHandler(sessionTestKey, a.store, clock)
	a.e.POST("/api/session", h.IssueSession)
	api := a.e.Group("/api", apimw.APIKeyMiddleware(sessionTestKey, a.store, sessionTestOrigin, clock))
	api.DELETE("/session", h.Logout)
	api.GET("/sessions", h.ListSessions)
	api.DELETE("/sessions/:id", h.RevokeSession)
	return a
}

// do sends one request; a non-empty cookie goes with the allowed Origin.
func (a *sessionApp) do(method, path, cookie string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: handler.WbtSessionCookie, Value: cookie})
		req.Header.Set("Origin", sessionTestOrigin)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.e.ServeHTTP(rec, req)
	return rec
}

var keyHeader = map[string]string{"X-API-Key": sessionTestKey}

// login returns the cookie value of a new session.
func (a *sessionApp) login(t *testing.T) string {
	t.Helper()
	rec := a.do(http.MethodPost, "/api/session", "", keyHeader)
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	return cookies[0].Value
}

func (a *sessionApp) list(t *testing.T, cookie string, header map[string]string) []map[string]any {
	t.Helper()
	rec := a.do(http.MethodGet, "/api/sessions", cookie, header)
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("list = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	return out
}

func (a *sessionApp) rows(t *testing.T) int {
	t.Helper()
	rows, err := a.store.Store.List(context.Background(), websession.Fingerprint(sessionTestKey), a.now)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return len(rows)
}

// idOf is the session id the cookie belongs to.
func (a *sessionApp) idOf(t *testing.T, cookie string) string {
	t.Helper()
	for _, row := range a.list(t, cookie, nil) {
		if row["current"] == true {
			id, _ := row["id"].(string)
			return id
		}
	}
	t.Fatal("no current session")
	return ""
}

// [F1224-257] The device list and revoking another device.
func TestSessionHandlers_ListAndRevoke(t *testing.T) {
	a := newSessionApp(t)
	if rec := a.do(http.MethodGet, "/api/sessions", "", keyHeader); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list = %d %q, want 200 []", rec.Code, rec.Body.String())
	}
	phone, laptop := a.login(t), a.login(t)
	// Seeded after the logins: a login drops its key's expired rows.
	seedSession(t, a.store, sessionTestKey, a.now.Add(-websession.TTL-time.Hour))
	phoneID, laptopID := a.idOf(t, phone), a.idOf(t, laptop)
	// Only the live rows; current marks the caller's cookie, never a key caller.
	for _, row := range a.list(t, laptop, nil) {
		if row["current"] != (row["id"] == laptopID) {
			t.Errorf("current wrong for %v", row)
		}
	}
	keyRows := a.list(t, "", keyHeader)
	if len(keyRows) != 2 || keyRows[0]["current"] != false || keyRows[1]["current"] != false {
		t.Fatalf("key list = %v", keyRows)
	}

	cases := []struct {
		name, id string
		want     int
		body     string
	}{
		{"own session", laptopID, http.StatusConflict, "current_session"},
		{"unknown id", uuid.NewString(), http.StatusNotFound, "session_not_found"},
		{"not a uuid", "abc", http.StatusBadRequest, "invalid_session_id"},
		{"another device", phoneID, http.StatusNoContent, ""},
		{"already gone", phoneID, http.StatusNotFound, "session_not_found"},
	}
	for _, tc := range cases {
		rec := a.do(http.MethodDelete, "/api/sessions/"+tc.id, laptop, nil)
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%s = %d %q, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.want, tc.body)
		}
	}
	if rec := a.do(http.MethodGet, "/api/sessions", phone, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked device = %d, want 401", rec.Code)
	}
	if rec := a.do(http.MethodGet, "/api/sessions", laptop, nil); rec.Code != http.StatusOK {
		t.Errorf("own device = %d, want 200", rec.Code)
	}
	// An X-API-Key caller may revoke any row.
	if rec := a.do(http.MethodDelete, "/api/sessions/"+laptopID, "", keyHeader); rec.Code != http.StatusNoContent {
		t.Errorf("revoke by key = %d, want 204", rec.Code)
	}
	assertRevokeFailures(t, a, laptopID)
}

// assertRevokeFailures covers revoking without credentials and with a store
// that fails.
func assertRevokeFailures(t *testing.T, a *sessionApp, laptopID string) {
	t.Helper()
	for _, path := range []string{"/api/sessions", "/api/sessions/" + laptopID} {
		if rec := a.do(http.MethodDelete, path, "", nil); rec.Code == http.StatusNoContent {
			t.Errorf("DELETE %s without credentials = %d", path, rec.Code)
		}
	}
	a.store.list, a.store.del = errors.New("down"), errors.New("down")
	if rec := a.do(http.MethodGet, "/api/sessions", "", keyHeader); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("list with a failing store = %d, want 503", rec.Code)
	}
	rec := a.do(http.MethodDelete, "/api/sessions/"+laptopID, "", keyHeader)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("revoke with a failing store = %d, want 503", rec.Code)
	}
}

// [F1224-262] Logout deletes the row, and answers with one clearing cookie.
func TestSessionHandlers_LogoutDeletesRow(t *testing.T) {
	a := newSessionApp(t)
	phone, laptop := a.login(t), a.login(t)
	if rec := a.do(http.MethodDelete, "/api/session", "", keyHeader); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logout without a cookie session = %d, want 401", rec.Code)
	}
	rec := a.do(http.MethodDelete, "/api/session", phone, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d %s", rec.Code, rec.Body.String())
	}
	got := rec.Header().Values("Set-Cookie")
	if len(got) != 1 || !strings.HasPrefix(got[0], "wbt_session=;") || !strings.Contains(got[0], "Max-Age=0") {
		t.Fatalf("Set-Cookie = %q, want one clearing cookie", got)
	}
	if n := a.rows(t); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	if rec := a.do(http.MethodGet, "/api/sessions", phone, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out cookie = %d, want 401", rec.Code)
	}
	if rec := a.do(http.MethodGet, "/api/sessions", laptop, nil); rec.Code != http.StatusOK {
		t.Fatalf("other device = %d, want 200", rec.Code)
	}
	a.store.del = errors.New("down")
	if rec := a.do(http.MethodDelete, "/api/session", laptop, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("logout with a failing store = %d, want 503", rec.Code)
	}
}

// [F1224-263] Logging in again replaces the held row; a store failure issues
// no cookie.
func TestSessionHandlers_LoginReplacesAndFailsClosed(t *testing.T) {
	a := newSessionApp(t)
	old := a.login(t)
	a.login(t)
	rec := a.do(http.MethodPost, "/api/session", old, keyHeader)
	if rec.Code != http.StatusOK || a.rows(t) != 2 {
		t.Fatalf("re-login = %d, rows = %d, want 200 and 2", rec.Code, a.rows(t))
	}
	if rec := a.do(http.MethodGet, "/api/sessions", old, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replaced cookie = %d, want 401", rec.Code)
	}
	a.store.create = errors.New("down")
	rec = a.do(http.MethodPost, "/api/session", "", keyHeader)
	if rec.Code != http.StatusServiceUnavailable || len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("store failure = %d, Set-Cookie %q; want 503 and none", rec.Code, rec.Header().Values("Set-Cookie"))
	}
}

// [F1224-267] No log line and no response carries the credential, its hash or
// the API key.
func TestWebSession_NoCredentialInLogsOrResponses(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	a := newSessionApp(t)
	ua := "agent\x07\t" + strings.Repeat("é", 300)
	login := a.do(http.MethodPost, "/api/session", "",
		map[string]string{"X-API-Key": sessionTestKey, "User-Agent": ua})
	if login.Code != http.StatusOK {
		t.Fatalf("login = %d", login.Code)
	}
	token := login.Result().Cookies()[0].Value
	secrets := []string{token, websession.HashToken(token), sessionTestKey}
	var bodies strings.Builder
	bodies.WriteString(login.Body.String())
	send := func(method string, want int) {
		t.Helper()
		rec := a.do(method, map[string]string{http.MethodGet: "/api/sessions", http.MethodDelete: "/api/session"}[method], token, nil)
		if rec.Code != want {
			t.Fatalf("%s = %d %s, want %d", method, rec.Code, rec.Body.String(), want)
		}
		bodies.WriteString(rec.Body.String())
	}

	a.now = a.now.Add(61 * time.Minute)
	send(http.MethodGet, http.StatusOK) // extends
	a.now = a.now.Add(61 * time.Minute)
	a.store.touch = errors.New("write refused")
	send(http.MethodGet, http.StatusOK) // extend failure still passes
	a.store.touch, a.store.lookup = nil, errors.New("read refused")
	send(http.MethodGet, http.StatusServiceUnavailable)
	a.store.lookup = nil

	rows := a.list(t, token, nil)
	want := []string{"created_at", "current", "expires_at", "id", "last_seen_at", "user_agent"}
	for _, row := range rows {
		var keys []string
		for k := range row {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, want) {
			t.Errorf("keys = %v, want %v", keys, want)
		}
		got, _ := row["user_agent"].(string)
		if utf8.RuneCountInString(got) != 200 || !strings.HasPrefix(got, "agenté") || strings.ContainsFunc(got, unicode.IsControl) {
			t.Errorf("user_agent = %q (%d runes)", got, utf8.RuneCountInString(got))
		}
	}
	send(http.MethodDelete, http.StatusNoContent)

	// Positive control: the two failure lines did reach the buffer.
	for _, line := range []string{"session extend failed", "session lookup failed"} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("log lacks %q:\n%s", line, logs.String())
		}
	}
	for _, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("a log line carries a secret:\n%s", logs.String())
		}
		if strings.Contains(bodies.String(), secret) {
			t.Errorf("a response carries a secret:\n%s", bodies.String())
		}
	}
}

func TestAuthSessionHandler_IssueSession(t *testing.T) {
	const apiKey = sessionTestKey

	cases := []struct {
		name       string
		headerKey  string
		wantStatus int
		wantCookie bool
	}{
		{
			name:       "correct X-API-Key → 200 + cookie",
			headerKey:  apiKey,
			wantStatus: http.StatusOK,
			wantCookie: true,
		},
		{
			name:       "wrong X-API-Key → 401",
			headerKey:  "wrong-key",
			wantStatus: http.StatusUnauthorized,
			wantCookie: false,
		},
		{
			name:       "missing X-API-Key → 401",
			headerKey:  "",
			wantStatus: http.StatusUnauthorized,
			wantCookie: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newSessionApp(t)
			e := a.e
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/session", nil)
			if tc.headerKey != "" {
				req.Header.Set("X-API-Key", tc.headerKey)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d", rec.Code, tc.wantStatus)
			}

			if !tc.wantCookie {
				if n := a.rows(t); n != 0 {
					t.Fatalf("rows = %d after a refused login", n)
				}
				return
			}

			assertIssuedCookie(t, a, rec)
		})
	}
}

// assertIssuedCookie checks the cookie of a successful login and its row.
// [F1224-250] 30 days, 43 characters, one row found by its hash.
func assertIssuedCookie(t *testing.T, a *sessionApp, rec *httptest.ResponseRecorder) {
	t.Helper()
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == handler.WbtSessionCookie {
			found = c
			break
		}
	}
	if found == nil {
		t.Fatalf("expected cookie %q, got none", handler.WbtSessionCookie)
	}
	if !found.HttpOnly {
		t.Error("cookie must be HttpOnly")
	}
	if found.SameSite != http.SameSiteStrictMode {
		t.Errorf("expected SameSite=Strict, got %v", found.SameSite)
	}
	if found.MaxAge != 2592000 {
		t.Errorf("MaxAge = %d, want 2592000", found.MaxAge)
	}
	if len(found.Value) != 43 {
		t.Errorf("cookie length = %d, want 43", len(found.Value))
	}
	_, ok, err := a.store.Lookup(context.Background(),
		websession.HashToken(found.Value), websession.Fingerprint(sessionTestKey), a.now)
	if err != nil || !ok || a.rows(t) != 1 {
		t.Errorf("stored row: ok=%v err=%v rows=%d", ok, err, a.rows(t))
	}
}

func TestAuthSessionHandler_EmptyAPIKey(t *testing.T) {
	e := echo.New()
	h := handler.NewAuthSessionHandler("", newSessionStore(t), nil)
	e.POST("/api/session", h.IssueSession)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/session", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("empty apiKey: got status %d, want 500", rec.Code)
	}
}

// TestAuthSessionHandler_SecureFlag verifies the Secure cookie flag is driven by
// APP_ENV=production (or a real TLS connection), NOT by the client-controllable
// X-Forwarded-Proto header (M-4 mitigation).
func TestAuthSessionHandler_SecureFlag(t *testing.T) {
	const apiKey = "test-key"

	cases := []struct {
		name       string
		appEnv     string
		wantSecure bool
	}{
		{
			name:       "APP_ENV unset → Secure=false (local dev)",
			appEnv:     "",
			wantSecure: false,
		},
		{
			name:       "APP_ENV=production → Secure=true regardless of X-Forwarded-Proto",
			appEnv:     "production",
			wantSecure: true,
		},
		{
			name:       "APP_ENV=staging → Secure=false (not production)",
			appEnv:     "staging",
			wantSecure: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", tc.appEnv)

			e := echo.New()
			h := handler.NewAuthSessionHandler(apiKey, newSessionStore(t), nil)
			e.POST("/api/session", h.IssueSession)

			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/session", nil)
			req.Header.Set("X-API-Key", apiKey)
			// Deliberately do NOT set X-Forwarded-Proto to confirm it has no effect.
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d, want 200", rec.Code)
			}
			var found *http.Cookie
			for _, c := range rec.Result().Cookies() {
				if c.Name == handler.WbtSessionCookie {
					found = c
					break
				}
			}
			if found == nil {
				t.Fatal("cookie not set")
			}
			if found.Secure != tc.wantSecure {
				t.Errorf("Secure=%v, want %v", found.Secure, tc.wantSecure)
			}
		})
	}
}

// TestAuthSessionHandler_XForwardedProtoIgnored verifies that a spoofed
// X-Forwarded-Proto: https header does NOT cause Secure=true when APP_ENV is
// not "production" (M-4: attacker cannot spoof HTTPS on a plain HTTP channel).
func TestAuthSessionHandler_XForwardedProtoIgnored(t *testing.T) {
	const apiKey = "test-key"
	t.Setenv("APP_ENV", "") // local dev — not production

	e := echo.New()
	h := handler.NewAuthSessionHandler(apiKey, newSessionStore(t), nil)
	e.POST("/api/session", h.IssueSession)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/session", nil)
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("X-Forwarded-Proto", "https") // attacker-controlled header
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("got status %d, want 200", rec.Code)
	}
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == handler.WbtSessionCookie {
			found = c
			break
		}
	}
	if found == nil {
		t.Fatal("cookie not set")
	}
	if found.Secure {
		t.Error("Secure=true, want false: X-Forwarded-Proto must not control the Secure flag")
	}
}
