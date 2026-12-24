package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

const personaPath = "/api/control/persona"

const personaPutBody = `{"directness":0.5,"humor":0.99,"verbosity":"detailed","initiative":0.5,` +
	`"challenge_level":0.5,"context_mode":"execution"}`

// systemCand keeps the system prompt of the last call.
type systemCand struct {
	fakeRuntimeCand
	system string
}

func (c *systemCand) Generate(ctx context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	c.system = req.System
	return c.fakeRuntimeCand.Generate(ctx, req)
}

// [F1224-377] The Runner run() builds reads what is stored.
func TestWireRuntime_StoredPersonaReachesModel(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	s := wbtruntime.DefaultPersonaSettings()
	s.Profile.Humor = 0.99
	if err := stores.Persona().UpsertPersona(context.Background(), s); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	cand := &systemCand{fakeRuntimeCand: fakeRuntimeCand{name: "openrouter", model: "claude-haiku-4-5"}}
	runner := wireRuntime(stores, []llm.GenerateClient{cand}, wiringGateway(stores))
	if runner == nil {
		t.Fatal("no runner")
	}
	if _, err := runner.Run(context.Background(), wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "user_intent", Ref: "persona-wiring"},
		Principal: wbtruntime.Principal{Kind: "user", ID: "u"},
		Budget:    wbtruntime.NewInteractiveBudget(),
		Objective: "hello",
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(cand.system, "humor 0.99") {
		t.Errorf("system = %q, want the stored humor", cand.system)
	}
}

// personaApp is the persona routes behind the api group run() builds, over real
// stores.
func personaApp(t *testing.T, mutationRL echo.MiddlewareFunc) *echo.Echo {
	t.Helper()
	stores := newRuntimeWiringStores(t)
	e := echo.New()
	sessions := stores.WebSession()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	noLimit := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), noLimit)
	registerPersonaRoutes(api, handler.NewPersonaHandler(stores.Persona()), mutationRL)
	return e
}

func passThrough(next echo.HandlerFunc) echo.HandlerFunc { return next }

func personaRequest(
	e *echo.Echo, method, path, body string, header map[string]string, cookies ...*http.Cookie,
) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// [F1224-376] Both routes need a credential, and a cookie write its origin.
func TestPersonaRoutes_RequireAuth(t *testing.T) {
	e := personaApp(t, passThrough)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		rec := personaRequest(e, method, personaPath, personaPutBody, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credential = %d, want 401", method, rec.Code)
		}
	}

	login := personaRequest(e, http.MethodPost, "/api/session", "", map[string]string{"X-API-Key": approvalKey})
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body.String())
	}
	bad := personaRequest(e, http.MethodPut, personaPath, personaPutBody,
		map[string]string{"Origin": "http://evil.example"}, cookies...)
	if bad.Code != http.StatusForbidden || !strings.Contains(bad.Body.String(), "bad_origin") {
		t.Errorf("wrong origin = %d %s, want 403 bad_origin", bad.Code, bad.Body.String())
	}
	good := personaRequest(e, http.MethodPut, personaPath, personaPutBody,
		map[string]string{"Origin": wiringOrigin}, cookies...)
	if good.Code != http.StatusOK {
		t.Errorf("control: cookie with its origin = %d %s, want 200", good.Code, good.Body.String())
	}
}

// [F1224-377] Reading the persona needs no LLM key.
func TestPersonaRoutes_WorkWithoutLLMKey(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	if wireRuntime(stores, nil, wiringGateway(stores)) != nil {
		t.Fatal("control: a Runner was built without a key")
	}
	e := personaApp(t, passThrough)
	rec := personaRequest(e, http.MethodGet, personaPath, "", map[string]string{"X-API-Key": approvalKey})
	if rec.Code != http.StatusOK {
		t.Errorf("GET = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

// [F1224-377] PUT goes through the mutation limiter, GET does not.
func TestPersonaRoutes_PutIsRateLimited(t *testing.T) {
	limited := 0
	e := personaApp(t, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			limited++
			return next(c)
		}
	})
	key := map[string]string{"X-API-Key": approvalKey}
	if rec := personaRequest(e, http.MethodGet, personaPath, "", key); rec.Code != http.StatusOK || limited != 0 {
		t.Errorf("GET = %d limiter calls = %d, want 200 and 0", rec.Code, limited)
	}
	rec := personaRequest(e, http.MethodPut, personaPath, personaPutBody, key)
	if rec.Code != http.StatusOK || limited != 1 {
		t.Errorf("PUT = %d limiter calls = %d, want 200 and 1", rec.Code, limited)
	}
}

// checkPersonaRegistration reports what is wrong with how func run of src
// mounts the persona routes.
func checkPersonaRegistration(src string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		return nil, err
	}
	fn := findFuncDecl(file, "run")
	if fn == nil {
		return []string{"func run not found"}, nil
	}
	var calls []*ast.CallExpr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && types.ExprString(c.Fun) == "registerPersonaRoutes" {
			calls = append(calls, c)
		}
		return true
	})
	if len(calls) != 1 || len(calls[0].Args) != 3 {
		return []string{"run must call registerPersonaRoutes exactly once with three arguments"}, nil
	}
	var problems []string
	if got := types.ExprString(calls[0].Args[0]); got != "api" {
		problems = append(problems, "first argument is "+got+", want api")
	}
	if got := types.ExprString(calls[0].Args[2]); got != "mutationRL" {
		problems = append(problems, "third argument is "+got+", want mutationRL")
	}
	return problems, nil
}

// [F1224-377] run() mounts the routes behind auth with the mutation limiter.
func TestPersonaRoutes_RegisteredInRun(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(raw)
	problems, err := checkPersonaRegistration(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	const call = "registerPersonaRoutes(api, handler.NewPersonaHandler(stores.Persona()), mutationRL)"
	for name, bad := range map[string]string{
		"no registration": strings.Replace(src, "\t"+call+"\n", "", 1),
		"on the root":     strings.Replace(src, call, strings.Replace(call, "(api,", "(e.Group(\"/api\"),", 1), 1),
		"no limiter":      strings.Replace(src, call, strings.Replace(call, "mutationRL)", "nil)", 1), 1),
	} {
		if bad == src {
			t.Fatalf("%s: replacement did not apply -- test is stale", name)
		}
		got, err := checkPersonaRegistration(bad)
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
