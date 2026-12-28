package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Wayne997035/wayneblacktea/v3/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v3/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v3/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v3/internal/skill"
)

// The full load: 10 decisions, knowledge items, atoms, procedures and skills,
// 5 failed outcomes and 1 handoff. Every text is over 500 runes, so each
// summary is exactly 500, and every ID differs.
var bulkText = strings.Repeat("字", 600)

func bulkRows[T any](n int, row func() T) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = row()
	}
	return out
}

func bulkNow() pgtype.Timestamptz { return pgtype.Timestamptz{Time: time.Now(), Valid: true} }

func bulkDecisions() []db.Decision {
	return bulkRows(10, func() db.Decision {
		return db.Decision{ID: uuid.New(), Title: bulkText, Decision: "d", CreatedAt: bulkNow()}
	})
}

func bulkKnowledge() []db.KnowledgeItem {
	return bulkRows(10, func() db.KnowledgeItem {
		return db.KnowledgeItem{ID: uuid.New(), Title: bulkText, Content: "c", CreatedAt: bulkNow()}
	})
}

func bulkAtoms() []atom.Atom {
	return bulkRows(10, func() atom.Atom {
		return atom.Atom{ID: uuid.New(), Content: bulkText, CreatedAt: time.Now()}
	})
}

func bulkProcedures() []procedural.ProceduralMemory {
	return bulkRows(10, func() procedural.ProceduralMemory {
		return procedural.ProceduralMemory{ID: uuid.New(), Title: bulkText, CreatedAt: time.Now()}
	})
}

func bulkSkills() []*skill.Skill {
	return bulkRows(10, func() *skill.Skill {
		return &skill.Skill{ID: uuid.NewString(), Name: bulkText, CreatedAt: time.Now()}
	})
}

func bulkOutcomes() []outcome.Outcome {
	return bulkRows(5, func() outcome.Outcome {
		return outcome.Outcome{
			ID: uuid.New(), EntityType: "task", Result: "failure", Notes: bulkText, CreatedAt: time.Now(),
		}
	})
}

func bulkHandoff() *db.SessionHandoff {
	return &db.SessionHandoff{ID: uuid.New(), Intent: bulkText, CreatedAt: bulkNow()}
}

// bulletRunes counts the runes of the context bullets the model is sent: what
// follows the data notice up to the end marker.
func bulletRunes(t *testing.T, req GenerateRequest) int {
	t.Helper()
	_, after, ok := strings.Cut(renderUserPrompt(req), safetext.StoredDataNotice+"\n")
	if !ok {
		t.Fatal("prompt has no stored-context notice")
	}
	bullets, _, ok := strings.Cut(after, safetext.StoredContextMarkerEnd)
	if !ok {
		t.Fatal("prompt has no stored-context end marker")
	}
	return utf8.RuneCountInString(bullets)
}

// runBulk runs one turn over the full load and returns what the model got and
// the ports that were asked, sorted.
func runBulk(t *testing.T, trigger string, profile contextpack.Profile) (GenerateRequest, []string) {
	t.Helper()
	assembler, log := newFakeAssemblerWithLog(t)
	log.bulk = true
	var got GenerateRequest
	caller := &funcCaller{fn: func(_ context.Context, _ int, req GenerateRequest) (GenerateResponse, error) {
		got = req
		return GenerateResponse{Output: "done", FinishReason: "stop"}, nil
	}}
	_, err := RunLoop(context.Background(), caller, RunParams{
		Trigger: Trigger{Type: trigger}, Budget: NewInteractiveBudget(),
		Objective: "今天要先做什麼", ContextProfile: profile,
	}, LoopOptions{ContextAssembler: assembler})
	if err != nil {
		t.Fatalf("RunLoop: %v", err)
	}
	if got.ContextPack == nil {
		t.Fatal("the model got no context pack")
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	var ports []string
	for _, c := range log.ctxs {
		ports = append(ports, c.port)
	}
	slices.Sort(ports)
	return got, ports
}

// [F1224-557] A conversation turn gets at most 6000 characters from four
// sources; the zero profile stays as it was.
func TestContextCompiler_PresenceTurn_UsesCompactProfile_BelowRealtimeBudget(t *testing.T) {
	cases := []struct {
		name    string
		profile contextpack.Profile
		used    int
		items   int
		bullets int
		ports   []string
	}{
		{
			name: "zero profile", profile: contextpack.ProfileFull, used: 12000, items: 24, bullets: 12312,
			ports: []string{
				"atom.Search", "behaviorRule.List", "decision.All", "knowledge.SearchReadOnly",
				"outcome.ListFailedOutcomes", "procedural.Query", "reflection.RecentWithPatterns",
				"session.LatestHandoff", "skill.Search",
			},
		},
		{
			name: "compact", profile: contextpack.ProfileCompact, used: 6000, items: 12, bullets: 6152,
			ports: []string{"atom.Search", "decision.All", "knowledge.SearchReadOnly", "session.LatestHandoff"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, ports := runBulk(t, "user_intent", tc.profile)
			bullets := bulletRunes(t, req)
			t.Logf("%s: used_chars=%d items=%d bullet runes=%d",
				tc.name, req.ContextPack.UsedChars, len(req.ContextPack.Items), bullets)
			if req.ContextPack.UsedChars != tc.used || len(req.ContextPack.Items) != tc.items || bullets != tc.bullets {
				t.Errorf("used=%d items=%d bullets=%d, want %d %d %d",
					req.ContextPack.UsedChars, len(req.ContextPack.Items), bullets, tc.used, tc.items, tc.bullets)
			}
			if !slices.Equal(ports, tc.ports) {
				t.Errorf("ports = %v, want %v", ports, tc.ports)
			}
		})
	}
}

// [F1224-559] One run logs one line with the run id and three sizes, and no
// content, however many turns it takes.
func TestRuntimeLoop_ContextCompiled_LogsSizesOnly(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	assembler, log := newFakeAssemblerWithLog(t)
	log.bulk = true
	var reqs []GenerateRequest
	run, err := RunLoop(context.Background(), twoTurnCaller(&reqs), RunParams{
		Trigger: Trigger{Type: "user_intent"}, Budget: NewInteractiveBudget(),
		Objective: "SECRET-OBJ", ContextProfile: contextpack.ProfileCompact,
	}, LoopOptions{ContextAssembler: assembler})
	if err != nil || len(reqs) != 2 {
		t.Fatalf("err = %v, turns = %d, want nil and 2", err, len(reqs))
	}
	if all := logs.String(); strings.Contains(all, "SECRET") || strings.Contains(all, "字字") {
		t.Errorf("the log carries content: %s", all)
	}

	var compiled []map[string]any
	for _, line := range strings.FieldsFunc(logs.String(), func(r rune) bool { return r == '\n' }) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == "runtime: context compiled" {
			compiled = append(compiled, rec)
		}
	}
	if len(compiled) != 1 {
		t.Fatalf("context compiled records = %d, want 1: %s", len(compiled), logs.String())
	}
	got := compiled[0]
	delete(got, slog.TimeKey)
	delete(got, slog.LevelKey)
	delete(got, slog.MessageKey)
	want := map[string]any{
		"run_id": run.ID.String(), "budget_chars": float64(6000), "used_chars": float64(6000), "items": float64(12),
	}
	if !maps.Equal(got, want) {
		t.Errorf("fields = %v, want exactly %v", got, want)
	}
}

// [F1224-557] A deep analysis run is full even when the caller asks for less.
func TestContextCompiler_DeepAnalysisRun_StillUsesFullContextPack(t *testing.T) {
	for name, profile := range map[string]contextpack.Profile{
		"zero profile": contextpack.ProfileFull, "compact": contextpack.ProfileCompact,
	} {
		t.Run(name, func(t *testing.T) {
			req, _ := runBulk(t, "deep_analysis_delegation", profile)
			if req.ContextPack.BudgetChars != 12000 || req.ContextPack.UsedChars != 12000 {
				t.Errorf("budget=%d used=%d, want 12000 12000",
					req.ContextPack.BudgetChars, req.ContextPack.UsedChars)
			}
		})
	}
}
