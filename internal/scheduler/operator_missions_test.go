package scheduler

// The operator missions against stub stores and a fake model. The tests that
// need a real Service or real run records use SQLite. No test needs Docker.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	omModel       = llm.DefaultClaudeModel
	omTitleMark   = "MARKTITLE"
	omActionMark  = "MARKACT"
	omWait        = 20 * time.Second // only bounds a test that is already broken
	omInputTokens = 1000
)

// omTitles are the tags every test knowledge item shares.
var omTags = []string{"go", "sql", "db"}

// omReply is what the fake model does on one call.
type omReply func(ctx context.Context, call int) ([]ai.KnowledgeProposal, error)

func omProposals(n int) []ai.KnowledgeProposal {
	out := make([]ai.KnowledgeProposal, n)
	for i := range out {
		out[i] = ai.KnowledgeProposal{Title: fmt.Sprintf("%s %d", omTitleMark, i), Content: fmt.Sprintf("content %d", i)}
	}
	return out
}

func omAlways(n int) omReply {
	return func(context.Context, int) ([]ai.KnowledgeProposal, error) { return omProposals(n), nil }
}

// omModelFake is the model of every run a test starts. It reports usage to the
// recorder of the run only when a call succeeds, as ai.Reflector does.
type omModelFake struct {
	reply   omReply
	tokens  int64 // input tokens of a successful call
	prompts []string
}

type omClient struct {
	fake *omModelFake
	rec  aicost.Recorder
}

func (c omClient) Propose(ctx context.Context, prompt string) ([]ai.KnowledgeProposal, error) {
	c.fake.prompts = append(c.fake.prompts, prompt)
	out, err := c.fake.reply(ctx, len(c.fake.prompts))
	if err == nil {
		c.rec.Record(ctx, nil, aicost.RecordParams{Model: omModel, InputTokens: c.fake.tokens})
	}
	return out, err
}

type omLedger struct{ params []aicost.RecordParams }

func (l *omLedger) Record(_ context.Context, _ *uuid.UUID, p aicost.RecordParams) {
	l.params = append(l.params, p)
}

// omData is what the stores return to one test.
type omData struct {
	gtd       *stubGTDStore
	decision  *stubDecisionStore
	knowledge *stubKnowledgeStore
	proposal  *stubProposalStore
}

func omTime() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}
}

// omActivities is five rows for each of n sources.
func omActivities(n int) []db.ActivityLog {
	var out []db.ActivityLog
	for s := range n {
		for i := range consolidationMinClusterSize {
			out = append(out, db.ActivityLog{
				Actor: fmt.Sprintf("source%02d/agent", s), Action: fmt.Sprintf("%s s%02d r%d", omActionMark, s, i),
				CreatedAt: omTime(),
			})
		}
	}
	return out
}

func omDecisions() []db.Decision {
	var out []db.Decision
	for i := range playbookPromoterMinDecisions {
		out = append(out, db.Decision{ID: uuid.New(), Title: fmt.Sprintf("decision %d", i), CreatedAt: omTime()})
	}
	return out
}

func omKnowledge() []db.KnowledgeItem {
	var out []db.KnowledgeItem
	for i := range knowledgeConsolidationMinClusterSize {
		out = append(out, db.KnowledgeItem{
			ID: uuid.New(), Title: fmt.Sprintf("item %d", i), Tags: omTags, CreatedAt: omTime(),
		})
	}
	return out
}

// omFullData gives every operator enough for one group.
func omFullData() omData {
	return omData{
		gtd:       &stubGTDStore{activities: omActivities(1)},
		decision:  &stubDecisionStore{decisions: omDecisions()},
		knowledge: &stubKnowledgeStore{items: omKnowledge()},
		proposal:  &stubProposalStore{},
	}
}

func (d omData) deps(m *omModelFake, ledger aicost.Recorder) OperatorMissionDeps {
	return OperatorMissionDeps{
		GTD: d.gtd, Decision: d.decision, Knowledge: d.knowledge, Playbook: &stubPlaybookStore{},
		Proposal: d.proposal, Ledger: ledger,
		NewReflector: func(rec aicost.Recorder) ai.ReflectorIface { return omClient{fake: m, rec: rec} },
	}
}

// omContext is a hand-made RunContext and what the mission did with it.
type omContext struct {
	allows, writes int
	spent          []int64
}

func (c *omContext) run(key string, cursor []string) operator.RunContext {
	return operator.RunContext{
		RunID: uuid.New(), OperatorID: uuid.New(), Key: key, Trigger: operator.TriggerManual, Cursor: cursor,
		Allow:    func() error { c.allows++; return nil },
		CanWrite: func() error { c.writes++; return nil },
		AddSpend: func(m int64) error { c.spent = append(c.spent, m); return nil },
	}
}

func (c *omContext) total() int64 {
	var sum int64
	for _, m := range c.spent {
		sum += m
	}
	return sum
}

func omRun(t *testing.T, d OperatorMissionDeps, key string, cursor []string) (operator.Result, *omContext) {
	t.Helper()
	c := &omContext{}
	return NewOperatorMissions(d)[key](context.Background(), c.run(key, cursor)), c
}

func omWant(t *testing.T, res operator.Result, outcome operator.Outcome, code string, proposals int) {
	t.Helper()
	if res.Outcome != outcome || res.ErrorCode != code || res.Proposals != proposals {
		t.Errorf("result = %s %q %d proposals, want %s %q %d",
			res.Outcome, res.ErrorCode, res.Proposals, outcome, code, proposals)
	}
}

// omSQLite holds the real stores of one test.
type omSQLite struct {
	db      *sqlite.DB
	runs    *sqlite.RuntimeStore
	actions *sqlite.RuntimeActionStore
	spans   *sqlite.TraceStore
}

func omOpen(t *testing.T) omSQLite {
	t.Helper()
	d, err := sqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return omSQLite{
		db: d, runs: sqlite.NewRuntimeStore(d), actions: sqlite.NewRuntimeActionStore(d), spans: sqlite.NewTraceStore(d),
	}
}

func (s omSQLite) record(d OperatorMissionDeps) OperatorMissionDeps {
	d.Runs, d.Actions = s.runs, s.actions
	return d
}

// callCodes returns the error code of every model_call span of a run.
func (s omSQLite) callCodes(t *testing.T, runID uuid.UUID) []string {
	t.Helper()
	spans, err := s.spans.ListByRunID(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListByRunID: %v", err)
	}
	var codes []string
	for _, sp := range spans {
		if sp.Metadata.Turn > 0 && sp.Metadata.Capability == "" {
			codes = append(codes, sp.Metadata.ErrorCode)
		}
	}
	return codes
}

func (s omSQLite) get(t *testing.T, id uuid.UUID) *wbtruntime.Run {
	t.Helper()
	run, err := s.runs.GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return run
}

// omNormalise makes two prompts that differ only in map order equal.
func omNormalise(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		words := strings.FieldsFunc(l, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		sort.Strings(words)
		lines[i] = strings.Join(words, " ")
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestMission_EachOperatorRunsItsJob covers [F1224-602].
func TestMission_EachOperatorRunsItsJob(t *testing.T) {
	cases := []struct {
		key, proposedBy string
		kind            proposal.Type
		direct          func(d omData, r ai.ReflectorIface)
		normalised      bool
	}{
		{operator.KeyActivityReview, "reflection-cron", proposal.TypeKnowledge, func(d omData, r ai.ReflectorIface) {
			runReflection(reflectionDeps{gtd: d.gtd, decision: d.decision, proposal: d.proposal, reflector: r})
		}, false},
		{operator.KeyActivityDigest, "consolidation-cron", proposal.TypeKnowledge, func(d omData, r ai.ReflectorIface) {
			runConsolidation(consolidationDeps{gtd: d.gtd, proposal: d.proposal, reflector: r})
		}, false},
		{
			operator.KeyKnowledgeDigest, "knowledge-consolidation-cron", proposal.TypeKnowledge,
			func(d omData, r ai.ReflectorIface) {
				runKnowledgeConsolidation(knowledgeConsolidationDeps{knowledge: d.knowledge, proposal: d.proposal, reflector: r})
			}, true,
		},
		{operator.KeyPlaybookReview, "playbook-promoter-cron", proposal.TypePlaybook, func(d omData, r ai.ReflectorIface) {
			runPlaybookPromoter(playbookDeps{
				decision: d.decision, playbook: &stubPlaybookStore{}, proposal: d.proposal, reflector: r,
			})
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			data := omFullData()
			model := &omModelFake{reply: omAlways(1)}
			res, _ := omRun(t, data.deps(model, nil), tc.key, nil)
			omWant(t, res, operator.OutcomeSucceeded, "", 1)
			if !slices.Equal(data.proposal.proposedBys, []string{tc.proposedBy}) {
				t.Fatalf("proposed_by = %v, want %s", data.proposal.proposedBys, tc.proposedBy)
			}
			if got := data.proposal.created[0].Type; got != string(tc.kind) {
				t.Errorf("type = %s, want %s", got, tc.kind)
			}

			direct := &omModelFake{reply: omAlways(1)}
			other := data
			other.proposal = &stubProposalStore{}
			tc.direct(other, omClient{fake: direct, rec: aicost.NopRecorder{}})
			if len(model.prompts) != 1 || len(direct.prompts) != 1 {
				t.Fatalf("calls = %d via the mission, %d direct, want 1 each", len(model.prompts), len(direct.prompts))
			}
			got, want := model.prompts[0], direct.prompts[0]
			if tc.normalised {
				got, want = omNormalise(got), omNormalise(want)
			}
			if got != want {
				t.Errorf("prompt = %q, want %q", got, want)
			}
		})
	}
	if got := NewOperatorMissions(OperatorMissionDeps{}); got != nil {
		t.Errorf("without NewReflector = %v, want nil", got)
	}
}

// omSameTwice runs key, then again with the first run's digests as the cursor.
func omSameTwice(t *testing.T, data omData, key string) []string {
	t.Helper()
	model := &omModelFake{reply: omAlways(1)}
	first, _ := omRun(t, data.deps(model, nil), key, nil)
	omWant(t, first, operator.OutcomeSucceeded, "", len(model.prompts))
	asked := len(model.prompts)
	second, c := omRun(t, data.deps(model, nil), key, first.Digests)
	omWant(t, second, operator.OutcomeNoNewInput, "", 0)
	if len(model.prompts) != asked || c.allows != 0 {
		t.Fatalf("second run: %d more calls, %d Allow, want none", len(model.prompts)-asked, c.allows)
	}
	return first.Digests
}

// TestMission_SameInputSkipsModel covers [F1224-599].
func TestMission_SameInputSkipsModel(t *testing.T) {
	data := omFullData()
	data.gtd.activities = omActivities(3)
	for range 50 { // the order of clusters and tags comes from a map
		omSameTwice(t, data, operator.KeyKnowledgeDigest)
		if got := omSameTwice(t, data, operator.KeyActivityDigest); len(got) != 3 {
			t.Fatalf("digests = %d, want 3", len(got))
		}
	}
	cursor := omSameTwice(t, data, operator.KeyKnowledgeDigest)
	data.knowledge.items[0].Title = "another title"
	model := &omModelFake{reply: omAlways(1)}
	res, _ := omRun(t, data.deps(model, nil), operator.KeyKnowledgeDigest, cursor)
	omWant(t, res, operator.OutcomeSucceeded, "", 1)
	if len(model.prompts) != 1 {
		t.Errorf("calls after a title changed = %d, want 1", len(model.prompts))
	}
}

// omStore reports every write that leaves an operator without a run.
type omStore struct {
	operator.Store
	finished chan struct{}
}

func (s omStore) Update(ctx context.Context, key string, fn func(*operator.State) error) error {
	ended := false
	err := s.Store.Update(ctx, key, func(st *operator.State) error {
		had := st.RunToken != nil
		err := fn(st)
		ended = had && st.RunToken == nil
		return err
	})
	if ended && err == nil {
		s.finished <- struct{}{}
	}
	return err
}

// omService is a real Service over SQLite running one mission at a time.
type omService struct {
	svc      *operator.Service
	finished chan struct{}
	results  chan operator.Result
	runIDs   chan uuid.UUID
}

func omNewService(t *testing.T, s omSQLite, d OperatorMissionDeps) omService {
	t.Helper()
	out := omService{
		finished: make(chan struct{}, 10), results: make(chan operator.Result, 10), runIDs: make(chan uuid.UUID, 10),
	}
	missions := map[string]operator.Mission{}
	for key, mission := range NewOperatorMissions(d) {
		missions[key] = func(ctx context.Context, rc operator.RunContext) operator.Result {
			res := mission(ctx, rc)
			out.runIDs <- rc.RunID
			out.results <- res
			return res
		}
	}
	out.svc = operator.NewService(operator.Options{
		Store:    omStore{Store: sqlite.NewOperatorStore(s.db, nil), finished: out.finished},
		Missions: missions,
	})
	t.Cleanup(out.svc.Shutdown)
	return out
}

func (s omService) start(t *testing.T, key string) {
	t.Helper()
	if _, err := s.svc.Run(context.Background(), key); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func (s omService) wait(t *testing.T) (operator.Result, uuid.UUID) {
	t.Helper()
	select {
	case <-s.finished:
	case <-time.After(omWait):
		t.Fatal("the run did not finish")
	}
	return <-s.results, <-s.runIDs
}

func (s omService) view(t *testing.T, key string) operator.View {
	t.Helper()
	all, err := s.svc.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	i := slices.IndexFunc(all.Operators, func(v operator.View) bool { return v.Key == key })
	return all.Operators[i]
}

// TestMission_SixClustersStopAtFive covers [F1224-599].
func TestMission_SixClustersStopAtFive(t *testing.T) {
	const key = operator.KeyActivityDigest
	// runs starts the operator once per wanted call count over the same data.
	runs := func(t *testing.T, sources int, calls []int) *omModelFake {
		t.Helper()
		data := omFullData()
		data.gtd.activities = omActivities(sources)
		model := &omModelFake{reply: omAlways(1), tokens: omInputTokens}
		svc := omNewService(t, omOpen(t), data.deps(model, nil))
		for i, want := range calls {
			before := len(model.prompts)
			svc.start(t, key)
			res, _ := svc.wait(t)
			omWant(t, res, operator.OutcomeSucceeded, "", want)
			if got := len(model.prompts) - before; got != want {
				t.Fatalf("run %d: %d calls, want %d", i+1, got, want)
			}
			if v := svc.view(t, key); v.FailureStreak != 0 || v.Lifecycle != operator.LifecycleActive {
				t.Errorf("run %d: streak %d lifecycle %s, want 0 active", i+1, v.FailureStreak, v.Lifecycle)
			}
		}
		svc.start(t, key)
		res, _ := svc.wait(t)
		omWant(t, res, operator.OutcomeNoNewInput, "", 0)
		return model
	}

	t.Run("six sources", func(t *testing.T) {
		model := runs(t, 6, []int{5, 1})
		if slices.Contains(model.prompts[:5], model.prompts[5]) {
			t.Error("the second run asked about a group of the first")
		}
	})
	t.Run("twelve sources", func(t *testing.T) { runs(t, 12, []int{5, 5, 2}) })
	t.Run("the cost limit still stops", func(t *testing.T) {
		data := omFullData()
		data.gtd.activities = omActivities(6)
		model := &omModelFake{reply: omAlways(1), tokens: 160_000} // 16,000 micro USD a call
		svc := omNewService(t, omOpen(t), data.deps(model, nil))
		svc.start(t, key)
		res, _ := svc.wait(t)
		omWant(t, res, operator.OutcomeFailed, operator.CodeMaxCost, 2)
		if len(model.prompts) != 2 {
			t.Errorf("calls = %d, want 2", len(model.prompts))
		}
	})
}

// TestMission_InputIsCut covers [F1224-599].
func TestMission_InputIsCut(t *testing.T) {
	data := omFullData()
	data.gtd.activities = []db.ActivityLog{{Actor: "a", Action: strings.Repeat("字", 50_000), CreatedAt: omTime()}}
	model := &omModelFake{reply: omAlways(1)}
	omRun(t, data.deps(model, nil), operator.KeyActivityReview, nil)
	if len(model.prompts) != 1 {
		t.Fatalf("calls = %d, want 1", len(model.prompts))
	}
	got := model.prompts[0]
	if n := utf8.RuneCountInString(got); n != operator.MaxInputRunes || !utf8.ValidString(got) {
		t.Errorf("model received %d runes, valid %t, want %d valid", n, utf8.ValidString(got), operator.MaxInputRunes)
	}
}

// omRealReflector is an ai.Reflector whose server always answers with text.
func omRealReflector(t *testing.T, text string) func(aicost.Recorder) ai.ReflectorIface {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,`+
			`"content":[{"type":"text","text":%q}],"stop_reason":"end_turn",`+
			`"usage":{"input_tokens":1000,"output_tokens":10}}`, omModel, text)
	}))
	t.Cleanup(srv.Close)
	client := anthropic.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0))
	return func(rec aicost.Recorder) ai.ReflectorIface {
		return ai.NewReflectorWithClient(&client, omModel).WithCostRecorder(rec, nil)
	}
}

// TestMission_UnusableReplyIsFailure covers [F1224-601].
func TestMission_UnusableReplyIsFailure(t *testing.T) {
	const key = operator.KeyActivityReview
	nilReply := func(context.Context, int) ([]ai.KnowledgeProposal, error) { return nil, nil }
	cases := []struct {
		name    string
		reply   omReply
		real    string
		outcome operator.Outcome
		code    string
		digests int
	}{
		{name: "nil slice", reply: nilReply, outcome: operator.OutcomeFailed, code: operator.CodeReply},
		{name: "empty array", reply: omAlways(0), outcome: operator.OutcomeSucceeded, digests: 1},
		{name: "real reflector, not json", real: "not json", outcome: operator.OutcomeFailed, code: operator.CodeReply},
		{name: "real reflector, empty array", real: "[]", outcome: operator.OutcomeSucceeded, digests: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := omOpen(t)
			model := &omModelFake{reply: tc.reply, tokens: omInputTokens}
			deps := store.record(omFullData().deps(model, nil))
			if tc.real != "" {
				deps.NewReflector = omRealReflector(t, tc.real)
			}
			c := &omContext{}
			rc := c.run(key, nil)
			res := NewOperatorMissions(deps)[key](context.Background(), rc)
			omWant(t, res, tc.outcome, tc.code, 0)
			if len(res.Digests) != tc.digests || c.total() <= 0 {
				t.Errorf("digests %d spent %d, want %d digests and a cost", len(res.Digests), c.total(), tc.digests)
			}
			if got := store.callCodes(t, rc.RunID); !slices.Equal(got, []string{tc.code}) {
				t.Errorf("call error codes = %q, want %q", got, tc.code)
			}
		})
	}
}

// TestMission_StoreErrorsAreFailures covers [F1224-601].
func TestMission_StoreErrorsAreFailures(t *testing.T) {
	boom := errors.New("boom")
	reads := []struct {
		name, key string
		break_    func(d omData)
	}{
		{"review activities", operator.KeyActivityReview, func(d omData) { d.gtd.actErr = boom }},
		{"review decisions", operator.KeyActivityReview, func(d omData) { d.decision.decErr = boom }},
		{"digest activities", operator.KeyActivityDigest, func(d omData) { d.gtd.actErr = boom }},
		{"knowledge items", operator.KeyKnowledgeDigest, func(d omData) { d.knowledge.listErr = boom }},
		{"playbook decisions", operator.KeyPlaybookReview, func(d omData) { d.decision.decErr = boom }},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			store := omOpen(t)
			data := omFullData()
			tc.break_(data)
			model := &omModelFake{reply: omAlways(1)}
			c := &omContext{}
			rc := c.run(tc.key, nil)
			res := NewOperatorMissions(store.record(data.deps(model, nil)))[tc.key](context.Background(), rc)
			omWant(t, res, operator.OutcomeFailed, operator.CodeRead, 0)
			if len(model.prompts) != 0 || res.Recorded {
				t.Errorf("calls %d recorded %t, want neither", len(model.prompts), res.Recorded)
			}
			if _, err := store.runs.GetByID(context.Background(), rc.RunID); !errors.Is(err, wbtruntime.ErrRunNotFound) {
				t.Errorf("GetByID = %v, want no run", err)
			}
		})
	}

	t.Run("no proposal stored", func(t *testing.T) {
		store := omOpen(t)
		data := omFullData()
		data.proposal.createErr = boom
		c := &omContext{}
		rc := c.run(operator.KeyActivityReview, nil)
		deps := store.record(data.deps(&omModelFake{reply: omAlways(1)}, nil))
		res := NewOperatorMissions(deps)[rc.Key](context.Background(), rc)
		omWant(t, res, operator.OutcomeFailed, operator.CodeWrite, 0)
		if len(res.Digests) != 0 {
			t.Errorf("digests = %v, want none", res.Digests)
		}
		rows, err := store.actions.ListByRun(context.Background(), rc.RunID)
		if err != nil || len(rows) != 1 || rows[0].Status != capability.StatusFailed ||
			rows[0].ErrorCode != operator.CodeWrite {
			t.Errorf("actions = %+v, %v, want one failed write_failed", rows, err)
		}
	})

	t.Run("two of three stored", func(t *testing.T) {
		data := omFullData()
		deps := data.deps(&omModelFake{reply: omAlways(3)}, nil)
		deps.Proposal = &omFailingAfter{stubProposalStore: data.proposal, ok: 2}
		res, _ := omRun(t, deps, operator.KeyActivityReview, nil)
		omWant(t, res, operator.OutcomeFailed, operator.CodeWrite, 2)
		if len(res.Digests) != 1 {
			t.Errorf("digests = %d, want 1", len(res.Digests))
		}
	})
}

// omFailingAfter stores ok proposals and then fails.
type omFailingAfter struct {
	*stubProposalStore
	ok int
}

func (s *omFailingAfter) Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error) {
	if len(s.created) == s.ok {
		return nil, errors.New("boom")
	}
	return s.stubProposalStore.Create(ctx, p)
}

// TestMission_ModelErrorIsFailure covers [F1224-601].
func TestMission_ModelErrorIsFailure(t *testing.T) {
	const key = operator.KeyActivityDigest
	failSecond := func(err error) omReply {
		return func(_ context.Context, call int) ([]ai.KnowledgeProposal, error) {
			if call == 2 {
				return nil, err
			}
			return omProposals(1), nil
		}
	}
	cases := []struct {
		name  string
		err   error
		spent int64
	}{
		{"provider error", errors.New("boom"), 0},
		{"deadline mid call", fmt.Errorf("call: %w", context.DeadlineExceeded), operator.UnknownCallMicroUSD},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := omOpen(t)
			data := omFullData()
			data.gtd.activities = omActivities(3)
			model := &omModelFake{reply: failSecond(tc.err)}
			c := &omContext{}
			rc := c.run(key, nil)
			res := NewOperatorMissions(store.record(data.deps(model, nil)))[key](context.Background(), rc)
			omWant(t, res, operator.OutcomeFailed, operator.CodeModel, 2)
			if len(model.prompts) != 3 || len(res.Digests) != 2 {
				t.Fatalf("calls %d digests %d, want 3 and 2", len(model.prompts), len(res.Digests))
			}
			if c.total() != tc.spent {
				t.Errorf("spent %d, want %d", c.total(), tc.spent)
			}
			if got := store.callCodes(t, rc.RunID); !slices.Equal(got, []string{"", operator.CodeModel, ""}) {
				t.Errorf("call error codes = %q", got)
			}
			// Only the failed group is asked again. The clusters come in map order.
			again := &omModelFake{reply: omAlways(1)}
			omRun(t, data.deps(again, nil), key, res.Digests)
			if len(again.prompts) != 1 || again.prompts[0] != model.prompts[1] {
				t.Errorf("asked again %d times, want only the failed group", len(again.prompts))
			}
		})
	}
}

// omStopAfterWrite disables the operator once the first proposal is stored,
// before the wrapper's Create has returned.
type omStopAfterWrite struct {
	*stubProposalStore
	disable func()
}

func (s *omStopAfterWrite) Create(ctx context.Context, p proposal.CreateParams) (*db.PendingProposal, error) {
	row, err := s.stubProposalStore.Create(ctx, p)
	if len(s.created) == 1 {
		s.disable()
	}
	return row, err
}

// omStopKey is the operator the two disable cases run: three sources, three calls.
const omStopKey = operator.KeyActivityDigest

func omThreeSources() omData {
	data := omFullData()
	data.gtd.activities = omActivities(3)
	return data
}

func omDisable(t *testing.T, svc omService) {
	t.Helper()
	if _, err := svc.svc.Disable(context.Background(), omStopKey); err != nil {
		t.Errorf("Disable: %v", err)
	}
}

// TestMission_DisableStopsNextCallAndWrite covers [F1224-599] and [F1224-600].
func TestMission_DisableStopsNextCallAndWrite(t *testing.T) {
	t.Run("during a call", omDisableDuringCall)
	t.Run("between two writes", omDisableBetweenWrites)
}

func omDisableDuringCall(t *testing.T) {
	store := omOpen(t)
	data := omThreeSources()
	entered := make(chan struct{})
	model := &omModelFake{reply: func(ctx context.Context, call int) ([]ai.KnowledgeProposal, error) {
		if call > 1 {
			return omProposals(1), nil
		}
		close(entered)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("call: %w", ctx.Err())
		case <-time.After(5 * time.Second):
			t.Error("the call's context did not end")
			return nil, errors.New("not cancelled")
		}
	}}
	svc := omNewService(t, store, store.record(data.deps(model, nil)))
	svc.start(t, omStopKey)
	select {
	case <-entered:
	case <-time.After(omWait):
		t.Fatal("the model was not called")
	}
	omDisable(t, svc)
	res, runID := svc.wait(t)
	omWant(t, res, operator.OutcomeCancelled, "", 0)
	if len(model.prompts) != 1 || len(data.proposal.created) != 0 {
		t.Errorf("calls %d proposals %d, want 1 and 0", len(model.prompts), len(data.proposal.created))
	}
	if run := store.get(t, runID); run.Status != wbtruntime.StatusCancelled {
		t.Errorf("run status = %s, want cancelled", run.Status)
	}
	if got := store.callCodes(t, runID); !slices.Equal(got, []string{operator.CodeInterrupted}) {
		t.Errorf("call error codes = %q, want interrupted", got)
	}
	if v := svc.view(t, omStopKey); v.TodaySpentMicroUSD != operator.UnknownCallMicroUSD {
		t.Errorf("spent = %d, want the price of an unknown call", v.TodaySpentMicroUSD)
	}
}

func omDisableBetweenWrites(t *testing.T) {
	store := omOpen(t)
	data := omThreeSources()
	model := &omModelFake{reply: omAlways(2)}
	deps := store.record(data.deps(model, nil))
	var svc omService
	deps.Proposal = &omStopAfterWrite{stubProposalStore: data.proposal, disable: func() { omDisable(t, svc) }}
	svc = omNewService(t, store, deps)
	svc.start(t, omStopKey)
	res, runID := svc.wait(t)
	omWant(t, res, operator.OutcomeCancelled, "", 1)
	if len(model.prompts) != 1 || len(data.proposal.created) != 1 {
		t.Errorf("calls %d proposals %d, want 1 and 1", len(model.prompts), len(data.proposal.created))
	}
	rows, err := store.actions.ListByRun(context.Background(), runID)
	if err != nil || len(rows) != 1 || rows[0].Status != capability.StatusExecuted {
		t.Errorf("actions = %+v, %v, want the one executed row", rows, err)
	}
}

// TestMission_DryRunCollectsOnly covers [F1224-600].
func TestMission_DryRunCollectsOnly(t *testing.T) {
	cases := []struct {
		key  string
		kind proposal.Type
	}{
		{operator.KeyActivityReview, proposal.TypeKnowledge},
		{operator.KeyPlaybookReview, proposal.TypePlaybook},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			store := omOpen(t)
			data := omFullData()
			c := &omContext{}
			rc := c.run(tc.key, nil)
			rc.Trigger, rc.DryRun = operator.TriggerDryRun, true
			model := &omModelFake{reply: omAlways(1), tokens: omInputTokens}
			res := NewOperatorMissions(store.record(data.deps(model, nil)))[tc.key](context.Background(), rc)
			omWant(t, res, operator.OutcomeSucceeded, "", 0)
			want := []operator.PreviewItem{{Type: string(tc.kind), Title: omTitleMark + " 0", Content: "content 0"}}
			if !slices.Equal(res.Preview, want) {
				t.Errorf("preview = %+v, want %+v", res.Preview, want)
			}
			if len(data.proposal.created) != 0 || c.total() <= 0 {
				t.Errorf("proposals %d spent %d, want none stored and a cost", len(data.proposal.created), c.total())
			}
			if rows, err := store.actions.ListByRun(context.Background(), rc.RunID); err != nil || len(rows) != 0 {
				t.Errorf("actions = %+v, %v, want none", rows, err)
			}
			if ref := store.get(t, rc.RunID).Trigger.Ref; !strings.HasSuffix(ref, ":dry_run") {
				t.Errorf("trigger_ref = %q", ref)
			}
		})
	}
}

// omCaptureLog collects the default logger's output until the test ends.
func omCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestMission_RecordsRun covers [F1224-598].
func TestMission_RecordsRun(t *testing.T) {
	const key = operator.KeyActivityReview
	logs := omCaptureLog(t)
	store := omOpen(t)
	ledger := &omLedger{}
	workspace := uuid.New()
	model := &omModelFake{reply: omAlways(2), tokens: omInputTokens}
	deps := store.record(omFullData().deps(model, ledger))
	deps.WorkspaceID = &workspace
	c := &omContext{}
	rc := c.run(key, nil)
	res := NewOperatorMissions(deps)[key](context.Background(), rc)
	omWant(t, res, operator.OutcomeSucceeded, "", 2)
	if !res.Recorded {
		t.Error("Recorded = false")
	}

	run := store.get(t, rc.RunID)
	omCheckRun(t, run, rc, workspace)
	rows, err := store.actions.ListByRun(context.Background(), rc.RunID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("actions = %d, %v, want 2", len(rows), err)
	}
	omCheckActions(t, rows)
	if len(ledger.params) != len(model.prompts) || len(model.prompts) != 1 {
		t.Errorf("ledger %d calls %d, want 1 each", len(ledger.params), len(model.prompts))
	}
	spans, err := store.spans.ListByRunID(context.Background(), rc.RunID)
	if err != nil || len(spans) != 5 { // trigger, model_call, 2 capabilities, result
		t.Fatalf("spans = %d, %v, want 5", len(spans), err)
	}
	kept := fmt.Sprintf("%+v %+v %+v %s", *run, rows, spans, logs.String())
	for _, mark := range []string{omTitleMark, omActionMark} {
		if strings.Contains(kept, mark) {
			t.Errorf("%s reached the logs or the run records", mark)
		}
	}

	t.Run("no call, no run", omNoCallNoRun)
	t.Run("status of every outcome", omStatusOfEveryOutcome)
}

// omCheckRun compares the stored run of a manual activity_review field by field.
func omCheckRun(t *testing.T, run *wbtruntime.Run, rc operator.RunContext, workspace uuid.UUID) {
	t.Helper()
	if run.Trigger != (wbtruntime.Trigger{Type: "operator", Ref: rc.Key + ":manual"}) ||
		run.Principal != (wbtruntime.Principal{Kind: "operator", ID: rc.Key}) {
		t.Errorf("trigger %+v principal %+v", run.Trigger, run.Principal)
	}
	if run.OperatorID == nil || *run.OperatorID != rc.OperatorID {
		t.Errorf("operator = %v, want %s", run.OperatorID, rc.OperatorID)
	}
	if run.WorkspaceID == nil || *run.WorkspaceID != workspace {
		t.Errorf("workspace = %v, want %s", run.WorkspaceID, workspace)
	}
	if run.Status != wbtruntime.StatusCompleted || run.FinishReason != "stop" || run.ErrorCode != "" {
		t.Errorf("status %s reason %s code %q", run.Status, run.FinishReason, run.ErrorCode)
	}
	want := wbtruntime.Budget{
		MaxTurns: operator.MaxCalls, MaxDuration: operator.MaxRunDuration, MaxCostMicroUSD: operator.MaxRunMicroUSD,
	}
	if run.Budget != want {
		t.Errorf("budget = %+v, want %+v", run.Budget, want)
	}
}

func omCheckActions(t *testing.T, rows []capability.Action) {
	t.Helper()
	for _, a := range rows {
		if a.Capability != "propose_knowledge" || a.CapabilityVersion != "1" ||
			a.EffectClass.String() != "WRITE_REVERSIBLE" || a.RiskTier != 3 ||
			a.Status != capability.StatusExecuted || a.FinishedAt == nil {
			t.Errorf("action = %+v", a)
		}
	}
}

func omNoCallNoRun(t *testing.T) {
	const key = operator.KeyActivityReview
	cases := []struct {
		outcome operator.Outcome
		data    omData
		cursor  []string
	}{
		{operator.OutcomeNothingToDo, omData{gtd: &stubGTDStore{}, decision: &stubDecisionStore{}}, nil},
		{outcome: operator.OutcomeNoNewInput, data: omFullData()},
	}
	first, _ := omRun(t, cases[1].data.deps(&omModelFake{reply: omAlways(1)}, nil), key, nil)
	cases[1].cursor = first.Digests
	for _, tc := range cases {
		store := omOpen(t)
		c := &omContext{}
		rc := c.run(key, tc.cursor)
		deps := store.record(tc.data.deps(&omModelFake{reply: omAlways(1)}, nil))
		res := NewOperatorMissions(deps)[key](context.Background(), rc)
		omWant(t, res, tc.outcome, "", 0)
		if _, err := store.runs.GetByID(context.Background(), rc.RunID); !errors.Is(err, wbtruntime.ErrRunNotFound) {
			t.Errorf("%s: GetByID = %v, want no run", tc.outcome, err)
		}
	}
}

func omStatusOfEveryOutcome(t *testing.T) {
	const key = operator.KeyActivityReview
	cases := []struct {
		outcome operator.Outcome
		cause   error // ends the run's context during the call
		callErr error
		status  wbtruntime.Status
		reason  string
		code    string
	}{
		{operator.OutcomeSucceeded, nil, nil, wbtruntime.StatusCompleted, "stop", ""},
		{operator.OutcomeFailed, nil, errors.New("boom"), wbtruntime.StatusFailed, "model_error", "model_error"},
		{operator.OutcomeCancelled, operator.ErrDisabled, context.Canceled, wbtruntime.StatusCancelled, "cancelled", ""},
		{
			operator.OutcomeInterrupted, errors.New("gone"), context.Canceled,
			wbtruntime.StatusCancelled, "cancelled", "interrupted",
		},
	}
	for _, tc := range cases {
		store := omOpen(t)
		ctx, cancel := context.WithCancelCause(context.Background())
		model := &omModelFake{reply: func(context.Context, int) ([]ai.KnowledgeProposal, error) {
			if tc.cause != nil {
				cancel(tc.cause)
			}
			return omProposals(0), tc.callErr
		}}
		c := &omContext{}
		rc := c.run(key, nil)
		NewOperatorMissions(store.record(omFullData().deps(model, nil)))[key](ctx, rc)
		cancel(nil)
		run := store.get(t, rc.RunID)
		if run.Status != tc.status || string(run.FinishReason) != tc.reason || run.ErrorCode != tc.code {
			t.Errorf("%s: status %s reason %s code %q, want %s %s %q",
				tc.outcome, run.Status, run.FinishReason, run.ErrorCode, tc.status, tc.reason, tc.code)
		}
	}
}
