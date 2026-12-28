package contextpack

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/behaviorrule"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/reflection"
	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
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

// longText is over maxSummaryRunes, so every summary is cut to 500 runes.
var longText = strings.Repeat("字", 600)

func tsNow() pgtype.Timestamptz { return pgtype.Timestamptz{Time: time.Now(), Valid: true} }

// loadHandoff is one long session handoff.
func loadHandoff() *db.SessionHandoff {
	return &db.SessionHandoff{ID: uuid.New(), Intent: longText, CreatedAt: tsNow()}
}

// loadDecisionsAndRetrospection seeds what the chat question has in common in
// both load profiles: 10 decisions, 5 failures, 5 reflections, 10 active
// rules and 1 handoff.
func loadDecisionsAndRetrospection(f *fakes) {
	for range 10 {
		f.decision.all = append(f.decision.all,
			db.Decision{ID: uuid.New(), Title: longText, Decision: "d", CreatedAt: tsNow()})
		f.rule.rules = append(f.rule.rules, &behaviorrule.BehaviorRule{
			ID: uuid.New(), Condition: longText, Action: "a", Status: "active", CreatedAt: time.Now(),
		})
	}
	for range 5 {
		f.outcome.failedResults = append(f.outcome.failedResults, outcome.Outcome{
			ID: uuid.New(), EntityType: "task", Result: "failure", Notes: longText, CreatedAt: time.Now(),
		})
		f.reflection.recent = append(f.reflection.recent,
			&reflection.Reflection{ID: uuid.New(), Summary: longText, CreatedAt: time.Now()})
	}
	f.session.latestHandoff = loadHandoff()
}

// loadSearchSources adds 10 results to each of the four text search sources.
func loadSearchSources(f *fakes) {
	for range 10 {
		f.knowledge.searchResults = append(f.knowledge.searchResults,
			db.KnowledgeItem{ID: uuid.New(), Title: longText, Content: "c", CreatedAt: tsNow()})
		f.atom.searchResults = append(f.atom.searchResults,
			atom.Atom{ID: uuid.New(), Content: longText, CreatedAt: time.Now()})
		f.procedural.queryResults = append(f.procedural.queryResults,
			procedural.ProceduralMemory{ID: uuid.New(), Title: longText, CreatedAt: time.Now()})
		f.skill.searchResults = append(f.skill.searchResults,
			&skill.Skill{ID: uuid.NewString(), Name: longText, CreatedAt: time.Now()})
	}
}

func typeCounts(items []Item) map[string]int {
	out := map[string]int{}
	for _, it := range items {
		out[it.Type]++
	}
	return out
}

func assembleChat(t *testing.T, f *fakes, p Profile) *Pack {
	t.Helper()
	pack, err := f.assembler().Assemble(context.Background(), Request{Objective: "今天要先做什麼", Profile: p})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	return pack
}

// [F1224-556] Over the budget, recent decisions go first.
func TestCompactProfile_DropsDecisionsFirst(t *testing.T) {
	full := newFakes()
	loadDecisionsAndRetrospection(full)
	loadSearchSources(full)
	plain := newFakes()
	loadDecisionsAndRetrospection(plain)

	cases := []struct {
		name    string
		f       *fakes
		profile Profile
		used    int
		counts  map[string]int
		omitted []Omitted
	}{
		{
			name: "full load, compact", f: full, profile: ProfileCompact, used: 6000,
			counts:  map[string]int{TypeKnowledge: 5, TypeAtom: 5, TypeSession: 1, TypeDecision: 1},
			omitted: []Omitted{{Type: TypeDecision, Count: 4, Reason: "budget"}},
		},
		{
			name: "full load, full", f: full, profile: ProfileFull, used: 12000,
			counts: map[string]int{
				TypeDecision: 5, TypeOutcome: 3, TypeKnowledge: 5, TypeAtom: 5, TypeProcedure: 3, TypeSkill: 3,
			},
		},
		{
			name: "plain question, compact", f: plain, profile: ProfileCompact, used: 3000,
			counts:  map[string]int{TypeSession: 1, TypeDecision: 5},
			omitted: []Omitted{},
		},
		{
			name: "plain question, full", f: plain, profile: ProfileFull, used: 8000,
			counts: map[string]int{
				TypeDecision: 5, TypeOutcome: 3, TypeReflection: 2, TypeRule: 5, TypeSession: 1,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pack := assembleChat(t, tc.f, tc.profile)
			if pack.UsedChars != tc.used {
				t.Errorf("UsedChars = %d, want %d", pack.UsedChars, tc.used)
			}
			if got := typeCounts(pack.Items); !maps.Equal(got, tc.counts) {
				t.Errorf("items by type = %v, want %v", got, tc.counts)
			}
			if tc.omitted != nil && !slices.Equal(pack.Omitted, tc.omitted) {
				t.Errorf("Omitted = %v, want %v", pack.Omitted, tc.omitted)
			}
		})
	}
}

// rankID gives rank 1 the largest id, so ordering by id would reverse the
// search ranking.
func rankID(rank byte) uuid.UUID { return uuid.UUID{15: 100 - rank} }

// [F1224-556] Within one type the search rank decides, after the score.
func TestCompactProfile_KeepsSourceRank(t *testing.T) {
	f := newFakes()
	for rank := byte(1); rank <= 7; rank++ {
		f.knowledge.searchResults = append(f.knowledge.searchResults, db.KnowledgeItem{
			ID: rankID(rank), Title: "note", Content: strconv.Itoa(int(rank)), CreatedAt: tsNow(),
		})
		title := "choice"
		if rank == 7 {
			title = "release"
		}
		f.decision.all = append(f.decision.all, db.Decision{
			ID: rankID(rank), Title: title, Decision: strconv.Itoa(int(rank)), CreatedAt: tsNow(),
		})
	}
	pack, err := f.assembler().Assemble(context.Background(),
		Request{Objective: "release plan", Profile: ProfileCompact})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	got := map[string][]string{}
	for _, it := range pack.Items {
		got[it.Type] = append(got[it.Type], it.Summary)
	}
	wantKnowledge := []string{"note — 1", "note — 2", "note — 3", "note — 4", "note — 5"}
	if !slices.Equal(got[TypeKnowledge], wantKnowledge) {
		t.Errorf("knowledge = %v, want %v", got[TypeKnowledge], wantKnowledge)
	}
	wantDecisions := []string{"release — 7", "choice — 1", "choice — 2", "choice — 3", "choice — 4"}
	if !slices.Equal(got[TypeDecision], wantDecisions) {
		t.Errorf("decisions = %v, want %v", got[TypeDecision], wantDecisions)
	}
}

// [F1224-556] The current task and project survive any budget.
func TestCompactProfile_KeepsCurrentWork(t *testing.T) {
	f := newFakes()
	taskID, projectID := uuid.New(), uuid.New()
	f.gtd.taskByID = &db.Task{ID: taskID, Title: "current task", CreatedAt: tsNow()}
	f.gtd.projectByID = &db.Project{ID: projectID, Title: "current project", CreatedAt: tsNow()}
	pack, err := f.assembler().Assemble(context.Background(), Request{
		TaskID: &taskID, ProjectID: &projectID, BudgetChars: 1, Profile: ProfileCompact,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if findItem(pack.Items, TypeTask, taskID) == nil || findItem(pack.Items, TypeProject, projectID) == nil {
		t.Errorf("items = %+v, want the current task and project", pack.Items)
	}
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

// addUnsearched adds, five of each, the items a pack takes without searching.
// Their summaries fill the budget and none of them is about deploying.
func addUnsearched(f *fakes, filler string) {
	for rank := byte(1); rank <= 5; rank++ {
		f.decision.all = append(f.decision.all, db.Decision{ID: rankID(rank), Title: filler, CreatedAt: tsNow()})
		f.outcome.failedResults = append(f.outcome.failedResults, outcome.Outcome{
			ID: rankID(rank), Result: "failure", Notes: filler, CreatedAt: tsNow().Time,
		})
		f.rule.rules = append(f.rule.rules, &behaviorrule.BehaviorRule{
			ID: rankID(rank), Condition: filler, Status: "active", Confidence: 0.9, CreatedAt: tsNow().Time,
		})
	}
}

// [F1224-737] In a full pack what a Chinese question found is not pushed out by
// items nobody searched for.
func TestFullProfile_KeepsWhatAChineseQuestionFound(t *testing.T) {
	f := newFakes()
	filler := strings.Repeat("x", 600)
	addUnsearched(f, filler)
	for rank := byte(1); rank <= 5; rank++ {
		f.knowledge.searchResults = append(f.knowledge.searchResults, db.KnowledgeItem{
			ID: rankID(rank), Title: "部署", Content: filler, CreatedAt: tsNow(),
		})
		f.atom.searchResults = append(f.atom.searchResults, atom.Atom{
			ID: rankID(rank), Content: "部署" + filler, CreatedAt: tsNow().Time,
		})
		f.procedural.queryResults = append(f.procedural.queryResults, procedural.ProceduralMemory{
			ID: rankID(rank), Title: "部署", WhenToUse: filler, CreatedAt: tsNow().Time,
		})
		f.skill.searchResults = append(f.skill.searchResults, &skill.Skill{
			ID: rankID(rank).String(), Name: "部署", Description: filler, CreatedAt: tsNow().Time,
		})
	}
	pack, err := f.assembler().Assemble(context.Background(), Request{Objective: "我之前是怎麼處理部署的"})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	for _, typ := range []string{TypeProcedure, TypeSkill} {
		var got []uuid.UUID
		for _, it := range pack.Items {
			if it.Type == typ {
				got = append(got, it.ID)
			}
		}
		// the three best of the search, though their ids are the highest
		if want := []uuid.UUID{rankID(1), rankID(2), rankID(3)}; !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", typ, got, want)
		}
	}
}

// [F1224-737] What was found by a text the summary leaves out is kept too, in a
// pack too full for everything.
func TestFullProfile_KeepsFindsTheSummaryHides(t *testing.T) {
	const found = "部署 deploy"
	filler := strings.Repeat("x", 600)
	f := newFakes()
	addUnsearched(f, filler)
	for rank := byte(1); rank <= 5; rank++ {
		f.knowledge.searchResults = append(f.knowledge.searchResults, db.KnowledgeItem{
			ID: rankID(rank), Title: filler, Content: found, CreatedAt: tsNow(),
		})
		at := atom.Atom{ID: rankID(rank), Content: filler, Tags: []string{found}, CreatedAt: tsNow().Time}
		if rank <= 2 {
			at.Keywords, at.Tags = at.Tags, nil
		}
		f.atom.searchResults = append(f.atom.searchResults, at)
		f.procedural.queryResults = append(f.procedural.queryResults, procedural.ProceduralMemory{
			ID: rankID(rank), Title: filler, ApproachMD: found, CreatedAt: tsNow().Time,
		})
		f.skill.searchResults = append(f.skill.searchResults, &skill.Skill{
			ID: rankID(rank).String(), Name: filler, Description: found, CreatedAt: tsNow().Time,
		})
	}
	for _, objective := range []string{"我之前是怎麼處理部署的", "How did we handle the last deploy?"} {
		pack, err := f.assembler().Assemble(context.Background(), Request{Objective: objective})
		if err != nil {
			t.Fatalf("Assemble: %v", err)
		}
		got := map[string]int{}
		for _, it := range pack.Items {
			got[it.Type]++
		}
		for typ, want := range map[string]int{TypeKnowledge: 5, TypeAtom: 5, TypeProcedure: 3, TypeSkill: 3} {
			if got[typ] != want {
				t.Errorf("%s: %d %s items, want %d (all: %v)", objective, got[typ], typ, want, got)
			}
		}
	}
}
