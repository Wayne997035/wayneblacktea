package operator

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	stateNow = time.Date(2027, 1, 4, 4, 0, 0, 0, time.UTC) // Monday noon in Taipei
	// The activity_review slot after stateNow: Saturday 23:00 in Taipei.
	stateSlot     = time.Date(2027, 1, 9, 15, 0, 0, 0, time.UTC)
	stateSchedule = Manifests()[0].Schedule
	stateMine     = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	stateOther    = uuid.MustParse("22222222-2222-2222-2222-222222222222")
)

func ptr[T any](v T) *T { return &v }

// stateFull has every field set, so a transition that touches one it should not
// shows up in the comparison.
func stateFull(l Lifecycle) State {
	return State{
		Lifecycle: l, FailureStreak: 1,
		NextRunAt: ptr(stateNow.Add(-time.Hour)), BackoffUntil: ptr(stateNow.Add(time.Hour)),
		Cursor:        []string{"old"},
		LastStartedAt: ptr(stateNow.Add(-48 * time.Hour)), LastFinishedAt: ptr(stateNow.Add(-47 * time.Hour)),
		LastSuccessAt: ptr(stateNow.Add(-72 * time.Hour)), LastFailureAt: ptr(stateNow.Add(-96 * time.Hour)),
		LastOutcome: OutcomeSucceeded, LastRunID: ptr(stateOther), LastProposals: 3, LastCostMicroUSD: 7,
		SpendDay: "2027-01-04", SpendMicroUSD: 11,
		LastDryRun: &DryRunResult{Outcome: OutcomeSucceeded},
		UpdatedAt:  stateNow.Add(-47 * time.Hour),
	}
}

func stateRunning(l Lifecycle, trigger Trigger, lease time.Duration) State {
	st := stateFull(l)
	st.RunToken = ptr(stateMine)
	st.RunTrigger = trigger
	st.RunStartedAt = ptr(stateNow.Add(-time.Minute))
	st.LeaseUntil = ptr(stateNow.Add(lease))
	return st
}

func stateCheck(t *testing.T, name string, got, want State) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got  %+v\n want %+v", name, got, want)
	}
}

func stateEdit(st State, edit func(*State)) State {
	if edit != nil {
		edit(&st)
	}
	return st
}

var lifecycles = []Lifecycle{LifecycleActive, LifecyclePaused, LifecycleDegraded, LifecycleDisabled}

// [F1224-592] pause, resume and disable from every lifecycle.
func stateControlCases(t *testing.T) {
	resumed := func(s *State) {
		s.Lifecycle, s.FailureStreak, s.BackoffUntil, s.NextRunAt = LifecycleActive, 0, nil, ptr(stateSlot)
	}
	paused := func(s *State) { s.Lifecycle = LifecyclePaused }
	disabled := func(s *State) { s.Lifecycle, s.BackoffUntil = LifecycleDisabled, nil }
	pauseFn := pause
	resumeFn := func(s *State) error { resume(s, stateSchedule, stateNow); return nil }
	disableFn := func(s *State) error { disable(s); return nil }
	cases := []struct {
		name string
		from Lifecycle
		do   func(*State) error
		err  error
		edit func(*State)
	}{
		{"pause active", LifecycleActive, pauseFn, nil, paused},
		{"pause degraded", LifecycleDegraded, pauseFn, nil, paused},
		{"pause paused", LifecyclePaused, pauseFn, nil, nil},
		{"pause disabled", LifecycleDisabled, pauseFn, ErrDisabled, nil},
		{"resume active", LifecycleActive, resumeFn, nil, nil},
		{"resume paused", LifecyclePaused, resumeFn, nil, resumed},
		{"resume degraded", LifecycleDegraded, resumeFn, nil, resumed},
		{"resume disabled", LifecycleDisabled, resumeFn, nil, resumed},
		{"disable active", LifecycleActive, disableFn, nil, disabled},
		{"disable paused", LifecyclePaused, disableFn, nil, disabled},
		{"disable degraded", LifecycleDegraded, disableFn, nil, disabled},
		{"disable disabled", LifecycleDisabled, disableFn, nil, nil},
	}
	for _, c := range cases {
		// A run in progress keeps its lease through every control.
		st := stateRunning(c.from, TriggerManual, time.Minute)
		if err := c.do(&st); !errors.Is(err, c.err) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
		}
		stateCheck(t, c.name, st, stateEdit(stateRunning(c.from, TriggerManual, time.Minute), c.edit))
	}
}

// [F1224-593] [F1224-594] claim: who may start, and what starting writes.
func stateClaimCases(t *testing.T) {
	claimed := func(trigger Trigger) func(*State) {
		return func(s *State) {
			s.RunToken, s.RunTrigger = ptr(stateMine), trigger
			s.RunStartedAt, s.LeaseUntil = ptr(stateNow), ptr(stateNow.Add(time.Minute))
			if trigger == TriggerSchedule {
				s.NextRunAt = ptr(stateSlot)
			}
		}
	}
	cases := []struct {
		name    string
		st      State
		trigger Trigger
		err     error
		want    State
	}{
		{
			"schedule due", stateFull(LifecycleActive), TriggerSchedule, nil,
			stateEdit(stateFull(LifecycleActive), claimed(TriggerSchedule)),
		},
		{
			"manual active", stateFull(LifecycleActive), TriggerManual, nil,
			stateEdit(stateFull(LifecycleActive), claimed(TriggerManual)),
		},
		{
			"manual paused", stateFull(LifecyclePaused), TriggerManual, nil,
			stateEdit(stateFull(LifecyclePaused), claimed(TriggerManual)),
		},
		{
			"dry run degraded", stateFull(LifecycleDegraded), TriggerDryRun, nil,
			stateEdit(stateFull(LifecycleDegraded), claimed(TriggerDryRun)),
		},
		{"manual disabled", stateFull(LifecycleDisabled), TriggerManual, ErrDisabled, stateFull(LifecycleDisabled)},
		{"schedule paused", stateFull(LifecyclePaused), TriggerSchedule, errNotDue, stateFull(LifecyclePaused)},
		{"schedule degraded", stateFull(LifecycleDegraded), TriggerSchedule, errNotDue, stateFull(LifecycleDegraded)},
		{
			"already running", stateRunning(LifecycleActive, TriggerManual, time.Second), TriggerManual,
			ErrAlreadyRunning, stateRunning(LifecycleActive, TriggerManual, time.Second),
		},
	}
	for _, c := range cases {
		st := c.st
		err := claim(&st, stateSchedule, claimRequest{token: stateMine, trigger: c.trigger, lease: time.Minute}, stateNow)
		if !errors.Is(err, c.err) {
			t.Errorf("claim %s: err = %v, want %v", c.name, err, c.err)
		}
		stateCheck(t, "claim "+c.name, st, c.want)
	}

	later := stateFull(LifecycleActive)
	later.NextRunAt = ptr(stateNow.Add(time.Millisecond))
	err := claim(&later, stateSchedule, claimRequest{token: stateMine, trigger: TriggerSchedule}, stateNow)
	if !errors.Is(err, errNotDue) {
		t.Errorf("claim before the slot: err = %v", err)
	}
	// A slot that is exactly now is due.
	later.NextRunAt = ptr(stateNow)
	if err := claim(&later, stateSchedule, claimRequest{token: stateMine, trigger: TriggerSchedule}, stateNow); err != nil {
		t.Errorf("claim at the slot: %v", err)
	}
}

// [F1224-594] An expired lease is collected: the run is recorded as interrupted
// (a dry run is not), and streak, slot and lifecycle stay.
func stateExpireCases(t *testing.T) {
	cleared := func(s *State) { s.RunToken, s.RunTrigger, s.RunStartedAt, s.LeaseUntil = nil, "", nil, nil }
	interrupted := func(s *State) {
		cleared(s)
		s.LastOutcome, s.LastErrorCode = OutcomeInterrupted, CodeInterrupted
		s.LastStartedAt, s.LastFinishedAt = ptr(stateNow.Add(-time.Minute)), ptr(stateNow)
		s.LastProposals, s.LastCostMicroUSD, s.LastRunID = 0, 0, nil
	}
	cases := []struct {
		name    string
		trigger Trigger
		lease   time.Duration
		done    bool
		edit    func(*State)
	}{
		{"scheduled run", TriggerSchedule, 0, true, interrupted},
		{"dry run", TriggerDryRun, 0, true, cleared},
		{"live lease", TriggerManual, time.Millisecond, false, nil},
	}
	for _, c := range cases {
		st := stateRunning(LifecycleActive, c.trigger, c.lease)
		if got := expire(&st, stateNow); got != c.done {
			t.Errorf("expire %s = %v", c.name, got)
		}
		stateCheck(t, "expire "+c.name, st, stateEdit(stateRunning(LifecycleActive, c.trigger, c.lease), c.edit))
	}
	idle := stateFull(LifecycleActive)
	if expire(&idle, stateNow) {
		t.Error("expire collected a state without a run")
	}

	// Claiming over an expired lease collects it first.
	st := stateRunning(LifecycleActive, TriggerManual, -time.Second)
	if err := claim(&st, stateSchedule, claimRequest{token: stateOther, trigger: TriggerManual, lease: time.Minute}, stateNow); err != nil {
		t.Fatalf("claim over an expired lease: %v", err)
	}
	if st.LastOutcome != OutcomeInterrupted || *st.RunToken != stateOther {
		t.Errorf("claim over an expired lease = %+v", st)
	}
}

func stateFinished(trigger Trigger, outcome Outcome, code string) finishedRun {
	return finishedRun{
		token: stateMine, trigger: trigger, cost: 42, runID: ptr(stateMine),
		result: Result{
			Outcome: outcome, ErrorCode: code, Proposals: 2, Digests: []string{"new", "old"}, Recorded: true,
			Preview: []PreviewItem{{Type: "t", Title: "a", Content: "b"}},
		},
	}
}

// stateWritten is what every finished run that is not a dry run records.
func stateWritten(s *State, outcome Outcome, code string) {
	s.RunToken, s.RunTrigger, s.RunStartedAt, s.LeaseUntil = nil, "", nil, nil
	s.LastStartedAt, s.LastFinishedAt = ptr(stateNow.Add(-time.Minute)), ptr(stateNow)
	s.LastOutcome, s.LastErrorCode, s.LastRunID = outcome, code, ptr(stateMine)
	s.LastProposals, s.LastCostMicroUSD = 2, 42
	s.Cursor = []string{"new", "old"}
	switch outcome {
	case OutcomeSucceeded, OutcomeNothingToDo, OutcomeNoNewInput:
		s.LastSuccessAt = ptr(stateNow)
	case OutcomeFailed:
		s.LastFailureAt = ptr(stateNow)
	case OutcomeCancelled, OutcomeInterrupted:
	}
}

// [F1224-592] The transition table of finish, every outcome from every lifecycle.
func stateFinishCases(t *testing.T) {
	succeeded := func(l Lifecycle, s *State) {
		if l == LifecycleActive || l == LifecycleDegraded {
			s.Lifecycle, s.FailureStreak, s.BackoffUntil, s.NextRunAt = LifecycleActive, 0, nil, ptr(stateSlot)
		}
	}
	failed := func(l Lifecycle, s *State) {
		if l == LifecycleActive {
			// Second failure in a row: six hours.
			s.FailureStreak = 2
			s.BackoffUntil, s.NextRunAt = ptr(stateNow.Add(6*time.Hour)), ptr(stateNow.Add(6*time.Hour))
		}
	}
	kept := func(Lifecycle, *State) {}
	cases := []struct {
		outcome Outcome
		code    string
		change  func(Lifecycle, *State)
	}{
		{OutcomeSucceeded, "", succeeded},
		{OutcomeNothingToDo, "", succeeded},
		{OutcomeNoNewInput, "", succeeded},
		{OutcomeFailed, CodeModel, failed},
		{OutcomeFailed, CodeDailyBudget, kept},
		{OutcomeCancelled, "", kept},
		{OutcomeInterrupted, CodeInterrupted, kept},
	}
	for _, c := range cases {
		for _, l := range lifecycles {
			name := string(c.outcome) + " " + c.code + " while " + string(l)
			st := stateRunning(l, TriggerManual, time.Minute)
			if err := finish(&st, stateSchedule, stateFinished(TriggerManual, c.outcome, c.code), stateNow); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want := stateRunning(l, TriggerManual, time.Minute)
			stateWritten(&want, c.outcome, c.code)
			c.change(l, &want)
			stateCheck(t, name, st, want)
		}
	}
}

// [F1224-592] The backoff of the first failure, a backoff later than the next
// slot, and the third failure.
func stateBackoffCases(t *testing.T) {
	soon := stateSlot.Add(-time.Minute)
	cases := []struct {
		streak   int
		now      time.Time
		next     time.Time
		backoff  *time.Time
		want     Lifecycle
		unchange bool
	}{
		{0, stateNow, stateNow.Add(time.Hour), ptr(stateNow.Add(time.Hour)), LifecycleActive, false},
		{0, soon, stateSlot, ptr(soon.Add(time.Hour)), LifecycleActive, false},
		{2, stateNow, time.Time{}, nil, LifecycleDegraded, true},
	}
	for _, c := range cases {
		name := "failure " + strconv.Itoa(c.streak+1) + " at " + c.now.String()
		st := stateRunning(LifecycleActive, TriggerSchedule, time.Minute)
		st.FailureStreak = c.streak
		before := *st.NextRunAt
		if err := finish(&st, stateSchedule, stateFinished(TriggerSchedule, OutcomeFailed, CodeModel), c.now); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		next := c.next
		if c.unchange {
			next = before
		}
		if st.Lifecycle != c.want || st.FailureStreak != c.streak+1 || !st.NextRunAt.Equal(next) ||
			!reflect.DeepEqual(st.BackoffUntil, c.backoff) {
			t.Errorf("%s = %+v", name, st)
		}
	}
}

// [F1224-592] [F1224-593] A dry run writes only its preview; a run that lost its
// token writes nothing.
func stateDryRunAndTokenCases(t *testing.T) {
	st := stateRunning(LifecycleActive, TriggerDryRun, time.Minute)
	in := stateFinished(TriggerDryRun, OutcomeFailed, CodeModel)
	if err := finish(&st, stateSchedule, in, stateNow); err != nil {
		t.Fatalf("finish dry run: %v", err)
	}
	want := stateFull(LifecycleActive)
	want.LastDryRun = &DryRunResult{
		FinishedAt: stateNow, Outcome: OutcomeFailed, ErrorCode: CodeModel, CostMicroUSD: 42, Items: in.result.Preview,
	}
	stateCheck(t, "dry run", st, want)

	for name, st := range map[string]State{
		"another token": stateRunning(LifecycleActive, TriggerManual, time.Minute),
		"no token":      stateFull(LifecycleActive),
	} {
		before := st
		in := stateFinished(TriggerManual, OutcomeSucceeded, "")
		in.token = stateOther
		if err := finish(&st, stateSchedule, in, stateNow); !errors.Is(err, errLeaseLost) {
			t.Errorf("%s: err = %v", name, err)
		}
		stateCheck(t, name, st, before)
	}
}

// [F1224-592] [F1224-594] [F1224-595] Every transition, field by field.
func TestOperatorLifecycle_ManifestDrivenStateTransitions(t *testing.T) {
	first := initialState(Manifests()[0], stateNow)
	stateCheck(t, "initial", first, State{Lifecycle: LifecycleActive, NextRunAt: ptr(stateSlot), UpdatedAt: stateNow})

	t.Run("controls", stateControlCases)
	t.Run("claim", stateClaimCases)
	t.Run("expire", stateExpireCases)
	t.Run("finish", stateFinishCases)
	t.Run("backoff", stateBackoffCases)
	t.Run("dry run and token", stateDryRunAndTokenCases)

	st := State{}
	spend(&st, "2027-01-04", 5)
	spend(&st, "2027-01-04", 6)
	if st.SpendMicroUSD != 11 || spentOn(st, "2027-01-04") != 11 || spentOn(st, "2027-01-05") != 0 {
		t.Errorf("same day = %+v", st)
	}
	spend(&st, "2027-01-05", 1)
	if st.SpendMicroUSD != 1 || st.SpendDay != "2027-01-05" {
		t.Errorf("next day = %+v", st)
	}
}

// [F1224-592] The newest digests come first, without repeats, at most 100.
func TestOperatorState_MergeCursor(t *testing.T) {
	var old []string
	for i := range 100 {
		old = append(old, strconv.Itoa(i))
	}
	got := mergeCursor([]string{"new", "5", "new"}, old)
	if len(got) != 100 || got[0] != "new" || got[1] != "5" || got[2] != "0" || got[99] != "98" {
		t.Errorf("merged = %d %v ... %v", len(got), got[:3], got[len(got)-1])
	}
}
