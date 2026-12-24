package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// timelineAggregatorLit returns the only timeline.Aggregator literal in f.
func timelineAggregatorLit(t *testing.T, f *ast.File) *ast.CompositeLit {
	t.Helper()
	var lits []*ast.CompositeLit
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if sel, ok := cl.Type.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "timeline" && sel.Sel.Name == "Aggregator" {
				lits = append(lits, cl)
			}
		}
		return true
	})
	if len(lits) != 1 {
		t.Fatalf("want exactly 1 timeline.Aggregator literal in main.go, got %d", len(lits))
	}
	return lits[0]
}

// TestTimelineAggregator_WiresProjectSource pins that production wiring hands
// the timeline Aggregator a project source. Without it task events carry no
// repo_name and the calendar repo filter shows 0 task events (GTD:850ae3c8).
func TestTimelineAggregator_WiresProjectSource(t *testing.T) {
	// [F1203-64]
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	for _, el := range timelineAggregatorLit(t, f).Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "Projects" {
			continue
		}
		call, ok := kv.Value.(*ast.CallExpr)
		if !ok {
			t.Fatalf("Projects value is %T, want a call to stores.GTD()", kv.Value)
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "GTD" {
			t.Fatalf("Projects value is not a stores.GTD() call")
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "stores" {
			t.Fatalf("Projects value is not called on stores")
		}
		return
	}
	t.Fatal("timeline.Aggregator literal in main.go has no Projects field")
}
