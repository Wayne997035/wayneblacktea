package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Wayne997035/wayneblacktea/v2/internal/completioncandidate"
	"github.com/Wayne997035/wayneblacktea/v2/internal/mergedprs"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

type fakeSnapStore struct{ snapshot.StoreIface }

type fakeCandidateStore struct{ completioncandidate.Store }

type fakeMergedPRsStore struct{ mergedprs.Store }

// poolStores is the SQLite bundle that claims to have a Postgres pool. The
// pool is never dialled or used.
type poolStores struct{ storage.ServerStores }

func (poolStores) PgxPool() *pgxpool.Pool { return new(pgxpool.Pool) }

func newSQLiteStores(t *testing.T) storage.ServerStores {
	t.Helper()
	s, err := storage.NewServerStores(context.Background(),
		storage.FactoryConfig{Backend: storage.BackendSQLite, SQLitePath: ":memory:"})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type wantSpec struct {
	name         string
	retention    time.Duration
	hour, minute uint
	storeType    string // %T of spec.Store, for the adapter rows
	store        any    // expected Store value, for the rest
}

func assertSpecs(t *testing.T, got []scheduler.PrunerSpec, want []wantSpec) {
	t.Helper()
	if len(got) != len(want) {
		names := make([]string, 0, len(got))
		for _, s := range got {
			names = append(names, s.Name)
		}
		t.Fatalf("got %d specs %v, want %d", len(got), names, len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || g.Retention != w.retention || g.Hour != w.hour || g.Minute != w.minute {
			t.Errorf("spec %d = %s %v %02d:%02d, want %s %v %02d:%02d",
				i, g.Name, g.Retention, g.Hour, g.Minute, w.name, w.retention, w.hour, w.minute)
		}
		if g.Store == nil {
			t.Errorf("spec %q has nil Store", g.Name)
			continue
		}
		if w.storeType != "" {
			if typ := fmt.Sprintf("%T", g.Store); typ != w.storeType {
				t.Errorf("spec %q Store type = %s, want %s", g.Name, typ, w.storeType)
			}
		} else if any(g.Store) != w.store {
			t.Errorf("spec %q Store = %T (%p), want %T (%p)", g.Name, g.Store, g.Store, w.store, w.store)
		}
	}
}

const day = 24 * time.Hour

// wantAllSpecs is the full list with every optional dependency present and no
// Postgres pool.
func wantAllSpecs(stores storage.ServerStores, snap snapshot.StoreIface) []wantSpec {
	return []wantSpec{
		{name: "candidate", retention: 30 * day, hour: 23, minute: 0, storeType: "scheduler.candidatePrunerAdapter"},
		{name: "merged_prs_observed", retention: 30 * day, hour: 3, minute: 0, storeType: "scheduler.mergedPRsPrunerAdapter"},
		{name: "reflection", retention: 180 * day, hour: 3, minute: 45, store: stores.Reflection()},
		{name: "behavior_rule", retention: 365 * day, hour: 4, minute: 0, store: stores.BehaviorRule()},
		{name: "work_session_evidence", retention: 90 * day, hour: 4, minute: 20, store: stores.WorkSession()},
		{name: "activity_log", retention: 365 * day, hour: 4, minute: 35, store: stores.GTD()},
		{name: "project_status_snapshot", retention: 180 * day, hour: 4, minute: 40, store: snap},
		{name: "session_handoff", retention: 365 * day, hour: 4, minute: 45, store: stores.Session()},
		{
			name: "deletion_tombstones", retention: 30 * day, hour: 4, minute: 50,
			storeType: "scheduler.deletionTombstonePrunerAdapter",
		},
	}
}

// TestStorePrunerSpecs_SQLite pins order, retention, slot and store of every
// pruner on SQLite; there is no outcome pruner without a pool.
func TestStorePrunerSpecs_SQLite(t *testing.T) {
	// [F1224-193]
	stores := newSQLiteStores(t)
	snap := &fakeSnapStore{}
	got := storePrunerSpecs(stores, snap, &fakeCandidateStore{}, &fakeMergedPRsStore{})
	assertSpecs(t, got, wantAllSpecs(stores, snap))
}

// TestStorePrunerSpecs_SkipsNil: a missing optional dependency leaves its
// pruner out.
func TestStorePrunerSpecs_SkipsNil(t *testing.T) {
	// [F1224-193]
	stores := newSQLiteStores(t)
	var want []wantSpec
	for _, w := range wantAllSpecs(stores, nil) {
		if w.name != "candidate" && w.name != "merged_prs_observed" && w.name != "project_status_snapshot" {
			want = append(want, w)
		}
	}
	if len(want) != 6 {
		t.Fatalf("expected list has %d rows, want 6", len(want))
	}
	assertSpecs(t, storePrunerSpecs(stores, nil, nil, nil), want)
}

// TestStorePrunerSpecs_PostgresIncludesOutcome: with a pool the outcome pruner
// is third.
func TestStorePrunerSpecs_PostgresIncludesOutcome(t *testing.T) {
	// [F1224-193]
	stores := poolStores{newSQLiteStores(t)}
	snap := &fakeSnapStore{}
	all := wantAllSpecs(stores, snap)
	want := append([]wantSpec{}, all[:2]...)
	want = append(want, wantSpec{name: "outcome", retention: 90 * day, hour: 3, minute: 30, store: stores.Outcome()})
	want = append(want, all[2:]...)
	got := storePrunerSpecs(stores, snap, &fakeCandidateStore{}, &fakeMergedPRsStore{})
	assertSpecs(t, got, want)
}

// calledNames lists, in source order, the name of every function or method
// called under body.
func calledNames(body ast.Node) []string {
	var names []string
	ast.Inspect(body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := c.Fun.(type) {
		case *ast.Ident:
			names = append(names, f.Name)
		case *ast.SelectorExpr:
			names = append(names, f.Sel.Name)
		}
		return true
	})
	return names
}

// registersNamedSpec reports whether body passes a PrunerSpec literal whose
// Name is name to WithPruner.
func registersNamedSpec(body ast.Node, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := c.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "WithPruner" {
			return true
		}
		ast.Inspect(c, func(m ast.Node) bool {
			if lit, ok := m.(*ast.BasicLit); ok && lit.Value == `"`+name+`"` {
				found = true
			}
			return true
		})
		return true
	})
	return found
}

func funcIn(src, name string) (*ast.FuncDecl, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name+".go", src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	fn := findFuncDecl(file, name)
	if fn == nil {
		return nil, fmt.Errorf("func %s not found", name)
	}
	return fn, nil
}

// checkSchedulerWiring reports what is missing from the scheduler wiring in
// mainSrc (wireScheduler) and jobsSrc (registerSchedulerJobs).
func checkSchedulerWiring(mainSrc, jobsSrc string) ([]string, error) {
	wire, err := funcIn(mainSrc, "wireScheduler")
	if err != nil {
		return nil, err
	}
	jobs, err := funcIn(jobsSrc, "registerSchedulerJobs")
	if err != nil {
		return nil, err
	}
	var problems []string
	want := []string{
		"WithBehaviorGovernance", "WithAtomConsolidator", "WithAtomBridge",
		"WithCognitiveDeps", "wirePendingProposalsPruneSQLite",
	}
	next := 0
	for _, name := range calledNames(jobs.Body) {
		if next < len(want) && name == want[next] {
			next++
		}
	}
	if next < len(want) {
		problems = append(problems, "registerSchedulerJobs: missing or out of order: "+want[next])
	}
	if !rangeRegistersSpecs(wire.Body, "storePrunerSpecs") {
		problems = append(problems, "wireScheduler does not register every storePrunerSpecs entry")
	}
	if !strings.Contains(" "+strings.Join(calledNames(wire.Body), " ")+" ", " registerSchedulerJobs ") {
		problems = append(problems, "wireScheduler does not call registerSchedulerJobs")
	}
	if !registersNamedSpec(wire.Body, "discipline_event_m8") {
		problems = append(problems, "wireScheduler does not register discipline_event_m8")
	}
	return problems, nil
}

// TestWireScheduler_CallsEveryJobRegistrar reads the wiring source: no job
// registration may be dropped, and the checker must report each dropped one.
func TestWireScheduler_CallsEveryJobRegistrar(t *testing.T) {
	// [F1224-194]
	rawMain, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	rawJobs, err := os.ReadFile("scheduler_jobs.go")
	if err != nil {
		t.Fatalf("read scheduler_jobs.go: %v", err)
	}
	mainSrc, jobsSrc := string(rawMain), string(rawJobs)
	problems, err := checkSchedulerWiring(mainSrc, jobsSrc)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}

	cases := []struct {
		name, old string
		inJobs    bool
	}{
		{"no behavior governance", "sched.WithBehaviorGovernance(", true},
		{"no atom consolidator", "sched.WithAtomConsolidator(", true},
		{"no atom bridge", "sched.WithAtomBridge(", true},
		{"no cognitive deps", "sched.WithCognitiveDeps(", true},
		{"no proposals prune", "return wirePendingProposalsPruneSQLite(", true},
		{"no range over storePrunerSpecs", "range storePrunerSpecs(", false},
		{"no registerSchedulerJobs", "registerSchedulerJobs(sched", false},
		{"no discipline_event_m8", `"discipline_event_m8"`, false},
	}
	for _, tc := range cases {
		repl := "other("
		switch {
		case strings.HasPrefix(tc.old, "return "):
			repl = "return other("
		case strings.HasPrefix(tc.old, "range "):
			repl = "range other("
		case strings.HasPrefix(tc.old, "registerSchedulerJobs"):
			repl = "other(sched"
		case strings.HasPrefix(tc.old, `"`):
			repl = `"other"`
		}
		badMain, badJobs := mainSrc, jobsSrc
		target := &badMain
		if tc.inJobs {
			target = &badJobs
		}
		if strings.Count(*target, tc.old) != 1 {
			t.Fatalf("%s: %q must appear exactly once -- test is stale", tc.name, tc.old)
		}
		*target = strings.Replace(*target, tc.old, repl, 1)
		got, err := checkSchedulerWiring(badMain, badJobs)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) == 0 {
			t.Errorf("%s: not reported", tc.name)
		} else {
			t.Logf("%s: reported %v", tc.name, got)
		}
	}
}
