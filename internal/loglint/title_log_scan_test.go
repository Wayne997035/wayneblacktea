package loglint

// [F1213-48] Repo-wide guard: a title value must never be an argument of a
// log call (rule 1), of fmt.Errorf (rule 2), or of fmt.Sprintf inside an
// Error() method (rule 3, [F1213-59]: that text becomes the error that gets
// logged). It is the standing guard for F1213-41 (gtd/store.go,
// sqlite/gtd.go), F1213-49 (decision/store.go), F1213-50 and F1213-56
// (mcp/tools_plan.go), F1213-55 (learning/store.go, gtd/store.go goal,
// gtd/delivery.go), F1213-59 (knowledge/errors.go) and F1213-60 (both
// knowledge fan-out logs), none of which has a DB-free test of its own.
// F1213-43 and F1213-45 are guarded here for rule 1 as well.
//
// What it matches: an identifier named title or ending in Title, or a field
// named Title, ending in Title, or HeadingPath, anywhere in an argument
// subtree. len(...) calls are not descended into, so len(p.Title) is fine;
// clipSafe(d.Title, 80) is not.
//
// What it cannot see: titles under another variable name, titles wrapped by
// fmt.Sprintf or a custom helper before reaching the log call, loggers held
// in variables (slog.With), non-title values such as keywords or near "..."
// excerpts, and a title used as the format string itself (the first argument
// of fmt.Errorf / Sprintf is skipped). It does not scan *_test.go files, and
// it skips cmd/seed, whose logs only carry demo titles written in that file.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type leak struct {
	Rule int    // 1 = log call, 2 = fmt.Errorf
	Loc  string // path relative to the module root, plus line
}

// isTitleValue reports whether n itself names a title value: an identifier
// named title or ending in Title (existingTitle, logTitle), or a field named
// Title, ending in Title (ExistingTitle) or HeadingPath (a path made of
// section titles). [F1213-59] [F1213-60]
func isTitleValue(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.Ident:
		return v.Name == "title" || strings.HasSuffix(v.Name, "Title")
	case *ast.SelectorExpr:
		return v.Sel != nil && (strings.HasSuffix(v.Sel.Name, "Title") || v.Sel.Name == "HeadingPath")
	}
	return false
}

// argHasTitle walks one argument subtree, skipping len(...) calls.
func argHasTitle(arg ast.Expr) bool {
	found := false
	ast.Inspect(arg, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, isIdent := call.Fun.(*ast.Ident); isIdent && id.Name == "len" {
				return false
			}
		}
		if isTitleValue(n) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isLogCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch x := sel.X.(type) {
	case *ast.Ident:
		return x.Name == "slog"
	case *ast.CallExpr:
		inner, isSel := x.Fun.(*ast.SelectorExpr)
		return isSel && inner.Sel.Name == "Logger"
	}
	return false
}

func isErrorf(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Errorf" {
		return false
	}
	id, isIdent := sel.X.(*ast.Ident)
	return isIdent && id.Name == "fmt"
}

func isSprintf(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Sprintf" {
		return false
	}
	id, isIdent := sel.X.(*ast.Ident)
	return isIdent && id.Name == "fmt"
}

// errorMethodBodies returns the bodies of `func (x T) Error() string` methods:
// what they format becomes error text, which reaches logs. [F1213-59]
func errorMethodBodies(f *ast.File) []*ast.BlockStmt {
	var out []*ast.BlockStmt
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if ok && fd.Recv != nil && fd.Name.Name == "Error" && fd.Body != nil {
			out = append(out, fd.Body)
		}
	}
	return out
}

// findTitleLeaks returns one leak per offending call expression.
func findTitleLeaks(fset *token.FileSet, f *ast.File) []leak {
	var out []leak
	errBodies := errorMethodBodies(f)
	inErrorMethod := func(p token.Pos) bool {
		for _, b := range errBodies {
			if p >= b.Pos() && p < b.End() {
				return true
			}
		}
		return false
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		rule := 0
		args := call.Args
		switch {
		case isLogCall(call):
			rule = 1
		case isErrorf(call):
			rule = 2
			if len(args) > 0 {
				args = args[1:] // the format string itself is not a value
			}
		case isSprintf(call) && inErrorMethod(call.Pos()):
			rule = 3
			if len(args) > 0 {
				args = args[1:]
			}
		default:
			return true
		}
		for _, a := range args {
			if argHasTitle(a) {
				pos := fset.Position(call.Pos())
				out = append(out, leak{Rule: rule, Loc: fmt.Sprintf("%s:%d", pos.Filename, pos.Line)})
				return false // do not double count nested calls
			}
		}
		return true
	})
	return out
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("walked up to filesystem root without finding go.mod")
		}
		dir = parent
	}
}

func TestNoTitleLeakInLogsAndErrors(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	scannedByTop := map[string]int{}
	var leaks []leak
	for _, top := range []string{"internal", "cmd"} {
		walkErr := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "cmd/seed" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			src, readErr := os.ReadFile(path) //nolint:gosec // G304: path comes from WalkDir over the repo's own tree
			if readErr != nil {
				return readErr
			}
			f, parseErr := parser.ParseFile(fset, rel, src, 0)
			if parseErr != nil {
				return fmt.Errorf("parse %s: %w", rel, parseErr)
			}
			scannedByTop[top]++
			leaks = append(leaks, findTitleLeaks(fset, f)...)
			return nil
		})
		if walkErr != nil {
			t.Fatalf("walking %s: %v", top, walkErr)
		}
	}
	// [F1213-48] The expected directories are a fixed list of their own, NOT
	// derived from the list that was walked: dropping a directory from the
	// walk must fail here instead of silently shrinking the guard.
	for _, want := range []struct {
		dir string
		min int // the count must be strictly greater than this
	}{{"internal", 100}, {"cmd", 0}} {
		if got := scannedByTop[want.dir]; got <= want.min {
			t.Fatalf("scanned %d files under %s, want more than %d; module root %q is probably wrong or the directory was dropped",
				got, want.dir, want.min, root)
		}
	}
	if len(leaks) > 0 {
		sort.Slice(leaks, func(i, j int) bool { return leaks[i].Loc < leaks[j].Loc })
		var b strings.Builder
		for _, l := range leaks {
			fmt.Fprintf(&b, "\n  rule %d: %s", l.Rule, l.Loc)
		}
		t.Errorf("%d title value(s) passed to a log call or fmt.Errorf (log title_len=len(x) instead):%s", len(leaks), b.String())
	}
}

func TestTitleLeakFixtures(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		wantRule int // 0 = no leak expected
	}{
		{"slog with Title field", `slog.Warn("x", "title", kp.Title)`, 1},
		{"slog with logTitle var", `slog.Info("x", "t", logTitle)`, 1},
		{"Logger() method with Title", `c.Logger().Warnf("%s", args.Title)`, 1},
		{"Errorf with quoted Title", `fmt.Errorf("creating task %q: %w", p.Title, err)`, 2},
		{"Errorf with title var", `fmt.Errorf("x %q", title)`, 2},
		{"slog with len", `slog.Warn("x", "title_len", len(kp.Title))`, 0},
		{"slog with literal title key", `slog.Warn("x", "title", "literal")`, 0},
		{"Sprintf is not a sink", `_ = fmt.Sprintf("%s", title)`, 0},
		{"Errorf with len", `fmt.Errorf("creating task (title_len=%d): %w", len(p.Title), err)`, 0},
		{"Errorf without title", `fmt.Errorf("x: %w", err)`, 0},
		{"slog with ExistingTitle field", `slog.Warn("x", "t", d.ExistingTitle)`, 1},
		{"slog with HeadingPath field", `slog.Warn("x", "heading", sec.HeadingPath)`, 1},
		{"Errorf with existingTitle var", `fmt.Errorf("x %q", existingTitle)`, 2},
		{"slog with len of HeadingPath", `slog.Warn("x", "heading_len", len(sec.HeadingPath))`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\nfunc f() {\n" + tc.src + "\n}\n"
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", src, 0)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			got := findTitleLeaks(fset, f)
			if tc.wantRule == 0 {
				if len(got) != 0 {
					t.Errorf("fixture %q: want no leak, got %v", tc.src, got)
				}
				return
			}
			if len(got) != 1 || got[0].Rule != tc.wantRule {
				t.Errorf("fixture %q: want exactly one rule %d leak, got %v", tc.src, tc.wantRule, got)
			}
		})
	}
}

// [F1213-59] Inside an Error() method, fmt.Sprintf builds error text, so a
// title there leaks the same way fmt.Errorf does (rule 3). Elsewhere Sprintf
// is not a sink.
func TestTitleLeakFixtures_ErrorMethod(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantRule int
	}{
		{"Error() with title field", `return fmt.Sprintf("dup: %q (%d)", e.ExistingTitle, e.N)`, 3},
		{"Error() with title length", `return fmt.Sprintf("dup (title_len=%d)", len(e.ExistingTitle))`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\ntype E struct{ ExistingTitle string; N int }\n" +
				"func (e E) Error() string {\n" + tc.body + "\n}\n" +
				"func (e E) UserMessage() string {\nreturn fmt.Sprintf(\"%q\", e.ExistingTitle)\n}\n"
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "fixture.go", src, 0)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			got := findTitleLeaks(fset, f)
			if tc.wantRule == 0 {
				if len(got) != 0 {
					t.Errorf("want no leak (UserMessage is not an Error method), got %v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Rule != tc.wantRule {
				t.Errorf("want exactly one rule %d leak, got %v", tc.wantRule, got)
			}
		})
	}
}
