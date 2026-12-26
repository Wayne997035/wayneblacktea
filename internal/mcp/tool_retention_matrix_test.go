package mcp

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// registeredToolNames returns the sorted names a real server registers.
func registeredToolNames(t *testing.T) []string {
	t.Helper()
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: newMigratedSQLitePath(t, "mcp-tool-docs.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	srv, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var names []string
	for name := range srv.MCPServer().ListTools() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func readDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(filepath.Join("..", "..", "docs")), name)
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(b)
}

// matrixVerdict applies the rule in docs/mcp-tool-retention-matrix.md: a tool
// is a candidate only when every column says no.
func matrixVerdict(columns []string) string {
	for _, c := range columns {
		if strings.HasPrefix(c, "yes") {
			return "keep"
		}
	}
	return "candidate"
}

// [F1224-242]
func TestToolRetentionMatrix_MatchesRegisteredTools(t *testing.T) {
	t.Parallel()
	row := regexp.MustCompile("^\\| `([a-z_]+)` \\|")
	var rows []string
	for _, line := range strings.Split(readDoc(t, "mcp-tool-retention-matrix.md"), "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		rows = append(rows, m[1])
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cells) != 6 {
			t.Errorf("%s: %d cells, want 6", m[1], len(cells))
			continue
		}
		for i, c := range cells[1:5] {
			if !strings.HasPrefix(c, "yes") && !strings.HasPrefix(c, "no") {
				t.Errorf("%s: column %d is %q, want it to start with yes or no", m[1], i+1, c)
			}
		}
		if want := matrixVerdict(cells[1:5]); cells[5] != want {
			t.Errorf("%s: verdict %q, its columns give %q", m[1], cells[5], want)
		}
	}
	slices.Sort(rows)
	if want := registeredToolNames(t); !slices.Equal(rows, want) {
		t.Errorf("matrix rows differ from the registered tools\n rows: %v\n want: %v", rows, want)
	}
}

// TestMCPToolsDoc_ListsEveryRegisteredTool pins the permissions matrix and the
// per-tool sections of docs/mcp-tools.md to the registered set. [F1224-242]
func TestMCPToolsDoc_ListsEveryRegisteredTool(t *testing.T) {
	t.Parallel()
	doc := readDoc(t, "mcp-tools.md")
	_, matrix, ok := strings.Cut(doc, "## Permissions matrix")
	if !ok {
		t.Fatal("docs/mcp-tools.md has no permissions matrix")
	}
	matrix, _, _ = strings.Cut(matrix, "\n## ")
	// One heading may cover two tools: "### `list_projects` / `list_goals`".
	headings := strings.Join(regexp.MustCompile("(?m)^### .*$").FindAllString(doc, -1), "\n")
	for _, name := range registeredToolNames(t) {
		if n := strings.Count(matrix, "\n| `"+name+"` |"); n != 1 {
			t.Errorf("%s has %d permissions-matrix rows, want 1", name, n)
		}
		if !strings.Contains(headings, "`"+name+"`") {
			t.Errorf("%s has no section in docs/mcp-tools.md", name)
		}
	}
}
