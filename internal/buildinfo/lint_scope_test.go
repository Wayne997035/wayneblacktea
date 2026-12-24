package buildinfo

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ciStep struct {
	If               string `yaml:"if"`
	Run              string `yaml:"run"`
	WorkingDirectory string `yaml:"working-directory"`
	ContinueOnError  any    `yaml:"continue-on-error"`
}

type ciJob struct {
	If              string   `yaml:"if"`
	ContinueOnError any      `yaml:"continue-on-error"`
	Steps           []ciStep `yaml:"steps"`
}

func readCIJobs(t *testing.T) map[string]ciJob {
	t.Helper()
	var wf struct {
		Jobs map[string]ciJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github/workflows/ci.yml")), &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	return wf.Jobs
}

// golangciInstallStep returns the index of the step that installs golangci-lint.
func golangciInstallStep(t *testing.T, job ciJob, name string) int {
	t.Helper()
	i := slices.IndexFunc(job.Steps, func(s ciStep) bool {
		return strings.Contains(s.Run, "golangci-lint/") && strings.Contains(s.Run, "install.sh")
	})
	if i < 0 {
		t.Fatalf("CI job %s does not install golangci-lint", name)
	}
	return i
}

// [F1224-208] cmd/server is left out of `task lint` (it needs web/dist), so
// something else has to lint it, both locally and in CI, and be able to fail.
func TestLintCoversCmdServer(t *testing.T) {
	tasks := readTaskfile(t)
	t.Run("task", func(t *testing.T) { assertLintServerTask(t, tasks) })
	t.Run("check", func(t *testing.T) { assertCheckRunsLintServer(t, tasks) })
	t.Run("ci", assertCIRunsLintServer)
}

func assertLintServerTask(t *testing.T, tasks map[string]taskfileTask) {
	t.Helper()
	task, ok := tasks["lint-server"]
	if !ok {
		t.Fatal("no lint-server task")
	}
	// Each run is its own cmd, so either one failing fails the task.
	want := []taskfileCmd{
		{Sh: "golangci-lint run --config build/.golangci.yml ./cmd/server/..."},
		{Sh: "golangci-lint run --config build/.golangci.yml --build-tags integration ./cmd/server/..."},
	}
	if !slices.Equal(task.Cmds, want) {
		t.Errorf("lint-server cmds = %+v, want %+v", task.Cmds, want)
	}
	if task.Dir != ".." {
		t.Errorf("lint-server dir = %q, want %q", task.Dir, "..")
	}
	const distCheck = "test -f cmd/server/web/dist/index.html"
	found := false
	for _, p := range task.Preconditions {
		found = found || p.Sh == distCheck
	}
	if !found {
		t.Errorf("lint-server has no precondition %q", distCheck)
	}
	if len(task.Status) != 0 || len(task.Sources) != 0 || task.IgnoreError {
		t.Errorf("lint-server can be skipped or ignored: status=%v sources=%v ignore_error=%v",
			task.Status, task.Sources, task.IgnoreError)
	}
}

func assertCheckRunsLintServer(t *testing.T, tasks map[string]taskfileTask) {
	t.Helper()
	cmds := tasks["check"].Cmds
	build := slices.Index(cmds, taskfileCmd{Task: "build-all"})
	lint := slices.Index(cmds, taskfileCmd{Task: "lint-server"})
	if build < 0 || lint < 0 || lint < build {
		t.Errorf("check cmds = %+v, want lint-server after build-all", cmds)
	}
}

func assertCIRunsLintServer(t *testing.T) {
	t.Helper()
	jobs := readCIJobs(t)
	lintJob, buildJob := jobs["lint"], jobs["build"]
	lintInstall := golangciInstallStep(t, lintJob, "lint")
	buildInstall := golangciInstallStep(t, buildJob, "build")
	if lintJob.Steps[lintInstall].Run != buildJob.Steps[buildInstall].Run {
		t.Error("the two golangci-lint install commands differ")
	}
	if buildJob.If != "" || buildJob.ContinueOnError != nil {
		t.Error("CI build job is conditional or allowed to fail")
	}
	i := slices.IndexFunc(buildJob.Steps, func(s ciStep) bool {
		return strings.TrimSpace(s.Run) == "task lint-server"
	})
	if i < 0 {
		t.Fatal("CI build job does not run task lint-server")
	}
	if i < buildInstall {
		t.Error("CI build job runs lint-server before installing golangci-lint")
	}
	for _, step := range []ciStep{buildJob.Steps[buildInstall], buildJob.Steps[i]} {
		if step.If != "" || step.ContinueOnError != nil {
			t.Errorf("CI step %q is conditional or allowed to fail", step.Run)
		}
	}
	if got := buildJob.Steps[i].WorkingDirectory; got != "build" {
		t.Errorf("lint-server step working-directory = %q, want build", got)
	}
}

var (
	installScriptRe    = regexp.MustCompile(`raw\.githubusercontent\.com/golangci/golangci-lint/\S*install\.sh`)
	pinnedInstallScrRe = regexp.MustCompile(`raw\.githubusercontent\.com/golangci/golangci-lint/[0-9a-f]{40}/install\.sh`)
)

// [F0925-28] CI pipes the golangci-lint install script into a shell, so every
// download must name a full commit: a branch or tag can be moved afterwards.
func TestCIGolangciInstallScriptIsPinned(t *testing.T) {
	seen := 0
	for name, job := range readCIJobs(t) {
		for _, step := range job.Steps {
			for _, url := range installScriptRe.FindAllString(step.Run, -1) {
				seen++
				if !pinnedInstallScrRe.MatchString(url) {
					t.Errorf("job %s downloads %s, want a 40-character commit in the path", name, url)
				}
			}
		}
	}
	if seen < 2 {
		t.Errorf("found %d install script downloads, want one in the lint job and one in the build job", seen)
	}
}
