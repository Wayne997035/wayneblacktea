package mcp

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// recall's three branch functions MUST return only their own safe slice type,
// and handleRecall MUST assemble its response only from known builders. This
// file is the mechanical guard for that, modelled on
// session_handoff_scope_test.go (go/parser over the package's non-test files,
// scope names from declScopes / funcScopeName).
//
// The rule core is the pure function recallScopeViolations, so probe snippets
// can exercise it without touching the production tree.
//
// Rules:
//
//   - G1 every guarded function exists (findRecallScopes errors otherwise, and
//     the production test Fatalf's on it): renaming or moving a branch must not
//     silently shrink the scan to nothing.
//   - G2 (branch funcs) no selector named KnowledgeItem / Decision / Atom whose
//     qualifier resolves, through the file's imports (alias honoured), to
//     internal/db or internal/atom. Resolving the import matters: a bare name
//     match would flag the `d.Decision` field read recallDecisions filters on.
//   - G3 (branch funcs) every returned expression is an empty composite
//     literal, a call to a safe builder, or an identifier whose EVERY
//     assignment in the function is nil / empty literal / append(<same ident>,
//     <builder call>...). Rejects `return []any{row}`, `any(row)`,
//     `*wrapUntrustedDecision(&d)` and a bare store result.
//   - G4 (branch funcs) every append(...) argument after the first is a call to
//     a safe builder.
//   - G5 (handleRecall) every `result[k] = rhs`, and every value of a map
//     literal assigned into result, is a call to a known result builder or an
//     identifier whose every assignment is such a call.
//   - G6 (branch funcs) the declared result type is, verbatim, []recallKnowledgeItem
//     / []recallDecisionItem / []recallAtomItem. With typed returns the compiler
//     rejects the raw-row shapes outright; the only way back to raw rows is to
//     widen the declared type to `any` first, and G6 blocks that step.
//
// Known gaps, named rather than silently absent (the guard is syntactic, it
// does not use go/types):
//
//   - laundering a raw row through an `any` in a way that never spells a
//     matched shape inside the guarded scope, e.g. via another function;
//   - reflection;
//   - a fourth branch function that is not named in recallBranchResultTypes
//     (G1 only knows the three plus handleRecall);
//   - a builder that itself forgets a field or copies one raw: covered only by
//     TestRecallSafeTypes_FieldSets, TestRecallDecisionItem_KeysMatchDecisionMarshalJSON
//     and the marker tests TestRecallBudget_Knowledge / _Atoms / _Decisions /
//     _EmbeddingAbsent.

// recallBranchResultTypes maps each guarded branch function to the only result
// element type it may declare (G6).
var recallBranchResultTypes = map[string]string{
	"recallKnowledge": "recallKnowledgeItem",
	"recallDecisions": "recallDecisionItem",
	"recallAtoms":     "recallAtomItem",
}

// recallSafeBuilders are the only callees a branch function may return or
// append (G3, G4).
var recallSafeBuilders = map[string]bool{
	"newRecallKnowledgeItems": true,
	"newRecallDecisionItem":   true,
	"newRecallAtomItems":      true,
}

// recallResultBuilders are the only callees whose result handleRecall may store
// into its response map (G5). enforceRecallRuneBudget is the budget pass.
var recallResultBuilders = map[string]bool{
	"recallEpisodic":                  true,
	"recallKnowledge":                 true,
	"recallDecisions":                 true,
	"recallAtoms":                     true,
	"wrapUntrustedProceduralMemories": true,
	"enforceRecallRuneBudget":         true,
}

// recallRawTypeNames are the raw row types G2 keeps out of the branch funcs.
var recallRawTypeNames = map[string]bool{"KnowledgeItem": true, "Decision": true, "Atom": true}

const recallHandleScope = "Server.handleRecall"

// recallScopeTarget is one guarded declaration together with its file.
type recallScopeTarget struct {
	file *ast.File
	decl *ast.FuncDecl
}

// findRecallScopes returns every guarded function found in files, or an error
// naming each one that is missing (G1).
func findRecallScopes(files []*ast.File) ([]recallScopeTarget, error) {
	want := map[string]bool{recallHandleScope: true}
	for name := range recallBranchResultTypes {
		want[name] = true
	}
	var found []recallScopeTarget
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if scope := funcScopeName(fd); want[scope] {
				found = append(found, recallScopeTarget{file: f, decl: fd})
				delete(want, scope)
			}
		}
	}
	if len(want) > 0 {
		var missing []string
		for name := range want {
			missing = append(missing, name)
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("G1: guarded function(s) not found: %s", strings.Join(missing, ", "))
	}
	return found, nil
}

// recallScopeViolations applies the rules above to one declaration and returns
// one message per violation, each prefixed `file:scope: <rule>`.
func recallScopeViolations(fset *token.FileSet, file *ast.File, decl ast.Decl) []string {
	fd, ok := decl.(*ast.FuncDecl)
	if !ok {
		return nil
	}
	scope := funcScopeName(fd)
	var out []string
	report := func(n ast.Node, rule, msg string) {
		pos := fset.Position(n.Pos())
		out = append(out, fmt.Sprintf("%s:%s: %s %s (line %d)", pos.Filename, scope, rule, msg, pos.Line))
	}
	if wantElem, isBranch := recallBranchResultTypes[scope]; isBranch {
		recallCheckResultType(fd, wantElem, report)
		recallCheckRawTypes(file, fd, report)
		recallCheckReturns(fd, report)
		recallCheckAppends(fd, report)
	}
	if scope == recallHandleScope {
		recallCheckResultAssembly(fd, report)
	}
	return out
}

type recallReport func(n ast.Node, rule, msg string)

// recallCheckResultType implements G6.
func recallCheckResultType(fd *ast.FuncDecl, wantElem string, report recallReport) {
	res := fd.Type.Results
	if res != nil && len(res.List) == 1 && len(res.List[0].Names) <= 1 {
		if at, ok := res.List[0].Type.(*ast.ArrayType); ok && at.Len == nil {
			if id, ok := at.Elt.(*ast.Ident); ok && id.Name == wantElem {
				return
			}
		}
	}
	report(fd.Name, "G6", "declared result type must be exactly []"+wantElem)
}

// recallImportNames maps each local import name to its path.
func recallImportNames(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		names[name] = path
	}
	return names
}

// recallCheckRawTypes implements G2.
func recallCheckRawTypes(file *ast.File, fd *ast.FuncDecl, report recallReport) {
	imports := recallImportNames(file)
	ast.Inspect(fd, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !recallRawTypeNames[sel.Sel.Name] {
			return true
		}
		qual, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		path, isImport := imports[qual.Name]
		if isImport && (strings.HasSuffix(path, "/internal/db") || strings.HasSuffix(path, "/internal/atom")) {
			report(sel, "G2", "raw row type "+qual.Name+"."+sel.Sel.Name+" named in a recall branch function")
		}
		return true
	})
}

// recallCalleeIn reports whether e is a call whose callee is a bare identifier
// in set.
func recallCalleeIn(e ast.Expr, set map[string]bool) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && set[id.Name]
}

// recallAppendBuiltin is the builtin G3 / G4 look for.
const recallAppendBuiltin = "append"

func recallIsNilIdent(e ast.Expr) bool {
	return isNilIdent(e)
}

func recallIsEmptyLiteral(e ast.Expr) bool {
	cl, ok := e.(*ast.CompositeLit)
	return ok && len(cl.Elts) == 0
}

// recallAssignments returns the right-hand side of every assignment or
// declaration that binds name inside root. A nil entry is a declaration with no
// initial value (`var name T`). An assignment whose right-hand side does not pair
// one-to-one with the left (`a, b := f()`) yields that single right-hand
// expression. found is false when name is never bound.
func recallAssignments(root ast.Node, name string) (rhs []ast.Expr, found bool) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name == name {
					found = true
					if len(x.Lhs) == len(x.Rhs) {
						rhs = append(rhs, x.Rhs[i])
					} else {
						rhs = append(rhs, x.Rhs[0])
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if id.Name != name {
					continue
				}
				found = true
				switch {
				case len(x.Values) == 0:
					rhs = append(rhs, nil)
				case len(x.Values) == len(x.Names):
					rhs = append(rhs, x.Values[i])
				default:
					rhs = append(rhs, x.Values[0])
				}
			}
		}
		return true
	})
	return rhs, found
}

// recallIsAppendOfBuilders reports whether e is append(<name>, <builder call>...).
func recallIsAppendOfBuilders(e ast.Expr, name string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != recallAppendBuiltin || len(call.Args) < 2 {
		return false
	}
	if first, ok := call.Args[0].(*ast.Ident); !ok || first.Name != name {
		return false
	}
	for _, a := range call.Args[1:] {
		if !recallCalleeIn(a, recallSafeBuilders) {
			return false
		}
	}
	return true
}

// recallCheckReturns implements G3.
func recallCheckReturns(fd *ast.FuncDecl, report recallReport) {
	ast.Inspect(fd, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, r := range ret.Results {
			switch {
			case recallIsEmptyLiteral(r), recallCalleeIn(r, recallSafeBuilders):
			case isIdent(r):
				recallCheckReturnedIdent(fd, r.(*ast.Ident), report)
			default:
				report(r, "G3", "return value is not an empty literal, a safe builder call or a builder-only accumulator")
			}
		}
		return true
	})
}

func isIdent(e ast.Expr) bool {
	_, ok := e.(*ast.Ident)
	return ok
}

func recallCheckReturnedIdent(fd *ast.FuncDecl, id *ast.Ident, report recallReport) {
	rhs, found := recallAssignments(fd.Body, id.Name)
	if !found {
		report(id, "G3", "returned identifier "+id.Name+" is not built inside the function")
		return
	}
	for _, e := range rhs {
		if e == nil || recallIsNilIdent(e) || recallIsEmptyLiteral(e) || recallIsAppendOfBuilders(e, id.Name) {
			continue
		}
		report(id, "G3", "returned identifier "+id.Name+" has an assignment that is not nil, empty or a builder-only append")
		return
	}
}

// recallCheckAppends implements G4.
func recallCheckAppends(fd *ast.FuncDecl, report recallReport) {
	ast.Inspect(fd, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != recallAppendBuiltin {
			return true
		}
		for _, a := range call.Args[min(1, len(call.Args)):] {
			if !recallCalleeIn(a, recallSafeBuilders) {
				report(a, "G4", "append argument is not a safe builder call")
			}
		}
		return true
	})
}

// recallResultValueOK reports whether e may be stored in handleRecall's result.
func recallResultValueOK(fd *ast.FuncDecl, e ast.Expr) bool {
	if recallCalleeIn(e, recallResultBuilders) {
		return true
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	rhs, found := recallAssignments(fd.Body, id.Name)
	if !found {
		return false
	}
	for _, r := range rhs {
		if r == nil || !recallCalleeIn(r, recallResultBuilders) {
			return false
		}
	}
	return true
}

// recallCheckMapLiteral applies the G5 value rule to every value of lit.
func recallCheckMapLiteral(fd *ast.FuncDecl, lit *ast.CompositeLit, report recallReport) {
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			report(el, "G5", "map literal element is not key: value")
			continue
		}
		if !recallResultValueOK(fd, kv.Value) {
			report(kv.Value, "G5", "map literal value is not a known result builder")
		}
	}
}

// recallCheckResultAssembly implements G5.
func recallCheckResultAssembly(fd *ast.FuncDecl, report recallReport) {
	ast.Inspect(fd, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, l := range as.Lhs {
			rhs := as.Rhs[i]
			switch lx := l.(type) {
			case *ast.IndexExpr:
				if base, ok := lx.X.(*ast.Ident); !ok || base.Name != "result" {
					continue
				}
				if lit, ok := rhs.(*ast.CompositeLit); ok {
					recallCheckMapLiteral(fd, lit, report)
				} else if !recallResultValueOK(fd, rhs) {
					report(rhs, "G5", "value stored into result is not a known result builder")
				}
			case *ast.Ident:
				if lx.Name != "result" {
					continue
				}
				if lit, ok := rhs.(*ast.CompositeLit); ok {
					recallCheckMapLiteral(fd, lit, report)
				}
			}
		}
		return true
	})
}

// TestRecallBranchesReturnOnlySafeTypes runs the guard over the production tree.
func TestRecallBranchesReturnOnlySafeTypes(t *testing.T) {
	// [F1203-74] G1-G6 over recallKnowledge / recallDecisions / recallAtoms / handleRecall.
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading internal/mcp: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		files = append(files, f)
	}
	targets, err := findRecallScopes(files)
	if err != nil {
		t.Fatalf("%v", err)
	}
	for _, tg := range targets {
		for _, v := range recallScopeViolations(fset, tg.file, tg.decl) {
			t.Errorf("%s", v)
		}
	}
}

const recallProbeHeader = `package mcp

import (
	"context"

	dbx "github.com/Wayne997035/wayneblacktea/v2/internal/db"
)

var _ = dbx.Decision{}

`

// recallProbeViolations parses src (recallProbeHeader is prepended) and runs the
// guard over every FuncDecl in it.
func recallProbeViolations(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "probe.go", recallProbeHeader+src, 0)
	if err != nil {
		t.Fatalf("probe does not parse: %v", err)
	}
	var out []string
	for _, d := range file.Decls {
		out = append(out, recallScopeViolations(fset, file, d)...)
	}
	return out
}

// TestRecallScopeGuard_BadProbes is the guard's own positive control: each bad
// shape MUST produce a violation naming the expected rule.
func TestRecallScopeGuard_BadProbes(t *testing.T) {
	// [F1203-74] P1-P6 each trip the rule they target.
	t.Parallel()
	probes := []struct{ name, rule, src string }{
		{"P1 return []any{row}", "G3", `
func recallKnowledge(ctx context.Context, s *Server, query string) []recallKnowledgeItem {
	rows, _ := s.knowledge.Search(ctx, query, 5)
	return []any{rows[0]}
}`},
		{"P2 append of a dereferenced wrapper", "G3", `
func recallDecisions(ctx context.Context, s *Server, query string) []recallDecisionItem {
	all, _ := s.decision.All(ctx, 20)
	var filtered []recallDecisionItem
	for _, d := range all {
		filtered = append(filtered, *wrapUntrustedDecision(&d))
	}
	return filtered
}`},
		{"P3 return the bare store result", "G3", `
func recallKnowledge(ctx context.Context, s *Server, query string) []recallKnowledgeItem {
	items, _ := s.knowledge.Search(ctx, query, 5)
	return items
}`},
		{"P4 aliased raw type in the signature", "G2", `
func recallDecisions(ctx context.Context, s *Server, query string) []dbx.Decision {
	return []recallDecisionItem{}
}`},
		{"P5 handleRecall stores raw rows", "G5", `
func (s *Server) handleRecall(ctx context.Context, query string) {
	result := map[string]any{}
	rows, _ := s.knowledge.Search(ctx, query, 5)
	result["x"] = rows
}`},
		{"P6 widened result type", "G6", `
func recallAtoms(ctx context.Context, s *Server, query string) any {
	return newRecallAtomItems(nil)
}`},
		{"P4b append argument is raw", "G4", `
func recallAtoms(ctx context.Context, s *Server, query string) []recallAtomItem {
	var out []recallAtomItem
	out = append(out, recallAtomItem{})
	return newRecallAtomItems(nil)
}`},
	}
	for _, p := range probes {
		got := recallProbeViolations(t, p.src)
		hit := false
		for _, v := range got {
			if strings.Contains(v, p.rule) {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: want a %s violation, got %v", p.name, p.rule, got)
		}
	}
}

// TestRecallScopeGuard_GoodProbes is the false-positive control: the intended
// shapes, including the `d.Decision` field read, produce no violation.
func TestRecallScopeGuard_GoodProbes(t *testing.T) {
	// [F1203-74] the post-change shapes are clean.
	t.Parallel()
	probes := map[string]string{
		"decisions with builder append and a d.Decision read": `
func recallDecisions(ctx context.Context, s *Server, query string) []recallDecisionItem {
	if s.decision == nil {
		return []recallDecisionItem{}
	}
	all, err := s.decision.All(ctx, 20)
	if err != nil {
		return []recallDecisionItem{}
	}
	var filtered []recallDecisionItem
	for _, d := range all {
		if d.Decision == query {
			filtered = append(filtered, newRecallDecisionItem(&d))
		}
	}
	if filtered == nil {
		return []recallDecisionItem{}
	}
	return filtered
}`,
		"knowledge builder return": `
func recallKnowledge(ctx context.Context, s *Server, query string) []recallKnowledgeItem {
	items, err := s.knowledge.Search(ctx, query, 5)
	if err != nil {
		return []recallKnowledgeItem{}
	}
	return newRecallKnowledgeItems(items)
}`,
		"handleRecall with known builders": `
func (s *Server) handleRecall(ctx context.Context, query string) {
	result := map[string]any{}
	episodic := recallEpisodic(ctx, s, query)
	result["episodic"] = episodic
	result["semantic"] = map[string]any{
		"knowledge": recallKnowledge(ctx, s, query),
		"decisions": recallDecisions(ctx, s, query),
	}
	result["atoms"] = recallAtoms(ctx, s, query)
	_ = enforceRecallRuneBudget(result, 1)
}`,
	}
	for name, src := range probes {
		if got := recallProbeViolations(t, src); len(got) != 0 {
			t.Errorf("%s: unexpected violations %v", name, got)
		}
	}
}

// TestRecallScopeGuard_MissingTarget pins G1: a tree without a guarded function
// is an error naming it, never a silent pass.
func TestRecallScopeGuard_MissingTarget(t *testing.T) {
	// [F1203-74] G1 reports the missing function by name.
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "probe.go", "package mcp\n\nfunc recallAtoms() {}\n", 0)
	if err != nil {
		t.Fatalf("probe does not parse: %v", err)
	}
	_, err = findRecallScopes([]*ast.File{file})
	if err == nil {
		t.Fatal("findRecallScopes returned no error for a tree missing recallKnowledge")
	}
	for _, name := range []string{"recallKnowledge", "recallDecisions", recallHandleScope} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

// recallJSONKeys returns the json key set of a struct type (tag name before the
// comma), failing on embedded fields and on fields typed as a raw row.
func recallJSONKeys(t *testing.T, v any) []string {
	t.Helper()
	typ := reflect.TypeOf(v)
	raw := []reflect.Type{
		reflect.TypeOf(db.KnowledgeItem{}), reflect.TypeOf(db.Decision{}), reflect.TypeOf(atom.Atom{}),
	}
	var keys []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Anonymous {
			t.Errorf("%s embeds %s; safe types must list fields explicitly", typ.Name(), f.Name)
		}
		for _, r := range raw {
			if f.Type == r {
				t.Errorf("%s.%s is typed as the raw row %s", typ.Name(), f.Name, r)
			}
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

func recallSortedWords(s string) []string {
	w := strings.Fields(s)
	sort.Strings(w)
	return w
}

// TestRecallSafeTypes_FieldSets pins the exact key set of each safe type, so a
// new db column does not reach recall until someone adds it here on purpose.
func TestRecallSafeTypes_FieldSets(t *testing.T) {
	// [F1203-74] field sets are pinned.
	t.Parallel()
	cases := []struct {
		name string
		v    any
		want string
	}{
		{"recallKnowledgeItem", recallKnowledgeItem{}, "id type title content url tags created_at updated_at source " +
			"learning_value workspace_id importance recall_count last_recalled_at base_lambda archived_at parent_id " +
			"heading_path heading_level project_id task_id decision_id"},
		{"recallDecisionItem", recallDecisionItem{}, "id project_id repo_name title context decision rationale " +
			"alternatives created_at workspace_id task_id source"},
		{"recallAtomItem", recallAtomItem{}, "id workspace_id parent_table parent_id content keywords tags " +
			"created_at digest_status"},
	}
	for _, tc := range cases {
		got := recallJSONKeys(t, tc.v)
		want := recallSortedWords(tc.want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s keys = %v, want %v", tc.name, got, want)
		}
	}
	if len(recallJSONKeys(t, recallKnowledgeItem{})) != 22 || len(recallJSONKeys(t, recallDecisionItem{})) != 12 ||
		len(recallJSONKeys(t, recallAtomItem{})) != 9 {
		t.Errorf("key counts drifted from 22 / 12 / 9")
	}
}

// topLevelKeys marshals v and returns its top-level key set, sorted.
func recallTopLevelKeys(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %T output: %v", v, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestRecallDecisionItem_KeysMatchDecisionMarshalJSON binds recallDecisionItem's
// key set to db.Decision.MarshalJSON's, for a row with EVERY field filled in.
func TestRecallDecisionItem_KeysMatchDecisionMarshalJSON(t *testing.T) {
	// [F1203-71] drift on either side turns this red.
	t.Parallel()
	d := db.Decision{
		ID:                uuid.New(),
		Title:             "t",
		Context:           "c",
		Decision:          "d",
		Rationale:         "r",
		Alternatives:      recallPGText("a"),
		RepoName:          recallPGText("repo"),
		Embedding:         make([]byte, 64),
		EmbeddingProvider: recallPGText("prov"),
		EmbeddingModel:    recallPGText("model"),
		EmbeddingDim:      pgtype.Int4{Int32: 3, Valid: true},
		Source:            "manual",
		ActorSessionID:    recallPGText("actor"),
		ConfirmedByHuman:  true,
	}
	got := recallTopLevelKeys(t, newRecallDecisionItem(&d))
	want := recallTopLevelKeys(t, d)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recallDecisionItem keys %v != db.Decision.MarshalJSON keys %v", got, want)
	}
	for _, k := range []string{
		"embedding", "embedding_provider", "embedding_model", "embedding_dim", "actor_session_id", "confirmed_by_human",
	} {
		for name, keys := range map[string][]string{"recallDecisionItem": got, "db.Decision": want} {
			for _, have := range keys {
				if have == k {
					t.Errorf("%s output carries hidden key %q", name, k)
				}
			}
		}
	}
}
