package buildinfo

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// runManifest runs a frontend-dist-manifest.sh and returns its exit code and stderr.
func runManifest(t *testing.T, script string, args ...string) (int, string) {
	t.Helper()
	argv := append([]string{script}, args...)
	cmd := exec.CommandContext(t.Context(), "sh", argv...) //nolint:gosec // G204: script and args are built by this test
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatalf("run %s: %v", script, err)
	}
	return 0, stderr.String()
}

func writeFile(t *testing.T, file, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newDist(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "index.html"), "<html></html>")
	writeFile(t, filepath.Join(dir, "assets", "a.js"), "a")
	writeFile(t, filepath.Join(dir, "assets", "b c.txt"), "b")
}

func mustRemove(t *testing.T, file string) {
	t.Helper()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
}

// [F1224-203] `verify` passes only while dist still holds exactly what `write`
// recorded; each failure names its reason.
func TestFrontendDistManifest(t *testing.T) {
	script := filepath.Join("..", "..", "build", "frontend-dist-manifest.sh")
	const (
		differ    = "contents differ"
		noIndex   = "index.html is missing"
		irregular = "non-regular file"
	)
	cases := []struct {
		name   string
		change func(t *testing.T, dist, manifest string) // applied after a successful write
		want   string                                    // stderr reason; empty means verify passes
	}{
		{name: "unchanged", change: func(*testing.T, string, string) {}},
		{name: "modified", want: differ, change: func(t *testing.T, dist, _ string) {
			writeFile(t, filepath.Join(dist, "assets", "a.js"), "tampered")
		}},
		{name: "added", want: differ, change: func(t *testing.T, dist, _ string) {
			writeFile(t, filepath.Join(dist, "extra.js"), "x")
		}},
		{name: "removed", want: differ, change: func(t *testing.T, dist, _ string) {
			mustRemove(t, filepath.Join(dist, "assets", "a.js"))
		}},
		{name: "spaced", want: differ, change: func(t *testing.T, dist, _ string) {
			if err := os.Rename(filepath.Join(dist, "assets", "b c.txt"), filepath.Join(dist, "assets", "b  d.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink", want: irregular, change: func(t *testing.T, dist, _ string) {
			if err := os.Symlink("index.html", filepath.Join(dist, "link.html")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no_manifest", want: "no manifest", change: func(t *testing.T, _, manifest string) {
			mustRemove(t, manifest)
		}},
		{name: "no_index", want: noIndex, change: func(t *testing.T, dist, _ string) {
			mustRemove(t, filepath.Join(dist, "index.html"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			dist := filepath.Join(tmp, "dist")
			manifest := filepath.Join(tmp, "out", "dist.manifest")
			newDist(t, dist)
			if code, msg := runManifest(t, script, "write", dist, manifest); code != 0 {
				t.Fatalf("write exit %d: %s", code, msg)
			}
			tc.change(t, dist, manifest)
			// Twice: verify must not alter what it checks.
			for range 2 {
				code, msg := runManifest(t, script, "verify", dist, manifest)
				if tc.want == "" {
					if code != 0 {
						t.Fatalf("verify exit %d, want 0: %s", code, msg)
					}
					continue
				}
				if code != 1 || !strings.Contains(msg, tc.want) {
					t.Fatalf("verify exit %d stderr %q, want exit 1 with %q", code, msg, tc.want)
				}
			}
		})
	}

	// A dist that fails the shape checks is never recorded.
	t.Run("write_refuses_without_index", func(t *testing.T) { assertWriteRefusesWithoutIndex(t, script) })
	t.Run("default_paths", func(t *testing.T) { assertManifestDefaultPaths(t, script) })
}

func assertWriteRefusesWithoutIndex(t *testing.T, script string) {
	t.Helper()
	tmp := t.TempDir()
	dist, manifest := filepath.Join(tmp, "dist"), filepath.Join(tmp, "dist.manifest")
	writeFile(t, filepath.Join(dist, "a.js"), "a")
	const want = "index.html is missing"
	if code, msg := runManifest(t, script, "write", dist, manifest); code != 1 || !strings.Contains(msg, want) {
		t.Fatalf("write exit %d stderr %q, want exit 1 with %q", code, msg, want)
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatalf("manifest exists after a refused write (stat err = %v)", err)
	}
}

// assertManifestDefaultPaths runs a copy of the script without path arguments,
// so the defaults must resolve from the script's own directory.
func assertManifestDefaultPaths(t *testing.T, script string) {
	t.Helper()
	src, err := os.ReadFile(script) //nolint:gosec // G304: constant repo path
	if err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	copied := filepath.Join(tree, "build", "frontend-dist-manifest.sh")
	writeFile(t, copied, string(src))
	newDist(t, filepath.Join(tree, "cmd", "server", "web", "dist"))
	for _, mode := range []string{"write", "verify"} {
		if code, msg := runManifest(t, copied, mode); code != 0 {
			t.Fatalf("%s exit %d: %s", mode, code, msg)
		}
	}
	if _, err := os.Stat(filepath.Join(tree, "tmp", "frontend-dist.manifest")); err != nil {
		t.Fatalf("default manifest path: %v", err)
	}
}

// taskfileCmd is one entry of a task's cmds: a shell line or a call to a task.
type taskfileCmd struct {
	Sh          string
	Task        string
	IgnoreError bool
}

func (c *taskfileCmd) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		c.Sh = n.Value
		return nil
	}
	var m struct {
		Cmd         string `yaml:"cmd"`
		Task        string `yaml:"task"`
		IgnoreError bool   `yaml:"ignore_error"`
	}
	if err := n.Decode(&m); err != nil {
		return err
	}
	c.Sh, c.Task, c.IgnoreError = m.Cmd, m.Task, m.IgnoreError
	return nil
}

type taskfileTask struct {
	Dir           string        `yaml:"dir"`
	Cmds          []taskfileCmd `yaml:"cmds"`
	Status        []string      `yaml:"status"`
	Sources       []string      `yaml:"sources"`
	Preconditions []struct {
		Sh string `yaml:"sh"`
	} `yaml:"preconditions"`
	IgnoreError bool `yaml:"ignore_error"`
}

func readTaskfile(t *testing.T) map[string]taskfileTask {
	t.Helper()
	var tf struct {
		Tasks map[string]taskfileTask `yaml:"tasks"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "build/Taskfile.yml")), &tf); err != nil {
		t.Fatalf("parse Taskfile: %v", err)
	}
	return tf.Tasks
}

// [F1224-203] The script only matters if frontend-check consults it, and only
// frontend-check (which runs lint and tests first) may record a manifest.
func TestTaskfile_FrontendCheckVerifiesManifest(t *testing.T) {
	tasks := readTaskfile(t)
	check, ok := tasks["frontend-check"]
	if !ok {
		t.Fatal("no frontend-check task")
	}
	const verify = "sh ../build/frontend-dist-manifest.sh verify"
	const write = "sh ../build/frontend-dist-manifest.sh write"
	if !slices.Equal(check.Status, []string{verify}) {
		t.Errorf("frontend-check status = %v, want [%q]", check.Status, verify)
	}
	n := len(check.Cmds)
	if n < 2 || check.Cmds[n-1].Sh != write || check.Cmds[n-2].Task != "_frontend-copy-dist" {
		t.Errorf("frontend-check cmds = %+v, want _frontend-copy-dist then %q last", check.Cmds, write)
	}
	for name, task := range tasks {
		if name == "frontend-check" {
			continue
		}
		for _, cmd := range task.Cmds {
			if strings.Contains(cmd.Sh, "frontend-dist-manifest.sh write") {
				t.Errorf("task %s records a manifest; only frontend-check may", name)
			}
		}
	}
}
