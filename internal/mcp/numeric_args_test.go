//go:build !integration

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/completioncandidate"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/learning"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/reflection"
	"github.com/Wayne997035/wayneblacktea/v2/internal/vision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/watchdog"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	mcpmsg "github.com/mark3labs/mcp-go/mcp"
)

type toolHandler func(context.Context, mcpmsg.CallToolRequest) (*mcpmsg.CallToolResult, error)

func callHandler(t *testing.T, h toolHandler, args map[string]any) *mcpmsg.CallToolResult {
	t.Helper()
	req := mcpmsg.CallToolRequest{}
	req.Params.Arguments = args
	r, err := h(context.Background(), req)
	if err != nil {
		t.Fatalf("handler returned unexpected Go error: %v", err)
	}
	return r
}

// --- F1224-133: the two argument helpers ---

func TestIntArgHelpers_OutOfRange(t *testing.T) {
	t.Parallel()
	helpers := map[string]func(map[string]any, string) (int32, *mcpmsg.CallToolResult){
		"requireIntArg":  requireIntArg,
		"optionalIntArg": optionalIntArg,
	}
	for name, fn := range helpers {
		t.Run(name, func(t *testing.T) {
			// [F1224-133]
			for _, v := range []float64{1e20, 2147483648, -2147483649} {
				got, errResult := fn(map[string]any{"count": v}, "count")
				if errResult == nil {
					t.Errorf("%v: accepted as %d, want out of range", v, got)
					continue
				}
				if text := resultText(errResult); !strings.HasPrefix(text, "count is out of range") {
					t.Errorf("%v: text = %q", v, text)
				}
			}
			for v, want := range map[float64]int32{2147483647: 2147483647, -2147483648: -2147483648} {
				got, errResult := fn(map[string]any{"count": v}, "count")
				if errResult != nil || got != want {
					t.Errorf("%v: got %d, errResult %v, want %d", v, got, errResult, want)
				}
			}
		})
	}
}

// [F1224-133] An omitted or null optional argument counts as not given.
func TestOptionalIntArg_NullMeansAbsent(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]map[string]any{
		"absent": {},
		"null":   {"count": nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, errResult := optionalIntArg(args, "count")
			if errResult != nil || got != 0 {
				t.Errorf("got %d, errResult %v, want 0, nil", got, errResult)
			}
		})
	}
	t.Run("string", func(t *testing.T) {
		_, errResult := optionalIntArg(map[string]any{"count": "5"}, "count")
		if errResult == nil || resultText(errResult) != "count must be a number" {
			t.Errorf("errResult = %v, want count must be a number", errResult)
		}
	})
}

// --- F1224-134: every integer argument site rejects a fraction ---

type writeCounter struct{ reads, writes int }

type writeCountingProposalStore struct {
	proposal.StoreIface
	c *writeCounter
}

func (s writeCountingProposalStore) Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error) {
	s.c.writes++
	return s.StoreIface.Create(ctx, p)
}

type writeCountingVisionStore struct {
	vision.StoreIface
	c *writeCounter
}

func (s writeCountingVisionStore) GetByID(_ context.Context, id uuid.UUID) (*vision.VisionItem, error) {
	s.c.reads++
	return &vision.VisionItem{ID: id, Title: "v"}, nil
}

func (s writeCountingVisionStore) Promote(_ context.Context, id uuid.UUID, _ vision.PromoteParams) (*vision.VisionItem, error) {
	s.c.writes++
	return &vision.VisionItem{ID: id}, nil
}

type writeCountingTaskStore struct {
	gtd.StoreIface
	c *writeCounter
}

func (s writeCountingTaskStore) CreateTask(_ context.Context, _ gtd.CreateTaskParams) (*db.Task, error) {
	s.c.writes++
	return &db.Task{ID: uuid.New()}, nil
}

type writeCountingLearningStore struct {
	learning.StoreIface
	c *writeCounter
}

func (s writeCountingLearningStore) GetScheduleState(_ context.Context, _ uuid.UUID) (learning.CardState, error) {
	return learning.CardState{}, nil
}

func (s writeCountingLearningStore) SubmitReview(_ context.Context, _ uuid.UUID, _ learning.CardState, _ learning.Rating) error {
	s.c.writes++
	return nil
}

type writeCountingCandidateStore struct {
	fakeDashCandidateStore
	c *writeCounter
}

func (s *writeCountingCandidateStore) DetectAndUpsert(
	_ context.Context, _ completioncandidate.DetectParams,
) ([]completioncandidate.Candidate, error) {
	s.c.writes++
	return nil, nil
}

type writeCountingEventStore struct {
	stubDisciplineEventStore
	c *writeCounter
}

func (s *writeCountingEventStore) Insert(_ context.Context, _ watchdog.InsertParams) error {
	s.c.writes++
	return nil
}

func inProgressTask(age time.Duration) db.Task {
	return db.Task{
		ID:        uuid.New(),
		Title:     "stuck",
		Status:    "in_progress",
		UpdatedAt: pgtype.Timestamptz{Time: time.Now().Add(-age), Valid: true},
	}
}

type fractionCase struct {
	tool    string
	param   string
	args    map[string]any
	handler func(s *Server) toolHandler
	// prepare swaps in recording stores; nil for read-only tools.
	prepare func(s *Server, c *writeCounter)
}

func fractionCases() []fractionCase {
	id := "00000000-0000-0000-0000-000000000001"
	query := func() map[string]any { return map[string]any{"query": "q"} }
	none := func() map[string]any { return map[string]any{} }
	return []fractionCase{
		{
			tool: "assemble_context", param: "budget_chars", args: map[string]any{"objective": "o"},
			handler: func(s *Server) toolHandler { return s.handleAssembleContext },
		},
		{
			tool: "list_recent_work_sessions", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListRecentWorkSessions },
		},
		{
			tool: "traverse_atoms", param: "depth", args: map[string]any{"start_atom_id": id},
			handler: func(s *Server) toolHandler { return s.handleTraverseAtoms },
		},
		{
			tool: "search_atoms", param: "limit", args: query(),
			handler: func(s *Server) toolHandler { return s.handleSearchAtoms },
		},
		{
			tool: "analyze_agent_behavior", param: "stuck_threshold_hours", args: none(),
			handler: func(s *Server) toolHandler { return s.handleAnalyzeAgentBehavior },
			prepare: func(s *Server, c *writeCounter) {
				s.gtd = &fakeHealthGTDStore{tasks: []db.Task{inProgressTask(5 * 24 * time.Hour)}}
				s.disciplineEventStore = &writeCountingEventStore{c: c}
			},
		},
		{
			tool: "propose_project", param: "priority",
			args:    map[string]any{"name": "n", "title": "t", "area": "a"},
			handler: func(s *Server) toolHandler { return s.handleProposeProject },
			prepare: func(s *Server, c *writeCounter) { s.proposal = writeCountingProposalStore{s.proposal, c} },
		},
		{
			tool: "list_decisions", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListDecisions },
		},
		{
			tool: "list_decisions", param: "offset", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListDecisions },
		},
		{
			tool: "promote_vision_to_task", param: "priority", args: map[string]any{"id": id},
			handler: func(s *Server) toolHandler { return s.handlePromoteVisionToTask },
			prepare: func(s *Server, c *writeCounter) {
				s.vision = writeCountingVisionStore{s.vision, c}
				s.gtd = writeCountingTaskStore{s.gtd, c}
			},
		},
		{
			tool: "list_behavior_rules", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListBehaviorRules },
		},
		{
			tool: "list_recent_outcomes", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListRecentOutcomes },
		},
		{
			tool: "find_failed_patterns", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleFindFailedPatterns },
		},
		{
			tool: "list_reflections", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListReflections },
		},
		{
			tool: "analyze_recent_patterns", param: "days", args: none(),
			handler: func(s *Server) toolHandler { return s.handleAnalyzeRecentPatterns },
		},
		{
			tool: "submit_review", param: "rating", args: map[string]any{"schedule_id": id},
			handler: func(s *Server) toolHandler { return s.handleSubmitReview },
			prepare: func(s *Server, c *writeCounter) { s.learning = writeCountingLearningStore{s.learning, c} },
		},
		{
			tool: "search_skills", param: "limit", args: query(),
			handler: func(s *Server) toolHandler { return s.handleSearchSkills },
		},
		{
			tool: "list_relevant_skills", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListRelevantSkills },
		},
		{
			tool: "search_knowledge", param: "limit", args: query(),
			handler: func(s *Server) toolHandler { return s.handleSearchKnowledge },
		},
		{
			tool: "list_knowledge", param: "limit", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListKnowledge },
		},
		{
			tool: "list_knowledge", param: "offset", args: none(),
			handler: func(s *Server) toolHandler { return s.handleListKnowledge },
		},
		{
			tool: "system_health", param: "recent_calls", args: none(),
			handler: func(s *Server) toolHandler { return s.handleSystemHealth },
		},
		{
			tool: "system_health", param: "stuck_threshold_hours", args: none(),
			handler: func(s *Server) toolHandler { return s.handleSystemHealth },
		},
		{
			tool: "query_procedural", param: "limit", args: map[string]any{"keywords": "k"},
			handler: func(s *Server) toolHandler { return s.handleQueryProcedural },
		},
		{
			tool: "detect_completion_candidates", param: "stale_threshold_hours", args: none(),
			handler: func(s *Server) toolHandler { return s.handleDetectCompletionCandidates },
			prepare: func(s *Server, c *writeCounter) { s.completionCandidates = &writeCountingCandidateStore{c: c} },
		},
		{
			tool: "detect_completion_candidates", param: "lookback_days", args: none(),
			handler: func(s *Server) toolHandler { return s.handleDetectCompletionCandidates },
			prepare: func(s *Server, c *writeCounter) { s.completionCandidates = &writeCountingCandidateStore{c: c} },
		},
	}
}

// [F1224-134] 2.5 is refused at every site, before anything is read or written.
func TestNumericArgs_FractionRejected_AllHandlers(t *testing.T) {
	t.Parallel()
	cases := fractionCases()
	if len(cases) != 25 {
		t.Fatalf("table has %d rows, want 25", len(cases))
	}
	for _, c := range cases {
		t.Run(c.tool+"/"+c.param, func(t *testing.T) {
			s := newTestWorkSessionServer(t)
			counter := &writeCounter{}
			if c.prepare != nil {
				c.prepare(s, counter)
			}
			c.args[c.param] = 2.5
			r := callHandler(t, c.handler(s), c.args)
			if want := c.param + " must be a whole number"; !r.IsError || resultText(r) != want {
				t.Errorf("IsError = %v, text = %.200q, want %q", r.IsError, resultText(r), want)
			}
			if counter.writes != 0 {
				t.Errorf("writes = %d, want 0", counter.writes)
			}
			if counter.reads != 0 {
				t.Errorf("reads = %d, want 0", counter.reads)
			}
		})
	}
}

type recordingDecisionStore struct {
	decision.StoreIface
	last *decision.ListParams
}

func (s recordingDecisionStore) List(ctx context.Context, p decision.ListParams) ([]db.Decision, error) {
	*s.last = p
	return s.StoreIface.List(ctx, p)
}

// [F1224-134] Positive control: a whole limit still reaches the store (as
// limit+1, the has_more probe row).
func TestNumericArgs_WholeLimitReachesStore(t *testing.T) {
	t.Parallel()
	s := newTestWorkSessionServer(t)
	var got decision.ListParams
	s.decision = recordingDecisionStore{s.decision, &got}
	r := callHandler(t, s.handleListDecisions, map[string]any{"limit": float64(3)})
	if r.IsError {
		t.Fatalf("unexpected error: %s", resultText(r))
	}
	if got.Limit != 4 {
		t.Errorf("store limit = %d, want 4", got.Limit)
	}
}

func truncatingHelpers(src string) int {
	return strings.Count(src, "func numberArg") + strings.Count(src, "int(floatArg(")
}

// [F1224-134] Neither known truncating form may come back.
func TestNumericArgs_NoTruncatingHelper(t *testing.T) {
	t.Parallel()
	bad := "func numberArg() {}\nvar x = int(floatArg(args, k))"
	if got := truncatingHelpers(bad); got != 2 {
		t.Fatalf("scanner found %d in synthetic source, want 2", got)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name) //nolint:gosec // G304: source files listed from this package dir
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		scanned++
		if n := truncatingHelpers(string(src)); n != 0 {
			t.Errorf("%s: %d truncating integer conversions", name, n)
		}
	}
	if scanned <= 20 {
		t.Fatalf("only %d files scanned", scanned)
	}
}

// --- F1224-135: upper bounds on the two reflection tools ---

func TestListReflections_LimitClamped(t *testing.T) {
	t.Parallel()
	// [F1224-135]
	for name, c := range map[string]struct {
		args map[string]any
		want int
	}{
		"above_cap": {map[string]any{"limit": float64(1000)}, 100},
		"below_cap": {map[string]any{"limit": float64(50)}, 50},
		"omitted":   {map[string]any{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			store := &stubReflectionStore{}
			r := callListReflections(t, newReflectionServer(store), c.args)
			if r.IsError {
				t.Fatalf("unexpected error: %s", resultText(r))
			}
			if got := store.lastListParams.Limit; got != c.want {
				t.Errorf("store limit = %d, want %d", got, c.want)
			}
		})
	}
}

type sinceReflectionStore struct {
	*stubReflectionStore
	since *time.Time
}

func (s sinceReflectionStore) RecentWithPatterns(
	_ context.Context, _ *uuid.UUID, since time.Time, _ int,
) ([]*reflection.Reflection, error) {
	*s.since = since
	return nil, nil
}

func TestAnalyzeRecentPatterns_DaysClamped(t *testing.T) {
	t.Parallel()
	// [F1224-135]
	for name, c := range map[string]struct {
		args map[string]any
		days int
	}{
		"above_cap": {map[string]any{"days": float64(200000)}, 365},
		"below_cap": {map[string]any{"days": float64(30)}, 30},
		"omitted":   {map[string]any{}, 7},
	} {
		t.Run(name, func(t *testing.T) {
			var since time.Time
			s := newReflectionServer(sinceReflectionStore{&stubReflectionStore{}, &since})
			r := callHandler(t, s.handleAnalyzeRecentPatterns, c.args)
			if r.IsError {
				t.Fatalf("unexpected error: %s", resultText(r))
			}
			want := time.Now().Add(-time.Duration(c.days) * 24 * time.Hour)
			if diff := since.Sub(want); diff < -time.Minute || diff > time.Minute {
				t.Errorf("since = %v, want about %v", since, want)
			}
		})
	}
}

// --- F1224-136: upper bound on system_health's stuck threshold ---

func TestSystemHealth_StuckHoursClamped(t *testing.T) {
	t.Parallel()
	// [F1224-136] ages are hours since the task was updated; only the second
	// task of each pair is older than the 168 hour cap.
	for name, ages := range map[string][2]time.Duration{
		"far_apart": {100 * time.Hour, 200 * time.Hour},
		"at_cap":    {167*time.Hour + 30*time.Minute, 168*time.Hour + 30*time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			older := inProgressTask(ages[1])
			srv := &Server{
				gtd:        &fakeHealthGTDStore{tasks: []db.Task{inProgressTask(ages[0]), older}},
				proposal:   &fakeHealthProposalStore{},
				learning:   &fakeHealthLearningStore{},
				watchdog:   watchdog.New(10),
				discipline: &stubHealthDisciplineStore{},
				sessionID:  "test-health-clamp",
			}
			r := callHandler(t, srv.handleSystemHealth, map[string]any{"stuck_threshold_hours": float64(3000000)})
			if r.IsError {
				t.Fatalf("unexpected error: %s", resultText(r))
			}
			var snap healthSnapshot
			if err := json.Unmarshal([]byte(resultText(r)), &snap); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if snap.Tasks.Stuck != 1 || len(snap.Tasks.StuckIDs) != 1 || snap.Tasks.StuckIDs[0] != older.ID.String() {
				t.Errorf("stuck = %d %v, want only %s", snap.Tasks.Stuck, snap.Tasks.StuckIDs, older.ID)
			}
		})
	}
}
