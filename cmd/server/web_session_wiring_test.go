package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
)

const wiringOrigin = "http://a"

// wiringStores is the real SQLite store bundle.
func wiringStores(t *testing.T) storage.ServerStores {
	t.Helper()
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend: storage.BackendSQLite, SQLitePath: filepath.Join(t.TempDir(), "w.db"),
	})
	if err != nil {
		t.Fatalf("stores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	return stores
}

func wiringSessions(t *testing.T) websession.Store {
	t.Helper()
	return wiringStores(t).WebSession()
}

func seedWiringSession(t *testing.T, s websession.Store, key string, at time.Time) (string, uuid.UUID) {
	t.Helper()
	token, err := websession.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	sess, err := s.Create(context.Background(), websession.NewSession{
		TokenHash: websession.HashToken(token), Fingerprint: websession.Fingerprint(key),
	}, "", at)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return token, sess.ID
}

// wiringApp is the login routes and presence mounted by the two functions run()
// calls, behind the real middleware.
type wiringApp struct {
	sessions websession.Store
	srv      *httptest.Server
	key      string
	offset   atomic.Int64
	start    time.Time
}

func (a *wiringApp) clock() time.Time        { return a.start.Add(time.Duration(a.offset.Load())) }
func (a *wiringApp) advance(d time.Duration) { a.offset.Add(int64(d)) }

func newWiringApp(t *testing.T, key string, sessions websession.Store) *wiringApp {
	t.Helper()
	a := &wiringApp{sessions: sessions, key: key, start: time.Now().UTC().Truncate(time.Millisecond)}
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key, sessions, wiringOrigin, a.clock))
	noLimit := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(key, sessions, a.clock), noLimit)
	registerPresence(api, fakeStarter{}, wiringOrigin, key, sessions,
		presenceTiming{now: a.clock, pingInterval: 50 * time.Millisecond})
	a.srv = httptest.NewServer(e)
	t.Cleanup(a.srv.Close)
	return a
}

// do sends a request; a non-empty cookie goes with the allowed Origin.
func (a *wiringApp) do(t *testing.T, method, path, key, cookie string) (int, []byte, []*http.Cookie) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, a.srv.URL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: cookie})
		req.Header.Set("Origin", wiringOrigin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, body, resp.Cookies()
}

// dial creates a presence session and opens its socket with the cookie.
func (a *wiringApp) dial(t *testing.T, cookie string) (*websocket.Conn, int) {
	t.Helper()
	status, body, _ := a.do(t, http.MethodPost, "/api/presence/sessions", a.key, "")
	var created struct{ ID string }
	if err := json.Unmarshal(body, &created); status != http.StatusCreated || err != nil {
		t.Fatalf("create presence session: %d %s", status, body)
	}
	h := http.Header{}
	h.Set("Origin", wiringOrigin)
	h.Set("Cookie", apimw.WbtSessionCookie+"="+cookie)
	url := "ws" + strings.TrimPrefix(a.srv.URL, "http") + "/api/presence/sessions/" + created.ID + "/control"
	conn, resp, err := websocket.DefaultDialer.Dial(url, h)
	if resp != nil {
		status = resp.StatusCode
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, status
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, status
}

func readUntilClose(t *testing.T, conn *websocket.Conn) *websocket.CloseError {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var ce *websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatalf("socket not closed within 3s: %v", err)
		}
		return ce
	}
}

// [F1224-266] Two devices log in through the production routes; revoking and
// logging out both take effect, on open sockets too.
func TestWebSessionWiring_RevokeClosesSocket(t *testing.T) {
	const key = "wiring-key"

	t.Run("presence refuses to mount without a credential", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("RegisterRoutes accepted a nil Credential")
			}
		}()
		presence.RegisterRoutes(echo.New().Group("/api"), presence.Config{})
	})

	t.Run("revoke then log out", func(t *testing.T) {
		a := newWiringApp(t, key, wiringSessions(t))
		login := func() string {
			status, body, cookies := a.do(t, http.MethodPost, "/api/session", key, "")
			if status != http.StatusOK || len(cookies) != 1 {
				t.Fatalf("login = %d %s", status, body)
			}
			return cookies[0].Value
		}
		other, mine := login(), login()

		status, body, _ := a.do(t, http.MethodGet, "/api/sessions", "", mine)
		var rows []struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		}
		if err := json.Unmarshal(body, &rows); status != http.StatusOK || err != nil || len(rows) != 2 {
			t.Fatalf("list = %d %s", status, body)
		}
		otherID := rows[slices.IndexFunc(rows, func(r struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		},
		) bool {
			return !r.Current
		})].ID

		assertNeedsCredentials(t, a, otherID)

		if status, body, _ := a.do(t, http.MethodDelete, "/api/sessions/"+otherID, "", mine); status != http.StatusNoContent {
			t.Fatalf("revoke = %d %s", status, body)
		}
		if status, _, _ := a.do(t, http.MethodGet, "/api/sessions", "", other); status != http.StatusUnauthorized {
			t.Fatalf("revoked device = %d, want 401", status)
		}

		conn, status := a.dial(t, mine)
		if conn == nil {
			t.Fatalf("dial: %d", status)
		}
		if status, body, _ := a.do(t, http.MethodDelete, "/api/session", "", mine); status != http.StatusNoContent {
			t.Fatalf("logout = %d %s", status, body)
		}
		if ce := readUntilClose(t, conn); ce.Code != websocket.ClosePolicyViolation || ce.Text != "session revoked" {
			t.Fatalf("close = %d %q, want 1008 session revoked", ce.Code, ce.Text)
		}
		if status, _, _ := a.do(t, http.MethodGet, "/api/sessions", "", mine); status != http.StatusUnauthorized {
			t.Fatalf("logged-out cookie = %d, want 401", status)
		}
	})

	t.Run("run wires every user of the session store", checkWebSessionSourceWiring)
}

// assertNeedsCredentials sends each of the four endpoints with no credential.
func assertNeedsCredentials(t *testing.T, a *wiringApp, otherID string) {
	t.Helper()
	for _, req := range [][2]string{
		{http.MethodPost, "/api/session"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodDelete, "/api/sessions/" + otherID},
		{http.MethodDelete, "/api/session"},
	} {
		if status, _, _ := a.do(t, req[0], req[1], "", ""); status != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials = %d, want 401", req[0], req[1], status)
		}
	}
}

// checkWebSessionSourceWiring reads main.go: every place that needs the session
// store takes it from stores.WebSession(), and run() mounts both route sets.
func checkWebSessionSourceWiring(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	calls := map[string][]string{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			args := make([]string, len(call.Args))
			for i, a := range call.Args {
				args[i] = types.ExprString(a)
			}
			name := types.ExprString(call.Fun)
			calls[name] = append(calls[name], fn.Name.Name+"("+strings.Join(args, "; ")+")")
			return true
		})
	}
	for name, want := range map[string][]string{
		"apimw.APIKeyMiddleware": {
			"run(apiKey; stores.WebSession(); allowedOrigins; nil)",
			"run(apiKey; stores.WebSession(); allowedOrigins; nil)",
		},
		"registerPresence": {
			"run(api; newRunnerStarter(runner); allowedOrigins; apiKey; stores.WebSession(); presenceTiming{})",
		},
		"registerSessionRoutes":         {"run(e; api; handlers.authSession; mutationRL)"},
		"handler.NewAuthSessionHandler": {"wireHandlers(apiKey; stores.WebSession(); nil)"},
	} {
		if !slices.Equal(calls[name], want) {
			t.Errorf("%s calls = %q, want %q", name, calls[name], want)
		}
	}
}

// [F1224-259] A message on an already open socket extends the session through
// the production wiring.
func TestWebSessionWiring_UserTextExtends(t *testing.T) {
	const key = "wiring-key"
	a := newWiringApp(t, key, wiringSessions(t))
	token, _ := seedWiringSession(t, a.sessions, key, a.clock())
	lastSeen := func() time.Time {
		rows, err := a.sessions.List(context.Background(), websession.Fingerprint(key), a.clock())
		if err != nil || len(rows) != 1 {
			t.Fatalf("List = %v, %v", rows, err)
		}
		return rows[0].LastSeenAt
	}
	conn, status := a.dial(t, token)
	if conn == nil {
		t.Fatalf("dial: %d", status)
	}
	a.advance(61 * time.Minute)
	if err := conn.WriteJSON(map[string]any{"type": "user.text", "payload": map[string]string{"text": "hi"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !lastSeen().Equal(a.clock()) {
		if time.Now().After(deadline) {
			t.Fatalf("last_seen_at = %v, want %v", lastSeen(), a.clock())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// schedulerJobs reads the registered jobs; the scheduler exposes no accessor.
func schedulerJobs(t *testing.T, sc *scheduler.Scheduler) []gocron.Job {
	t.Helper()
	field := reflect.ValueOf(sc).Elem().FieldByName("s")
	if !field.IsValid() {
		t.Fatal("scheduler.Scheduler has no field s -- test is stale")
	}
	//nolint:gosec // G103: test-only read of an unexported field of a sibling package.
	s, ok := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(gocron.Scheduler)
	if !ok {
		t.Fatal("scheduler field s is not a gocron.Scheduler")
	}
	return s.Jobs()
}

func postgresWiringStores(t *testing.T) storage.ServerStores {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg16",
		tcpostgres.WithDatabase("wbt_wiring"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}
	if err := storage.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Setenv("WORKSPACE_ID", uuid.NewString())
	stores, err := storage.NewServerStores(ctx, storage.FactoryConfig{Backend: storage.BackendPostgres, PostgresDSN: dsn})
	if err != nil {
		t.Fatalf("stores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	return stores
}

// [F1224-260] The scheduler run() builds has the web_session job on both
// backends, and running it deletes only the long-expired row.
func TestWebSessionPruner_RegisteredOnBothBackends(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			sessions := stores.WebSession()
			now := time.Now()
			// Created first: a login drops its own key's expired rows.
			seedWiringSession(t, sessions, "old-key", now.Add(-websession.TTL-48*time.Hour))
			seedWiringSession(t, sessions, "new-key", now)

			sched, err := wireScheduler(stores, aiWiring{}, nil, nil, nil, nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("wireScheduler: %v", err)
			}
			jobs := schedulerJobs(t, sched)
			i := slices.IndexFunc(jobs, func(j gocron.Job) bool { return j.Name() == "daily-web_session-prune" })
			if i < 0 {
				t.Fatal("no daily-web_session-prune job")
			}
			sched.Start()
			defer sched.Stop()
			if err := jobs[i].RunNow(); err != nil {
				t.Fatalf("RunNow: %v", err)
			}
			// An early cutoff counts every row still there.
			long := now.Add(-365 * 24 * time.Hour)
			count := func(key string) int {
				rows, err := sessions.List(context.Background(), websession.Fingerprint(key), long)
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				return len(rows)
			}
			deadline := time.Now().Add(5 * time.Second)
			for count("old-key") != 0 {
				if time.Now().After(deadline) {
					t.Fatal("the expired row was not pruned")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if count("new-key") != 1 {
				t.Fatal("the live row was pruned")
			}
		})
	}
}
