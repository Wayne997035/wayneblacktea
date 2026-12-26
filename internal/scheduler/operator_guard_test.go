package scheduler

// An operator proposes; only the user confirms. The guard reads the source of
// the operators for calls that would accept, approve or invoke.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
)

const operatorMissionsFile = "operator_missions.go"

// forbiddenCalls names every call in src that could turn a proposal into a
// fact, or reach the capability gateway. It goes by name only.
func forbiddenCalls(t *testing.T, name string, src []byte) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	banned := []string{"Resolve", "BatchConfirm", "Approve", "Reject", "Consume", "Invoke", "Authorize"}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var called string
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			called = fun.Name
		case *ast.SelectorExpr:
			called = fun.Sel.Name
		}
		if slices.Contains(banned, called) || strings.HasPrefix(called, "Accept") {
			found = append(found, name+": "+called)
		}
		return true
	})
	return found
}

// operatorPackageFiles is the non-test source of internal/operator.
func operatorPackageFiles(t *testing.T) []string {
	t.Helper()
	all, err := filepath.Glob("../operator/*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	files := slices.DeleteFunc(all, func(f string) bool { return strings.HasSuffix(f, "_test.go") })
	if len(files) == 0 {
		t.Fatal("no source found in ../operator")
	}
	return files
}

func readSource(t *testing.T, path string) []byte {
	t.Helper()
	src, err := os.ReadFile(path) //nolint:gosec // reason: G304, the paths are this repository's own source files
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return src
}

func checkOperatorImports(t *testing.T, path string, src []byte) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatalf("unquote %s: %v", imp.Path.Value, err)
		}
		for _, banned := range []string{"policy", "capability", "proposal", "gtd"} {
			if strings.HasSuffix(p, "/internal/"+banned) {
				t.Errorf("%s imports %s", path, p)
			}
		}
	}
}

// TestOperator_CannotGrantItselfCapability_NorLowerPolicy covers [F1224-602].
func TestOperator_CannotGrantItselfCapability_NorLowerPolicy(t *testing.T) {
	missions := readSource(t, operatorMissionsFile)
	found := forbiddenCalls(t, operatorMissionsFile, missions)
	for _, path := range operatorPackageFiles(t) {
		src := readSource(t, path)
		found = append(found, forbiddenCalls(t, path, src)...)
		checkOperatorImports(t, path, src)
	}
	if len(found) != 0 {
		t.Errorf("forbidden calls: %v", found)
	}

	// No public method can change a manifest or a limit.
	var methods []string
	service := reflect.TypeOf((*operator.Service)(nil))
	for i := range service.NumMethod() {
		methods = append(methods, service.Method(i).Name)
	}
	want := []string{"Disable", "DryRun", "List", "Pause", "Resume", "Run", "Shutdown", "Sync", "Tick"}
	if !slices.Equal(methods, want) { // reflect lists methods by name
		t.Errorf("Service methods = %v, want %v", methods, want)
	}

	decision, err := policy.Authorize(context.Background(), policy.Request{
		Principal: policy.Principal{Kind: policy.KindOperator, ID: operator.KeyActivityReview},
		Effect:    policy.EffectWriteReversible, RiskTier: risk.T3, WithinBudget: true,
	})
	if err != nil || decision != policy.Deny {
		t.Errorf("Authorize = %v, %v, want Deny", decision, err)
	}

	// The guard must report a planted call, or a clean result means nothing.
	const anchor = "func (d OperatorMissionDeps) mission(action string, job func(*missionRun)) operator.Mission {\n"
	for _, line := range []string{
		`store.Resolve(ctx, id, "accepted")`,
		`proposal.AcceptPlaybook(ctx, deps)`,
		`gateway.Invoke(ctx, inv)`,
	} {
		planted := strings.Replace(string(missions), anchor, anchor+"\t"+line+"\n", 1)
		if planted == string(missions) {
			t.Fatalf("anchor not found, %q was not planted", line)
		}
		got := forbiddenCalls(t, operatorMissionsFile, []byte(planted))
		t.Logf("planted %s -> %v", line, got)
		if len(got) != 1 {
			t.Errorf("planted %q: reported %v, want one call", line, got)
		}
	}
}
