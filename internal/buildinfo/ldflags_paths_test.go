package buildinfo

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ldflagsXPattern captures the package path (group 1) and the symbol name
// (group 2) of every `-X <pkg>.<Symbol>=` injection in a build file.
var ldflagsXPattern = regexp.MustCompile(`-X\s+([A-Za-z0-9._/-]+)\.(Version|Commit|Date)=`)

// readRepoFile reads a repo-root-relative file; this test's cwd is
// internal/buildinfo, so the repo root is two levels up.
func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // G304: path is joined from constants in this file, not input
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// modulePath returns the value of the first `module ` line in go.mod. The
// module line is not necessarily line 1 (a comment may precede it).
func modulePath(t *testing.T) string {
	t.Helper()
	for _, line := range strings.Split(readRepoFile(t, "go.mod"), "\n") {
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	t.Fatal("go.mod has no module line")
	return ""
}

// [F1130-01] Generation 2 (GTD decisions 7a414844 / 79a491b4) means the module
// path MUST end in /v2; Go refuses v2+ tags on a path without the suffix.
func TestGoMod_ModulePathIsV2(t *testing.T) {
	const want = "github.com/Wayne997035/wayneblacktea/v2"
	if got := modulePath(t); got != want {
		t.Errorf("go.mod module path = %q, want %q", got, want)
	}
}

// [F1130-02] A -X pointing at a package path that no longer exists is silently
// ignored by the build, so a drifted path ships a fake default version. Pin
// every -X path in the build files to the go.mod module path.
func TestLdflagsXPaths_MatchModulePath(t *testing.T) {
	wantPkg := modulePath(t) + "/internal/buildinfo"
	cases := []struct {
		file        string
		wantSymbols []string
	}{
		// The production image injects all three identity fields.
		{"build/Dockerfile", []string{"Commit", "Date", "Version"}},
		// Local builds deliberately leave Version at its sentinel (see the
		// comment block above the go build line in build/Taskfile.yml).
		{"build/Taskfile.yml", []string{"Commit", "Date"}},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			matches := ldflagsXPattern.FindAllStringSubmatch(readRepoFile(t, tc.file), -1)
			var symbols []string
			for _, m := range matches {
				if m[1] != wantPkg {
					t.Errorf("%s: -X %s.%s uses %q, want %q", tc.file, m[1], m[2], m[1], wantPkg)
				}
				symbols = append(symbols, m[2])
			}
			slices.Sort(symbols)
			if !slices.Equal(symbols, tc.wantSymbols) {
				t.Errorf("%s: -X symbols = %v, want %v", tc.file, symbols, tc.wantSymbols)
			}
		})
	}
}
