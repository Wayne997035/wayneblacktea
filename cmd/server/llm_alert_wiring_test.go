package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/discord"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/labstack/echo/v4"
)

func TestWireLLMNotifier_NilClientReturnsNilNotifier(t *testing.T) {
	// [F1203-52]
	if got := wireLLMNotifier(nil); got != nil {
		t.Errorf("wireLLMNotifier(nil) = %#v, want a nil interface (a typed nil would panic on Send)", got)
	}
	if got := wireLLMNotifier(&discord.Client{}); got == nil {
		t.Error("wireLLMNotifier(non-nil client) = nil, want a notifier")
	}
}

// statusRequest sends one request to a fresh echo with the status route and an
// API-key-protected /api group registered, mirroring main.go's layout.
func statusRequest(t *testing.T, method string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.Group("/api", apimw.APIKeyMiddleware("0123456789abcdef0123456789abcdef", nil, "", nil))
	registerLLMStatusRoute(e, handler.NewLLMHealthHandler(nil))
	req := httptest.NewRequestWithContext(context.Background(), method, "/health/llm-status", nil)
	req.RemoteAddr = "192.0.2.10:4321"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestRegisterLLMStatusRoute_ReachableWithoutAPIKey(t *testing.T) {
	// [F1203-54]
	t.Run("GET", func(t *testing.T) {
		rec := statusRequest(t, http.MethodGet)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code = %d, want 503 (and not 401)", rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"status":"down"}` {
			t.Errorf("body = %q, want {\"status\":\"down\"}", got)
		}
	})
	t.Run("HEAD", func(t *testing.T) {
		rec := statusRequest(t, http.MethodHead)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code = %d, want 503 (not 401, not 405)", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("HEAD body = %q, want empty", rec.Body.String())
		}
	})
}

func TestRegisterLLMStatusRoute_RateLimitsPerIP(t *testing.T) {
	// [F1203-54]
	e := echo.New()
	registerLLMStatusRoute(e, handler.NewLLMHealthHandler(nil))
	codes := make([]int, 0, 2)
	for range 2 {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health/llm-status", nil)
		req.RemoteAddr = "192.0.2.20:4321"
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		codes = append(codes, rec.Code)
	}
	if codes[0] == http.StatusTooManyRequests {
		t.Fatalf("first request already limited: %v", codes)
	}
	if codes[1] != http.StatusTooManyRequests {
		t.Errorf("second immediate request code = %d, want 429 (codes %v)", codes[1], codes)
	}
}

// parseMain parses main.go for the structural wiring tests below.
func parseMain(t *testing.T) (*token.FileSet, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	return fset, f
}

func identName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func TestMain_RegistersLLMStatusRouteOnRootEcho(t *testing.T) {
	// [F1203-54]
	_, f := parseMain(t)
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || identName(call.Fun) != "registerLLMStatusRoute" || len(call.Args) == 0 {
			return true
		}
		found = true
		if got := identName(call.Args[0]); got != "e" {
			t.Errorf("registerLLMStatusRoute first argument = %q, want the root echo `e` (the api group would require an API key)", got)
		}
		return true
	})
	if !found {
		t.Error("main.go never calls registerLLMStatusRoute")
	}
}

// setNotifierPos returns the position of aiw.chain.SetNotifier(wireLLMNotifier(discordClient)).
func setNotifierPos(f *ast.File) token.Pos {
	var pos token.Pos
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "SetNotifier" {
			return true
		}
		inner, ok := call.Args[0].(*ast.CallExpr)
		if !ok || identName(inner.Fun) != "wireLLMNotifier" || len(inner.Args) != 1 || identName(inner.Args[0]) != "discordClient" {
			return true
		}
		pos = call.Pos()
		return true
	})
	return pos
}

func TestMain_AttachesLLMNotifierAfterDiscordClient(t *testing.T) {
	// [F1203-52]
	_, f := parseMain(t)
	var clientPos token.Pos
	ast.Inspect(f, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || identName(as.Lhs[0]) != "discordClient" || len(as.Rhs) != 1 {
			return true
		}
		if call, ok := as.Rhs[0].(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewClient" && identName(sel.X) == "discord" {
				clientPos = as.Pos()
			}
		}
		return true
	})
	if !clientPos.IsValid() {
		t.Fatal("main.go has no `discordClient := discord.NewClient()`")
	}
	notifyPos := setNotifierPos(f)
	if !notifyPos.IsValid() {
		t.Fatal("main.go never calls aiw.chain.SetNotifier(wireLLMNotifier(discordClient))")
	}
	if notifyPos < clientPos {
		t.Error("SetNotifier is called before discordClient exists")
	}
}

func TestMain_LaunchesGroqProbeInGoroutine(t *testing.T) {
	// [F1203-53]
	_, f := parseMain(t)
	var goStmts []*ast.GoStmt
	ast.Inspect(f, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok {
			goStmts = append(goStmts, g)
		}
		return true
	})
	inGo := func(p token.Pos) bool {
		for _, g := range goStmts {
			if p >= g.Pos() && p < g.End() {
				return true
			}
		}
		return false
	}
	notifyPos := setNotifierPos(f)
	calls := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ProbeGroqModels" {
			return true
		}
		calls++
		if !inGo(call.Pos()) {
			t.Error("ProbeGroqModels is called outside a go statement: it would block startup")
		}
		if !notifyPos.IsValid() || call.Pos() < notifyPos {
			t.Error("ProbeGroqModels must come after SetNotifier so a not-listed event can be delivered")
		}
		return true
	})
	if calls == 0 {
		t.Error("main.go never calls ProbeGroqModels")
	}
}
