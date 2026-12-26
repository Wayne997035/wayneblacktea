package mcp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// safetextMember returns the selected name when e is exactly safetext.<name>.
func safetextMember(e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "safetext" {
		return ""
	}
	return sel.Sel.Name
}

// forwardsMarkers reports whether fn's whole body is one return of a safetext
// marker function.
func forwardsMarkers(fn *ast.FuncDecl) bool {
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	name := safetextMember(call.Fun)
	return name == "BoundaryMarkers" || name == "NeutralizeBoundaryMarkers"
}

// localAliases lists the package-level names in f that only rename a safetext
// symbol.
func localAliases(f *ast.File) []string {
	var found []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if forwardsMarkers(d) {
				found = append(found, d.Name.Name)
			}
		case *ast.GenDecl:
			if d.Tok != token.CONST && d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if safetextMember(v) != "" {
						found = append(found, vs.Names[i].Name)
					}
				}
			}
		}
	}
	return found
}

// [F1224-222] internal/safetext is the only definition of the boundary markers:
// no file in this package may give one of its symbols a second name.
func TestBoundaryMarkers_NoLocalAliases(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()

	// Scanner self-check, so a scanner that matches nothing cannot pass.
	const sample = `package p
const a = safetext.X
var b = safetext.Y
func c() []string { return safetext.BoundaryMarkers() }
func d(s string) string { return safetext.NeutralizeBoundaryMarkers(s) }
const e = safetext.X + "\n"
func f(s string) string { return safetext.ClipRunes(s, 1) }
`
	f, err := parser.ParseFile(fset, "sample.go", sample, 0)
	if err != nil {
		t.Fatalf("parse sample: %v", err)
	}
	if got := localAliases(f); len(got) != 4 {
		t.Fatalf("scanner found %q in the sample, want a b c d", got)
	}

	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list package files: %v (%d files)", err, len(files))
	}
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, name := range localAliases(f) {
			t.Errorf("%s: %s is a local alias of a safetext symbol; use safetext directly", path, name)
		}
	}
}
