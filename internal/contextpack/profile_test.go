package contextpack

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// warningSummaries assembles req and returns the warnings, which name every
// source that was queried when all of them fail.
func warningSummaries(t *testing.T, f *fakes, req Request) []string {
	t.Helper()
	pack, err := f.assembler().Assemble(context.Background(), req)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	out := make([]string, 0, len(pack.Warnings))
	for _, w := range pack.Warnings {
		out = append(out, w.Summary)
	}
	return out
}

// [F1224-555] A source the compact profile does not list is never queried.
func TestCompactProfile_AsksFourSourcesOnly(t *testing.T) {
	f := newFakes()
	boom := errors.New("boom")
	f.decision.allErr, f.knowledge.searchErr, f.atom.searchErr = boom, boom, boom
	f.procedural.queryErr, f.skill.searchErr, f.outcome.failedErr = boom, boom, boom
	f.reflection.recentErr, f.rule.listErr, f.session.latestErr = boom, boom, boom

	if got := warningSummaries(t, f, Request{Objective: "q"}); len(got) != 9 {
		t.Errorf("full profile queried %d sources, want 9: %v", len(got), got)
	}
	want := []string{
		"decision.All failed", "knowledge.SearchReadOnly failed",
		"atom.Search failed", "session.LatestHandoff failed",
	}
	got := warningSummaries(t, f, Request{Objective: "q", Profile: ProfileCompact})
	if !slices.Equal(got, want) {
		t.Errorf("compact profile queried %v, want %v", got, want)
	}
	got = warningSummaries(t, f, Request{Objective: "q", Profile: ProfileCompact, IncludeTypes: []string{"outcomes"}})
	if len(got) != 0 {
		t.Errorf("compact profile with include_types=outcomes queried %v, want nothing", got)
	}
}

// [F1224-555] The compact profile caps the budget and keeps a smaller one.
func TestCompactProfile_Budget(t *testing.T) {
	cases := []struct {
		name    string
		profile Profile
		give    int
		want    int
	}{
		{"compact unset", ProfileCompact, 0, 6000},
		{"compact negative", ProfileCompact, -5, 6000},
		{"compact default", ProfileCompact, 12000, 6000},
		{"compact one over", ProfileCompact, 6001, 6000},
		{"compact exact", ProfileCompact, 6000, 6000},
		{"compact smaller", ProfileCompact, 100, 100},
		{"full unset", ProfileFull, 0, 12000},
		{"full default", ProfileFull, 12000, 12000},
		{"full larger", ProfileFull, 50000, 50000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pack, err := newFakes().assembler().Assemble(context.Background(),
				Request{Profile: tc.profile, BudgetChars: tc.give})
			if err != nil {
				t.Fatalf("Assemble: %v", err)
			}
			if pack.BudgetChars != tc.want {
				t.Errorf("BudgetChars = %d, want %d", pack.BudgetChars, tc.want)
			}
		})
	}
}
