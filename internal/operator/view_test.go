package operator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// viewStore is an in-memory Store: this package's tests cannot import the
// SQLite one, which imports this package.
type viewStore struct {
	mu     sync.Mutex
	states map[string]State
}

func (s *viewStore) Sync(_ context.Context, ms []Manifest, _ time.Time, initial func(Manifest) State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range ms {
		if _, ok := s.states[m.Key]; !ok {
			s.states[m.Key] = initial(m)
		}
	}
	return nil
}

func (s *viewStore) List(context.Context) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for key, st := range s.states {
		out = append(out, Record{ID: RowID(uuid.Nil, key), Key: key, State: st})
	}
	return out, nil
}

func (s *viewStore) Update(_ context.Context, key string, fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[key]
	if !ok {
		return ErrUnknownOperator
	}
	if err := fn(&st); err != nil {
		return err
	}
	s.states[key] = st
	return nil
}

var viewNow = time.Date(2027, 1, 4, 4, 0, 0, 0, time.UTC) // Monday noon in Taipei

// viewJSON is the body of one operator, by its position in the overview.
func viewJSON(t *testing.T, s *Service, i int) string {
	t.Helper()
	o, err := s.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	body, err := json.Marshal(o.Operators[i])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(body)
}

const viewManifest = `"key":"activity_review","version":1,"manifest":{` +
	`"objective":"Turn the last 7 days of activity and decisions into knowledge proposals",` +
	`"schedule":{"weekday":6,"hour":23,"minute":0,"timezone":"Asia/Taipei"},` +
	`"capabilities":["propose_knowledge"],` +
	`"budget":{"max_input_chars":40000,"max_calls":5,"max_cost_micro_usd":30000,"max_duration_seconds":300}}`

// [F1224-596] The bodies of /api/operators, byte for byte.
func TestOperatorView_JSON(t *testing.T) {
	store := &viewStore{states: map[string]State{}}
	idle := func(context.Context, RunContext) Result { return Result{Outcome: OutcomeNothingToDo} }
	s := NewService(Options{
		Store: store, Now: func() time.Time { return viewNow },
		Missions: map[string]Mission{KeyActivityReview: idle},
	})
	t.Cleanup(s.Shutdown)
	check := func(name, want string) {
		t.Helper()
		if got := viewJSON(t, s, 0); got != want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, want)
		}
	}

	check("new", `{`+viewManifest+`,"status":"active","lifecycle":"active","failure_streak":0,`+
		`"next_run_at":"2027-01-09T15:00:00Z","today_spent_micro_usd":0}`)

	// Another zone and sub-millisecond digits must not reach the body.
	tpe := time.FixedZone("tpe", 8*60*60)
	at := func(minute int) *time.Time { return ptr(time.Date(2027, 1, 4, 11, minute, 0, 123_999_000, tpe)) }
	runID := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	full := State{
		Lifecycle: LifecycleActive, FailureStreak: 2, NextRunAt: at(50), BackoffUntil: at(51),
		LastStartedAt: at(1), LastFinishedAt: at(2), LastOutcome: OutcomeFailed, LastErrorCode: CodeModel,
		LastRunID: &runID, LastProposals: 3, LastCostMicroUSD: 321,
		SpendDay: "2027-01-04", SpendMicroUSD: 654,
		LastDryRun: &DryRunResult{
			FinishedAt: *at(3), Outcome: OutcomeSucceeded, ErrorCode: "x", CostMicroUSD: 9,
			Items: []PreviewItem{{Type: "knowledge", Title: "T", Content: "C"}},
		},
	}
	store.states[KeyActivityReview] = full
	check("every field", `{`+viewManifest+`,"status":"active","lifecycle":"active","failure_streak":2,`+
		`"next_run_at":"2027-01-04T03:50:00.123Z","backoff_until":"2027-01-04T03:51:00.123Z",`+
		`"last_run":{"started_at":"2027-01-04T03:01:00.123Z","finished_at":"2027-01-04T03:02:00.123Z",`+
		`"outcome":"failed","error_code":"model_error","proposals":3,"cost_micro_usd":321,`+
		`"run_id":"33333333-3333-3333-3333-333333333333"},"today_spent_micro_usd":654,`+
		`"dry_run":{"finished_at":"2027-01-04T03:03:00.123Z","outcome":"succeeded","error_code":"x",`+
		`"cost_micro_usd":9,"items":[{"type":"knowledge","title":"T","content":"C"}]}}`)

	var stored DryRunResult
	const noItems = `{"finished_at":"2027-01-04T03:00:00Z","outcome":"failed","error_code":"model_error","cost_micro_usd":0}`
	if err := json.Unmarshal([]byte(noItems), &stored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	store.states[KeyActivityReview] = State{Lifecycle: LifecyclePaused, NextRunAt: at(50), LastDryRun: &stored}
	check("failed dry run", `{`+viewManifest+`,"status":"paused","lifecycle":"paused","failure_streak":0,`+
		`"today_spent_micro_usd":0,"dry_run":{"finished_at":"2027-01-04T03:00:00Z","outcome":"failed",`+
		`"error_code":"model_error","cost_micro_usd":0,"items":[]}}`)

	t.Run("not configured", viewNotConfigured)
}

// viewNotConfigured: without a mission an operator is not configured: no next
// run, no manual run, no scheduled one. Rows the code does not know are not
// listed. [F1224-596]
func viewNotConfigured(t *testing.T) {
	store := &viewStore{states: map[string]State{"retired": {Lifecycle: LifecycleActive, SpendDay: "2027-01-04", SpendMicroUSD: 5}}}
	var runs atomic.Int32
	now := viewNow
	s := NewService(Options{
		Store: store, Now: func() time.Time { return now },
		Missions: map[string]Mission{KeyActivityDigest: func(context.Context, RunContext) Result {
			runs.Add(1)
			return Result{Outcome: OutcomeNothingToDo}
		}},
	})
	o, err := s.List(context.Background())
	if err != nil || len(o.Operators) != 4 {
		t.Fatalf("operators = %d, %v", len(o.Operators), err)
	}
	for i, m := range Manifests() {
		if o.Operators[i].Key != m.Key {
			t.Errorf("operator %d = %s", i, o.Operators[i].Key)
		}
	}
	if v := o.Operators[0]; v.Status != "not_configured" || v.Lifecycle != LifecycleActive || v.NextRunAt != nil {
		t.Errorf("without a mission = %+v", v)
	}
	if o.DailySpentMicroUSD != 0 {
		t.Errorf("daily total = %d", o.DailySpentMicroUSD)
	}
	for _, start := range []func(context.Context, string) (View, error){s.Run, s.DryRun} {
		if _, err := start(context.Background(), KeyActivityReview); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("run without a mission = %v", err)
		}
		if _, err := start(context.Background(), "retired"); !errors.Is(err, ErrUnknownOperator) {
			t.Errorf("run of an unknown key = %v", err)
		}
	}
	before := store.states[KeyActivityReview]
	now = viewNow.AddDate(0, 0, 14)
	s.Tick(context.Background())
	s.Shutdown()
	if runs.Load() != 1 || store.states[KeyActivityReview].RunToken != nil ||
		!store.states[KeyActivityReview].NextRunAt.Equal(*before.NextRunAt) {
		t.Errorf("due Tick: %d runs, %+v", runs.Load(), store.states[KeyActivityReview])
	}
}
