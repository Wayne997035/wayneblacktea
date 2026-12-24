package occupier

import (
	"context"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// [F1224-241] The returned port is one the process is listening on.
func TestStart_ListensOnReturnedPort(t *testing.T) {
	for _, ignoreTerm := range []bool{false, true} {
		port, cmd := Start(t, ignoreTerm)
		conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp",
			net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			t.Fatalf("ignoreTerm %v: dial port %d of pid %d: %v", ignoreTerm, port, cmd.Process.Pid, err)
		}
		_ = conn.Close()
	}
}

// [F1224-241] A process that dies or hangs is reported as such, with its stderr.
func TestStart_ReportsWhyItDidNotListen(t *testing.T) {
	cases := []struct {
		name, script, want string
	}{
		{"exits", "echo boom >&2; exit 7", "exit status 7"},
		{"killed", "echo boom >&2; kill -9 $$", "signal: killed"},
		{"hangs", "echo boom >&2; exec sleep 30", "not listening after"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(context.Background(), "sh", "-c", tc.script) //nolint:gosec // G204: fixed scripts above
			_, err := start(t, cmd, 2*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "boom") {
				t.Errorf("err = %v, want %q and the stderr text", err, tc.want)
			}
		})
	}
}
