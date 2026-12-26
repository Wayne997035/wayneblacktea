package scheduler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// squashSpace collapses every run of whitespace to a single space so a clause
// compares equal wherever a copy wraps or indents it.
func squashSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// TestPendingProposalsPruneExclusion_MatchesTaskfileAndSQLite [F204-05] pins the
// permanent-retention clause for 'scheduler:decision_outcome_review' task rows
// across its three copies. The scheduler's DELETE uses
// pendingProposalsPruneKeepReviewTasks directly; the manual
// `pending-proposals-prune` Taskfile target is a psql string and the SQLite prune
// is raw SQL in another package, neither of which Go can reference, so this test
// reads their source text and requires the constant (whitespace-normalised) to
// appear in it. A copy that loses COALESCE, or turns AND NOT into OR NOT, no
// longer contains the constant and fails here — and so does the constant itself
// drifting away from the copies.
func TestPendingProposalsPruneExclusion_MatchesTaskfileAndSQLite(t *testing.T) {
	want := squashSpace(pendingProposalsPruneKeepReviewTasks)
	if want == "" {
		t.Fatal("pendingProposalsPruneKeepReviewTasks is empty; the comparison below would pass for any file")
	}

	tests := []struct {
		name string
		path string
	}{
		{name: "Taskfile pending-proposals-prune", path: "../../build/Taskfile.yml"},
		{name: "sqlite MarkAndDeleteStaleProposals", path: "../storage/sqlite/proposal.go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Clean(tc.path))
			if err != nil {
				t.Fatalf("read %s: %v", tc.path, err)
			}
			if !strings.Contains(squashSpace(string(raw)), want) {
				t.Errorf("%s no longer contains the exclusion clause %q; "+
					"the manual and scheduled prune would delete different rows", tc.path, want)
			}
		})
	}
}

// normalizePruneSQL removes layout differences only: whitespace runs, and the
// space inside parentheses and after commas. [F1224-108]
func normalizePruneSQL(s string) string {
	s = squashSpace(s)
	s = strings.ReplaceAll(s, "( ", "(")
	s = strings.ReplaceAll(s, " )", ")")
	return strings.ReplaceAll(s, ", ", ",")
}

// TestPendingProposalsPruneDelete_MatchesTaskfile binds the whole DELETE of the
// scheduled prune to the manual `pending-proposals-prune` Taskfile target:
// status, type, both retention periods and the exclusion clause. [F1224-108]
func TestPendingProposalsPruneDelete_MatchesTaskfile(t *testing.T) {
	const path = "../../build/Taskfile.yml"
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	start := strings.Index(string(raw), "DELETE FROM pending_proposals")
	if start < 0 {
		t.Fatalf("%s: no `DELETE FROM pending_proposals` statement", path)
	}
	stmt, _, found := strings.Cut(string(raw)[start:], `"`)
	if !found {
		t.Fatalf("%s: DELETE statement has no closing quote", path)
	}
	got := normalizePruneSQL(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
	want := normalizePruneSQL(pendingProposalsPruneDeleteSQL)
	if got != want {
		t.Errorf("manual and scheduled DELETE differ\nTaskfile:  %s\nscheduler: %s", got, want)
	}
}

// TestNormalizePruneSQL: layout differences compare equal, value differences do
// not. [F1224-108]
func TestNormalizePruneSQL(t *testing.T) {
	tests := []struct {
		name      string
		a, b      string
		wantEqual bool
	}{
		{"newlines and comma spacing", "status IN ('a', 'b')\n   AND x", "status IN ( 'a','b' ) AND x", true},
		{"retention differs", "INTERVAL '90 days'", "INTERVAL '91 days'", false},
		{"word spacing is kept", "a OR b", "aORb", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizePruneSQL(tc.a) == normalizePruneSQL(tc.b); got != tc.wantEqual {
				t.Errorf("equal = %v, want %v (%q vs %q)", got, tc.wantEqual, normalizePruneSQL(tc.a), normalizePruneSQL(tc.b))
			}
		})
	}
}
