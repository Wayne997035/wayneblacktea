package operator_test

// The Service against real stores. The clock is Options.Now and missions are
// held and released through channels; nothing waits by sleeping.

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/operator"
	"github.com/google/uuid"
)

const opWait = 20 * time.Second // only bounds a test that is already broken

var opTaipei = time.FixedZone("tpe", 8*60*60)

// opStart is Monday noon in Taipei; the next slots are the following weekend.
var opStart = time.Date(2027, 1, 4, 12, 0, 0, 0, opTaipei)

type opClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *opClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *opClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *opClock) Add(d time.Duration) { c.Set(c.Now().Add(d)) }

// opSpy passes through to a real store and reports what was written.
type opSpy struct {
	operator.Store
	finished   chan string   // a run's token was cleared
	beats      chan struct{} // a write that kept the token
	syncFails  atomic.Int32
	failWrites atomic.Bool
	gate       func() // called before every Update
}

func newSpy(s operator.Store) *opSpy {
	return &opSpy{Store: s, finished: make(chan string, 100), beats: make(chan struct{}, 100)}
}

var errSpy = errors.New("spy: store unavailable")

func (s *opSpy) Sync(ctx context.Context, ms []operator.Manifest, now time.Time, initial func(operator.Manifest) operator.State) error {
	if s.syncFails.Add(-1) >= 0 {
		return errSpy
	}
	return s.Store.Sync(ctx, ms, now, initial)
}

func (s *opSpy) Update(ctx context.Context, key string, fn func(*operator.State) error) error {
	if s.gate != nil {
		s.gate()
	}
	if s.failWrites.Load() {
		return errSpy
	}
	var before, after *uuid.UUID
	err := s.Store.Update(ctx, key, func(st *operator.State) error {
		before = st.RunToken
		err := fn(st)
		after = st.RunToken
		return err
	})
	if err == nil && before != nil {
		if after == nil {
			s.finished <- key
		} else {
			select {
			case s.beats <- struct{}{}:
			default:
			}
		}
	}
	return err
}

func opReceive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(opWait):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

type opRun struct {
	ctx context.Context
	rc  operator.RunContext
}

// opHeld is a mission the test holds: every run announces itself on started and
// returns what the test sends on done.
type opHeld struct {
	started chan opRun
	done    chan operator.Result
	runs    atomic.Int32
}

// newHeld is followed by t.Cleanup(h.release) after the Services are built, so
// that held missions return before the Services shut down.
func newHeld() *opHeld {
	return &opHeld{started: make(chan opRun, 100), done: make(chan operator.Result)}
}

func (h *opHeld) release() { close(h.done) }

func (h *opHeld) mission(ctx context.Context, rc operator.RunContext) operator.Result {
	h.runs.Add(1)
	h.started <- opRun{ctx: ctx, rc: rc}
	return <-h.done
}

var opKeys = []string{
	operator.KeyActivityReview, operator.KeyActivityDigest, operator.KeyKnowledgeDigest, operator.KeyPlaybookReview,
}

// opAll gives every operator the same mission.
func opAll(m operator.Mission) map[string]operator.Mission {
	out := map[string]operator.Mission{}
	for _, k := range opKeys {
		out[k] = m
	}
	return out
}

// opService builds a Service that is shut down with the test.
func opService(t *testing.T, o operator.Options) *operator.Service {
	t.Helper()
	if o.ShutdownWait == 0 {
		o.ShutdownWait = opWait
	}
	s := operator.NewService(o)
	t.Cleanup(s.Shutdown)
	return s
}

func opSync(t *testing.T, s *operator.Service) {
	t.Helper()
	if err := s.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

type opControl func(context.Context, string) (operator.View, error)

func opDo(t *testing.T, control opControl, key string) operator.View {
	t.Helper()
	v, err := control(context.Background(), key)
	if err != nil {
		t.Fatalf("control %s: %v", key, err)
	}
	return v
}

func opRecord(t *testing.T, s operator.Store, key string) operator.State {
	t.Helper()
	recs, err := s.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, r := range recs {
		if r.Key == key {
			return r.State
		}
	}
	t.Fatalf("no operator %s in %d records", key, len(recs))
	return operator.State{}
}

func opView(t *testing.T, s *operator.Service, key string) operator.View {
	t.Helper()
	o, err := s.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, v := range o.Operators {
		if v.Key == key {
			return v
		}
	}
	t.Fatalf("no operator %s", key)
	return operator.View{}
}

func opSucceeded() operator.Result { return operator.Result{Outcome: operator.OutcomeSucceeded} }

// opSlot is the first activity_review slot after opStart.
var opSlot = time.Date(2027, 1, 9, 23, 0, 0, 0, opTaipei)

// opOnly gives a mission to activity_review alone.
func opOnly(m operator.Mission) map[string]operator.Mission {
	return map[string]operator.Mission{operator.KeyActivityReview: m}
}

// [F1224-590] [F1224-593] Disabled stays disabled over a restart on a new
// connection, and a due Tick does not run it.
func TestOperatorState_DisabledSurvivesProcessRestart(t *testing.T) {
	opEachBackend(t, func(t *testing.T, open opOpen) {
		ws := uuid.New()
		clk := &opClock{now: opStart}
		storeOf, closeDB := open(t)
		first := opService(t, operator.Options{Store: storeOf(&ws), Now: clk.Now})
		opDo(t, first.Disable, operator.KeyActivityReview)
		first.Shutdown()
		closeDB()

		storeOf, _ = open(t)
		var runs atomic.Int32
		s := opService(t, operator.Options{
			Store: storeOf(&ws), Now: clk.Now,
			Missions: opOnly(func(context.Context, operator.RunContext) operator.Result {
				runs.Add(1)
				return opSucceeded()
			}),
		})
		clk.Set(opSlot.Add(time.Minute))
		s.Tick(context.Background())
		if got := opView(t, s, operator.KeyActivityReview); got.Lifecycle != operator.LifecycleDisabled {
			t.Errorf("lifecycle after the restart = %s", got.Lifecycle)
		}
		s.Shutdown() // every started mission has returned
		if got := runs.Load(); got != 0 {
			t.Errorf("a disabled operator ran %d times", got)
		}
	})
}

// [F1224-594] A process killed mid-run leaves a lease; once it has passed, the
// run shows as not running and Tick records it as interrupted, without a retry.
func TestOperatorTick_ExpiredLeaseMarkedInterrupted(t *testing.T) {
	key := operator.KeyActivityReview
	for _, trigger := range []operator.Trigger{operator.TriggerManual, operator.TriggerDryRun} {
		t.Run(string(trigger), func(t *testing.T) {
			storeOf, _ := opSQLiteBackend(t)(t)
			store := storeOf(nil)
			clk := &opClock{now: opStart}
			// The killed process: its mission never returns while the test looks.
			dead := newHeld()
			killed := opService(t, operator.Options{Store: store, Missions: opOnly(dead.mission), Now: clk.Now})
			t.Cleanup(dead.release)
			start := killed.Run
			if trigger == operator.TriggerDryRun {
				start = killed.DryRun
			}
			opDo(t, start, key)
			opReceive(t, dead.started, "the mission")
			if err := opRecordFailure(t, store, key); err != nil {
				t.Fatalf("give the operator a failure streak: %v", err)
			}

			var runs atomic.Int32
			s := opService(t, operator.Options{
				Store: store, Now: clk.Now,
				Missions: opOnly(func(context.Context, operator.RunContext) operator.Result {
					runs.Add(1)
					return opSucceeded()
				}),
			})
			clk.Add(2*time.Minute + time.Second)
			if v := opView(t, s, key); v.Status != "active" || v.LastRun != nil {
				t.Errorf("view with an expired lease = %+v %+v", v, v.LastRun)
			}
			s.Tick(context.Background())
			st := opRecord(t, store, key)
			if st.RunToken != nil || st.LeaseUntil != nil || st.FailureStreak != 1 || st.Lifecycle != operator.LifecycleActive {
				t.Errorf("state after Tick = %+v", st)
			}
			opCheckKilled(t, trigger, opView(t, s, key).LastRun)
			s.Shutdown()
			if got := runs.Load(); got != 0 {
				t.Errorf("the interrupted run was run again %d times", got)
			}
		})
	}
}

// opCheckKilled checks what a killed run left: a killed dry run nothing, any
// other an interrupted run that ended when its lease did.
func opCheckKilled(t *testing.T, trigger operator.Trigger, last *operator.LastRun) {
	t.Helper()
	if trigger == operator.TriggerDryRun {
		if last != nil {
			t.Errorf("a killed dry run left a last run: %+v", last)
		}
		return
	}
	if last == nil || last.Outcome != operator.OutcomeInterrupted || last.ErrorCode != operator.CodeInterrupted ||
		!last.FinishedAt.Equal(opStart.Add(2*time.Minute)) {
		t.Errorf("last run = %+v", last)
	}
}

func opRecordFailure(t *testing.T, s operator.Store, key string) error {
	t.Helper()
	return s.Update(context.Background(), key, func(st *operator.State) error {
		st.FailureStreak = 1
		return nil
	})
}

// [F1224-594] Three slots passed while nothing ran: one run, not three, and the
// slot moves on already at the claim.
func TestOperatorTick_CatchesUpOnce(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	h := newHeld()
	s := opService(t, operator.Options{Store: spy, Missions: opOnly(h.mission), Now: clk.Now})
	t.Cleanup(h.release)
	key := operator.KeyActivityReview
	s.Tick(context.Background())
	if st := opRecord(t, spy, key); st.RunToken != nil {
		t.Fatalf("a run before its slot: %+v", st)
	}

	clk.Set(opSlot.AddDate(0, 0, 15)) // past the slots of the 9th, 16th and 23rd
	s.Tick(context.Background())
	run := opReceive(t, h.started, "the mission")
	if run.rc.Trigger != operator.TriggerSchedule || run.rc.DryRun {
		t.Errorf("run = %+v", run.rc)
	}
	// The end of the run moves the slot too, so look while it is still going.
	want := opSlot.AddDate(0, 0, 21)
	if st := opRecord(t, spy, key); st.NextRunAt == nil || !st.NextRunAt.Equal(want) {
		t.Fatalf("next run during the run = %v, want %v", st.NextRunAt, want)
	}
	h.done <- opSucceeded()
	opReceive(t, spy.finished, "the finish")
	s.Tick(context.Background())
	s.Tick(context.Background())
	s.Shutdown()
	if got := h.runs.Load(); got != 1 {
		t.Errorf("mission runs = %d", got)
	}
}

// [F1224-591] A database that is down at start is retried by each Tick until the
// sync has worked once.
func TestOperatorTick_RetriesSync(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	spy.syncFails.Store(2)
	clk := &opClock{now: opStart}
	h := newHeld()
	s := opService(t, operator.Options{Store: spy, Missions: opOnly(h.mission), Now: clk.Now})
	t.Cleanup(h.release)

	records := func() int {
		recs, err := spy.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		return len(recs)
	}
	for i, want := range []int{0, 0, 4} {
		s.Tick(context.Background())
		if got := records(); got != want {
			t.Fatalf("records after Tick %d = %d, want %d", i+1, got, want)
		}
	}
	clk.Set(opSlot)
	s.Tick(context.Background())
	opReceive(t, h.started, "the run at its slot")
	h.done <- opSucceeded()
	opReceive(t, spy.finished, "the finish")
	if got := h.runs.Load(); got != 1 {
		t.Errorf("mission runs = %d", got)
	}
}

// [F1224-591] Sync creates active operators, and a later Sync leaves what the
// user set. Workspaces do not see each other.
func TestOperatorSync_CreatesActiveAndKeepsUserState(t *testing.T) {
	opEachBackend(t, func(t *testing.T, open opOpen) {
		storeOf, _ := open(t)
		ws, other := uuid.New(), uuid.New()
		store := storeOf(&ws)
		clk := &opClock{now: opStart}
		first := opService(t, operator.Options{Store: store, Now: clk.Now})
		opSync(t, first)

		opCheckNew(t, store, ws)

		opDo(t, first.Pause, operator.KeyActivityReview)
		opDo(t, first.Disable, operator.KeyActivityDigest)
		before, err := store.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		clk.Add(30 * 24 * time.Hour)
		opSync(t, opService(t, operator.Options{Store: store, Now: clk.Now}))
		after, err := store.List(context.Background())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Errorf("a second sync changed the state:\n before %+v\n after  %+v", before, after)
		}
		if got := opRecord(t, store, operator.KeyActivityReview).Lifecycle; got != operator.LifecyclePaused {
			t.Errorf("paused operator = %s", got)
		}
		if got := opRecord(t, store, operator.KeyActivityDigest).Lifecycle; got != operator.LifecycleDisabled {
			t.Errorf("disabled operator = %s", got)
		}

		opCheckIsolated(t, storeOf(&other), clk)
	})
}

// opCheckNew checks the four rows of a first sync at opStart.
func opCheckNew(t *testing.T, store operator.Store, ws uuid.UUID) {
	t.Helper()
	recs, err := store.List(context.Background())
	if err != nil || len(recs) != 4 {
		t.Fatalf("records = %d, %v; want 4", len(recs), err)
	}
	slots := map[string]time.Time{
		operator.KeyActivityReview:  opSlot,
		operator.KeyActivityDigest:  opSlot,
		operator.KeyKnowledgeDigest: time.Date(2027, 1, 10, 1, 0, 0, 0, opTaipei),
		operator.KeyPlaybookReview:  time.Date(2027, 1, 10, 3, 0, 0, 0, opTaipei),
	}
	for _, r := range recs {
		next := r.State.NextRunAt
		if r.ID != operator.RowID(ws, r.Key) || r.State.Lifecycle != operator.LifecycleActive ||
			next == nil || !next.Equal(slots[r.Key]) || next.Location() != time.UTC {
			t.Errorf("new %s = %+v", r.Key, r)
		}
	}
}

// opCheckIsolated syncs a second workspace over the same database.
func opCheckIsolated(t *testing.T, theirs operator.Store, clk *opClock) {
	t.Helper()
	if recs, err := theirs.List(context.Background()); err != nil || len(recs) != 0 {
		t.Fatalf("another workspace before its sync = %d, %v", len(recs), err)
	}
	opSync(t, opService(t, operator.Options{Store: theirs, Now: clk.Now}))
	if got := opRecord(t, theirs, operator.KeyActivityDigest).Lifecycle; got != operator.LifecycleActive {
		t.Errorf("another workspace = %s", got)
	}
	err := theirs.Update(context.Background(), "unknown", func(*operator.State) error { return nil })
	if !errors.Is(err, operator.ErrUnknownOperator) {
		t.Errorf("Update of an unknown key = %v", err)
	}
}

// [F1224-593] Twenty callers over two Services start exactly one run. Every
// Update waits until all of them have passed the pre-check, so only the claim
// can tell them apart.
func TestOperatorClaim_ConcurrentSingleWinner(t *testing.T) {
	const callers = 20
	opEachBackend(t, func(t *testing.T, open opOpen) {
		storeOf, _ := open(t)
		ws := uuid.New()
		store := storeOf(&ws)
		var listed atomic.Int32
		all := make(chan struct{})
		counting := &opCounting{Store: store, onList: func() {
			if listed.Add(1) == callers {
				close(all)
			}
		}}
		spy := newSpy(counting)
		spy.gate = func() {
			select {
			case <-all:
			case <-time.After(opWait):
			}
		}
		clk := &opClock{now: opStart}
		h := newHeld()
		services := make([]*operator.Service, 2)
		for i := range services {
			services[i] = opService(t, operator.Options{Store: spy, Missions: opAll(h.mission), Now: clk.Now})
			opSync(t, services[i])
		}
		t.Cleanup(h.release)

		errs := make(chan error, callers)
		for i := range callers {
			go func() {
				_, err := services[i%2].Run(context.Background(), operator.KeyActivityReview)
				errs <- err
			}()
		}
		var won, running int
		for range callers {
			switch err := opReceive(t, errs, "a Run"); {
			case err == nil:
				won++
			case errors.Is(err, operator.ErrAlreadyRunning):
				running++
			default:
				t.Errorf("Run = %v", err)
			}
		}
		if won != 1 || running != callers-1 {
			t.Fatalf("won = %d, already running = %d", won, running)
		}
		opReceive(t, h.started, "the mission")
		h.done <- opSucceeded()
		opReceive(t, spy.finished, "the finish")
		for _, s := range services {
			s.Shutdown()
		}
		if got := h.runs.Load(); got != 1 {
			t.Errorf("mission runs = %d", got)
		}
	})
}

// opCounting reports every List.
type opCounting struct {
	operator.Store
	onList func()
}

func (c *opCounting) List(ctx context.Context) ([]operator.Record, error) {
	defer c.onList()
	return c.Store.List(ctx)
}

// [F1224-593] The heartbeat moves the lease on; once someone else holds the
// token the run is cancelled and its end is not written over the new one.
func TestOperatorHeartbeat_KeepsAndLosesLease(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	h := newHeld()
	s := opService(t, operator.Options{Store: spy, Missions: opAll(h.mission), Now: clk.Now, Heartbeat: 2 * time.Millisecond})
	t.Cleanup(h.release)
	key := operator.KeyActivityReview
	opDo(t, s.Run, key)
	run := opReceive(t, h.started, "the mission")

	clk.Add(time.Hour)
	for len(spy.beats) > 0 {
		<-spy.beats
	}
	// The first beat after the drain may have read the clock before the Add.
	opReceive(t, spy.beats, "a heartbeat")
	opReceive(t, spy.beats, "a second heartbeat")
	if got, want := opRecord(t, spy, key).LeaseUntil, clk.Now().Add(2*time.Minute); got == nil || !got.Equal(want) {
		t.Fatalf("lease = %v, want %v", got, want)
	}
	if run.ctx.Err() != nil {
		t.Fatalf("a run with its lease was cancelled: %v", context.Cause(run.ctx))
	}

	theirs := uuid.New()
	err := spy.Store.Update(context.Background(), key, func(st *operator.State) error {
		st.RunToken = &theirs
		return nil
	})
	if err != nil {
		t.Fatalf("replace the token: %v", err)
	}
	opReceive(t, run.ctx.Done(), "the run to be cancelled")
	outcome, code, stopped := operator.StopReason(run.ctx, nil)
	if !stopped || outcome != operator.OutcomeInterrupted || code != operator.CodeInterrupted {
		t.Errorf("StopReason = %s %s %v", outcome, code, stopped)
	}
	h.done <- opSucceeded()
	s.Shutdown() // waits for the finish
	st := opRecord(t, spy, key)
	if st.RunToken == nil || *st.RunToken != theirs || st.LastOutcome != "" {
		t.Errorf("the old run wrote over the new one: %+v", st)
	}
}

// [F1224-593] Pausing does not stop the run in progress, and its end does not
// undo the pause.
func TestOperatorPause_DuringRun_KeepsResultAndStaysPaused(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	h := newHeld()
	s := opService(t, operator.Options{Store: spy, Missions: opAll(h.mission), Now: clk.Now})
	t.Cleanup(h.release)
	key := operator.KeyActivityReview
	if v := opDo(t, s.Run, key); v.Status != "running" {
		t.Errorf("view of a started run = %+v", v)
	}
	run := opReceive(t, h.started, "the mission")
	if err := run.rc.Allow(); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if v := opDo(t, s.Pause, key); v.Lifecycle != operator.LifecyclePaused || v.Status != "running" {
		t.Errorf("view after pause = %+v", v)
	}
	if err := run.rc.CanWrite(); err != nil {
		t.Errorf("CanWrite of a paused run = %v", err)
	}
	if run.ctx.Err() != nil {
		t.Errorf("pause cancelled the run: %v", context.Cause(run.ctx))
	}
	res := opSucceeded()
	res.Proposals = 2
	h.done <- res
	opReceive(t, spy.finished, "the finish")
	v := opView(t, s, key)
	if v.Lifecycle != operator.LifecyclePaused || v.Status != "paused" || v.NextRunAt != nil ||
		v.LastRun == nil || v.LastRun.Proposals != 2 || v.LastRun.Outcome != operator.OutcomeSucceeded {
		t.Errorf("view after the run = %+v %+v", v, v.LastRun)
	}
}

// [F1224-593] Disabling stops the run: at once in the same process, and at the
// next Allow or CanWrite when another process disabled it.
func TestOperatorDisable_DuringRun_StopsWrites(t *testing.T) {
	setup := func(t *testing.T) (s, other *operator.Service, spy *opSpy, h *opHeld, run opRun) {
		t.Helper()
		storeOf, _ := opSQLiteBackend(t)(t)
		spy = newSpy(storeOf(nil))
		clk := &opClock{now: opStart}
		h = newHeld()
		s = opService(t, operator.Options{Store: spy, Missions: opAll(h.mission), Now: clk.Now})
		other = opService(t, operator.Options{Store: spy.Store, Now: clk.Now})
		t.Cleanup(h.release)
		opDo(t, s.Run, operator.KeyActivityReview)
		return s, other, spy, h, opReceive(t, h.started, "the mission")
	}
	cancelled := func(t *testing.T, run opRun, err error) {
		t.Helper()
		outcome, code, stopped := operator.StopReason(run.ctx, err)
		if !stopped || outcome != operator.OutcomeCancelled || code != "" {
			t.Errorf("StopReason = %s %q %v", outcome, code, stopped)
		}
	}

	t.Run("same process", func(t *testing.T) {
		s, _, spy, h, run := setup(t)
		if err := run.rc.Allow(); err != nil {
			t.Fatalf("first Allow: %v", err)
		}
		opDo(t, s.Disable, operator.KeyActivityReview)
		opReceive(t, run.ctx.Done(), "the run to be cancelled")
		cancelled(t, run, nil)
		if run.rc.Allow() == nil || run.rc.CanWrite() == nil {
			t.Error("a disabled run may still call or write")
		}
		h.done <- operator.Result{Outcome: operator.OutcomeCancelled}
		opReceive(t, spy.finished, "the finish")
		v := opView(t, s, operator.KeyActivityReview)
		if v.Lifecycle != operator.LifecycleDisabled || v.LastRun.Outcome != operator.OutcomeCancelled {
			t.Errorf("view after the run = %+v %+v", v, v.LastRun)
		}
	})
	t.Run("another process, CanWrite only", func(t *testing.T) {
		_, other, _, _, run := setup(t)
		opDo(t, other.Disable, operator.KeyActivityReview)
		err := run.rc.CanWrite()
		if err == nil {
			t.Fatal("CanWrite after another process disabled = nil")
		}
		cancelled(t, run, err)
	})
	t.Run("another process, Allow only", func(t *testing.T) {
		_, other, _, _, run := setup(t)
		opDo(t, other.Disable, operator.KeyActivityReview)
		err := run.rc.Allow()
		if err == nil {
			t.Fatal("Allow after another process disabled = nil")
		}
		cancelled(t, run, err)
	})
}

// opScript runs whatever next is set to when the run starts, and waits for the
// run to be recorded.
type opScript struct {
	t    *testing.T
	spy  *opSpy
	next func(context.Context, operator.RunContext) operator.Result
}

func newScript(t *testing.T, spy *opSpy) *opScript { return &opScript{t: t, spy: spy} }

func (p *opScript) mission(ctx context.Context, rc operator.RunContext) operator.Result {
	return p.next(ctx, rc)
}

func (p *opScript) run(control opControl, key string, next operator.Mission) {
	p.t.Helper()
	p.next = next
	opDo(p.t, control, key)
	opReceive(p.t, p.spy.finished, "the finish")
}

func opFailed(digests ...string) operator.Result {
	return operator.Result{Outcome: operator.OutcomeFailed, ErrorCode: operator.CodeModel, Digests: digests}
}

// [F1224-592] One hour, then six, then no more scheduled runs; a manual success
// brings the operator back.
func TestOperatorFailureStreak_DegradesAtThree(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	var runs atomic.Int32
	result := opFailed()
	s := opService(t, operator.Options{
		Store: spy, Now: clk.Now,
		Missions: opOnly(func(context.Context, operator.RunContext) operator.Result {
			runs.Add(1)
			return result
		}),
	})
	key := operator.KeyActivityReview
	opSync(t, s)
	clk.Set(opSlot)
	for i, wait := range []time.Duration{time.Hour, 6 * time.Hour} {
		s.Tick(context.Background())
		opReceive(t, spy.finished, "the finish")
		due := clk.Now().Add(wait)
		opCheckBackoff(t, opView(t, s, key), i+1, due)
		clk.Set(due)
	}
	s.Tick(context.Background())
	opReceive(t, spy.finished, "the finish")
	v := opView(t, s, key)
	if v.Lifecycle != operator.LifecycleDegraded || v.FailureStreak != 3 || v.NextRunAt != nil || v.BackoffUntil != nil {
		t.Fatalf("after failure 3 = %+v", v)
	}
	clk.Add(14 * 24 * time.Hour)
	s.Tick(context.Background())
	if st := opRecord(t, spy, key); st.RunToken != nil || runs.Load() != 3 {
		t.Fatalf("a degraded operator was claimed: %d runs, %+v", runs.Load(), st)
	}
	result = opSucceeded()
	opDo(t, s.Run, key)
	opReceive(t, spy.finished, "the finish")
	if v := opView(t, s, key); v.Lifecycle != operator.LifecycleActive || v.FailureStreak != 0 {
		t.Errorf("after a manual success = %+v", v)
	}
}

func opCheckBackoff(t *testing.T, v operator.View, streak int, due time.Time) {
	t.Helper()
	if v.FailureStreak != streak || v.Lifecycle != operator.LifecycleActive || v.BackoffUntil == nil ||
		!v.BackoffUntil.Equal(due) || v.NextRunAt == nil || !v.NextRunAt.Equal(due) {
		t.Fatalf("after failure %d = %+v", streak, v)
	}
}

// [F1224-592] The digests a run handled are kept however it ended, except by a
// dry run; the oldest leaves after 100.
func TestOperatorCursor_KeptOnFailure(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	script := newScript(t, spy)
	options := operator.Options{Store: spy, Missions: opOnly(script.mission), Now: clk.Now, ShutdownWait: opWait}
	s := opService(t, options)
	key := operator.KeyActivityReview

	var seen []string
	report := func(res operator.Result) operator.Mission {
		return func(_ context.Context, rc operator.RunContext) operator.Result {
			seen = rc.Cursor
			return res
		}
	}
	wantSeen := func(want ...string) {
		t.Helper()
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("cursor = %v, want %v", seen, want)
		}
	}
	script.run(s.Run, key, report(opFailed("failed")))
	script.run(s.Run, key, func(_ context.Context, rc operator.RunContext) operator.Result {
		seen = rc.Cursor
		opDo(t, s.Disable, key)
		return operator.Result{Outcome: operator.OutcomeCancelled, Digests: []string{"cancelled"}}
	})
	wantSeen("failed")
	opDo(t, s.Resume, key)

	started := make(chan struct{})
	script.next = func(ctx context.Context, rc operator.RunContext) operator.Result {
		seen = rc.Cursor
		close(started)
		<-ctx.Done()
		return operator.Result{Outcome: operator.OutcomeInterrupted, ErrorCode: operator.CodeInterrupted, Digests: []string{"interrupted"}}
	}
	opDo(t, s.Run, key)
	opReceive(t, started, "the mission")
	s.Shutdown()
	opReceive(t, spy.finished, "the finish")
	wantSeen("cancelled", "failed")

	s = opService(t, options)
	script.run(s.DryRun, key, report(operator.Result{Outcome: operator.OutcomeSucceeded, Digests: []string{"dry"}}))
	wantSeen("interrupted", "cancelled", "failed")
	many := make([]string, 98)
	for i := range many {
		many[i] = uuid.NewString()
	}
	res := opSucceeded()
	res.Digests = many
	script.run(s.Run, key, report(res))
	wantSeen("interrupted", "cancelled", "failed")
	script.run(s.Run, key, report(opSucceeded()))
	if len(seen) != 100 || seen[0] != many[0] || seen[98] != "interrupted" || seen[99] != "cancelled" {
		t.Errorf("cursor after 101 digests = %d, ends %v", len(seen), seen[max(0, len(seen)-3):])
	}
}

// opStopped is what StopReason says about an error from Allow.
type opStopped struct {
	outcome operator.Outcome
	code    string
}

func opReason(ctx context.Context, err error) opStopped {
	outcome, code, _ := operator.StopReason(ctx, err)
	return opStopped{outcome, code}
}

// [F1224-595] Five calls a run, US$0.03 a run, and a time limit.
func TestOperatorBudget_PerRunCallsAndCost(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	script := newScript(t, spy)
	options := operator.Options{Store: spy, Missions: opOnly(script.mission), Now: clk.Now}
	s := opService(t, options)
	key := operator.KeyActivityReview

	// spendEach asks for six calls and spends micro on each it gets.
	spendEach := func(micro int64) (int, opStopped) {
		var calls int
		var stopped opStopped
		script.run(s.Run, key, func(ctx context.Context, rc operator.RunContext) operator.Result {
			for range 6 {
				if err := rc.Allow(); err != nil {
					stopped = opReason(ctx, err)
					break
				}
				calls++
				if err := rc.AddSpend(micro); err != nil {
					t.Errorf("AddSpend: %v", err)
				}
			}
			return opSucceeded()
		})
		return calls, stopped
	}
	if calls, got := spendEach(0); calls != 5 || got != (opStopped{operator.OutcomeFailed, operator.CodeMaxCalls}) {
		t.Errorf("free calls = %d, %+v", calls, got)
	}
	if calls, got := spendEach(16_000); calls != 2 || got != (opStopped{operator.OutcomeFailed, operator.CodeMaxCost}) {
		t.Errorf("calls of 16000 = %d, %+v", calls, got)
	}
	// Exactly the limit is spent.
	if calls, got := spendEach(15_000); calls != 2 || got.code != operator.CodeMaxCost {
		t.Errorf("calls of 15000 = %d, %+v", calls, got)
	}

	options.MaxDuration = 20 * time.Millisecond
	s = opService(t, options)
	var got opStopped
	var allowed opStopped
	script.run(s.Run, key, func(ctx context.Context, rc operator.RunContext) operator.Result {
		select {
		case <-ctx.Done():
		case <-time.After(opWait):
		}
		got = opReason(ctx, nil)
		allowed = opReason(ctx, rc.Allow())
		return operator.Result{Outcome: got.outcome, ErrorCode: got.code}
	})
	want := opStopped{operator.OutcomeFailed, operator.CodeMaxDuration}
	if got != want || allowed != want {
		t.Errorf("past the time limit = %+v, Allow %+v", got, allowed)
	}
}

// [F1224-595] The day's US$0.10 is shared by all operators and starts over at
// midnight in Taipei.
func TestOperatorBudget_DailyCapAcrossOperators(t *testing.T) {
	opEachBackend(t, func(t *testing.T, open opOpen) {
		storeOf, _ := open(t)
		ws := uuid.New()
		spy := newSpy(storeOf(&ws))
		// Sunday: Taipei is still on the same UTC date at 10:00, and on the
		// date before it at 00:30 on Monday.
		clk := &opClock{now: time.Date(2027, 1, 10, 0, 0, 0, 0, opTaipei)}
		var spending atomic.Int64
		reasons := make(chan opStopped, 10)
		s := opService(t, operator.Options{
			Store: spy, Now: clk.Now,
			Missions: opAll(func(ctx context.Context, rc operator.RunContext) operator.Result {
				got := opReason(ctx, rc.Allow())
				reasons <- got
				if got != (opStopped{}) {
					return operator.Result{Outcome: got.outcome, ErrorCode: got.code}
				}
				if err := rc.AddSpend(spending.Load()); err != nil {
					t.Errorf("AddSpend: %v", err)
				}
				return opSucceeded()
			}),
		})
		opSync(t, s)
		clk.Set(time.Date(2027, 1, 10, 10, 0, 0, 0, opTaipei))
		run := func(key string, micro int64) {
			t.Helper()
			spending.Store(micro)
			opDo(t, s.Run, key)
			opReceive(t, spy.finished, "the finish")
			if got := opReceive(t, reasons, "the reason"); got != (opStopped{}) {
				t.Fatalf("Allow of %s = %+v", key, got)
			}
		}
		run(operator.KeyActivityReview, 60_000)
		run(operator.KeyActivityDigest, 40_000)

		third := operator.KeyKnowledgeDigest
		if _, err := s.Run(context.Background(), third); !errors.Is(err, operator.ErrDailyBudget) {
			t.Errorf("Run with the day spent = %v", err)
		}
		s.Tick(context.Background()) // knowledge_digest and playbook_review are due
		spent := opStopped{operator.OutcomeFailed, operator.CodeDailyBudget}
		for range 2 {
			if got := opReceive(t, reasons, "a scheduled run"); got != spent {
				t.Fatalf("Allow with the day spent = %+v", got)
			}
			opReceive(t, spy.finished, "the finish")
		}
		opCheckSkippedForBudget(t, opView(t, s, third))

		clk.Set(time.Date(2027, 1, 11, 0, 30, 0, 0, opTaipei))
		o, err := s.List(context.Background())
		if err != nil || o.DailySpentMicroUSD != 0 || o.DailyLimitMicroUSD != 100_000 {
			t.Errorf("overview after midnight = %+v, %v", o, err)
		}
		run(third, 1)
	})
}

// opCheckSkippedForBudget checks a knowledge_digest that came due on the 10th
// with the day spent: its slot moved on and nothing counts against it.
func opCheckSkippedForBudget(t *testing.T, v operator.View) {
	t.Helper()
	next := time.Date(2027, 1, 17, 1, 0, 0, 0, opTaipei)
	if v.Lifecycle != operator.LifecycleActive || v.FailureStreak != 0 || v.LastRun == nil ||
		v.LastRun.ErrorCode != operator.CodeDailyBudget || v.NextRunAt == nil || !v.NextRunAt.Equal(next) {
		t.Errorf("the third operator = %+v %+v", v, v.LastRun)
	}
}

// [F1224-595] A model without a price is charged, never counted as free.
func TestOperatorBudget_UnpricedModelCounted(t *testing.T) {
	cases := []struct {
		model string
		want  int64
	}{
		{"a-model-nobody-priced", 10_000},
		{"", 10_000},
		{"claude-haiku-5-5", 200},
		{"openrouter/free", 0},
	}
	for _, c := range cases {
		if got := operator.CallCost(c.model, 1000, 200); got != c.want {
			t.Errorf("CallCost(%q) = %d, want %d", c.model, got, c.want)
		}
	}
}

// [F1224-595] A cost that cannot be written down fails AddSpend and ends the run.
func TestOperatorBudget_SpendFailureStopsRun(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	script := newScript(t, spy)
	s := opService(t, operator.Options{Store: spy, Missions: opOnly(script.mission), Now: clk.Now})
	script.run(s.Run, operator.KeyActivityReview, func(ctx context.Context, rc operator.RunContext) operator.Result {
		if err := rc.Allow(); err != nil {
			t.Errorf("first Allow: %v", err)
		}
		spy.failWrites.Store(true)
		err := rc.AddSpend(5)
		spy.failWrites.Store(false)
		if err == nil {
			t.Error("AddSpend that could not write = nil")
		}
		want := opStopped{operator.OutcomeFailed, operator.CodeState}
		if got := opReason(ctx, rc.Allow()); got != want {
			t.Errorf("Allow after the failed AddSpend = %+v", got)
		}
		return operator.Result{Outcome: operator.OutcomeFailed, ErrorCode: operator.CodeState}
	})
}

// [F1224-596] What a run cost and reported is what the user sees: the sum of
// AddSpend, and a run id only when a runtime_runs row exists.
func TestOperatorRun_RecordsResult(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	ws := uuid.New()
	spy := newSpy(storeOf(&ws))
	clk := &opClock{now: opStart}
	script := newScript(t, spy)
	s := opService(t, operator.Options{Store: spy, Missions: opOnly(script.mission), Now: clk.Now})
	key := operator.KeyActivityReview
	var rc operator.RunContext
	spending := func(res operator.Result, costs ...int64) operator.Mission {
		return func(_ context.Context, got operator.RunContext) operator.Result {
			rc = got
			for _, c := range costs {
				if err := got.AddSpend(c); err != nil {
					t.Errorf("AddSpend: %v", err)
				}
			}
			clk.Add(time.Second)
			return res
		}
	}
	res := operator.Result{Outcome: operator.OutcomeSucceeded, Proposals: 2, Recorded: true}
	script.run(s.Run, key, spending(res, 16_000, 16_000))
	opCheckFirstRun(t, opView(t, s, key), rc, ws)

	res.Recorded = false
	script.run(s.Run, key, spending(res))
	if got := opView(t, s, key).LastRun; got.RunID != nil || got.CostMicroUSD != 0 {
		t.Errorf("unrecorded run = %+v", got)
	}

	lastRun := opView(t, s, key).LastRun
	items := []operator.PreviewItem{{Type: "knowledge", Title: "a title", Content: "a body"}}
	script.run(s.DryRun, key, spending(operator.Result{Outcome: operator.OutcomeSucceeded, Preview: items}, 200))
	v := opView(t, s, key)
	if v.DryRun == nil || v.DryRun.CostMicroUSD != 200 || v.DryRun.Outcome != operator.OutcomeSucceeded ||
		!reflect.DeepEqual(v.DryRun.Items, items) || !rc.DryRun || rc.Trigger != operator.TriggerDryRun {
		t.Errorf("dry run = %+v", v.DryRun)
	}
	if !reflect.DeepEqual(v.LastRun, lastRun) {
		t.Errorf("a dry run changed the last run: %+v", v.LastRun)
	}

	failed := operator.Result{Outcome: operator.OutcomeFailed, ErrorCode: operator.CodeModel}
	script.run(s.DryRun, key, spending(failed))
	opCheckFailedDryRun(t, opView(t, s, key))
}

// opCheckFirstRun checks a run of one second that spent 16000 twice.
func opCheckFirstRun(t *testing.T, v operator.View, rc operator.RunContext, ws uuid.UUID) {
	t.Helper()
	want := &operator.LastRun{
		StartedAt: opStart.UTC(), FinishedAt: opStart.Add(time.Second).UTC(),
		Outcome: operator.OutcomeSucceeded, Proposals: 2, CostMicroUSD: 32_000, RunID: &rc.RunID,
	}
	if !reflect.DeepEqual(v.LastRun, want) || v.TodaySpentMicroUSD != 32_000 {
		t.Errorf("last run = %+v, today %d; want %+v", v.LastRun, v.TodaySpentMicroUSD, want)
	}
	if rc.RunID == uuid.Nil || rc.OperatorID != operator.RowID(ws, v.Key) || rc.Key != v.Key ||
		rc.Trigger != operator.TriggerManual || rc.DryRun {
		t.Errorf("run context = %+v", rc)
	}
}

func opCheckFailedDryRun(t *testing.T, v operator.View) {
	t.Helper()
	if v.DryRun.Outcome != operator.OutcomeFailed || v.DryRun.ErrorCode != operator.CodeModel ||
		v.DryRun.Items == nil || len(v.DryRun.Items) != 0 || v.FailureStreak != 0 {
		t.Errorf("failed dry run = %+v", v.DryRun)
	}
}

// [F1224-597] Shutting down records the run as interrupted before returning,
// and nothing starts afterwards. A mission that ignores it does not hold the
// process up.
func TestOperatorService_ShutdownInterrupts(t *testing.T) {
	key := operator.KeyActivityReview
	t.Run("waits for the run", func(t *testing.T) {
		storeOf, _ := opSQLiteBackend(t)(t)
		store := storeOf(nil)
		clk := &opClock{now: opStart}
		var runs atomic.Int32
		started, cancelled, release := make(chan struct{}, 10), make(chan struct{}, 10), make(chan struct{})
		s := opService(t, operator.Options{
			Store: store, Now: clk.Now,
			Missions: opOnly(func(ctx context.Context, _ operator.RunContext) operator.Result {
				runs.Add(1)
				started <- struct{}{}
				<-ctx.Done()
				cancelled <- struct{}{}
				<-release
				outcome, code, _ := operator.StopReason(ctx, nil)
				return operator.Result{Outcome: outcome, ErrorCode: code}
			}),
		})
		opDo(t, s.Run, key)
		opReceive(t, started, "the mission")
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			s.Shutdown()
		}()
		opReceive(t, cancelled, "the run to be cancelled")
		// Bounds how long we watch for a return that must not happen.
		select {
		case <-returned:
			t.Error("Shutdown returned with a run still going")
		case <-time.After(200 * time.Millisecond):
		}
		close(release)
		opReceive(t, returned, "Shutdown")
		st := opRecord(t, store, key)
		if st.LastOutcome != operator.OutcomeInterrupted || st.LastErrorCode != operator.CodeInterrupted ||
			st.FailureStreak != 0 || st.RunToken != nil {
			t.Errorf("state after Shutdown = %+v", st)
		}

		if _, err := s.Run(context.Background(), key); err == nil {
			t.Error("Run after Shutdown = nil")
		}
		clk.Set(opSlot)
		s.Tick(context.Background())
		s.Shutdown()
		if st := opRecord(t, store, key); st.RunToken != nil || runs.Load() != 1 {
			t.Errorf("a run started after Shutdown: %d runs, %+v", runs.Load(), st)
		}
	})
	t.Run("gives up", func(t *testing.T) {
		storeOf, _ := opSQLiteBackend(t)(t)
		h := newHeld()
		s := operator.NewService(operator.Options{
			Store: storeOf(nil), Missions: opOnly(h.mission), Now: (&opClock{now: opStart}).Now,
			ShutdownWait: 20 * time.Millisecond,
		})
		opDo(t, s.Run, key)
		run := opReceive(t, h.started, "the mission")
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			s.Shutdown()
		}()
		opReceive(t, returned, "Shutdown of a mission that ignores it")
		if run.ctx.Err() == nil {
			t.Error("the run was not cancelled")
		}
		h.release()
	})
}

// [F1224-597] A mission that panics is a failed run, not a dead process.
func TestOperatorMission_PanicIsFailure(t *testing.T) {
	storeOf, _ := opSQLiteBackend(t)(t)
	spy := newSpy(storeOf(nil))
	clk := &opClock{now: opStart}
	script := newScript(t, spy)
	s := opService(t, operator.Options{Store: spy, Missions: opOnly(script.mission), Now: clk.Now})
	key := operator.KeyActivityReview
	script.run(s.Run, key, func(_ context.Context, rc operator.RunContext) operator.Result {
		if err := rc.AddSpend(7); err != nil {
			t.Errorf("AddSpend: %v", err)
		}
		panic("boom")
	})
	v := opView(t, s, key)
	if v.Status != "active" || v.FailureStreak != 1 || v.LastRun.Outcome != operator.OutcomeFailed ||
		v.LastRun.ErrorCode != operator.CodeInternal || v.LastRun.CostMicroUSD != 7 {
		t.Errorf("after a panic = %+v %+v", v, v.LastRun)
	}
	script.run(s.Run, key, func(context.Context, operator.RunContext) operator.Result { return opSucceeded() })
	if v := opView(t, s, key); v.LastRun.Outcome != operator.OutcomeSucceeded {
		t.Errorf("the run after a panic = %+v", v.LastRun)
	}
}
