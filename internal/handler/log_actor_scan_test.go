// Pins F1213-67: actor / action are free text from HTTP callers and must not
// be written to a log; only their lengths may be. The scan is a plain AST
// walk (not internal/loglint, which is out of scope). Helpers are prefixed
// fenceA.
package handler_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"sync"
	"testing"
)

// fenceALockedBuf is a goroutine-safe slog sink (the drain worker and the
// request goroutine both log).
type fenceALockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *fenceALockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *fenceALockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fenceACaptureSlog swaps the default slog logger for a text handler writing
// to the returned buffer and restores it on cleanup. Tests that use it must
// not run in parallel.
func fenceACaptureSlog(t *testing.T) *fenceALockedBuf {
	t.Helper()
	out := &fenceALockedBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return out
}

var fenceAActorNames = map[string]bool{"actor": true, "action": true, "Actor": true, "Action": true}

// fenceAIsLogCall reports whether call is slog.X(...) or <expr>.Logger().X(...).
func fenceAIsLogCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch x := sel.X.(type) {
	case *ast.Ident:
		return x.Name == "slog"
	case *ast.CallExpr:
		inner, ok := x.Fun.(*ast.SelectorExpr)
		return ok && inner.Sel.Name == "Logger"
	}
	return false
}

// fenceAMentionsActor reports whether expr carries an identifier or field
// named actor / action, without looking inside len(...).
func fenceAMentionsActor(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "len" {
				return false
			}
		case *ast.Ident:
			if fenceAActorNames[v.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

// fenceAScanActorLogs returns "file:line" for every log call in src whose
// arguments carry actor / action text.
func fenceAScanActorLogs(filename string, src any) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	var hits []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !fenceAIsLogCall(call) {
			return true
		}
		for _, a := range call.Args {
			if fenceAMentionsActor(a) {
				hits = append(hits, fmt.Sprintf("%s:%d", filename, fset.Position(a.Pos()).Line))
			}
		}
		return true
	})
	return hits, nil
}

// [F1213-67] 67-e: the real files carry no raw actor / action in any log call.
func TestHandlerLogsOmitActorAction(t *testing.T) {
	for _, file := range []string{"autolog_handler.go", "posttooluse_handler.go"} {
		hits, err := fenceAScanActorLogs(file, nil)
		if err != nil {
			t.Fatalf("scan %s: %v", file, err)
		}
		for _, h := range hits {
			t.Errorf("log call passes raw actor / action text at %s (log len() instead)", h)
		}
	}
}

// [F1213-67] 67-e: the scanner itself must fire on the bad shapes and stay
// quiet on the good ones, otherwise a clean scan above proves nothing.
func TestLogActorScanFixtures(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"slog actor", `slog.Warn("x", "actor", actor)`, 1},
		{"slog action field", `slog.Warn("x", "action", req.Action)`, 1},
		{"echo logger", `c.Logger().Errorf("%s", evt.Actor)`, 1},
		{"length only", `slog.Warn("x", "actor_len", len(actor))`, 0},
		{"literal only", `slog.Warn("x", "k", "字面")`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package x\nfunc f(c echoCtx, actor string, req R, evt R) {\n" + tc.body + "\n}\n"
			hits, err := fenceAScanActorLogs("fixture.go", src)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(hits) != tc.want {
				t.Errorf("hits = %v, want %d", hits, tc.want)
			}
		})
	}
}
