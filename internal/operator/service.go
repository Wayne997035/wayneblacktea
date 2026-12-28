package operator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultHeartbeat    = 30 * time.Second
	defaultLease        = 120 * time.Second
	defaultShutdownWait = 10 * time.Second
	// storeTimeout bounds a write that must not depend on the caller's context.
	storeTimeout = 5 * time.Second
)

// errSpendLost ends a run whose cost could not be written down.
var errSpendLost = errors.New("operator: a cost could not be recorded")

// Options configures a Service. Zero values mean the production defaults.
type Options struct {
	Store     Store
	Missions  map[string]Mission // by key; an operator without one is not configured
	Now       func() time.Time   // time.Now
	Manifests []Manifest         // Manifests()

	Heartbeat    time.Duration // 30s
	Lease        time.Duration // 120s
	MaxDuration  time.Duration // MaxRunDuration
	ShutdownWait time.Duration // 10s
}

// Service runs the operators of one workspace. [F1224-593]
type Service struct {
	o Options

	syncMu sync.Mutex
	synced bool

	// mu orders claims against shutting down and against Disable. It is held
	// while the claim is written, so no Update callback may take it.
	mu     sync.Mutex
	closed bool
	active map[*activeRun]struct{}
	runs   sync.WaitGroup
}

// NewService returns a Service. It does not touch the database.
func NewService(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Manifests == nil {
		o.Manifests = Manifests()
	}
	if o.Heartbeat <= 0 {
		o.Heartbeat = defaultHeartbeat
	}
	if o.Lease <= 0 {
		o.Lease = defaultLease
	}
	if o.MaxDuration <= 0 {
		o.MaxDuration = MaxRunDuration
	}
	if o.ShutdownWait <= 0 {
		o.ShutdownWait = defaultShutdownWait
	}
	return &Service{o: o, active: map[*activeRun]struct{}{}}
}

// Sync writes the manifests and the missing states. Once it has succeeded it
// does nothing; every other method calls it first. [F1224-591]
func (s *Service) Sync(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.synced {
		return nil
	}
	now := s.o.Now()
	initial := func(m Manifest) State { return initialState(m, now) }
	if err := s.o.Store.Sync(ctx, s.o.Manifests, now, initial); err != nil {
		return fmt.Errorf("operator: sync: %w", err)
	}
	s.synced = true
	return nil
}

// ready syncs and finds the manifest of key.
func (s *Service) ready(ctx context.Context, key string) (Manifest, error) {
	if err := s.Sync(ctx); err != nil {
		return Manifest{}, err
	}
	for _, m := range s.o.Manifests {
		if m.Key == key {
			return m, nil
		}
	}
	return Manifest{}, ErrUnknownOperator
}

// update is Store.Update with updated_at taken from the Service's clock.
func (s *Service) update(ctx context.Context, key string, fn func(*State) error) error {
	err := s.o.Store.Update(ctx, key, func(st *State) error {
		if err := fn(st); err != nil {
			return err
		}
		st.UpdatedAt = s.o.Now()
		return nil
	})
	if err != nil {
		return fmt.Errorf("operator: %s: %w", key, err)
	}
	return nil
}

// records returns every operator of the workspace by key.
func (s *Service) records(ctx context.Context) (map[string]Record, error) {
	recs, err := s.o.Store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("operator: read state: %w", err)
	}
	out := make(map[string]Record, len(recs))
	for _, r := range recs {
		out[r.Key] = r
	}
	return out, nil
}

// spentToday adds up what the operators of this Service spent today.
func (s *Service) spentToday(recs map[string]Record) int64 {
	day := taipeiDay(s.o.Now())
	var total int64
	for _, m := range s.o.Manifests {
		total += spentOn(recs[m.Key].State, day)
	}
	return total
}

func (s *Service) view(m Manifest, st State) View {
	return viewOf(m, st, s.o.Missions[m.Key] != nil, s.o.Now())
}

// List returns every operator in display order. [F1224-596]
func (s *Service) List(ctx context.Context) (Overview, error) {
	if err := s.Sync(ctx); err != nil {
		return Overview{}, err
	}
	recs, err := s.records(ctx)
	if err != nil {
		return Overview{}, err
	}
	out := Overview{Operators: []View{}, DailySpentMicroUSD: s.spentToday(recs), DailyLimitMicroUSD: DailyMicroUSD}
	for _, m := range s.o.Manifests {
		if r, ok := recs[m.Key]; ok {
			out.Operators = append(out.Operators, s.view(m, r.State))
		}
	}
	return out, nil
}

// control applies one user action to a state.
func (s *Service) control(ctx context.Context, key string, apply func(*State, Schedule) error) (View, error) {
	m, err := s.ready(ctx, key)
	if err != nil {
		return View{}, err
	}
	var after State
	err = s.update(ctx, key, func(st *State) error {
		if err := apply(st, m.Schedule); err != nil {
			return err
		}
		after = *st
		return nil
	})
	if err != nil {
		return View{}, err
	}
	return s.view(m, after), nil
}

// Pause stops the schedule; a run in progress finishes. [F1224-593]
func (s *Service) Pause(ctx context.Context, key string) (View, error) {
	return s.control(ctx, key, func(st *State, _ Schedule) error { return pause(st) })
}

// Resume makes an operator active again, from its next slot. [F1224-592]
func (s *Service) Resume(ctx context.Context, key string) (View, error) {
	return s.control(ctx, key, func(st *State, sch Schedule) error {
		resume(st, sch, s.o.Now())
		return nil
	})
}

// Disable stops an operator, including its run in progress. [F1224-593]
func (s *Service) Disable(ctx context.Context, key string) (View, error) {
	v, err := s.control(ctx, key, func(st *State, _ Schedule) error {
		disable(st)
		return nil
	})
	if err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.active {
		if r.manifest.Key == key {
			r.cancel(ErrDisabled)
		}
	}
	return v, nil
}

// Run starts a run in the background. [F1224-593]
func (s *Service) Run(ctx context.Context, key string) (View, error) {
	return s.manual(ctx, key, TriggerManual)
}

// DryRun starts a run that stores no proposal and changes only its preview.
func (s *Service) DryRun(ctx context.Context, key string) (View, error) {
	return s.manual(ctx, key, TriggerDryRun)
}

func (s *Service) manual(ctx context.Context, key string, trigger Trigger) (View, error) {
	m, err := s.ready(ctx, key)
	if err != nil {
		return View{}, err
	}
	if s.o.Missions[key] == nil {
		return View{}, ErrNotConfigured
	}
	recs, err := s.records(ctx)
	if err != nil {
		return View{}, err
	}
	switch st := recs[key].State; {
	case st.Lifecycle == LifecycleDisabled:
		return View{}, ErrDisabled
	case leaseValid(st, s.o.Now()):
		return View{}, ErrAlreadyRunning
	case s.spentToday(recs) >= DailyMicroUSD:
		return View{}, ErrDailyBudget
	}
	st, err := s.start(ctx, m, recs[key].ID, trigger)
	if err != nil {
		return View{}, err
	}
	return s.view(m, st), nil
}

// errNotExpired keeps collect from writing a row it has nothing to do with.
var errNotExpired = errors.New("operator: lease not expired")

// Tick is the once-a-minute work: collect the runs whose lease ran out, then
// start whatever is due. A slot missed while nothing ran is made up once,
// because the claim moves to the first slot after now. [F1224-594]
func (s *Service) Tick(ctx context.Context) {
	if err := s.Sync(ctx); err != nil {
		slog.Warn("operator: tick", "err", err)
		return
	}
	if err := s.collect(ctx); err != nil {
		slog.Warn("operator: tick", "err", err)
		return
	}
	for _, m := range s.o.Manifests {
		if s.o.Missions[m.Key] != nil {
			s.startDue(ctx, m)
		}
	}
}

// collect records every expired run as interrupted.
func (s *Service) collect(ctx context.Context) error {
	recs, err := s.records(ctx)
	if err != nil {
		return err
	}
	for _, m := range s.o.Manifests {
		if st := recs[m.Key].State; st.RunToken == nil || leaseValid(st, s.o.Now()) {
			continue
		}
		err := s.update(ctx, m.Key, func(st *State) error {
			if !expire(st, s.o.Now()) {
				return errNotExpired
			}
			return nil
		})
		if err != nil && !errors.Is(err, errNotExpired) {
			return err
		}
	}
	return nil
}

// startDue claims m if its slot has come. The claim decides what "due" means.
func (s *Service) startDue(ctx context.Context, m Manifest) {
	recs, err := s.records(ctx)
	if err == nil {
		_, err = s.start(ctx, m, recs[m.Key].ID, TriggerSchedule)
	}
	switch {
	case err == nil, errors.Is(err, errNotDue), errors.Is(err, ErrDisabled),
		errors.Is(err, ErrAlreadyRunning), errors.Is(err, errShutdown):
	default:
		slog.Warn("operator: scheduled run not started", "key", m.Key, "err", err)
	}
}

// activeRun is a run of this process.
type activeRun struct {
	manifest Manifest
	trigger  Trigger
	token    uuid.UUID
	id       uuid.UUID // operator id
	cursor   []string
	ctx      context.Context
	cancel   context.CancelCauseFunc
	stop     context.CancelFunc // releases the time limit

	mu        sync.Mutex // guards the three below
	calls     int
	cost      int64
	spendLost bool
}

// start claims the operator and runs its mission in the background. The claim
// outlives the caller's context: a claimed row without a run would stay
// "running" until its lease ran out.
func (s *Service) start(ctx context.Context, m Manifest, id uuid.UUID, trigger Trigger) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return State{}, errShutdown
	}

	claimCtx, done := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer done()
	token := uuid.New()
	var claimed State
	err := s.update(claimCtx, m.Key, func(st *State) error {
		req := claimRequest{token: token, trigger: trigger, lease: s.o.Lease}
		if err := claim(st, m.Schedule, req, s.o.Now()); err != nil {
			return err
		}
		claimed = *st
		return nil
	})
	if err != nil {
		return State{}, err
	}
	base, cancel := context.WithCancelCause(context.Background())
	runCtx, stop := context.WithTimeoutCause(base, s.o.MaxDuration, errMaxDuration)
	r := &activeRun{
		manifest: m, trigger: trigger, token: token, id: id, cursor: claimed.Cursor,
		ctx: runCtx, cancel: cancel, stop: stop,
	}
	s.active[r] = struct{}{}
	s.runs.Add(1)
	//nolint:contextcheck // by design: a run outlives the request that started it, so its context starts at Background
	go s.execute(runCtx, r)
	return claimed, nil
}

// execute works under ctx, the run's own context. The writes about the run use
// it without its cancellation: they must happen after the run was cancelled.
func (s *Service) execute(ctx context.Context, r *activeRun) {
	defer s.runs.Done()
	defer func() {
		r.stop()
		r.cancel(nil)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.active, r)
	}()
	quit, beating := make(chan struct{}), make(chan struct{})
	go s.heartbeat(context.WithoutCancel(ctx), r, quit, beating)
	res := s.callMission(ctx, r)
	close(quit)
	<-beating
	s.finish(context.WithoutCancel(ctx), r, res)
}

// callMission runs the mission. A panic is a failed run; only its type is
// logged, since its value may hold what the model wrote. [F1224-597]
func (s *Service) callMission(ctx context.Context, r *activeRun) (res Result) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("operator: mission panicked", "key", r.manifest.Key, "panic_type", fmt.Sprintf("%T", p))
			res = Result{Outcome: OutcomeFailed, ErrorCode: CodeInternal}
		}
	}()
	books := context.WithoutCancel(ctx) // money is booked after the run's context ended too
	return s.o.Missions[r.manifest.Key](ctx, RunContext{
		RunID: r.token, OperatorID: r.id, Key: r.manifest.Key,
		Trigger: r.trigger, DryRun: r.trigger == TriggerDryRun, Cursor: r.cursor,
		Allow:    func() error { return s.allow(r) },
		CanWrite: func() error { return s.canWrite(r) },
		AddSpend: func(micro int64) error { return s.addSpend(books, r, micro) },
	})
}

// heartbeat keeps the lease while the mission works, and cancels the run when
// the lease is someone else's or the operator was disabled. [F1224-593]
// ctx carries no cancellation: the lease is kept even after the run's context
// ended, until the mission has returned. stopped is closed on the way out.
func (s *Service) heartbeat(ctx context.Context, r *activeRun, quit <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	tick := time.NewTicker(s.o.Heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-quit:
			return
		case <-tick.C:
			s.beat(ctx, r)
		}
	}
}

func (s *Service) beat(ctx context.Context, r *activeRun) {
	ctx, done := context.WithTimeout(ctx, storeTimeout)
	defer done()
	err := s.update(ctx, r.manifest.Key, func(st *State) error {
		if err := holds(*st, r.token); err != nil {
			return err
		}
		until := s.o.Now().Add(s.o.Lease)
		st.LeaseUntil = &until
		return nil
	})
	switch {
	case errors.Is(err, errLeaseLost):
		r.cancel(errLeaseLost)
	case errors.Is(err, ErrDisabled):
		r.cancel(ErrDisabled)
	case err != nil:
		slog.Warn("operator: heartbeat failed", "key", r.manifest.Key, "err", err)
	}
}

// holds says whether the run of token may go on.
func holds(st State, token uuid.UUID) error {
	if st.RunToken == nil || *st.RunToken != token {
		return errLeaseLost
	}
	if st.Lifecycle == LifecycleDisabled {
		return ErrDisabled
	}
	return nil
}

// check reads the operators and ends a run that may not go on.
func (s *Service) check(r *activeRun) (map[string]Record, error) {
	if r.ctx.Err() != nil {
		return nil, fmt.Errorf("operator: run ended: %w", context.Cause(r.ctx))
	}
	recs, err := s.records(r.ctx)
	if err != nil {
		return nil, err
	}
	if err := holds(recs[r.manifest.Key].State, r.token); err != nil {
		r.cancel(err)
		return nil, err
	}
	return recs, nil
}

// allow is RunContext.Allow. [F1224-595]
func (s *Service) allow(r *activeRun) error {
	recs, err := s.check(r)
	if err != nil {
		return err
	}
	today := s.spentToday(recs)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.spendLost:
		return errSpendLost
	case r.calls >= MaxCalls:
		return errMaxCalls
	case r.cost >= MaxRunMicroUSD:
		return errMaxCost
	case today >= DailyMicroUSD:
		return ErrDailyBudget
	}
	r.calls++
	return nil
}

// canWrite is RunContext.CanWrite. [F1224-593]
func (s *Service) canWrite(r *activeRun) error {
	_, err := s.check(r)
	return err
}

// addSpend is RunContext.AddSpend. The money is spent whatever happened to the
// run since, so neither its context nor its token matters. [F1224-595]
func (s *Service) addSpend(ctx context.Context, r *activeRun, micro int64) error {
	r.mu.Lock()
	r.cost += micro
	r.mu.Unlock()

	ctx, done := context.WithTimeout(ctx, storeTimeout)
	defer done()
	err := s.update(ctx, r.manifest.Key, func(st *State) error {
		spend(st, taipeiDay(s.o.Now()), micro)
		return nil
	})
	if err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.spendLost = true
		return err
	}
	return nil
}

// finish records how the run ended. If the write fails, the lease runs out and
// Tick records the run as interrupted. [F1224-596]
func (s *Service) finish(ctx context.Context, r *activeRun, res Result) {
	r.mu.Lock()
	done := finishedRun{token: r.token, trigger: r.trigger, cost: r.cost, result: res}
	r.mu.Unlock()
	if res.Recorded {
		done.runID = &r.token
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	err := s.update(ctx, r.manifest.Key, func(st *State) error {
		return finish(st, r.manifest.Schedule, done, s.o.Now())
	})
	if err != nil {
		slog.Warn("operator: finish not recorded",
			"key", r.manifest.Key, "outcome", res.Outcome, "code", res.ErrorCode, "err", err)
	}
}

// Shutdown stops further runs, cancels those of this process and waits for them
// to be recorded, at most ShutdownWait. It may be called again. [F1224-597]
func (s *Service) Shutdown() {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.mu.Lock()
		s.closed = true // no claim, and so no runs.Add, can follow
		for r := range s.active {
			r.cancel(errShutdown)
		}
		s.mu.Unlock()
		s.runs.Wait()
	}()
	select {
	case <-ended:
	case <-time.After(s.o.ShutdownWait):
		slog.Warn("operator: shutting down with runs still going", "waited", s.o.ShutdownWait)
	}
}
