package llm

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	placeEnv    = "internal/llm/env.go"
	placeWiring = "cmd/server/runtime_wiring.go"
)

// providerPlaces is how many calls of each provider constructor every file may
// hold. A client built anywhere else would not pass runtimeProviders.
var providerPlaces = map[string]map[string]int{
	"NewClaudeClient":           {placeEnv: 1, placeWiring: 1}, // wiring: re-answering
	"NewGroqClient":             {placeEnv: 1},
	"NewOpenRouterClient":       {placeEnv: 1},
	"NewOpenAICompatibleClient": {placeEnv: 1},
}

// providerPlaceProblems counts constructor calls in files (path -> source) and
// reports every constructor whose places differ from providerPlaces.
func providerPlaceProblems(t *testing.T, files map[string]string) []string {
	t.Helper()
	got := map[string]map[string]int{}
	for path, src := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			if _, watched := providerPlaces[name]; watched {
				if got[name] == nil {
					got[name] = map[string]int{}
				}
				got[name][path]++
			}
			return true
		})
	}
	var problems []string
	for name, want := range providerPlaces {
		if !reflect.DeepEqual(got[name], want) {
			problems = append(problems, name)
		}
	}
	slices.Sort(problems)
	return problems
}

// productionSources reads every non-test .go file under internal and cmd.
func productionSources(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join("..", "..")
	files := map[string]string{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(filepath.Clean(path))
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			files[filepath.ToSlash(rel)] = string(src)
			return err
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	return files
}

// [F1224-652] Every provider client is built in one place (re-answering's
// Claude client is the one exception).
func TestProviderConstruction_OnePlace(t *testing.T) {
	files := productionSources(t)
	if problems := providerPlaceProblems(t, files); len(problems) != 0 {
		t.Errorf("constructor calls differ from the allowed places: %v", problems)
	}

	// The checker itself must notice one extra construction.
	mutants := []struct{ name, path, old, added, want string }{
		{
			name: "openrouter_in_wiring", path: placeWiring,
			old:   "client, err := llm.NewClaudeClient(cfg.claude)",
			added: "_, _ = llm.NewOpenRouterClient(llm.OpenRouterConfig{})\n\t",
			want:  "NewOpenRouterClient",
		},
		{
			name: "claude_in_env", path: placeEnv,
			old:   "order := resolveOrder()",
			added: "_, _ = NewClaudeClient(ClaudeConfig{})\n\t",
			want:  "NewClaudeClient",
		},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			src := strings.Replace(files[m.path], m.old, m.added+m.old, 1)
			if src == files[m.path] {
				t.Fatalf("replacement did not apply to %s", m.path)
			}
			changed := map[string]string{}
			for k, v := range files {
				changed[k] = v
			}
			changed[m.path] = src
			if problems := providerPlaceProblems(t, changed); !slices.Contains(problems, m.want) {
				t.Errorf("problems = %v, want %s reported", problems, m.want)
			}
		})
	}
}
