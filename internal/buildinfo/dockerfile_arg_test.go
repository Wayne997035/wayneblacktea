package buildinfo

import (
	"strings"
	"testing"
)

// p230bDockerfileLines returns the 1-based line numbers of the last FROM, the
// first ARG RAILWAY_GIT_COMMIT_SHA line after it, and the first non-comment
// `apk --no-cache upgrade` line. A line number of 0 means "not found".
func p230bDockerfileLines(content string) (lastFrom, argLine, apkLine int) {
	lines := strings.Split(content, "\n")
	for i, raw := range lines {
		if strings.HasPrefix(strings.TrimSpace(raw), "FROM ") {
			lastFrom = i + 1
		}
	}
	for i, raw := range lines {
		l := strings.TrimSpace(raw)
		if argLine == 0 && i+1 > lastFrom && strings.HasPrefix(l, "ARG RAILWAY_GIT_COMMIT_SHA") {
			argLine = i + 1
		}
		if apkLine == 0 && !strings.HasPrefix(l, "#") && strings.Contains(l, "apk --no-cache upgrade") {
			apkLine = i + 1
		}
	}
	return lastFrom, argLine, apkLine
}

// [F1213-07] Docker ARG scope is per stage, so the builder-stage ARG does not
// reach the runtime stage. Without a runtime-stage ARG the commit SHA never
// changes the cache key of the `apk --no-cache upgrade` layer and a new commit
// can reuse stale patches.
// [F1211-24] It also fails when the runtime stage loses its
// `apk --no-cache upgrade` line (apkLine == 0).
func TestDockerfile_RuntimeStageDeclaresRailwaySHAArg(t *testing.T) {
	lastFrom, argLine, apkLine := p230bDockerfileLines(readRepoFile(t, "build/Dockerfile"))
	if lastFrom == 0 || apkLine == 0 {
		t.Fatalf("Dockerfile shape unexpected: lastFrom=%d apk=%d", lastFrom, apkLine)
	}
	if argLine == 0 {
		t.Fatalf("no ARG RAILWAY_GIT_COMMIT_SHA after the last FROM (line %d)", lastFrom)
	}
	if lastFrom >= argLine || argLine >= apkLine {
		t.Fatalf("want last FROM < ARG < apk upgrade, got FROM=%d ARG=%d apk=%d", lastFrom, argLine, apkLine)
	}
}

// [F1213-07] Self-check of the line finder on synthetic Dockerfiles, so the
// real-file test cannot pass vacuously (builder ARG, comment mention, order).
func TestP230bDockerfileLines_Synthetic(t *testing.T) {
	cases := []struct {
		name    string
		content string
		ok      bool
	}{
		{
			"arg in runtime stage before apk",
			"FROM a AS b\nARG RAILWAY_GIT_COMMIT_SHA=\nFROM c\nARG RAILWAY_GIT_COMMIT_SHA=\nRUN apk --no-cache upgrade\n", true,
		},
		{"arg only in builder stage", "FROM a AS b\nARG RAILWAY_GIT_COMMIT_SHA=\nFROM c\nRUN apk --no-cache upgrade\n", false},
		{"arg after apk", "FROM c\nRUN apk --no-cache upgrade\nARG RAILWAY_GIT_COMMIT_SHA=\n", false},
		{"only a comment mentions the arg", "FROM c\n# ARG RAILWAY_GIT_COMMIT_SHA is here\nRUN apk --no-cache upgrade\n", false},
		{
			"apk mentioned in comment first",
			"FROM c\n# RUN apk --no-cache upgrade\nARG RAILWAY_GIT_COMMIT_SHA=\nRUN apk --no-cache upgrade\n", true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			from, arg, apk := p230bDockerfileLines(tc.content)
			got := from != 0 && arg != 0 && apk != 0 && from < arg && arg < apk
			if got != tc.ok {
				t.Fatalf("from=%d arg=%d apk=%d: ordered=%v, want %v", from, arg, apk, got, tc.ok)
			}
		})
	}
}
