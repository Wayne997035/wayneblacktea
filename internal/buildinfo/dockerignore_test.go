package buildinfo

import (
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/patternmatcher"
)

// dockerignoreMatcher compiles .dockerignore the way the builder reads it:
// blank and comment lines dropped, the rest cleaned (without Clean a trailing
// slash pattern such as ".claude/" never matches) and stripped of a leading "/".
func dockerignoreMatcher(t *testing.T) *patternmatcher.PatternMatcher {
	t.Helper()
	var patterns []string
	for _, line := range strings.Split(readRepoFile(t, ".dockerignore"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, strings.TrimPrefix(filepath.Clean(line), "/"))
	}
	pm, err := patternmatcher.New(patterns)
	if err != nil {
		t.Fatalf("compile .dockerignore: %v", err)
	}
	return pm
}

func isExcluded(t *testing.T, pm *patternmatcher.PatternMatcher, file string) bool {
	t.Helper()
	excluded, err := pm.MatchesOrParentMatches(file)
	if err != nil {
		t.Fatalf("match %s: %v", file, err)
	}
	return excluded
}

// [F1224-201] Secret-shaped and machine-local files never reach the builder
// stage through `COPY . .`, at any depth.
func TestDockerignore_ExcludesSecretsAndLocalFiles(t *testing.T) {
	pm := dockerignoreMatcher(t)
	for _, file := range []string{
		"sub/configs/app.local.yaml",
		"configs/app.local.yaml",
		"scripts/gtd-code-audit/reports/x.md",
		"web/.env.local",
		"sub/x.db",
		"sub/x.db-wal",
		"x/y.crt",
		"a/b.pem",
		"a/b.key",
		"a/credentials.yaml",
		"sub/local.yaml",
		"sub/.mcp.json",
		".wayneblacktea/config.json",
		"sub/secrets/t",
	} {
		if !isExcluded(t, pm, file) {
			t.Errorf("%s reaches the build context, want it excluded", file)
		}
	}
	// A "!" line re-includes files an earlier line excluded, so none is allowed.
	for i, line := range strings.Split(readRepoFile(t, ".dockerignore"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "!") {
			t.Errorf(".dockerignore line %d re-includes files: %q", i+1, line)
		}
	}
}

// [F1224-202] Every tracked file the image build needs stays in the context.
// An over-broad pattern breaks the deploy while CI stays green.
func TestDockerignore_KeepsBuildInputs(t *testing.T) {
	pm := dockerignoreMatcher(t)

	cmd := exec.CommandContext(t.Context(), "git", "ls-files", "-z")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	files := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(files) == 0 || files[0] == "" {
		t.Fatal("git ls-files returned no files")
	}

	// Each pattern is path.Match syntax; a trailing "/" means the whole tree
	// and a leading "*." means that extension at any depth.
	for _, want := range []string{
		"*.go", "go.mod", "go.sum", "migrations/", "web/src/", "web/public/", "web/index.html",
		"web/package*.json", "web/vite.config.*", "web/eslint.config.*", "web/tsconfig*",
		"build/build-identity.sh", "internal/storage/sqlite/schema.sql", "internal/evals/testdata/*.json",
	} {
		hits := 0
		for _, file := range files {
			if !matchesBuildInput(t, want, file) {
				continue
			}
			hits++
			if isExcluded(t, pm, file) {
				t.Errorf("build input %s (pattern %s) is excluded by .dockerignore", file, want)
			}
		}
		if hits == 0 {
			t.Fatalf("no tracked file matches %q; the check for it would be vacuous", want)
		}
	}
}

func matchesBuildInput(t *testing.T, pattern, file string) bool {
	t.Helper()
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(file, pattern)
	}
	if strings.HasPrefix(pattern, "*.") {
		file = path.Base(file)
	}
	ok, err := path.Match(pattern, file)
	if err != nil {
		t.Fatalf("bad pattern %q: %v", pattern, err)
	}
	return ok
}
