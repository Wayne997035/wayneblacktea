package buildinfo

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// [F1224-200] build/build-identity.sh validates the values that go into the
// -ldflags string. Each rejecting case asserts both the exit code and the
// message, so a case cannot pass because the script failed for another reason.
func TestBuildIdentityScript(t *testing.T) {
	const script = `set -eu; . ./build/build-identity.sh; printf "%s|%s|%s" "$VERSION_VAL" "$COMMIT_VAL" "$DATE_VAL"`
	defaults := map[string]string{
		"WBT_VERSION": "dev", "WBT_COMMIT": "none", "WBT_BUILD_DATE": "unknown", "RAILWAY_GIT_COMMIT_SHA": "",
	}
	exact := func(s string) string { return "^" + regexp.QuoteMeta(s) + "$" }

	cases := []struct {
		name    string
		set     map[string]string
		wantOut string // regexp over stdout, for accepted values
		wantErr string // substring of stderr, for rejected values
	}{
		{name: "defaults", wantOut: exact("dev|none|unknown")},
		{
			name: "explicit_values",
			set: map[string]string{
				"WBT_VERSION": "v2.1.0+20261224", "WBT_COMMIT": "abc123", "WBT_BUILD_DATE": "2026-12-24T01:02:03Z",
			},
			wantOut: exact("v2.1.0+20261224|abc123|2026-12-24T01:02:03Z"),
		},
		{
			name:    "railway_sha_fills_commit_and_date",
			set:     map[string]string{"RAILWAY_GIT_COMMIT_SHA": "deadBEEF01"},
			wantOut: `^dev\|deadBEEF01\|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`,
		},
		{
			name:    "explicit_commit_ignores_railway_sha",
			set:     map[string]string{"WBT_COMMIT": "abc", "RAILWAY_GIT_COMMIT_SHA": "zzz"},
			wantOut: exact("dev|abc|unknown"),
		},
		{
			name:    "railway_sha_not_hex",
			set:     map[string]string{"RAILWAY_GIT_COMMIT_SHA": "abc def"},
			wantErr: "RAILWAY_GIT_COMMIT_SHA is not a hex sha",
		},
		{name: "version_empty", set: map[string]string{"WBT_VERSION": ""}, wantErr: "WBT_VERSION is empty"},
		{
			name:    "version_extra_flag",
			set:     map[string]string{"WBT_VERSION": "1.0 -X a=b"},
			wantErr: "WBT_VERSION has characters",
		},
		{name: "commit_empty", set: map[string]string{"WBT_COMMIT": ""}, wantErr: "WBT_COMMIT is empty"},
		{
			name:    "commit_empty_with_railway_sha",
			set:     map[string]string{"WBT_COMMIT": "", "RAILWAY_GIT_COMMIT_SHA": "abc"},
			wantErr: "WBT_COMMIT is empty",
		},
		{
			name:    "commit_not_hex",
			set:     map[string]string{"WBT_COMMIT": "abc;id"},
			wantErr: "neither none nor a hex sha",
		},
		{name: "date_empty", set: map[string]string{"WBT_BUILD_DATE": ""}, wantErr: "WBT_BUILD_DATE is empty"},
		{
			name:    "date_empty_with_railway_sha",
			set:     map[string]string{"WBT_BUILD_DATE": "", "RAILWAY_GIT_COMMIT_SHA": "abc"},
			wantErr: "WBT_BUILD_DATE is empty",
		},
		{
			name:    "date_not_timestamp",
			set:     map[string]string{"WBT_BUILD_DATE": "now ok"},
			wantErr: "neither unknown nor a timestamp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
			cmd.Dir = filepath.Join("..", "..")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			for k, v := range defaults {
				if override, ok := tc.set[k]; ok {
					v = override
				}
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()

			if tc.wantErr != "" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("err = %v, want exit 1 (stdout %q)", err, stdout.String())
				}
				if !strings.Contains(stderr.String(), tc.wantErr) {
					t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("script failed: %v (stderr %q)", err, stderr.String())
			}
			if !regexp.MustCompile(tc.wantOut).MatchString(stdout.String()) {
				t.Fatalf("stdout = %q, want match of %s", stdout.String(), tc.wantOut)
			}
		})
	}
}

// dockerInstructions returns the Dockerfile's instructions one per element:
// comment lines dropped, backslash continuations joined, whitespace squeezed.
func dockerInstructions(content string) []string {
	var out []string
	var current strings.Builder
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		body, continued := strings.CutSuffix(line, `\`)
		current.WriteString(body + " ")
		if continued {
			continue
		}
		if joined := strings.Join(strings.Fields(current.String()), " "); joined != "" {
			out = append(out, joined)
		}
		current.Reset()
	}
	return out
}

// [F1224-200] The script only guards the image build if the same RUN that
// compiles the binary sources it first: variables and `exit 1` do not carry
// from one RUN to the next.
func TestDockerfile_SourcesBuildIdentityScript(t *testing.T) {
	content := readRepoFile(t, "build/Dockerfile")
	var builds []string
	for _, ins := range dockerInstructions(content) {
		if strings.Contains(ins, "go build") {
			builds = append(builds, ins)
		}
	}
	if len(builds) != 1 {
		t.Fatalf("want exactly one instruction with go build, got %d", len(builds))
	}
	const want = "RUN set -eu; . ./build/build-identity.sh; "
	if !strings.HasPrefix(builds[0], want) {
		t.Fatalf("go build instruction = %q, want prefix %q", builds[0], want)
	}
	if strings.Contains(content, "*[!") {
		t.Fatal("Dockerfile carries its own validation again; it belongs in build/build-identity.sh")
	}
}
