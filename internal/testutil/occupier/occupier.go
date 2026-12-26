// Package occupier starts a real process that holds a TCP port, for tests of
// port reclamation. [F1224-241]
package occupier

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// startTimeout is far above the usual start time (under a second), so reaching
// it means the process hangs, not that the machine is busy.
const startTimeout = 30 * time.Second

var servingLine = regexp.MustCompile(` port (\d+) `)

// Start runs a python3 HTTP server on 127.0.0.1 and returns its port and
// command; the process is killed when the test ends. The kernel picks the port
// while the server binds it, so no other process can take it in between. With
// ignoreTerm the process ignores SIGTERM. A server that never comes up fails
// the test with its exit status and stderr.
func Start(t *testing.T, ignoreTerm bool) (int, *exec.Cmd) {
	t.Helper()
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("python3 not in PATH: %v", err)
	}
	//nolint:gosec // G204: pyBin from exec.LookPath, fixed args
	cmd := exec.CommandContext(context.Background(), pyBin, "-u", "-m", "http.server", "0", "--bind", "127.0.0.1")
	if ignoreTerm {
		bashBin, err := exec.LookPath("bash")
		if err != nil {
			t.Skipf("bash not in PATH: %v", err)
		}
		script := fmt.Sprintf(`trap '' TERM; exec %q -u -m http.server 0 --bind 127.0.0.1`, pyBin)
		//nolint:gosec // G204: bashBin from exec.LookPath, script is fixed here
		cmd = exec.CommandContext(context.Background(), bashBin, "-c", script)
	}
	port, err := start(t, cmd, startTimeout)
	if err != nil {
		t.Fatalf("port occupier: %v", err)
	}
	return port, cmd
}

// start runs cmd and waits for the line that names its port.
func start(t *testing.T, cmd *exec.Cmd, timeout time.Duration) (int, error) {
	t.Helper()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("stdout: %w", err)
	}
	// A file, not a buffer: callers wait on cmd.Process directly, which would
	// leave a copying goroutine behind.
	errFile, err := os.Create(filepath.Join(t.TempDir(), "occupier.stderr"))
	if err != nil {
		return 0, fmt.Errorf("stderr file: %w", err)
	}
	t.Cleanup(func() { _ = errFile.Close() })
	cmd.Stderr = errFile
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start: %w", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	lines := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		lines <- line
	}()
	select {
	case line := <-lines:
		if m := servingLine.FindStringSubmatch(line); m != nil {
			port, err := strconv.Atoi(m[1])
			if err != nil {
				return 0, fmt.Errorf("port in %q: %w", line, err)
			}
			return port, nil
		}
		_ = cmd.Process.Kill() // no effect when it already exited
		state, waitErr := cmd.Process.Wait()
		return 0, fmt.Errorf("exited before listening: stdout %q, state %v (%v), stderr %q",
			line, state, waitErr, readAll(errFile))
	case <-time.After(timeout):
		return 0, fmt.Errorf("not listening after %s, stderr %q", timeout, readAll(errFile))
	}
}

func readAll(f *os.File) string {
	b, err := io.ReadAll(io.NewSectionReader(f, 0, 4096))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return string(b)
}
