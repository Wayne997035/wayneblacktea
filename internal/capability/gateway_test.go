package capability_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/risk"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

const argSentinel = "SENTINEL-ARG-9f3a"

// Error codes as the spec spells them.
const (
	wantUnknown   = "unknown_capability"
	wantInvalid   = "invalid_arguments"
	wantExecution = "execution_error"
)

// fakeDecisions implements only the two reads the capability may use; any
// other method panics through the nil embedded interface.
type fakeDecisions struct {
	decision.StoreIface
	rows        []db.Decision
	err         error
	byRepoCalls int
	allCalls    int
	repo        string
	limit       int32
	offset      int32
}

func (f *fakeDecisions) ByRepo(_ context.Context, repo string, limit, offset int32) ([]db.Decision, error) {
	f.byRepoCalls++
	f.repo, f.limit, f.offset = repo, limit, offset
	return f.rows, f.err
}

func (f *fakeDecisions) All(_ context.Context, limit int32) ([]db.Decision, error) {
	f.allCalls++
	f.limit = limit
	return f.rows, f.err
}

func decisionRow(title, text, repo string) db.Decision {
	return db.Decision{
		Title: title, Decision: text,
		RepoName:  pgtype.Text{String: repo, Valid: repo != ""},
		CreatedAt: pgtype.Timestamptz{Time: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), Valid: true},
	}
}

type testCap struct {
	spec  capability.Spec
	exec  func(context.Context, capability.Request) (capability.Result, error)
	calls atomic.Int32
}

func (c *testCap) Spec() capability.Spec { return c.spec }

func (c *testCap) Execute(ctx context.Context, req capability.Request) (capability.Result, error) {
	c.calls.Add(1)
	if c.exec == nil {
		return capability.Result{Evidence: "done"}, nil
	}
	return c.exec(ctx, req)
}

func newTestCap(name string, effect capability.EffectClass) *testCap {
	return &testCap{spec: capability.Spec{
		Name: name, Version: "1", EffectClass: effect, RiskTier: risk.T1, Timeout: 30 * time.Second,
	}}
}

func passThrough(json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }

func registration(c *testCap) capability.Registration {
	return capability.Registration{
		Capability: c, Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`), Normalize: passThrough,
	}
}

// spyStore wraps a real store, injecting errors and recording the contexts.
type spyStore struct {
	capability.ActionStore
	createErr, finishErr     error
	createCalls, finishCalls int
	createLeft, finishLeft   time.Duration
}

func timeLeft(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return time.Until(deadline)
}

func (s *spyStore) Create(ctx context.Context, a capability.Action) error {
	s.createCalls++
	s.createLeft = timeLeft(ctx)
	if s.createErr != nil {
		return s.createErr
	}
	return s.ActionStore.Create(ctx, a)
}

func (s *spyStore) Finish(ctx context.Context, id uuid.UUID, st capability.Status, code string, at time.Time) error {
	s.finishCalls++
	s.finishLeft = timeLeft(ctx)
	if s.finishErr != nil {
		return s.finishErr
	}
	return s.ActionStore.Finish(ctx, id, st, code, at)
}

func openStore(t *testing.T) (*wbtsqlite.RuntimeActionStore, *wbtsqlite.DB) {
	t.Helper()
	d, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return wbtsqlite.NewRuntimeActionStore(d), d
}

func newGateway(t *testing.T, store capability.ActionStore, regs ...capability.Registration) *capability.Gateway {
	t.Helper()
	reg, err := capability.NewRegistry(regs...)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	g, err := capability.NewGateway(reg, store)
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g
}

func invocation(name, args string) capability.Invocation {
	turn := uuid.New()
	return capability.Invocation{
		RunID: uuid.New(), TurnID: &turn, Principal: policy.Principal{Kind: policy.KindHuman, ID: "t"},
		Name: name, Args: json.RawMessage(args),
	}
}

func onlyRow(t *testing.T, store capability.ActionStore, runID uuid.UUID) capability.Action {
	t.Helper()
	rows, err := store.ListByRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListByRun: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want exactly 1", len(rows))
	}
	return rows[0]
}

// rawRows renders every column of every audit row, including the ones Action
// does not carry.
func rawRows(t *testing.T, d *wbtsqlite.DB) string {
	t.Helper()
	rows, err := d.SqlConn().QueryContext(context.Background(), `SELECT id, run_id, turn_id, capability,
capability_version, effect_class, risk_tier, status, idempotency_key, approval_id, external_id,
verification_status, started_at, finished_at, error_code FROM runtime_actions`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	var out strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan: %v", err)
		}
		for _, v := range vals {
			fmt.Fprintf(&out, "%s|", v)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out.String()
}

// captureLog redirects slog. Tests using it must not call t.Parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// invokeList runs args through a fresh Gateway over the real capability.
func invokeList(t *testing.T, src *fakeDecisions, args string) capability.Outcome {
	t.Helper()
	store, _ := openStore(t)
	g := newGateway(t, store, capability.NewListRecentDecisions(src))
	return g.Invoke(context.Background(), invocation("list_recent_decisions", args))
}

// [F1224-10]
func TestCapabilityGateway_ExecuteReadCapability_ReturnsEvidence(t *testing.T) {
	t.Run("evidence_and_limit", readEvidenceAndLimit)
	t.Run("execute_gets_normalized_args", readNormalizedArgs)

	t.Run("repo_uses_by_repo", func(t *testing.T) {
		src := &fakeDecisions{}
		invokeList(t, src, `{"repo_name":"a","limit":5}`)
		if src.byRepoCalls != 1 || src.allCalls != 0 || src.repo != "a" || src.limit != 5 || src.offset != 0 {
			t.Errorf("ByRepo calls %d (%q,%d,%d), All calls %d", src.byRepoCalls, src.repo, src.limit, src.offset, src.allCalls)
		}
	})

	t.Run("no_repo_uses_all_and_empty_result", func(t *testing.T) {
		src := &fakeDecisions{}
		out := invokeList(t, src, ``)
		if src.allCalls != 1 || src.byRepoCalls != 0 {
			t.Errorf("All calls %d, ByRepo calls %d, want 1 and 0", src.allCalls, src.byRepoCalls)
		}
		if out.Evidence != "no decisions found" {
			t.Errorf("evidence = %q", out.Evidence)
		}
	})

	t.Run("line_format", func(t *testing.T) {
		out := invokeList(t, &fakeDecisions{rows: []db.Decision{decisionRow("t1", "d1", "")}}, `{}`)
		if want := "- 2026-01-02 [-] t1: d1"; out.Evidence != want {
			t.Errorf("evidence = %q, want %q", out.Evidence, want)
		}
	})
}

func readEvidenceAndLimit(t *testing.T) {
	src := &fakeDecisions{rows: []db.Decision{
		decisionRow("SENTINEL-ONE", "a", "r"), decisionRow("SENTINEL-TWO", "b", "r"),
	}}
	out := invokeList(t, src, `{"limit":5}`)
	if out.Decision != policy.Allow || out.Status != capability.StatusExecuted {
		t.Fatalf("decision/status = %v/%q, want ALLOW/executed", out.Decision, out.Status)
	}
	for _, want := range []string{"SENTINEL-ONE", "SENTINEL-TWO"} {
		if !strings.Contains(out.Evidence, want) {
			t.Errorf("evidence lacks %s: %q", want, out.Evidence)
		}
	}
	if src.limit != 5 {
		t.Errorf("store limit = %d, want 5", src.limit)
	}
}

// readNormalizedArgs wraps the real capability to see what Execute receives.
func readNormalizedArgs(t *testing.T) {
	reg := capability.NewListRecentDecisions(&fakeDecisions{})
	inner := reg.Capability
	var seen string
	spy := &testCap{spec: inner.Spec()}
	spy.exec = func(ctx context.Context, req capability.Request) (capability.Result, error) {
		seen = string(req.Args)
		return inner.Execute(ctx, req)
	}
	reg.Capability = spy
	store, _ := openStore(t)
	out := newGateway(t, store, reg).Invoke(context.Background(),
		invocation("list_recent_decisions", `{ "limit" : 5 }`))
	if seen != `{"limit":5}` || out.NormalizedArgs != `{"limit":5}` {
		t.Errorf("args seen %q, outcome %q, want both {\"limit\":5}", seen, out.NormalizedArgs)
	}
}

// [F1224-11]
func TestCapabilityGateway_PersistsRuntimeAction_WithEffectClassAndRiskTier(t *testing.T) {
	t.Run("executed_row", auditExecutedRow)
	t.Run("pending_while_executing", auditPendingWhileExecuting)

	for _, tc := range []struct{ name, capName, args, code string }{
		{"unknown", "send_email", `{}`, wantUnknown},
		{"invalid_arguments", "list_recent_decisions", `{"repo_name":"` + argSentinel + `","limit":0}`, wantInvalid},
		{"policy_denied", "writer", `{"x":"` + argSentinel + `"}`, "policy_denied"},
	} {
		t.Run("denied_"+tc.name, func(t *testing.T) {
			logs := captureLog(t)
			store, d := openStore(t)
			g := newGateway(t, store, capability.NewListRecentDecisions(&fakeDecisions{}),
				registration(newTestCap("writer", policy.EffectWriteReversible)))
			inv := invocation(tc.capName, tc.args)
			g.Invoke(context.Background(), inv)
			row := onlyRow(t, store, inv.RunID)
			if row.Status != capability.StatusDenied || row.ErrorCode != tc.code || row.FinishedAt == nil {
				t.Errorf("row = %+v, want denied/%s finished", row, tc.code)
			}
			if strings.Contains(rawRows(t, d), argSentinel) || strings.Contains(logs.String(), argSentinel) {
				t.Errorf("argument leaked into the row or the log: %s", logs)
			}
		})
	}
}

func auditExecutedRow(t *testing.T) {
	logs := captureLog(t)
	store, d := openStore(t)
	g := newGateway(t, store, capability.NewListRecentDecisions(&fakeDecisions{}))
	inv := invocation("list_recent_decisions", `{"repo_name":"`+argSentinel+`"}`)
	out := g.Invoke(context.Background(), inv)
	row := onlyRow(t, store, inv.RunID)
	want := capability.Action{
		ID: out.ActionID, RunID: inv.RunID, Capability: "list_recent_decisions", CapabilityVersion: "1",
		EffectClass: policy.EffectRead, RiskTier: risk.T0, Status: capability.StatusExecuted,
	}
	got := row
	got.TurnID, got.StartedAt, got.FinishedAt = nil, time.Time{}, nil
	if got != want {
		t.Errorf("row = %+v, want %+v (id = the outcome's ActionID)", got, want)
	}
	if row.TurnID == nil || *row.TurnID != *inv.TurnID || row.FinishedAt == nil {
		t.Errorf("turn_id or finished_at wrong: %+v", row)
	}
	if out.StartedAt.IsZero() || out.FinishedAt.IsZero() {
		t.Errorf("outcome times = %v %v", out.StartedAt, out.FinishedAt)
	}
	if raw := rawRows(t, d); raw == "" || strings.Contains(raw, argSentinel) {
		t.Errorf("stored row empty or carries the argument: %q", raw)
	}
	if strings.Contains(logs.String(), argSentinel) {
		t.Errorf("log carries the argument: %s", logs)
	}
}

func auditPendingWhileExecuting(t *testing.T) {
	store, _ := openStore(t)
	inv := invocation("probe", `{}`)
	var during []capability.Action
	c := newTestCap("probe", policy.EffectRead)
	c.exec = func(ctx context.Context, _ capability.Request) (capability.Result, error) {
		rows, err := store.ListByRun(ctx, inv.RunID)
		during = rows
		return capability.Result{}, err
	}
	newGateway(t, store, registration(c)).Invoke(context.Background(), inv)
	if len(during) != 1 || during[0].Status != capability.StatusPending || during[0].FinishedAt != nil {
		t.Errorf("rows during Execute = %+v, want one pending, unfinished", during)
	}
}

// [F1224-12]
func TestCapabilityGateway_UnknownCapability_DeniedT7(t *testing.T) {
	store, _ := openStore(t)
	c := newTestCap("probe", policy.EffectRead)
	g := newGateway(t, store, registration(c))
	inv := invocation("send_email", `{}`)
	out := g.Invoke(context.Background(), inv)
	if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != wantUnknown ||
		out.RiskTier != risk.T7 || out.EffectClass != policy.EffectDestructive || out.NormalizedArgs != "" {
		t.Errorf("outcome = %+v", out)
	}
	if out.Evidence != "capability is not available" {
		t.Errorf("evidence = %q", out.Evidence)
	}
	row := onlyRow(t, store, inv.RunID)
	if row.Capability != "send_email" || row.RiskTier != risk.T7 || row.EffectClass != policy.EffectDestructive {
		t.Errorf("row = %+v", row)
	}
	if n := c.calls.Load(); n != 0 {
		t.Errorf("registered capability executed %d times", n)
	}
}

// [F1224-13]
func TestCapabilityGateway_HostileName_NotPersisted(t *testing.T) {
	for label, name := range map[string]string{
		"nul": "bad\x00name", "long": strings.Repeat("a", 500), "upper": "Send_Email", "empty": "",
	} {
		t.Run(label, func(t *testing.T) {
			logs := captureLog(t)
			store, d := openStore(t)
			g := newGateway(t, store, registration(newTestCap("probe", policy.EffectRead)))
			inv := invocation(name, `{"a":"`+argSentinel+`"}`)
			out := g.Invoke(context.Background(), inv)
			if out.Capability != "invalid_name" {
				t.Errorf("Capability = %q, want invalid_name", out.Capability)
			}
			if row := onlyRow(t, store, inv.RunID); row.Capability != "invalid_name" {
				t.Errorf("stored capability = %q", row.Capability)
			}
			if strings.Contains(logs.String(), argSentinel) {
				t.Errorf("log carries the argument: %s", logs)
			}
			if name == "" {
				return
			}
			for where, text := range map[string]string{
				"outcome": fmt.Sprintf("%s|%s|%s|%s|%s", out.Capability, out.Version, out.ErrorCode, out.Evidence, out.NormalizedArgs),
				"row":     rawRows(t, d),
				"log":     logs.String(),
			} {
				if strings.Contains(text, name) {
					t.Errorf("%s carries the raw name", where)
				}
			}
		})
	}
}

// The real policy checks who asks before it lets a read through. [F1224-290]
func TestGateway_Policy_ReadNeedsKnownPrincipal(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		allow bool
	}{
		{policy.KindHuman, true}, {"user", false}, {"", false},
	} {
		t.Run("kind_"+tc.kind, func(t *testing.T) {
			store, _ := openStore(t)
			c := newTestCap("reader", policy.EffectRead)
			inv := invocation("reader", `{}`)
			inv.Principal = policy.Principal{Kind: tc.kind, ID: "web"}
			out := newGateway(t, store, registration(c)).Invoke(context.Background(), inv)
			decision, status, code, calls := policy.Allow, capability.StatusExecuted, "", int32(1)
			if !tc.allow {
				decision, status, code, calls = policy.Deny, capability.StatusDenied, "policy_denied", 0
			}
			if out.Decision != decision || out.Status != status || out.ErrorCode != code || c.calls.Load() != calls {
				t.Errorf("outcome = %+v, calls %d", out, c.calls.Load())
			}
		})
	}
}

// [F1224-15]
func TestCapabilityGateway_InvalidArguments_NotExecuted(t *testing.T) {
	for _, args := range []string{
		`{"limit":0}`, `{"limit":21}`, `{"limit":2.5}`, `{"limit":"x"}`, `{"zzz":1}`, `{"limit":`, `[1]`,
		`{"limit":1} {}`, `{"zzz_sentinel":1}`, `{"repo_name":"` + argSentinel + `","limit":0}`,
	} {
		t.Run(args, func(t *testing.T) {
			logs := captureLog(t)
			store, _ := openStore(t)
			src := &fakeDecisions{}
			g := newGateway(t, store, capability.NewListRecentDecisions(src))
			out := g.Invoke(context.Background(), invocation("list_recent_decisions", args))
			if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != wantInvalid {
				t.Errorf("outcome = %+v", out)
			}
			if out.Evidence != "arguments are not valid for this capability" || out.NormalizedArgs != "" {
				t.Errorf("evidence %q normalized %q", out.Evidence, out.NormalizedArgs)
			}
			if src.allCalls+src.byRepoCalls != 0 {
				t.Errorf("executed %d times", src.allCalls+src.byRepoCalls)
			}
			if strings.Contains(logs.String(), "zzz_sentinel") || strings.Contains(logs.String(), argSentinel) {
				t.Errorf("log carries argument content: %s", logs)
			}
		})
	}
}

type brokenAudit struct {
	spy            *spyStore
	reader, writer *testCap
	g              *capability.Gateway
}

func newBrokenAudit(t *testing.T) brokenAudit {
	t.Helper()
	store, _ := openStore(t)
	b := brokenAudit{
		spy:    &spyStore{ActionStore: store},
		reader: newTestCap("reader", policy.EffectRead),
		writer: newTestCap("writer", policy.EffectWriteExternal),
	}
	b.g = newGateway(t, b.spy, registration(b.reader), registration(b.writer),
		capability.NewListRecentDecisions(&fakeDecisions{}))
	return b
}

func (b brokenAudit) invoke(name, args string) capability.Outcome {
	return b.g.Invoke(context.Background(), invocation(name, args))
}

// [F1224-16]
func TestCapabilityGateway_AuditUnavailable(t *testing.T) {
	t.Run("create_fails", auditCreateFails)

	t.Run("finish_fails", func(t *testing.T) {
		logs := captureLog(t)
		b := newBrokenAudit(t)
		b.spy.finishErr = errors.New("store down")
		out := b.invoke("reader", `{"a":"`+argSentinel+`"}`)
		if out.Status != capability.StatusExecuted || out.ErrorCode != "" || out.Evidence != "done" {
			t.Errorf("outcome = %+v", out)
		}
		if logs.Len() == 0 || strings.Contains(logs.String(), argSentinel) {
			t.Errorf("want a warning without the argument, got %q", logs)
		}
	})

	t.Run("nil_dependencies", func(t *testing.T) {
		reg, err := capability.NewRegistry()
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		store, _ := openStore(t)
		if _, err := capability.NewGateway(nil, store); err == nil {
			t.Error("nil registry: want an error")
		}
		if _, err := capability.NewGateway(reg, nil); err == nil {
			t.Error("nil store: want an error")
		}
	})
}

func auditCreateFails(t *testing.T) {
	logs := captureLog(t)
	b := newBrokenAudit(t)
	b.spy.createErr = errors.New("store down")

	out := b.invoke("reader", `{"a":"`+argSentinel+`"}`)
	if out.Status != capability.StatusExecuted || b.reader.calls.Load() != 1 || b.spy.finishCalls != 0 {
		t.Errorf("read: status %q calls %d finish %d", out.Status, b.reader.calls.Load(), b.spy.finishCalls)
	}
	out = b.invoke("writer", `{"a":"`+argSentinel+`"}`)
	if out.Decision != policy.Deny || out.Status != capability.StatusDenied || out.ErrorCode != "audit_unavailable" ||
		out.Evidence != "the action could not be recorded" || b.writer.calls.Load() != 0 {
		t.Errorf("write: %+v calls %d", out, b.writer.calls.Load())
	}
	out = b.invoke("send_email", `{}`)
	if out.ErrorCode != wantUnknown || out.Evidence != "capability is not available" {
		t.Errorf("unknown: %+v", out)
	}
	out = b.invoke("list_recent_decisions", `{"repo_name":"`+argSentinel+`","limit":0}`)
	if out.ErrorCode != wantInvalid || out.Evidence != "arguments are not valid for this capability" {
		t.Errorf("invalid: %+v", out)
	}
	if strings.Contains(logs.String(), argSentinel) {
		t.Errorf("log carries the argument: %s", logs)
	}
}

// [F1224-17]
func TestCapabilityGateway_CallerCancelled_StillFinishesAudit(t *testing.T) {
	checkDeadlines := func(t *testing.T, spy *spyStore) {
		t.Helper()
		for op, left := range map[string]time.Duration{"Create": spy.createLeft, "Finish": spy.finishLeft} {
			if left <= 0 || left > 2*time.Second {
				t.Errorf("%s ctx: %v left, want a deadline within 2s", op, left)
			}
		}
	}

	t.Run("cancelled_during_execute", func(t *testing.T) {
		store, _ := openStore(t)
		spy := &spyStore{ActionStore: store}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c := newTestCap("probe", policy.EffectRead)
		c.exec = func(context.Context, capability.Request) (capability.Result, error) {
			cancel()
			return capability.Result{Evidence: "ok"}, nil
		}
		inv := invocation("probe", `{}`)
		newGateway(t, spy, registration(c)).Invoke(ctx, inv)
		row := onlyRow(t, store, inv.RunID)
		if row.Status != capability.StatusExecuted || row.FinishedAt == nil {
			t.Errorf("row = %+v, want executed and finished", row)
		}
		checkDeadlines(t, spy)
	})

	t.Run("cancelled_before_invoke", func(t *testing.T) {
		store, _ := openStore(t)
		spy := &spyStore{ActionStore: store}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		inv := invocation("send_email", `{}`)
		newGateway(t, spy).Invoke(ctx, inv)
		row := onlyRow(t, store, inv.RunID)
		if row.Status != capability.StatusDenied || row.ErrorCode != wantUnknown {
			t.Errorf("row = %+v", row)
		}
		checkDeadlines(t, spy)
	})
}

// [F1224-22]
func TestNewRegistry_RejectsInvalidRegistration(t *testing.T) {
	good := func() capability.Registration { return registration(newTestCap("ok", policy.EffectRead)) }
	mutated := func(f func(*testCap)) capability.Registration {
		c := newTestCap("ok", policy.EffectRead)
		f(c)
		return registration(c)
	}
	noCap, noNormalize := good(), good()
	noCap.Capability = nil
	noNormalize.Normalize = nil

	cases := []struct {
		name string
		regs []capability.Registration
	}{
		{"uppercase_name", []capability.Registration{mutated(func(c *testCap) { c.spec.Name = "Ok" })}},
		{"name_65", []capability.Registration{mutated(func(c *testCap) { c.spec.Name = strings.Repeat("a", 65) })}},
		{"duplicate", []capability.Registration{good(), good()}},
		{"nil_capability", []capability.Registration{noCap}},
		{"nil_normalize", []capability.Registration{noNormalize}},
		{"effect_zero", []capability.Registration{mutated(func(c *testCap) { c.spec.EffectClass = 0 })}},
		{"timeout_zero", []capability.Registration{mutated(func(c *testCap) { c.spec.Timeout = 0 })}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := capability.NewRegistry(tc.regs...); err == nil {
				t.Error("want an error")
			}
		})
	}
	t.Run("valid", func(t *testing.T) {
		if _, err := capability.NewRegistry(good()); err != nil {
			t.Errorf("valid registration: %v", err)
		}
	})
}

// [F1224-23]
func TestCapabilityGateway_ExecuteFailure_FixedEvidence(t *testing.T) {
	const errSentinel = "SENTINEL-ERR-77c1"
	const failedText = "the capability failed"
	check := func(
		t *testing.T, store capability.ActionStore, runID uuid.UUID, out capability.Outcome, code, evidence string,
	) {
		t.Helper()
		if out.Status != capability.StatusFailed || out.ErrorCode != code || out.Evidence != evidence {
			t.Errorf("outcome = %+v", out)
		}
		if row := onlyRow(t, store, runID); row.Status != capability.StatusFailed || row.ErrorCode != code {
			t.Errorf("row = %+v", row)
		}
		all := fmt.Sprintf("%s|%s|%s|%s|%s", out.Capability, out.Version, out.ErrorCode, out.Evidence, out.NormalizedArgs)
		if strings.Contains(all, errSentinel) {
			t.Errorf("error text reached the outcome: %s", all)
		}
	}

	t.Run("error", func(t *testing.T) {
		store, _ := openStore(t)
		c := newTestCap("probe", policy.EffectRead)
		c.exec = func(context.Context, capability.Request) (capability.Result, error) {
			return capability.Result{Evidence: errSentinel}, errors.New(errSentinel)
		}
		inv := invocation("probe", `{}`)
		out := newGateway(t, store, registration(c)).Invoke(context.Background(), inv)
		check(t, store, inv.RunID, out, wantExecution, failedText)
	})

	t.Run("timeout", func(t *testing.T) {
		store, _ := openStore(t)
		c := newTestCap("probe", policy.EffectRead)
		c.spec.Timeout = 50 * time.Millisecond
		var hasDeadline bool
		var left time.Duration
		c.exec = func(ctx context.Context, _ capability.Request) (capability.Result, error) {
			var deadline time.Time
			deadline, hasDeadline = ctx.Deadline()
			left = time.Until(deadline)
			<-ctx.Done()
			return capability.Result{}, ctx.Err()
		}
		parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		inv := invocation("probe", `{}`)
		out := newGateway(t, store, registration(c)).Invoke(parent, inv)
		if !hasDeadline || left > c.spec.Timeout {
			t.Errorf("deadline %v, %v left, want within %v", hasDeadline, left, c.spec.Timeout)
		}
		check(t, store, inv.RunID, out, "timeout", "the capability timed out")
	})

	t.Run("caller_cancel_reaches_execute", func(t *testing.T) {
		store, _ := openStore(t)
		c := newTestCap("probe", policy.EffectRead)
		started := make(chan struct{})
		c.exec = func(ctx context.Context, _ capability.Request) (capability.Result, error) {
			close(started)
			<-ctx.Done()
			return capability.Result{}, ctx.Err()
		}
		g := newGateway(t, store, registration(c))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		inv := invocation("probe", `{}`)
		done := make(chan capability.Outcome, 1)
		go func() { done <- g.Invoke(ctx, inv) }()
		giveUp := time.After(5 * time.Second)
		select {
		case <-started:
		case <-giveUp:
			t.Fatal("Execute never started")
		}
		cancel()
		select {
		case out := <-done:
			check(t, store, inv.RunID, out, wantExecution, failedText)
		case <-giveUp:
			t.Fatal("Execute did not wake up after the caller cancelled")
		}
	})
}

// [F1224-24]
func TestCapabilityGateway_Declarations_SortedWithSchema(t *testing.T) {
	store, _ := openStore(t)
	g := newGateway(t, store,
		registration(newTestCap("zeta", policy.EffectRead)),
		capability.NewListRecentDecisions(&fakeDecisions{}),
		registration(newTestCap("alpha", policy.EffectRead)))
	for range 50 {
		var names []string
		for _, d := range g.Declarations() {
			names = append(names, d.Name)
		}
		if got := strings.Join(names, ","); got != "alpha,list_recent_decisions,zeta" {
			t.Fatalf("names = %q", got)
		}
	}
	decl := g.Declarations()[1]
	var schema struct {
		AdditionalProperties *bool `json:"additionalProperties"`
		Properties           map[string]struct {
			Minimum int `json:"minimum"`
			Maximum int `json:"maximum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(decl.InputSchema, &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	limit := schema.Properties["limit"]
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties || limit.Minimum != 1 || limit.Maximum != 20 {
		t.Errorf("schema = %s", decl.InputSchema)
	}
	if _, ok := schema.Properties["repo_name"]; !ok || decl.Description == "" {
		t.Errorf("repo_name or description missing: %+v", decl)
	}
}

// A capability that runs out of its own time is told apart from one that
// failed. [F1224-454]
func TestCapabilityGateway_Timeout_RecordsTimeoutCode(t *testing.T) {
	log := captureLog(t)
	store, _ := openStore(t)
	c := newTestCap("probe", policy.EffectRead)
	c.spec.Timeout = 50 * time.Millisecond
	c.exec = func(ctx context.Context, _ capability.Request) (capability.Result, error) {
		<-ctx.Done()
		return capability.Result{}, ctx.Err()
	}
	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	inv := invocation("probe", `{}`)

	out := newGateway(t, store, registration(c)).Invoke(parent, inv)

	if out.Status != capability.StatusFailed || out.ErrorCode != "timeout" || out.Evidence != "the capability timed out" {
		t.Errorf("outcome = %+v", out)
	}
	if row := onlyRow(t, store, inv.RunID); row.Status != capability.StatusFailed || row.ErrorCode != "timeout" {
		t.Errorf("row = %+v", row)
	}
	if !strings.Contains(log.String(), "code=timeout") {
		t.Errorf("log has no code=timeout:\n%s", log)
	}
}

// A caller that gives up first is not the capability timing out. [F1224-454]
func TestCapabilityGateway_CallerCancel_NotTimeout(t *testing.T) {
	// The deadline case makes the execution context report DeadlineExceeded
	// too, so only the caller's context tells the two apart.
	callers := map[string]func() (context.Context, context.CancelFunc){
		"caller deadline before Spec.Timeout": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 50*time.Millisecond)
		},
		"caller cancels": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			return ctx, cancel
		},
	}
	for name, newCaller := range callers {
		t.Run(name, func(t *testing.T) {
			store, _ := openStore(t)
			c := newTestCap("probe", policy.EffectRead)
			c.exec = func(ctx context.Context, _ capability.Request) (capability.Result, error) {
				<-ctx.Done()
				return capability.Result{}, ctx.Err()
			}
			g := newGateway(t, store, registration(c))
			ctx, cancel := newCaller()
			defer cancel()
			inv := invocation("probe", `{}`)

			out := g.Invoke(ctx, inv)

			if out.Status != capability.StatusFailed || out.ErrorCode != wantExecution {
				t.Errorf("outcome = %+v, want %s", out, wantExecution)
			}
			if row := onlyRow(t, store, inv.RunID); row.ErrorCode != wantExecution {
				t.Errorf("row = %+v", row)
			}
		})
	}
}
