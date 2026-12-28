package websession_test

// Every contract below runs against both backends: Postgres (testcontainers)
// and SQLite. -short drops the Postgres half.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
	migrationfs "github.com/Wayne997035/wayneblacktea/v3/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	pgOnce sync.Once
	pgPool *pgxpool.Pool
	pgErr  error
)

// startPostgres runs postgres:16-alpine and applies only 000095: the table has
// no FK and depends on no other table.
func startPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_websession"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// up, down, up: the down file has to undo the up file completely.
	for _, f := range []string{"000095_web_sessions.up.sql", "000095_web_sessions.down.sql", "000095_web_sessions.up.sql"} {
		body, err := migrationfs.FS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

type backend struct {
	store websession.Store
	// count is the number of rows in web_sessions.
	count func(t *testing.T) int
	// dump is every column of every row as one string.
	dump func(t *testing.T) string
}

func sqliteBackend(t *testing.T) backend {
	t.Helper()
	db, err := wbtsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "w.db"), "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return backend{
		store: wbtsqlite.NewWebSessionStore(db),
		count: func(t *testing.T) int {
			t.Helper()
			var n int
			if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM web_sessions`).Scan(&n); err != nil {
				t.Fatalf("count: %v", err)
			}
			return n
		},
		dump: func(t *testing.T) string {
			t.Helper()
			var s string
			if err := db.QueryRowContext(context.Background(), `SELECT coalesce(group_concat(
    id || '|' || token_hash || '|' || key_fingerprint || '|' || user_agent || '|' ||
    created_at || '|' || last_seen_at || '|' || expires_at, char(10)), '') FROM web_sessions`).Scan(&s); err != nil {
				t.Fatalf("dump: %v", err)
			}
			return s
		},
	}
}

func postgresBackend(t *testing.T) backend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	pgOnce.Do(func() { pgPool, pgErr = startPostgres() })
	if pgErr != nil {
		t.Fatalf("start postgres: %v", pgErr)
	}
	if _, err := pgPool.Exec(context.Background(), `TRUNCATE web_sessions`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return backend{
		store: websession.NewPGStore(pgPool),
		count: func(t *testing.T) int {
			t.Helper()
			var n int
			if err := pgPool.QueryRow(context.Background(), `SELECT count(*) FROM web_sessions`).Scan(&n); err != nil {
				t.Fatalf("count: %v", err)
			}
			return n
		},
		dump: func(t *testing.T) string {
			t.Helper()
			var s string
			if err := pgPool.QueryRow(context.Background(),
				`SELECT coalesce(string_agg(row_to_json(w)::text, E'\n'), '') FROM web_sessions w`).Scan(&s); err != nil {
				t.Fatalf("dump: %v", err)
			}
			return s
		},
	}
}

func eachBackend(t *testing.T, run func(t *testing.T, b backend)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, sqliteBackend(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, postgresBackend(t)) })
}

func testNow() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func create(t *testing.T, s websession.Store, fp string, now time.Time) (websession.Session, string) {
	t.Helper()
	token, err := websession.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	sess, err := s.Create(context.Background(),
		websession.NewSession{TokenHash: websession.HashToken(token), Fingerprint: fp}, "", now)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sess, token
}

func lookup(t *testing.T, s websession.Store, token, fp string, now time.Time) (websession.Session, bool) {
	t.Helper()
	sess, ok, err := s.Lookup(context.Background(), websession.HashToken(token), fp, now)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	return sess, ok
}

func touch(t *testing.T, s websession.Store, id uuid.UUID, now time.Time) bool {
	t.Helper()
	ok, err := s.Touch(context.Background(), id, now)
	if err != nil {
		t.Fatalf("Touch: %v", err)
	}
	return ok
}

// [F1224-250] The row holds the SHA-256 of the credential, never the credential.
func TestWebSession_CreateStoresOnlyHash(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		sess, token := create(t, b.store, "fp", now)
		if len(token) != 43 {
			t.Fatalf("token length = %d, want 43", len(token))
		}
		row := b.dump(t)
		if strings.Contains(row, token) {
			t.Fatal("the credential itself is stored")
		}
		if !strings.Contains(row, websession.HashToken(token)) {
			t.Fatalf("row lacks the SHA-256 of the credential: %s", row)
		}
		if got := sess.ExpiresAt.Sub(now); got != websession.TTL {
			t.Fatalf("expires_at - now = %v, want %v", got, websession.TTL)
		}
		// Presenting the stored hash as the credential must not log in.
		if _, ok := lookup(t, b.store, websession.HashToken(token), "fp", now); ok {
			t.Fatal("the stored hash works as a credential")
		}
		if got, ok := lookup(t, b.store, token, "fp", now); !ok || got.ID != sess.ID {
			t.Fatalf("lookup = %+v, %v", got, ok)
		}
	})
}

// [F1224-251] Ten concurrent uses of a stale session write once.
func TestWebSession_TouchOnceUnderConcurrency(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		sess, _ := create(t, b.store, "fp", now.Add(-61*time.Minute))
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			wins int
		)
		for i := range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, err := b.store.Touch(context.Background(), sess.ID, now.Add(time.Duration(i)*time.Millisecond))
				if err != nil {
					t.Errorf("Touch: %v", err)
				}
				if ok {
					mu.Lock()
					wins++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if wins != 1 {
			t.Fatalf("Touch returned true %d times, want 1", wins)
		}
		// Fresh now: a later use within the hour writes nothing.
		if touch(t, b.store, sess.ID, now.Add(time.Second)) {
			t.Fatal("Touch wrote again one second after a write")
		}
	})
}

// [F1224-252] Extending after a logout must not bring the row back.
func TestWebSession_TouchAfterDeleteDoesNotRevive(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		sess, token := create(t, b.store, "fp", now.Add(-2*time.Hour))
		if _, ok := lookup(t, b.store, token, "fp", now); !ok {
			t.Fatal("lookup before delete failed")
		}
		if ok, err := b.store.Delete(context.Background(), sess.ID, "fp"); err != nil || !ok {
			t.Fatalf("Delete = %v, %v", ok, err)
		}
		if touch(t, b.store, sess.ID, now) {
			t.Fatal("Touch reported a write on a deleted row")
		}
		if n := b.count(t); n != 0 {
			t.Fatalf("rows = %d, want 0", n)
		}
		if _, ok := lookup(t, b.store, token, "fp", now); ok {
			t.Fatal("deleted session still logs in")
		}
	})
}

// [F1224-253] Another key's sessions are invisible, and nothing deletes them.
func TestWebSession_OtherFingerprintInvisibleAndKept(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx, now := context.Background(), testNow()
		keyA, keyB := websession.Fingerprint("key-a"), websession.Fingerprint("key-b")
		sess, token := create(t, b.store, keyA, now)
		if _, ok := lookup(t, b.store, token, keyB, now); ok {
			t.Fatal("key B sees key A's session")
		}
		list, err := b.store.List(ctx, keyB, now)
		if err != nil || list == nil || len(list) != 0 {
			t.Fatalf("List(B) = %#v, %v; want empty non-nil", list, err)
		}
		if ok, err := b.store.Delete(ctx, sess.ID, keyB); err != nil || ok {
			t.Fatalf("Delete with key B = %v, %v; want false", ok, err)
		}
		// A login under key B, even presenting A's cookie, leaves A's row.
		if _, err := b.store.Create(ctx, websession.NewSession{TokenHash: "h-b", Fingerprint: keyB},
			websession.HashToken(token), now); err != nil {
			t.Fatalf("Create(B): %v", err)
		}
		if _, ok := lookup(t, b.store, token, keyA, now); !ok {
			t.Fatal("key A's row was removed by key B")
		}
	})
}

// Spec row 6: expired a millisecond ago is gone; a second from now is live.
func TestWebSession_ExpiryBoundary(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		sess, live := create(t, b.store, "fp", now.Add(-websession.TTL+time.Second))
		// Created second: a Create drops the rows already expired at its time.
		_, expired := create(t, b.store, "fp", now.Add(-websession.TTL-time.Millisecond))
		if _, ok := lookup(t, b.store, expired, "fp", now); ok {
			t.Fatal("expired 1ms ago but still accepted")
		}
		if _, ok := lookup(t, b.store, live, "fp", now); !ok {
			t.Fatal("expires in 1s but refused")
		}
		list, err := b.store.List(context.Background(), "fp", now)
		if err != nil || len(list) != 1 || list[0].ID != sess.ID {
			t.Fatalf("List = %+v, %v; want only the live row", list, err)
		}
	})
}

// Spec row 7: a session in regular use has no absolute lifetime cap.
func TestWebSession_NoAbsoluteCap(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		start := now.Add(-400 * 24 * time.Hour)
		sess, token := create(t, b.store, "fp", start)
		for at := start.Add(29 * 24 * time.Hour); at.Before(now.Add(-24 * time.Hour)); at = at.Add(29 * 24 * time.Hour) {
			if !touch(t, b.store, sess.ID, at) {
				t.Fatalf("touch at %v wrote nothing", at)
			}
		}
		touch(t, b.store, sess.ID, now.Add(-24*time.Hour))
		if !touch(t, b.store, sess.ID, now) {
			t.Fatal("touch today wrote nothing")
		}
		got, ok := lookup(t, b.store, token, "fp", now)
		if !ok {
			t.Fatal("400-day-old session in use was refused")
		}
		if d := got.ExpiresAt.Sub(now.Add(websession.TTL)); d > time.Second || d < -time.Second {
			t.Fatalf("expires_at = %v, want now+30d", got.ExpiresAt)
		}
	})
}

// Spec row 10: the cap drops the least recently used session.
func TestWebSession_CapDropsOldest(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		_, oldest := create(t, b.store, "fp", now.Add(-200*time.Minute))
		_, second := create(t, b.store, "fp", now.Add(-199*time.Minute))
		for i := 2; i < websession.MaxPerFingerprint; i++ {
			create(t, b.store, "fp", now.Add(-time.Duration(200-i)*time.Minute))
		}
		if n := b.count(t); n != websession.MaxPerFingerprint {
			t.Fatalf("rows before = %d", n)
		}
		create(t, b.store, "fp", now)
		if n := b.count(t); n != websession.MaxPerFingerprint {
			t.Fatalf("rows after = %d, want %d", n, websession.MaxPerFingerprint)
		}
		if _, ok := lookup(t, b.store, oldest, "fp", now); ok {
			t.Fatal("the oldest session survived the cap")
		}
		if _, ok := lookup(t, b.store, second, "fp", now); !ok {
			t.Fatal("the second oldest session was dropped")
		}
	})
}

// [F1224-263] Replacing and inserting are one transaction.
func TestWebSession_CreateReplacesAtomically(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx, now := context.Background(), testNow()
		_, old := create(t, b.store, "fp", now)
		_, other := create(t, b.store, "fp", now)
		// The insert collides on token_hash, so the delete must roll back.
		if _, err := b.store.Create(ctx, websession.NewSession{TokenHash: websession.HashToken(other), Fingerprint: "fp"},
			websession.HashToken(old), now); err == nil {
			t.Fatal("duplicate token_hash was accepted")
		}
		if _, ok := lookup(t, b.store, old, "fp", now); !ok {
			t.Fatal("failed Create still removed the replaced row")
		}
		if _, err := b.store.Create(ctx, websession.NewSession{TokenHash: "h3", Fingerprint: "fp"},
			websession.HashToken(old), now); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, ok := lookup(t, b.store, old, "fp", now); ok || b.count(t) != 2 {
			t.Fatalf("replaced row still there: ok=%v rows=%d", ok, b.count(t))
		}
	})
}

// server is the login endpoint and the device list behind the real middleware,
// configured with one API key.
func server(s websession.Store, apiKey string, now time.Time) *echo.Echo {
	e := echo.New()
	clock := func() time.Time { return now }
	h := handler.NewAuthSessionHandler(apiKey, s, clock)
	e.POST("/api/session", h.IssueSession)
	api := e.Group("/api", apimw.APIKeyMiddleware(apiKey, s, "https://app.example", clock))
	api.GET("/sessions", h.ListSessions)
	return e
}

func request(e *echo.Echo, method, path, key, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// Spec rows 1-4, 9 and 11 through HTTP. [F1224-250] [F1224-253] [F1224-254]
// [F1224-257] [F1224-261]
func TestWebSession_HTTPContract(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		a := server(b.store, "key-a", now)
		if rec := request(a, http.MethodGet, "/api/sessions", "key-a", ""); strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("empty list = %d %q, want []", rec.Code, rec.Body.String())
		}
		for _, key := range []string{"", "wrong"} {
			if rec := request(a, http.MethodPost, "/api/session", key, ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("login with key %q = %d", key, rec.Code)
			}
		}
		if n := b.count(t); n != 0 {
			t.Fatalf("rows after refused logins = %d", n)
		}

		rec := request(a, http.MethodPost, "/api/session", "key-a", "")
		cookies := rec.Result().Cookies()
		if rec.Code != http.StatusOK || len(cookies) != 1 {
			t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
		}
		c := cookies[0]
		if len(c.Value) != 43 || c.MaxAge != 2592000 || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
			t.Fatalf("cookie = %+v", c)
		}
		if row := b.dump(t); strings.Contains(row, c.Value) || !strings.Contains(row, websession.HashToken(c.Value)) || b.count(t) != 1 {
			t.Fatalf("stored row = %s", row)
		}

		assertForgedCookiesRefused(t, a, now)
		assertResentWithoutWrite(t, b, now, c.Value)
		assertKeyChangeHidesSession(t, b, now, c.Value)
	})
}

// assertForgedCookiesRefused covers row 3: none, random and a correctly signed
// legacy cookie.
func assertForgedCookiesRefused(t *testing.T, a *echo.Echo, now time.Time) {
	t.Helper()
	ts := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte("key-a"))
	_, _ = mac.Write([]byte(ts))
	for name, cookie := range map[string]string{
		"no cookie": "", "random": "nope", "legacy signed": ts + "." + hex.EncodeToString(mac.Sum(nil)),
	} {
		if rec := request(a, http.MethodGet, "/api/sessions", "", cookie); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, rec.Code)
		}
	}
}

// assertResentWithoutWrite covers row 4: 59 minutes on nothing is written and
// the cookie carries what is left.
func assertResentWithoutWrite(t *testing.T, b backend, now time.Time, cookie string) {
	t.Helper()
	later := server(b.store, "key-a", now.Add(59*time.Minute))
	before := b.dump(t)
	rec := request(later, http.MethodGet, "/api/sessions", "", cookie)
	resent := rec.Result().Cookies()
	wantAge := int((websession.TTL - 59*time.Minute) / time.Second)
	if rec.Code != http.StatusOK || len(resent) != 1 || resent[0].MaxAge != wantAge {
		t.Fatalf("request at 59m = %d, cookies %v, want Max-Age %d", rec.Code, resent, wantAge)
	}
	if b.dump(t) != before {
		t.Fatal("the row was written within the hour")
	}
}

// assertKeyChangeHidesSession covers row 9: the same cookie is refused, the
// list is empty and the old row stays.
func assertKeyChangeHidesSession(t *testing.T, b backend, now time.Time, cookie string) {
	t.Helper()
	other := server(b.store, "key-b", now)
	if rec := request(other, http.MethodGet, "/api/sessions", "", cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("cookie under another key = %d, want 401", rec.Code)
	}
	if rec := request(other, http.MethodGet, "/api/sessions", "key-b", ""); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("list under another key = %q", rec.Body.String())
	}
	if n := b.count(t); n != 1 {
		t.Errorf("rows = %d, want the old key's row kept", n)
	}
}

// [F1224-260] Pruning deletes only what expired before the cutoff.
func TestWebSession_PruneDeletesOnlyExpired(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := testNow()
		create(t, b.store, "fp-old", now.Add(-websession.TTL-48*time.Hour))
		_, live := create(t, b.store, "fp", now)
		n, err := b.store.PruneOlderThan(context.Background(), now.Add(-24*time.Hour))
		if err != nil || n != 1 || b.count(t) != 1 {
			t.Fatalf("prune = %d, %v; rows = %d", n, err, b.count(t))
		}
		if _, ok := lookup(t, b.store, live, "fp", now); !ok {
			t.Fatal("prune removed a live session")
		}
	})
}

// [F1224-267] The stored user agent has no control characters and is capped.
func TestWebSession_UserAgentSanitised(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ua := "a\x00\r\n\x1b\tb\xff" + strings.Repeat("é", 300)
		sess, err := b.store.Create(context.Background(),
			websession.NewSession{TokenHash: "h", Fingerprint: "fp", UserAgent: ua}, "", testNow())
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		list, err := b.store.List(context.Background(), "fp", testNow())
		if err != nil || len(list) != 1 {
			t.Fatalf("List = %v, %v", list, err)
		}
		for _, got := range []string{sess.UserAgent, list[0].UserAgent} {
			if utf8.RuneCountInString(got) != 200 || !strings.HasPrefix(got, "abé") || strings.ContainsFunc(got, unicode.IsControl) {
				t.Fatalf("user agent = %q (%d runes)", got, utf8.RuneCountInString(got))
			}
		}
	})
}
