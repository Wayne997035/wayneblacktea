package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// [F1127-80] Production code in this package must never wait on bgWrites.
// Waiting would make a response wait on other requests' audit writes, or
// race bgWrites.Go against Wait (WaitGroup reuse panic). waitBackground
// lives in export_test.go for that reason; this test also catches a renamed
// wrapper added to a non-test file.
func TestBackgroundWait_NeverWaitedOnInProductionCode(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		// nil src: the parser reads the file itself.
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if x.Name.Name == "waitBackground" {
					t.Errorf("%s: waitBackground is defined in a non-test file", fset.Position(x.Pos()))
				}
			case *ast.CallExpr:
				if isBgWritesWait(x) {
					t.Errorf("%s: bgWrites.Wait() called from a non-test file", fset.Position(x.Pos()))
				}
			}
			return true
		})
	}
	// Positive control: the scan must have read the package's real sources,
	// otherwise a broken glob would pass silently.
	if scanned < 10 {
		t.Fatalf("scanned %d non-test files, want at least 10", scanned)
	}
}

// isBgWritesWait reports whether call is <expr>.bgWrites.Wait().
func isBgWritesWait(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Wait" {
		return false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	return ok && inner.Sel.Name == "bgWrites"
}
