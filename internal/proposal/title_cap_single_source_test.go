package proposal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
)

// declaredNames returns every name f declares with const, var or := , at package
// level or inside a function.
func declaredNames(f *ast.File) []string {
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch d := n.(type) {
		case *ast.ValueSpec:
			for _, id := range d.Names {
				names = append(names, id.Name)
			}
		case *ast.AssignStmt:
			if d.Tok != token.DEFINE {
				return true
			}
			for _, lhs := range d.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					names = append(names, id.Name)
				}
			}
		}
		return true
	})
	return names
}

// refersTo reports whether f mentions pkg.name.
func refersTo(f *ast.File, pkg, name string) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == pkg {
				found = true
			}
		}
		return true
	})
	return found
}

// parseProductFiles parses every non-test Go file in dir, keyed by file name.
// Finding none is a failure: an empty scan would pass every check.
func parseProductFiles(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s/%s: %v", dir, name, err)
		}
		files[name] = f
	}
	if len(files) == 0 {
		t.Fatalf("scanned no Go files in %s", dir)
	}
	return files
}

// [F1224-122] The 500-character task title cap has one definition,
// proposal.TaskTitleMaxLen, and both auto-capture paths use it.
func TestTaskTitleMaxLen_SingleDefinition(t *testing.T) {
	// Positive control: the scanner must see a constant declared inside a function.
	synthetic, err := parser.ParseFile(token.NewFileSet(), "synthetic.go",
		"package p\nfunc f() { const maxTaskTitle = 500; _ = maxTaskTitle }\n", 0)
	if err != nil {
		t.Fatalf("parse synthetic source: %v", err)
	}
	if got := declaredNames(synthetic); len(got) != 1 || got[0] != "maxTaskTitle" {
		t.Fatalf("scanner broken: synthetic declarations = %v, want [maxTaskTitle]", got)
	}

	declared := map[string][]string{}
	users := map[string]bool{}
	for _, dir := range []string{"../proposal", "../handler", "../mcp"} {
		for name, f := range parseProductFiles(t, dir) {
			for _, n := range declaredNames(f) {
				declared[n] = append(declared[n], name)
			}
			if refersTo(f, "proposal", "TaskTitleMaxLen") {
				users[name] = true
			}
		}
	}

	if got := declared["TaskTitleMaxLen"]; len(got) != 1 || got[0] != "accept_decode.go" {
		t.Errorf("TaskTitleMaxLen declared in %v, want exactly once in accept_decode.go", got)
	}
	for _, old := range []string{"taskTitleMaxLen", "maxTaskTitle", "mcpTaskMaxTitle"} {
		if got := declared[old]; len(got) != 0 {
			t.Errorf("%s declared in %v, want no second definition of the cap", old, got)
		}
	}
	for _, file := range []string{"autolog_handler.go", "middleware_classify.go"} {
		if !users[file] {
			t.Errorf("%s does not use proposal.TaskTitleMaxLen", file)
		}
	}
}

// [F1224-124] The accept side counts characters, the same unit the auto-capture
// paths truncate in, so a title they produce can always be accepted.
func TestDecodeTaskParams_TitleCapCountsRunes(t *testing.T) {
	const capText = "task title exceeds 500 characters"
	cases := []struct {
		name    string
		title   string
		wantErr bool
	}{
		{"500 CJK characters", strings.Repeat("あ", 500), false},
		{"501 CJK characters", strings.Repeat("あ", 501), true},
		{"500 ASCII characters", strings.Repeat("a", 500), false},
		{"501 ASCII characters", strings.Repeat("a", 501), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{"title":"` + tc.title + `"}`)
			params, _, err := proposal.DecodeTaskParams(payload, false)
			if tc.wantErr {
				if err == nil || err.Error() != capText {
					t.Fatalf("err = %v, want %q", err, capText)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeTaskParams: %v", err)
			}
			if params.Title != tc.title {
				t.Errorf("title changed: got %d bytes, want %d bytes unchanged", len(params.Title), len(tc.title))
			}
		})
	}
}
