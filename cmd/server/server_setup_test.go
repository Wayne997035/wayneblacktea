package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// TestResolveServerEnv pins the startup env rules. Not parallel: t.Setenv.
func TestResolveServerEnv(t *testing.T) {
	// [F1224-190]
	const key32 = "0123456789abcdef0123456789abcdef"
	cases := []struct {
		name                                   string
		apiKey, port, appEnv, railway, origins string
		wantErr, wantPort, wantOrigin          string
		wantAppEnv                             string
	}{
		{name: "empty key", wantErr: "API_KEY not set"},
		{name: "31 chars", apiKey: key32[:31], wantErr: "at least 32"},
		{name: "defaults", apiKey: key32, wantPort: "8420", wantOrigin: "http://localhost:8420"},
		{name: "explicit port", apiKey: key32, port: "9000", wantPort: "9000", wantOrigin: "http://localhost:9000"},
		{
			name: "railway production needs origins", apiKey: key32, railway: "production",
			wantErr: "ALLOWED_ORIGINS must be set in production", wantAppEnv: "production",
		},
		{
			name: "explicit APP_ENV staging wins", apiKey: key32, appEnv: "staging", railway: "production",
			wantPort: "8420", wantOrigin: "http://localhost:8420", wantAppEnv: "staging",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("API_KEY", tc.apiKey)
			t.Setenv("PORT", tc.port)
			t.Setenv("APP_ENV", tc.appEnv)
			t.Setenv("RAILWAY_ENVIRONMENT", tc.railway)
			t.Setenv("ALLOWED_ORIGINS", tc.origins)

			apiKey, port, origins, err := resolveServerEnv()

			if got := os.Getenv("APP_ENV"); got != tc.wantAppEnv {
				t.Errorf("APP_ENV = %q, want %q", got, tc.wantAppEnv)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveServerEnv: %v", err)
			}
			if apiKey != tc.apiKey || port != tc.wantPort {
				t.Errorf("apiKey, port = %q, %q; want %q, %q", apiKey, port, tc.apiKey, tc.wantPort)
			}
			if !strings.Contains(origins, tc.wantOrigin) {
				t.Errorf("origins = %q, want it to contain %q", origins, tc.wantOrigin)
			}
		})
	}
}

// TestMigrateIfPostgres_SQLiteSkips: a non-Postgres backend never looks at
// DATABASE_URL.
func TestMigrateIfPostgres_SQLiteSkips(t *testing.T) {
	// [F1224-191]
	t.Setenv("WBT_AUTO_MIGRATE", "")
	t.Setenv("DATABASE_URL", "garbage")
	if err := migrateIfPostgres(storage.BackendSQLite); err != nil {
		t.Fatalf("migrateIfPostgres(sqlite) = %v, want nil", err)
	}
}

// TestMigrateIfPostgres_PostgresReturnsError: the migration error reaches the
// caller. The DSN has no scheme, so nothing is dialled.
func TestMigrateIfPostgres_PostgresReturnsError(t *testing.T) {
	// [F1224-191]
	t.Setenv("WBT_AUTO_MIGRATE", "")
	t.Setenv("PGSSLROOTCERT", "")
	t.Setenv("DATABASE_URL", "garbage")
	err := migrateIfPostgres(storage.BackendPostgres)
	if err == nil || !strings.Contains(err.Error(), "auto-migrate:") {
		t.Fatalf("migrateIfPostgres(postgres) = %v, want an auto-migrate: error", err)
	}
}

// checkRunOrder reports what is wrong with the startup calls in func run of
// src: each must be there, and env check < migration < store construction.
func checkRunOrder(src string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	fn := findFuncDecl(file, "run")
	if fn == nil {
		return nil, fmt.Errorf("func run not found")
	}
	pos := map[string]token.Pos{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := c.Fun.(*ast.Ident); ok {
			if _, seen := pos[id.Name]; !seen {
				pos[id.Name] = c.Pos()
			}
		}
		return true
	})
	var problems []string
	for _, name := range []string{"resolveServerEnv", "migrateIfPostgres", "buildStores", "useGlobalMiddleware"} {
		if _, ok := pos[name]; !ok {
			problems = append(problems, "run does not call "+name)
		}
	}
	if len(problems) > 0 {
		return problems, nil
	}
	if pos["resolveServerEnv"] >= pos["migrateIfPostgres"] {
		problems = append(problems, "resolveServerEnv must run before migrateIfPostgres")
	}
	if pos["migrateIfPostgres"] >= pos["buildStores"] {
		problems = append(problems, "migrateIfPostgres must run before buildStores")
	}
	return problems, nil
}

// TestRun_ChecksEnvBeforeMigrating reads main.go: a deployment without API_KEY
// must fail before any migration, and run must mount the global middleware.
func TestRun_ChecksEnvBeforeMigrating(t *testing.T) {
	// [F1224-191] [F1224-192]
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	problems, err := checkRunOrder(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}

	const env, migrate, build = "resolveServerEnv()", "migrateIfPostgres(backend)", "buildStores(backend)"
	const mw = "useGlobalMiddleware(e, allowedOrigins)"
	swap := func(a, b string) string {
		return strings.NewReplacer(a, b, b, a).Replace(src)
	}
	broken := map[string]string{
		"env and migrate swapped":    swap(env, migrate),
		"migrate and stores swapped": swap(migrate, build),
		"no resolveServerEnv":        strings.Replace(src, env, "other()", 1),
		"no migrateIfPostgres":       strings.Replace(src, migrate, "other()", 1),
		"no useGlobalMiddleware":     strings.Replace(src, mw, "other()", 1),
	}
	for name, bad := range broken {
		if bad == src {
			t.Fatalf("%s: replacement did not apply -- test is stale", name)
		}
		got, err := checkRunOrder(bad)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) == 0 {
			t.Errorf("%s: not reported", name)
		} else {
			t.Logf("%s: reported %v", name, got)
		}
	}
}

// middlewareTestEcho is an echo with the global middleware and a few routes.
func middlewareTestEcho() *echo.Echo {
	e := echo.New()
	useGlobalMiddleware(e, "http://allowed.example")
	e.GET("/x", func(c echo.Context) error { return c.String(http.StatusOK, "ok") })
	e.GET("/health", func(c echo.Context) error { return c.String(http.StatusOK, "ok") })
	e.GET("/panic", func(echo.Context) error { panic("boom") })
	e.POST("/x", func(c echo.Context) error {
		if _, err := io.Copy(io.Discard, c.Request().Body); err != nil {
			return err
		}
		return c.String(http.StatusOK, "ok")
	})
	return e
}

// newReq is httptest.NewRequest bound to the test's context.
func newReq(t *testing.T, method, target string, body io.Reader) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), method, target, body)
}

// serve runs one request and turns an unrecovered panic into a test error.
func serve(t *testing.T, e *echo.Echo, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s %s: panic escaped the middleware: %v", req.Method, req.URL, r)
		}
	}()
	e.ServeHTTP(rec, req)
	return rec
}

// captureStdout returns what fn wrote to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	prev := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = prev }()
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	fn()
	_ = w.Close()
	return <-done
}

// TestUseGlobalMiddleware pins every header, limit and log rule the global
// middleware gives each route. Not parallel: it swaps os.Stdout.
func TestUseGlobalMiddleware(t *testing.T) {
	// [F1224-192]
	t.Setenv("APP_ENV", "")
	e := middlewareTestEcho()

	t.Run("security headers", func(t *testing.T) {
		rec := serve(t, e, newReq(t, http.MethodGet, "/x", http.NoBody))
		want := map[string]string{
			"Content-Security-Policy": "default-src 'self'; " +
				"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
				"font-src 'self' https://fonts.gstatic.com; script-src 'self'; connect-src 'self'; " +
				"img-src 'self' data:; frame-ancestors 'none'",
			"X-Frame-Options":           "DENY",
			"X-Content-Type-Options":    "nosniff",
			"Referrer-Policy":           "strict-origin-when-cross-origin",
			"Strict-Transport-Security": "",
		}
		for h, v := range want {
			if got := rec.Header().Get(h); got != v {
				t.Errorf("%s = %q, want %q", h, got, v)
			}
		}
	})

	t.Run("HSTS in production", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		rec := serve(t, e, newReq(t, http.MethodGet, "/x", http.NoBody))
		if got, want := rec.Header().Get("Strict-Transport-Security"), "max-age=31536000; includeSubDomains"; got != want {
			t.Errorf("Strict-Transport-Security = %q, want %q", got, want)
		}
	})

	t.Run("body limit", func(t *testing.T) {
		for size, status := range map[int]int{1000000: http.StatusOK, 1000001: http.StatusRequestEntityTooLarge} {
			rec := serve(t, e, newReq(t, http.MethodPost, "/x", bytes.NewReader(make([]byte, size))))
			if rec.Code != status {
				t.Errorf("%d bytes: status %d, want %d", size, rec.Code, status)
			}
		}
	})

	t.Run("panic becomes 500", func(t *testing.T) {
		rec := serve(t, e, newReq(t, http.MethodGet, "/panic", http.NoBody))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status %d, want 500", rec.Code)
		}
	})

	t.Run("CORS", func(t *testing.T) {
		for origin, want := range map[string]string{"http://allowed.example": "http://allowed.example", "http://evil.example": ""} {
			req := newReq(t, http.MethodGet, "/x", http.NoBody)
			req.Header.Set("Origin", origin)
			rec := serve(t, e, req)
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != want {
				t.Errorf("origin %s: Access-Control-Allow-Origin = %q, want %q", origin, got, want)
			}
		}
	})

	t.Run("request log", func(t *testing.T) {
		// The logger reads os.Stdout at call time, so the pipe sees it.
		out := captureStdout(t, func() {
			serve(t, e, newReq(t, http.MethodGet, "/x?q=1", http.NoBody))
			serve(t, e, newReq(t, http.MethodGet, "/health", http.NoBody))
		})
		if n := strings.Count(out, "INFO REQUEST"); n != 1 {
			t.Errorf("%d request lines, want 1: %q", n, out)
		}
		if want := "INFO REQUEST method=GET uri=/x?q=1 status=200 "; !strings.Contains(out, want) {
			t.Errorf("log = %q, want it to contain %q", out, want)
		}
	})
}
