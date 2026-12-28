package capability_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v3/internal/db"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v3/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v3/internal/storage/sqlite"
	sqlitemigrations "github.com/Wayne997035/wayneblacktea/v3/migrations/sqlite"
	"github.com/google/uuid"
)

type taskReader interface {
	GetTaskByID(ctx context.Context, id uuid.UUID) (*db.Task, error)
}

// approvalEnv is one workspace of one backend. Queries use ? placeholders.
type approvalEnv struct {
	ws        uuid.UUID
	actions   capability.ActionStore
	build     func(ws uuid.UUID, now func() time.Time) (capability.ApprovalLedger, taskReader)
	exec      func(t *testing.T, q string, args ...any)
	row       func(t *testing.T, q string, args []any, dest ...any)
	migration func(t *testing.T, direction string)
	objects   string // counts the table and index of migration 000096
}

// failWrite makes the update of the runtime_actions row with that id, or the
// insert of a token for that principal id, fail until the returned func is
// called. Both backends carry triggers that read injected_failure.
func (e approvalEnv) failWrite(t *testing.T, value string) func() {
	t.Helper()
	e.exec(t, `INSERT INTO injected_failure (v) VALUES (?)`, value)
	return func() { e.exec(t, `DELETE FROM injected_failure WHERE v = ?`, value) }
}

var sqliteFailureTriggers = []string{
	`CREATE TABLE injected_failure (v TEXT NOT NULL)`,
	`CREATE TRIGGER inject_audit BEFORE UPDATE ON runtime_actions
WHEN OLD.id IN (SELECT v FROM injected_failure) BEGIN SELECT RAISE(ABORT, 'injected'); END`,
	`CREATE TRIGGER inject_token BEFORE INSERT ON action_approvals
WHEN NEW.principal_id IN (SELECT v FROM injected_failure) BEGIN SELECT RAISE(ABORT, 'injected'); END`,
}

// Spellings the assertions repeat.
const (
	wantAwaiting = "awaiting"
	wantExecuted = "executed"
	wantPolicy   = "policy_denied"
)

func newSQLiteEnv(t *testing.T) approvalEnv {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "approval.db")
	ws := uuid.New()
	open := func(ws uuid.UUID) *wbtsqlite.DB {
		d, err := wbtsqlite.Open(ctx, path, ws.String())
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	main := open(ws)
	exec := func(t *testing.T, q string, args ...any) {
		t.Helper()
		if _, err := main.SqlConn().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %s: %v", q, err)
		}
	}
	for _, q := range sqliteFailureTriggers {
		if _, err := main.SqlConn().ExecContext(ctx, q); err != nil {
			t.Fatalf("install failure triggers: %v", err)
		}
	}
	return approvalEnv{
		ws:      ws,
		actions: wbtsqlite.NewRuntimeActionStore(main),
		build: func(other uuid.UUID, now func() time.Time) (capability.ApprovalLedger, taskReader) {
			d := main
			if other != ws {
				d = open(other)
			}
			store := wbtsqlite.NewGTDStore(d)
			return wbtsqlite.NewApprovalLedger(d, store, now), store
		},
		exec: exec,
		row: func(t *testing.T, q string, args []any, dest ...any) {
			t.Helper()
			if err := main.SqlConn().QueryRowContext(ctx, q, args...).Scan(dest...); err != nil {
				t.Fatalf("query %s: %v", q, err)
			}
		},
		migration: func(t *testing.T, direction string) {
			t.Helper()
			body, err := sqlitemigrations.FS.ReadFile("000096_action_approval_requests." + direction + ".sql")
			if err != nil {
				t.Fatalf("read migration: %v", err)
			}
			exec(t, string(body))
		},
		objects: `SELECT COUNT(*) FROM sqlite_master WHERE name IN ` +
			`('action_approval_requests','idx_action_approval_requests_created')`,
	}
}

// forEachBackend runs f against SQLite and, unless -short, Postgres.
func forEachBackend(t *testing.T, f func(t *testing.T, newEnv func(*testing.T) approvalEnv)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { f(t, newSQLiteEnv) })
	t.Run("postgres", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
		}
		f(t, newPGEnv)
	})
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

var webUser = policy.Principal{Kind: policy.KindHuman, ID: "web"}

// rig is a Gateway with create_task over one env.
type rig struct {
	env    approvalEnv
	clock  *testClock
	g      *capability.Gateway
	ledger capability.ApprovalLedger
	tasks  taskReader
}

func newRig(t *testing.T, env approvalEnv) rig {
	t.Helper()
	clock := &testClock{t: taipeiNoon}
	return rigOn(t, env, env.ws, clock, env.actions, capability.NewCreateTask(clock.now))
}

// rigOn builds a rig for workspace ws with the given audit store and registrations.
func rigOn(
	t *testing.T, env approvalEnv, ws uuid.UUID, clock *testClock, actions capability.ActionStore,
	regs ...capability.Registration,
) rig {
	t.Helper()
	ledger, tasks := env.build(ws, clock.now)
	g := newGateway(t, actions, regs...).WithApprovals(ledger, capability.ApprovalTTL, clock.now)
	return rig{env: env, clock: clock, g: g, ledger: ledger, tasks: tasks}
}

func createInvocation(args string) capability.Invocation {
	inv := invocation("create_task", args)
	inv.Principal = webUser
	return inv
}

// propose puts one card up and returns it.
func (r rig) propose(t *testing.T, args string) capability.ApprovalView {
	t.Helper()
	out := r.g.Invoke(context.Background(), createInvocation(args))
	if out.Decision != policy.RequireConfirmation {
		t.Fatalf("propose: outcome = %+v", out)
	}
	return r.view(t, out.ActionID)
}

func (r rig) view(t *testing.T, id uuid.UUID) capability.ApprovalView {
	t.Helper()
	views, err := r.g.Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	for _, v := range views {
		if v.ID == id {
			return v
		}
	}
	t.Fatalf("action %s is not in the pending list", id)
	return capability.ApprovalView{}
}

func (r rig) approve(v capability.ApprovalView) (capability.ApprovalView, bool, error) {
	return r.g.Approve(context.Background(), v.ID, webUser, v.TargetHash)
}

func (r rig) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	r.env.row(t, q, args, &n)
	return n
}

func (r rig) taskCount(t *testing.T) int {
	t.Helper()
	return r.count(t, `SELECT COUNT(*) FROM tasks WHERE workspace_id = ?`, r.env.ws.String())
}

func (r rig) recordCount(t *testing.T) int {
	t.Helper()
	return r.count(t, `SELECT COUNT(*) FROM action_approval_requests WHERE workspace_id = ?`, r.env.ws.String())
}

func (r rig) state(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var s string
	r.env.row(t, `SELECT state FROM action_approval_requests WHERE action_id = ?`, []any{id.String()}, &s)
	return s
}

func (r rig) tokenUsed(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var used bool
	r.env.row(t, `SELECT a.consumed_at IS NOT NULL FROM action_approvals a
JOIN action_approval_requests r ON r.approval_id = a.id WHERE r.action_id = ?`, []any{id.String()}, &used)
	return used
}

type auditRow struct {
	status, code     string
	finished, linked bool
}

func (r rig) audit(t *testing.T, id uuid.UUID) auditRow {
	t.Helper()
	var a auditRow
	r.env.row(t, `SELECT status, COALESCE(error_code, ''), finished_at IS NOT NULL, approval_id IS NOT NULL
FROM runtime_actions WHERE id = ?`, []any{id.String()}, &a.status, &a.code, &a.finished, &a.linked)
	return a
}

// [F1224-291]
func TestGateway_CreateTask_ProposesWithoutWriting(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		session := uuid.New()
		inv := createInvocation(`{"title":"A"}`)
		inv.PresenceSessionID = &session
		out := r.g.Invoke(context.Background(), inv)
		if out.Decision != policy.RequireConfirmation || out.Status != capability.StatusPending || out.ErrorCode != "" {
			t.Fatalf("outcome = %+v", out)
		}
		if got := r.audit(t, out.ActionID); got != (auditRow{status: "pending", linked: true}) {
			t.Errorf("audit = %+v, want pending, unfinished, with approval_id", got)
		}
		if n, state := r.taskCount(t), r.state(t, out.ActionID); n != 0 || state != wantAwaiting {
			t.Errorf("tasks = %d, state = %q, want 0 and awaiting", n, state)
		}
		if r.tokenUsed(t, out.ActionID) {
			t.Error("proposing used the token")
		}
		checkFreshCard(t, r.view(t, out.ActionID), session)
	})
}

func checkFreshCard(t *testing.T, view capability.ApprovalView, session uuid.UUID) {
	t.Helper()
	if view.State != wantAwaiting || string(view.Args) != `{"title":"A"}` ||
		view.TargetHash != policy.TargetHash([]byte(`{"title":"A"}`)) || view.CapabilityVersion != "1" ||
		!view.ExpiresAt.Equal(taipeiNoon.Add(24*time.Hour)) || !view.CreatedAt.Equal(taipeiNoon) {
		t.Errorf("view = %+v", view)
	}
	if view.PresenceSessionID == nil || *view.PresenceSessionID != session {
		t.Errorf("PresenceSessionID = %v, want %v", view.PresenceSessionID, session)
	}
}

// The conversation loop's presence session is what the ledger reads back.
// [F1224-291] [F1224-302]
func TestApprovalLedger_PresenceSessionThroughLoop_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		session := uuid.New()
		run, err := runtime.RunLoop(context.Background(), proposeCaller{}, runtime.RunParams{
			Principal:         runtime.Principal{Kind: webUser.Kind, ID: webUser.ID},
			Budget:            runtime.NewInteractiveBudget(),
			PresenceSessionID: &session,
			Objective:         "add a task",
		}, runtime.LoopOptions{ContextAssembler: newAssembler(t), Capabilities: r.g})
		if err != nil || run.FinishReason != runtime.FinishReasonApprovalRequired {
			t.Fatalf("run = %+v, err %v", run, err)
		}
		views, err := r.g.Pending(context.Background())
		if err != nil || len(views) != 1 {
			t.Fatalf("Pending = %v, %v", views, err)
		}
		if got := views[0].PresenceSessionID; got == nil || *got != session {
			t.Errorf("PresenceSessionID = %v, want %v", got, session)
		}
	})
}

type proposeCaller struct{}

func (proposeCaller) Generate(context.Context, runtime.GenerateRequest) (runtime.GenerateResponse, error) {
	return runtime.GenerateResponse{Intents: []runtime.Intent{
		{Name: "create_task", Args: json.RawMessage(`{"title":"A"}`)},
	}}, nil
}

// newAssembler is a context assembler over an empty store set.
func newAssembler(t *testing.T) *contextpack.Assembler {
	t.Helper()
	s, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend: storage.BackendSQLite, SQLitePath: filepath.Join(t.TempDir(), "context.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	a, err := contextpack.NewAssembler(s.GTD(), s.Decision(), s.Knowledge(), s.Atom(), s.Procedural(), s.Skill(),
		s.Outcome(), s.Reflection(), s.BehaviorRule(), s.Session(), s.WorkSession())
	if err != nil {
		t.Fatalf("NewAssembler: %v", err)
	}
	return a
}

// [F1224-292]
func TestGateway_CreateTask_NonHumanDenied(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		for _, kind := range []string{
			policy.KindOperator, policy.KindPresence, policy.KindMCPAgent, policy.KindScheduler,
		} {
			inv := createInvocation(`{"title":"A"}`)
			inv.Principal = policy.Principal{Kind: kind, ID: "web"}
			out := r.g.Invoke(context.Background(), inv)
			if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != wantPolicy {
				t.Errorf("%s: outcome = %+v", kind, out)
			}
		}
		if tasks, records := r.taskCount(t), r.recordCount(t); tasks != 0 || records != 0 {
			t.Errorf("tasks = %d, records = %d, want 0 and 0", tasks, records)
		}
	})
}

// approvableCap is a testCap that claims it can be approved.
type approvableCap struct{ *testCap }

func (approvableCap) Apply(context.Context, capability.TxWriter, capability.Request) (uuid.UUID, error) {
	return uuid.New(), nil
}

func (approvableCap) Canonical(a json.RawMessage) (json.RawMessage, error) { return a, nil }

// Only an approvable reversible write can ever become a card. [F1224-292]
func TestGateway_NonApprovableEffectsDenied(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		env := newEnv(t)
		for _, tc := range []struct {
			effect     capability.EffectClass
			approvable bool
		}{
			{policy.EffectWriteExternal, false},
			{policy.EffectDestructive, false},
			{policy.EffectCompute, false},
			{policy.EffectWriteReversible, false},
			{policy.EffectWriteExternal, true},
			{policy.EffectDestructive, true},
			{policy.EffectCompute, true},
		} {
			c := newTestCap("writer", tc.effect)
			reg := registration(c)
			if tc.approvable {
				reg.Capability = approvableCap{c}
			}
			r := rigOn(t, env, env.ws, &testClock{t: taipeiNoon}, env.actions, reg)
			inv := invocation("writer", `{}`)
			inv.Principal = webUser
			out := r.g.Invoke(context.Background(), inv)
			if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != wantPolicy ||
				out.Evidence != "denied by policy" || c.calls.Load() != 0 || r.recordCount(t) != 0 {
				t.Errorf("%s approvable=%v: outcome = %+v calls %d", tc.effect, tc.approvable, out, c.calls.Load())
			}
		}
		// Without a ledger even create_task is refused.
		out := newGateway(t, env.actions, capability.NewCreateTask(fixedClock(taipeiNoon))).
			Invoke(context.Background(), createInvocation(`{"title":"A"}`))
		if out.Decision != policy.Deny || out.ErrorCode != wantPolicy {
			t.Errorf("no ledger: outcome = %+v", out)
		}
	})
}

const exactDescription = "first <x> & \"y\"\n第二行\u3000末"

// [F1224-293]
func TestGateway_Approve_CreatesExactlyShownTask(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		card := r.propose(t, taskArgs(t, map[string]any{
			"title": "A <b>&", "description": exactDescription, "due_date": "2026-12-25",
		}))
		var shown struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(card.Args, &shown); err != nil ||
			shown.Title != "A <b>&" || shown.Description != exactDescription {
			t.Fatalf("card = %s, %v", card.Args, err)
		}
		view, changed, err := r.approve(card)
		if err != nil || !changed || view.State != wantExecuted || view.TaskID == nil || view.DecidedAt == nil {
			t.Fatalf("Approve = %+v, %v, %v", view, changed, err)
		}
		checkTask(t, r, *view.TaskID, shown.Title, shown.Description, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
		checkExecuted(t, r, card.ID, *view.TaskID)
	})
}

func checkTask(t *testing.T, r rig, id uuid.UUID, title, description string, due time.Time) {
	t.Helper()
	task, err := r.tasks.GetTaskByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskByID: %v", err)
	}
	if task.Title != title || task.Description.String != description {
		t.Errorf("task = %+q / %+q, card %+q / %+q", task.Title, task.Description.String, title, description)
	}
	if !task.DueDate.Valid || !task.DueDate.Time.Equal(due) {
		t.Errorf("due = %+v, want %v", task.DueDate, due)
	}
}

// checkExecuted is what one approval leaves behind.
func checkExecuted(t *testing.T, r rig, action, task uuid.UUID) {
	t.Helper()
	if got := r.audit(t, action); got != (auditRow{status: wantExecuted, finished: true, linked: true}) {
		t.Errorf("audit = %+v", got)
	}
	if n, state := r.taskCount(t), r.state(t, action); n != 1 || state != wantExecuted || !r.tokenUsed(t, action) {
		t.Errorf("tasks = %d, state = %q, token used %v", n, state, r.tokenUsed(t, action))
	}
	listed := r.view(t, action)
	if listed.State != wantExecuted || listed.TaskID == nil || *listed.TaskID != task {
		t.Errorf("listed = %+v", listed)
	}
}

// [F1224-294]
func TestApprovalLedger_ConcurrentApprove_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		card := r.propose(t, `{"title":"A"}`)
		const callers = 10
		views := make([]capability.ApprovalView, callers)
		changes := make([]bool, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				views[i], changes[i], errs[i] = r.approve(card)
			}()
		}
		close(start)
		wg.Wait()
		winners := 0
		for i := range callers {
			if errs[i] != nil || views[i].State != wantExecuted || views[i].TaskID == nil {
				t.Fatalf("caller %d: %+v, %v", i, views[i], errs[i])
			}
			if *views[i].TaskID != *views[0].TaskID {
				t.Errorf("caller %d got task %s, caller 0 got %s", i, views[i].TaskID, views[0].TaskID)
			}
			if changes[i] {
				winners++
			}
		}
		if n := r.taskCount(t); n != 1 || winners != 1 {
			t.Errorf("tasks = %d, changed=true %d times, want 1 and 1", n, winners)
		}
	})
}

// [F1224-294]
func TestApprovalLedger_ApproveRejectRace(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		executed := 0
		for range 8 {
			card := r.propose(t, `{"title":"A"}`)
			var approveErr, rejectErr error
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _, approveErr = r.approve(card)
			}()
			go func() {
				defer wg.Done()
				_, _, rejectErr = r.g.Reject(context.Background(), card.ID, webUser)
			}()
			wg.Wait()
			switch {
			case approveErr == nil && errors.Is(rejectErr, capability.ErrAlreadyDecided):
				executed++
			case rejectErr == nil && errors.Is(approveErr, capability.ErrAlreadyDecided):
			default:
				t.Fatalf("approve %v, reject %v, want exactly one winner", approveErr, rejectErr)
			}
			if n := r.taskCount(t); n != executed {
				t.Fatalf("tasks = %d, want %d", n, executed)
			}
		}
	})
}

// [F1224-295]
func TestGateway_Approve_Expired(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		toApprove, toReject := r.propose(t, `{"title":"A"}`), r.propose(t, `{"title":"B"}`)
		inTime := r.propose(t, `{"title":"C"}`)

		r.clock.set(taipeiNoon.Add(23*time.Hour + 59*time.Minute))
		if _, _, err := r.approve(inTime); err != nil {
			t.Fatalf("approve at T+23h59m: %v", err)
		}
		r.clock.set(taipeiNoon.Add(24 * time.Hour))
		if _, _, err := r.approve(toApprove); !errors.Is(err, capability.ErrApprovalExpired) {
			t.Errorf("Approve at expiry = %v, want ErrApprovalExpired", err)
		}
		if _, _, err := r.g.Reject(context.Background(), toReject.ID, webUser); !errors.Is(err, capability.ErrApprovalExpired) {
			t.Errorf("Reject at expiry = %v, want ErrApprovalExpired", err)
		}
		want := auditRow{status: "denied", code: "approval_expired", finished: true, linked: true}
		for _, card := range []capability.ApprovalView{toApprove, toReject} {
			if got := r.audit(t, card.ID); got != want {
				t.Errorf("audit = %+v, want %+v", got, want)
			}
			if state, view := r.state(t, card.ID), r.view(t, card.ID); state != wantAwaiting || view.State != "expired" {
				t.Errorf("state = %q, view %q, want awaiting shown as expired", state, view.State)
			}
		}
		if n := r.taskCount(t); n != 1 {
			t.Errorf("tasks = %d, want only the one approved in time", n)
		}
	})
}

// versionTwo is create_task after an upgrade.
type versionTwo struct{ capability.Approvable }

func (v versionTwo) Spec() capability.Spec {
	s := v.Approvable.Spec()
	s.Version = "2"
	return s
}

// [F1224-296]
func TestGateway_Approve_TargetChanged(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		env := newEnv(t)
		r := newRig(t, env)
		reg := capability.NewCreateTask(r.clock.now)
		approvable, ok := reg.Capability.(capability.Approvable)
		if !ok {
			t.Fatal("create_task is not Approvable")
		}
		reg.Capability = versionTwo{approvable}
		upgraded := rigOn(t, env, env.ws, r.clock, env.actions, reg)
		removed := rigOn(t, env, env.ws, r.clock, env.actions)
		tamper := func(t *testing.T, card capability.ApprovalView, args string) {
			env.exec(t, `UPDATE action_approval_requests SET args_json = ? WHERE action_id = ?`, args, card.ID.String())
		}
		cases := map[string]func(t *testing.T, card capability.ApprovalView) error{
			"body_hash": func(_ *testing.T, card capability.ApprovalView) error {
				card.TargetHash = card.TargetHash[:len(card.TargetHash)-1] + "x"
				_, _, err := r.approve(card)
				return err
			},
			"stored_args": func(t *testing.T, card capability.ApprovalView) error {
				tamper(t, card, `{"title":"B"}`)
				_, _, err := r.approve(card)
				return err
			},
			"not_canonical": func(t *testing.T, card capability.ApprovalView) error {
				const args = `{"title":"A" }`
				card.TargetHash = policy.TargetHash([]byte(args))
				tamper(t, card, args)
				env.exec(t, `UPDATE action_approval_requests SET target_hash = ? WHERE action_id = ?`,
					card.TargetHash, card.ID.String())
				_, _, err := r.approve(card)
				return err
			},
			"new_version": func(_ *testing.T, card capability.ApprovalView) error {
				_, _, err := upgraded.approve(card)
				return err
			},
			"removed_capability": func(_ *testing.T, card capability.ApprovalView) error {
				_, _, err := removed.approve(card)
				return err
			},
		}
		for name, approve := range cases {
			t.Run(name, func(t *testing.T) {
				card := r.propose(t, `{"title":"A"}`)
				if err := approve(t, card); !errors.Is(err, capability.ErrTargetChanged) {
					t.Errorf("err = %v, want ErrTargetChanged", err)
				}
				want := auditRow{status: "pending", code: "target_changed", linked: true}
				if got := r.audit(t, card.ID); got != want {
					t.Errorf("audit = %+v, want %+v", got, want)
				}
				if n, state := r.taskCount(t), r.state(t, card.ID); n != 0 || state != wantAwaiting {
					t.Errorf("tasks = %d, state = %q", n, state)
				}
			})
		}
	})
}

// A failure after the task is written takes the task and the token use back.
// [F1224-297]
func TestApprovalLedger_RollsBackAtomically_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		card := r.propose(t, `{"title":"A"}`)
		repair := r.env.failWrite(t, card.ID.String())
		if _, changed, err := r.approve(card); !errors.Is(err, capability.ErrApprovalUnavailable) || changed {
			t.Errorf("Approve = %v, %v, want ErrApprovalUnavailable", changed, err)
		}
		if n, state := r.taskCount(t), r.state(t, card.ID); n != 0 || state != wantAwaiting || r.tokenUsed(t, card.ID) {
			t.Errorf("tasks = %d, state = %q, token used %v, want a full rollback", n, state, r.tokenUsed(t, card.ID))
		}
		repair()
		if _, changed, err := r.approve(card); err != nil || !changed {
			t.Fatalf("Approve after the repair = %v, %v", changed, err)
		}
		if n := r.taskCount(t); n != 1 {
			t.Errorf("tasks = %d, want 1", n)
		}
	})
}

// [F1224-298]
func TestGateway_Propose_FailClosed(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		env := newEnv(t)
		clock := &testClock{t: taipeiNoon}
		check := func(t *testing.T, r rig, out capability.Outcome) {
			t.Helper()
			if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != "audit_unavailable" {
				t.Errorf("outcome = %+v", out)
			}
			if tasks, records := r.taskCount(t), r.recordCount(t); tasks != 0 || records != 0 {
				t.Errorf("tasks = %d, records = %d, want 0 and 0", tasks, records)
			}
		}
		t.Run("audit_create_fails", func(t *testing.T) {
			spy := &spyStore{ActionStore: env.actions, createErr: errors.New("store down")}
			r := rigOn(t, env, env.ws, clock, spy, capability.NewCreateTask(clock.now))
			check(t, r, r.g.Invoke(context.Background(), createInvocation(`{"title":"A"}`)))
		})
		t.Run("token_write_fails", func(t *testing.T) {
			r := rigOn(t, env, env.ws, clock, env.actions, capability.NewCreateTask(clock.now))
			inv := createInvocation(`{"title":"A"}`)
			inv.Principal.ID = uuid.NewString()
			defer env.failWrite(t, inv.Principal.ID)()
			out := r.g.Invoke(context.Background(), inv)
			check(t, r, out)
			want := auditRow{status: "denied", code: "audit_unavailable", finished: true}
			if got := r.audit(t, out.ActionID); got != want {
				t.Errorf("audit = %+v, want %+v", got, want)
			}
		})
	})
}

// An audit row that is not there fails the third step, so the first two must
// not survive. [F1224-298]
func TestApprovalLedger_Propose_Atomic_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		id, name := uuid.New(), "probe_"+uuid.NewString()
		err := r.ledger.Propose(context.Background(), capability.NewApproval{
			ActionID: id, Capability: name, CapabilityVersion: "1", ArgsJSON: []byte(`{}`),
			Binding: policy.ApprovalBinding{
				Capability: name, CapabilityVersion: "1", TargetHash: "h", PrincipalKind: "human", PrincipalID: "web",
			},
			CreatedAt: taipeiNoon, ExpiresAt: taipeiNoon.Add(time.Hour),
		})
		if err == nil {
			t.Error("Propose on a missing audit row: want an error")
		}
		records := r.count(t, `SELECT COUNT(*) FROM action_approval_requests WHERE action_id = ?`, id.String())
		tokens := r.count(t, `SELECT COUNT(*) FROM action_approvals WHERE capability = ?`, name)
		if records != 0 || tokens != 0 {
			t.Errorf("records = %d, tokens = %d, want 0 and 0", records, tokens)
		}
	})
}

// pendingIDs proposes n cards one second apart and returns their ids, oldest
// first.
func pendingIDs(t *testing.T, r rig, from time.Time, n int) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, 0, n)
	for i := range n {
		r.clock.set(from.Add(time.Duration(i) * time.Second))
		out := r.g.Invoke(context.Background(), createInvocation(`{"title":"A"}`))
		if out.Decision != policy.RequireConfirmation {
			t.Fatalf("propose: %+v", out)
		}
		ids = append(ids, out.ActionID)
	}
	return ids
}

func listed(t *testing.T, r rig) []uuid.UUID {
	t.Helper()
	views, err := r.g.Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	ids := make([]uuid.UUID, len(views))
	for i, v := range views {
		ids[i] = v.ID
	}
	return ids
}

// newestFirst is the last n of ids, reversed.
func newestFirst(ids []uuid.UUID, n int) []uuid.UUID {
	out := slices.Clone(ids[len(ids)-n:])
	slices.Reverse(out)
	return out
}

func rejectAll(t *testing.T, r rig, ids []uuid.UUID) {
	t.Helper()
	for _, id := range ids {
		if _, _, err := r.g.Reject(context.Background(), id, webUser); err != nil {
			t.Fatalf("Reject: %v", err)
		}
	}
}

// [F1224-303]
func TestGateway_Pending_Ordering(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		t.Run("more_awaiting_than_the_limit", func(t *testing.T) {
			r := newRig(t, newEnv(t))
			ids := pendingIDs(t, r, taipeiNoon, 25)
			if got, want := listed(t, r), newestFirst(ids, 20); !slices.Equal(got, want) {
				t.Errorf("list = %v, want the newest 20 %v", got, want)
			}
		})
		t.Run("old_awaiting_outrank_newer_decided", func(t *testing.T) {
			r := newRig(t, newEnv(t))
			awaiting := pendingIDs(t, r, taipeiNoon, 2)
			decided := pendingIDs(t, r, taipeiNoon.Add(time.Minute), 30)
			rejectAll(t, r, decided)
			want := append(newestFirst(decided, 18), newestFirst(awaiting, 2)...)
			if got := listed(t, r); !slices.Equal(got, want) {
				t.Errorf("list = %v, want %v", got, want)
			}
		})
		t.Run("recent_window", func(t *testing.T) {
			r := newRig(t, newEnv(t))
			longGone := pendingIDs(t, r, taipeiNoon.Add(-72*time.Hour), 1)
			oldDecision := pendingIDs(t, r, taipeiNoon.Add(-25*time.Hour), 1)
			rejectAll(t, r, oldDecision)
			justExpired := pendingIDs(t, r, taipeiNoon.Add(-25*time.Hour), 1)
			r.clock.set(taipeiNoon)
			got := listed(t, r)
			if !slices.Equal(got, justExpired) || slices.Contains(got, longGone[0]) {
				t.Errorf("list = %v, want only %v", got, justExpired)
			}
		})
	})
}

// [F1224-304]
func TestGateway_Decide_NonHumanRejected(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		card := r.propose(t, `{"title":"A"}`)
		before := r.audit(t, card.ID)
		refused := func(who policy.Principal, call string, err error) {
			t.Helper()
			if !errors.Is(err, capability.ErrApprovalUnavailable) {
				t.Errorf("%s by %+v = %v, want ErrApprovalUnavailable", call, who, err)
			}
			if state, n := r.state(t, card.ID), r.taskCount(t); state != wantAwaiting || n != 0 {
				t.Errorf("after %s by %+v: state %q, tasks %d", call, who, state, n)
			}
			if got := r.audit(t, card.ID); got != before || r.tokenUsed(t, card.ID) {
				t.Errorf("after %s by %+v: audit %+v, token used %v", call, who, got, r.tokenUsed(t, card.ID))
			}
		}
		for _, kind := range []string{
			policy.KindOperator, policy.KindPresence, policy.KindMCPAgent, policy.KindScheduler,
		} {
			who := policy.Principal{Kind: kind, ID: "web"}
			_, _, err := r.g.Approve(context.Background(), card.ID, who, card.TargetHash)
			refused(who, "Approve", err)
			_, _, err = r.g.Reject(context.Background(), card.ID, who)
			refused(who, "Reject", err)
		}
		other := policy.Principal{Kind: policy.KindHuman, ID: "other"}
		_, _, err := r.g.Approve(context.Background(), card.ID, other, card.TargetHash)
		refused(other, "Approve", err)
		_, _, err = r.g.Reject(context.Background(), card.ID, other)
		refused(other, "Reject", err)

		if _, _, err := r.approve(card); err != nil {
			t.Fatalf("control: Approve by the web user: %v", err)
		}
		if n := r.taskCount(t); n != 1 {
			t.Errorf("control: tasks = %d, want 1", n)
		}
	})
}

// checkRejection rejects card and returns the audit row that leaves.
func checkRejection(t *testing.T, r rig, card capability.ApprovalView) auditRow {
	t.Helper()
	view, changed, err := r.g.Reject(context.Background(), card.ID, webUser)
	if err != nil || !changed || view.State != "rejected" || view.DecidedAt == nil {
		t.Fatalf("Reject = %+v, %v, %v", view, changed, err)
	}
	got := r.audit(t, card.ID)
	if want := (auditRow{status: "denied", code: "user_rejected", finished: true, linked: true}); got != want {
		t.Errorf("rejected audit = %+v, want %+v", got, want)
	}
	if r.tokenUsed(t, card.ID) {
		t.Error("rejecting used the token")
	}
	return got
}

// checkRepeats sends both decisions again, and each the other way round.
func checkRepeats(t *testing.T, r rig, executed, rejected capability.ApprovalView, task uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	again, changed, err := r.approve(executed)
	if err != nil || changed || again.State != wantExecuted || *again.TaskID != task {
		t.Errorf("repeated Approve = %+v, %v, %v", again, changed, err)
	}
	again, changed, err = r.g.Reject(ctx, rejected.ID, webUser)
	if err != nil || changed || again.State != "rejected" {
		t.Errorf("repeated Reject = %+v, %v, %v", again, changed, err)
	}
	if _, _, err := r.approve(rejected); !errors.Is(err, capability.ErrAlreadyDecided) {
		t.Errorf("Approve of a rejected card = %v, want ErrAlreadyDecided", err)
	}
	if _, _, err := r.g.Reject(ctx, executed.ID, webUser); !errors.Is(err, capability.ErrAlreadyDecided) {
		t.Errorf("Reject of an executed card = %v, want ErrAlreadyDecided", err)
	}
}

// [F1224-305]
func TestGateway_Decide_DecidedAfterExpiry(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		executed, rejected := r.propose(t, `{"title":"A"}`), r.propose(t, `{"title":"B"}`)
		approveFirst, _, err := r.approve(executed)
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		auditRejected := checkRejection(t, r, rejected)
		auditExecuted := r.audit(t, executed.ID)

		r.clock.set(taipeiNoon.Add(25 * time.Hour))
		checkRepeats(t, r, executed, rejected, *approveFirst.TaskID)
		if a, b := r.audit(t, executed.ID), r.audit(t, rejected.ID); a != auditExecuted || b != auditRejected {
			t.Errorf("audit rewritten: %+v %+v, want %+v %+v", a, b, auditExecuted, auditRejected)
		}
		if n := r.taskCount(t); n != 1 {
			t.Errorf("tasks = %d, want 1", n)
		}
	})
}

// [F1224-306]
func TestApprovalLedger_WorkspaceIsolation_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		a := newRig(t, newEnv(t))
		card := a.propose(t, `{"title":"A"}`)
		otherWS := uuid.New()
		b := rigOn(t, a.env, otherWS, a.clock, a.env.actions, capability.NewCreateTask(a.clock.now))

		if got := listed(t, b); len(got) != 0 {
			t.Errorf("workspace B lists %v", got)
		}
		err := b.ledger.WithDecisionTx(context.Background(), func(tx capability.DecisionTx) error {
			_, lockErr := tx.Lock(context.Background(), card.ID)
			return lockErr
		})
		if !errors.Is(err, capability.ErrApprovalNotFound) {
			t.Errorf("workspace B Lock = %v, want ErrApprovalNotFound", err)
		}
		if _, _, err := b.approve(card); !errors.Is(err, capability.ErrApprovalNotFound) {
			t.Errorf("workspace B Approve = %v, want ErrApprovalNotFound", err)
		}
		if _, _, err := b.g.Reject(context.Background(), card.ID, webUser); !errors.Is(err, capability.ErrApprovalNotFound) {
			t.Errorf("workspace B Reject = %v, want ErrApprovalNotFound", err)
		}
		others := a.count(t, `SELECT COUNT(*) FROM tasks WHERE workspace_id = ?`, otherWS.String())
		if n, state := a.taskCount(t), a.state(t, card.ID); n != 0 || others != 0 || state != wantAwaiting {
			t.Errorf("tasks = %d/%d, state = %q", n, others, state)
		}
		if got := listed(t, a); !slices.Equal(got, []uuid.UUID{card.ID}) {
			t.Errorf("control: workspace A lists %v", got)
		}
	})
}

// [F1224-307]
func TestGateway_Approval_LogsCarryNoContent(t *testing.T) {
	const title, description = "SENTINEL-TITLE-5c2e", "SENTINEL-DESC-91ab"
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		logs := captureLog(t)
		args := `{"title":"` + title + `","description":"` + description + `"}`
		step := func(name string, run func()) {
			t.Helper()
			before := logs.Len()
			run()
			if logs.Len() == before {
				t.Errorf("%s logged nothing", name)
			}
		}
		step("approve", func() { _, _, _ = r.approve(r.propose(t, args)) })
		step("reject", func() { rejectAll(t, r, []uuid.UUID{r.propose(t, args).ID}) })
		step("changed", func() {
			card := r.propose(t, args)
			card.TargetHash = "sha256:0"
			_, _, _ = r.approve(card)
		})
		step("rolled_back", func() {
			card := r.propose(t, args)
			defer r.env.failWrite(t, card.ID.String())()
			_, _, _ = r.approve(card)
		})
		step("propose_fails", func() {
			inv := createInvocation(args)
			inv.Principal.ID = uuid.NewString()
			defer r.env.failWrite(t, inv.Principal.ID)()
			r.g.Invoke(context.Background(), inv)
		})
		step("expired", func() {
			card := r.propose(t, args)
			r.clock.set(taipeiNoon.Add(48 * time.Hour))
			_, _, _ = r.approve(card)
		})
		if got := logs.String(); strings.Contains(got, title) || strings.Contains(got, description) {
			t.Errorf("log carries content:\n%s", got)
		}
	})
}

// [F1224-308]
func TestApprovalRequestMigration_DownUp_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		want := func(step string, n int) {
			t.Helper()
			if got := r.count(t, r.env.objects); got != n {
				t.Fatalf("after %s: %d objects, want %d", step, got, n)
			}
		}
		want("open", 2)
		r.env.migration(t, "down")
		want("down", 0)
		r.env.migration(t, "up")
		want("up", 2)
		r.propose(t, `{"title":"A"}`)
	})
}

// Cards hold user text, so old ones are removed by age. [F1224-298]
func TestApprovalLedger_Prune_DualBackend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		old := pendingIDs(t, r, taipeiNoon.Add(-31*24*time.Hour), 1)
		fresh := pendingIDs(t, r, taipeiNoon.Add(-24*time.Hour), 1)
		if _, err := r.ledger.PruneOlderThan(context.Background(), taipeiNoon.Add(-30*24*time.Hour)); err != nil {
			t.Fatalf("PruneOlderThan: %v", err)
		}
		for id, want := range map[uuid.UUID]int{old[0]: 0, fresh[0]: 1} {
			got := r.count(t, `SELECT COUNT(*) FROM action_approval_requests WHERE action_id = ?`, id.String())
			if got != want {
				t.Errorf("rows for %s = %d, want %d", id, got, want)
			}
		}
	})
}

// The hash is that of the arguments, and the due date may pass while the card
// waits. [F1224-300]
func TestGateway_Approve_DueDateBecamePast(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		r := newRig(t, newEnv(t))
		r.clock.set(time.Date(2026, 12, 24, 15, 59, 0, 0, time.UTC)) // Taipei 12-24 23:59
		card := r.propose(t, `{"title":"A","due_date":"2026-12-24"}`)
		r.clock.set(time.Date(2026, 12, 24, 16, 5, 0, 0, time.UTC)) // Taipei 12-25 00:05
		view, _, err := r.approve(card)
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		task, err := r.tasks.GetTaskByID(context.Background(), *view.TaskID)
		if err != nil {
			t.Fatalf("GetTaskByID: %v", err)
		}
		if want := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC); !task.DueDate.Time.Equal(want) {
			t.Errorf("due = %v, want %v", task.DueDate.Time, want)
		}
	})
}

// slowApply writes through the decision transaction like create_task and, while
// stall is set, then hangs until its context ends. The short timeout applies
// only while it stalls, so the retry is not racing the clock.
type slowApply struct {
	capability.Approvable
	stall, wrote *atomic.Bool
}

func (s slowApply) Spec() capability.Spec {
	spec := s.Approvable.Spec()
	if s.stall.Load() {
		spec.Timeout = 250 * time.Millisecond
	}
	return spec
}

func (s slowApply) Apply(ctx context.Context, w capability.TxWriter, req capability.Request) (uuid.UUID, error) {
	id, err := s.Approvable.Apply(ctx, w, req)
	if err != nil || !s.stall.Load() {
		return id, err
	}
	s.wrote.Store(true)
	<-ctx.Done()
	return uuid.Nil, ctx.Err()
}

// A write that hangs is bounded, leaves nothing behind and can be approved
// again. [F1224-455]
func TestGateway_Approve_ApplyTimeout_LeavesAwaiting(t *testing.T) {
	forEachBackend(t, func(t *testing.T, newEnv func(*testing.T) approvalEnv) {
		env := newEnv(t)
		clock := &testClock{t: taipeiNoon}
		stall, wrote := &atomic.Bool{}, &atomic.Bool{}
		reg := capability.NewCreateTask(clock.now)
		reg.Capability = slowApply{Approvable: reg.Capability.(capability.Approvable), stall: stall, wrote: wrote}
		r := rigOn(t, env, env.ws, clock, env.actions, reg)
		card := r.propose(t, `{"title":"A"}`)

		stall.Store(true)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		_, changed, err := r.g.Approve(ctx, card.ID, webUser, card.TargetHash)
		if took := time.Since(start); took >= time.Second {
			t.Errorf("Approve took %v, want under 1s", took)
		}
		if !errors.Is(err, capability.ErrApprovalUnavailable) || changed {
			t.Errorf("Approve = %v, %v, want ErrApprovalUnavailable", changed, err)
		}
		if !wrote.Load() {
			t.Error("the task was never written, so the rollback is not proven")
		}
		if n, state := r.taskCount(t), r.state(t, card.ID); n != 0 || state != wantAwaiting || r.tokenUsed(t, card.ID) {
			t.Fatalf("tasks = %d, state = %q, token used %v, want a full rollback", n, state, r.tokenUsed(t, card.ID))
		}

		stall.Store(false)
		if _, changed, err := r.approve(card); err != nil || !changed {
			t.Fatalf("second Approve = %v, %v", changed, err)
		}
		if n, state := r.taskCount(t), r.state(t, card.ID); n != 1 || state != wantExecuted {
			t.Errorf("tasks = %d, state = %q, want 1 executed", n, state)
		}
	})
}
