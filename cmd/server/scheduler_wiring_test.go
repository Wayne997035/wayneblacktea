package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/discord"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/scheduler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

// wiringTestStores is a minimal storage.ServerStores test double for
// wirePendingProposalsPruneSQLite. It embeds the (nil) interface so any
// method other than the one overridden below panics if invoked --
// wirePendingProposalsPruneSQLite (main.go:954-963) only ever calls
// SqliteDB(), so that is the only method this stub needs to implement.
// Building a fuller fake ServerStores was explicitly out of scope per the
// dispatch prompt; this embed-nil-interface pattern keeps the double to the
// one method actually exercised.
type wiringTestStores struct {
	storage.ServerStores
	sqliteDB *wbtsqlite.DB
}

func (s wiringTestStores) SqliteDB() *wbtsqlite.DB { return s.sqliteDB }

// newWiringTestScheduler builds a minimal *scheduler.Scheduler suitable for
// exercising wirePendingProposalsPruneSQLite in isolation, without a live DB
// or the rest of wireScheduler's setup. All optional deps are nil; none of
// them are touched by scheduler.New's registration path (they are only read
// inside job-run callback methods, which nothing here invokes) -- matching
// the nil-heavy construction pattern internal/scheduler's own tests already
// use (e.g. internal/scheduler/pending_proposals_prune_sqlite_test.go).
func newWiringTestScheduler(t *testing.T) *scheduler.Scheduler {
	t.Helper()
	sc, err := scheduler.New(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	return sc
}

// pendingProposalsPruneSQLiteFieldIsNil reads the unexported
// pendingProposalsPruneSQLite field on *scheduler.Scheduler via reflection
// and reports whether it is a TRUE nil interface.
//
// reflect.Value.IsNil() operates directly on the interface's (type, value)
// pair and does NOT require calling Interface() (which panics on a field
// obtained from a different package via FieldByName) -- so this is a plain
// `field == nil` check, just reached through reflection because the field
// itself is package-private to internal/scheduler. It correctly distinguishes
// a true nil interface (both the type and value words are nil) from a
// non-nil interface boxing a broken/nil-backed concrete pointer (only the
// value word would be a "nil-ish" pointer; the type word is still set, so
// IsNil() on the interface reports false) -- exactly the typed-nil trap
// wirePendingProposalsPruneSQLite's doc comment (main.go:948-953) documents.
func pendingProposalsPruneSQLiteFieldIsNil(t *testing.T, sc *scheduler.Scheduler) bool {
	t.Helper()
	v := reflect.ValueOf(sc).Elem().FieldByName("pendingProposalsPruneSQLite")
	if !v.IsValid() {
		t.Fatal("scheduler.Scheduler has no field named pendingProposalsPruneSQLite -- test is stale, update it")
	}
	return v.IsNil()
}

// TestWirePendingProposalsPruneSQLite_SQLiteBackend_WiresUsableStore covers
// the happy path: when stores.SqliteDB() returns a real, non-nil *DB (SQLite
// backend), the scheduler must receive a non-nil, usable prune store.
func TestWirePendingProposalsPruneSQLite_SQLiteBackend_WiresUsableStore(t *testing.T) {
	db, err := wbtsqlite.Open(context.Background(), ":memory:", "")
	if err != nil {
		t.Fatalf("wbtsqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	sc := newWiringTestScheduler(t)
	stores := wiringTestStores{sqliteDB: db}

	if err := wirePendingProposalsPruneSQLite(sc, stores); err != nil {
		t.Fatalf("wirePendingProposalsPruneSQLite: %v", err)
	}

	if pendingProposalsPruneSQLiteFieldIsNil(t, sc) {
		t.Fatal("expected a non-nil prune store to be wired when SqliteDB() returns a real *DB")
	}

	// "Usable" proof: wirePendingProposalsPruneSQLite's production body
	// (main.go:957) constructs the wired store as
	// wbtsqlite.NewProposalStore(sqliteDB) from this exact db. Exercise that
	// same construction independently against the same in-memory DB to prove
	// it is a working store backed by real (migrated) schema, not just a
	// non-nil pointer.
	usable := wbtsqlite.NewProposalStore(db)
	if _, _, err := usable.MarkAndDeleteStaleProposals(
		context.Background(), 24*time.Hour, 24*time.Hour, 24*time.Hour, "wiring-test",
	); err != nil {
		t.Fatalf("MarkAndDeleteStaleProposals against wired store's backing DB: %v", err)
	}
}

// TestWirePendingProposalsPruneSQLite_PostgresBackend_StaysTrueNilInterface
// covers the boundary that matters: when stores.SqliteDB() returns nil
// (Postgres deployment), the interface reaching
// scheduler.WithPendingProposalsPruneSQLite -- and therefore the field it
// stores -- must stay a TRUE nil interface, not a non-nil interface boxing a
// broken concrete store. See pendingProposalsPruneSQLiteFieldIsNil's doc
// comment for exactly which failure mode this assertion catches.
func TestWirePendingProposalsPruneSQLite_PostgresBackend_StaysTrueNilInterface(t *testing.T) {
	sc := newWiringTestScheduler(t)
	stores := wiringTestStores{sqliteDB: nil} // Postgres deployment: no SQLite backend wired.

	if err := wirePendingProposalsPruneSQLite(sc, stores); err != nil {
		t.Fatalf("wirePendingProposalsPruneSQLite: %v", err)
	}

	if !pendingProposalsPruneSQLiteFieldIsNil(t, sc) {
		t.Fatal("expected pendingProposalsPruneSQLite to stay a TRUE nil interface on Postgres " +
			"(SqliteDB() == nil); a non-nil interface here means the typed-nil guard regressed and " +
			"a Postgres deployment would wire a broken SQLite prune store")
	}
}

// TestWireDiscordSender_NilClient_StaysTrueNilInterface covers the crash
// scenario (DISCORD_WEBHOOK_URL unset): discord.NewClient() returns a nil
// *discord.Client, and wireDiscordSender must hand scheduler.New a TRUE nil
// DiscordSender -- not a non-nil interface boxing a nil pointer. Unlike
// pendingProposalsPruneSQLiteFieldIsNil above, no reflection is needed here:
// wireDiscordSender's return value is directly inspectable in this package,
// so `dc == nil` on the interface value itself is the whole test.
func TestWireDiscordSender_NilClient_StaysTrueNilInterface(t *testing.T) {
	dc := wireDiscordSender(nil)
	if dc != nil {
		t.Fatal("expected wireDiscordSender(nil) to return a TRUE nil DiscordSender; got a non-nil " +
			"interface -- this means a nil *discord.Client got boxed and " +
			"sendDailyReviewReminder's `s.discord == nil` guard (scheduler.go:842) will not fire, " +
			"reproducing the SIGSEGV this fix exists to prevent")
	}
}

// TestWireDiscordSender_NonNilClient_PassesThrough covers the happy path
// (DISCORD_WEBHOOK_URL set): a real, non-nil *discord.Client must still reach
// the scheduler as a usable, non-nil DiscordSender.
func TestWireDiscordSender_NonNilClient_PassesThrough(t *testing.T) {
	client := &discord.Client{}
	dc := wireDiscordSender(client)
	if dc == nil {
		t.Fatal("expected wireDiscordSender to pass a non-nil *discord.Client through as a non-nil " +
			"DiscordSender")
	}
}

// findFuncDecl returns the receiver-less function called name, or nil when the
// file has none (or it has no body).
func findFuncDecl(file *ast.File, name string) *ast.FuncDecl {
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name && fd.Body != nil {
			return fd
		}
	}
	return nil
}

// rangeRegistersSpecs reports whether body ranges over listFunc(...) and passes
// the loop variable to WithPruner.
func rangeRegistersSpecs(body ast.Node, listFunc string) bool {
	registered := false
	ast.Inspect(body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		call, ok := rs.X.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != listFunc {
			return true
		}
		v, ok := rs.Value.(*ast.Ident)
		if !ok {
			return true
		}
		ast.Inspect(rs.Body, func(m ast.Node) bool {
			c, ok := m.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "WithPruner" || len(c.Args) == 0 {
				return true
			}
			if arg, ok := c.Args[0].(*ast.Ident); ok && arg.Name == v.Name {
				registered = true
			}
			return true
		})
		return true
	})
	return registered
}

// TestWireScheduler_RegistersEveryPgPrunerSpec is a source-level guard: it
// asserts wireScheduler ranges over pgPrunerSpecs(...) and passes the loop
// variable to WithPruner. Dropping the loop, the WithPruner call, or swapping
// in a different list turns it red, with no database needed.
func TestWireScheduler_RegistersEveryPgPrunerSpec(t *testing.T) {
	// [F1203-03] wireScheduler must register every pgPrunerSpecs entry via WithPruner.
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	fn := findFuncDecl(file, "wireScheduler")
	if fn == nil {
		t.Fatal("func wireScheduler not found in main.go -- test is stale, update it")
	}
	if !rangeRegistersSpecs(fn.Body, "pgPrunerSpecs") {
		t.Errorf("wireScheduler does not register every pgPrunerSpecs entry via WithPruner")
	}
}

// TestPgPrunerSpecs_PinsRuntimeRunAndAICostLedger pins the Postgres-only
// pruner list: names, retention, schedule slot and store type. Expected values
// come from the requirements, not from the code: ai_cost_ledger keeps 30 days
// and prunes at 04:15 (docs/retention-policy.md); runtime_run keeps 30 days and
// prunes at 04:55, the first free slot after 04:50 (WBT 3.0 slice 3d, GTD 55d814f6).
func TestPgPrunerSpecs_PinsRuntimeRunAndAICostLedger(t *testing.T) {
	// [F1127-36] runtime_run is registered with 30-day retention at 04:55 and a non-nil store.
	type want struct {
		retention    time.Duration
		hour, minute uint
		store        any // a value of the type the spec must use
	}
	expected := map[string]want{
		// [F1203-07] ai_cost_ledger uses its own adapter, never the runtime_run store (decision 81eb1ef6).
		"ai_cost_ledger": {30 * 24 * time.Hour, 4, 15, scheduler.NewAICostLedgerPrunerAdapter(nil)},
		"runtime_run":    {30 * 24 * time.Hour, 4, 55, (*wbtruntime.Store)(nil)},
		// [F1224-49] approval tokens keep 30 days past expiry, pruned at 05:05.
		"action_approval": {30 * 24 * time.Hour, 5, 5, (*policy.PGApprovalStore)(nil)},
	}

	specs := pgPrunerSpecs(nil)
	if len(specs) != len(expected) {
		t.Errorf("len(pgPrunerSpecs) = %d, want %d", len(specs), len(expected))
	}
	seen := map[string]int{}
	for _, spec := range specs {
		seen[spec.Name]++
		w, ok := expected[spec.Name]
		if !ok {
			t.Errorf("unexpected pruner %q", spec.Name)
			continue
		}
		if spec.Retention != w.retention || spec.Hour != w.hour || spec.Minute != w.minute {
			t.Errorf("pruner %q = retention %v at %02d:%02d, want %v at %02d:%02d",
				spec.Name, spec.Retention, spec.Hour, spec.Minute, w.retention, w.hour, w.minute)
		}
		// A nil Store has a nil type, so it fails here too.
		if got, want := reflect.TypeOf(spec.Store), reflect.TypeOf(w.store); got != want {
			t.Errorf("pruner %q Store type = %v, want %v", spec.Name, got, want)
		}
	}
	for name := range expected {
		if seen[name] != 1 {
			t.Errorf("pruner %q appears %d times, want exactly 1", name, seen[name])
		}
	}
}

// runPrunerJob takes the job name from the scheduler wireScheduler builds, runs
// it and waits until gone reports that the old row was deleted.
func runPrunerJob(t *testing.T, stores storage.ServerStores, name string, gone func() bool) {
	t.Helper()
	sched, err := wireScheduler(stores, aiWiring{}, nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("wireScheduler: %v", err)
	}
	var found []gocron.Job
	for _, j := range schedulerJobs(t, sched) {
		if j.Name() == name {
			found = append(found, j)
		}
	}
	if len(found) != 1 {
		t.Fatalf("jobs named %s = %d, want 1", name, len(found))
	}
	sched.Start()
	defer sched.Stop()
	if err := found[0].RunNow(); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	// RunNow only queues the job.
	deadline := time.Now().Add(5 * time.Second)
	for !gone() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not delete the 31 day old row", name)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// [F1224-314] wireScheduler registers the proposal prune on both backends, and
// running it deletes only what is older than 30 days.
func TestApprovalRequestPruner_BothBackends(t *testing.T) {
	for name, open := range map[string]func(*testing.T) storage.ServerStores{
		"sqlite": wiringStores, "postgres": postgresWiringStores,
	} {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			a := newRealApp(t, stores, nil)
			old, young := a.propose(t, "old"), a.propose(t, "young")
			age := func(id uuid.UUID, days int) {
				at := time.Now().UTC().AddDate(0, 0, -days)
				var err error
				if pool := stores.PgxPool(); pool != nil {
					_, err = pool.Exec(context.Background(),
						`UPDATE action_approval_requests SET created_at = $1 WHERE action_id = $2`, at, id)
				} else {
					_, err = stores.SqliteDB().SqlConn().ExecContext(context.Background(),
						`UPDATE action_approval_requests SET created_at = ? WHERE action_id = ?`,
						at.Format("2006-01-02T15:04:05.000Z07:00"), id.String())
				}
				if err != nil {
					t.Fatalf("age: %v", err)
				}
			}
			age(old.ID, 31)
			age(young.ID, 29)
			left := func(id uuid.UUID) int {
				if pool := stores.PgxPool(); pool != nil {
					return scanCount(t, pool.QueryRow(context.Background(),
						`SELECT COUNT(*) FROM action_approval_requests WHERE action_id = $1`, id))
				}
				return scanCount(t, stores.SqliteDB().SqlConn().QueryRowContext(context.Background(),
					`SELECT COUNT(*) FROM action_approval_requests WHERE action_id = ?`, id.String()))
			}
			if left(old.ID) != 1 || left(young.ID) != 1 {
				t.Fatal("rows missing before the prune")
			}
			runPrunerJob(t, stores, "daily-action_approval_request-prune", func() bool { return left(old.ID) == 0 })
			if left(young.ID) != 1 {
				t.Fatal("the 29 day old row was pruned")
			}
		})
	}
}

// [F1224-316] SQLite prunes spent and expired approval tokens too, 30 days past
// expiry.
func TestApprovalTokenPruner_SQLite(t *testing.T) {
	stores := wiringStores(t)
	token := func(daysAgo int) uuid.UUID {
		expired := time.Now().UTC().AddDate(0, 0, -daysAgo)
		tokens := wbtsqlite.NewApprovalStore(stores.SqliteDB(), func() time.Time { return expired.Add(-time.Hour) })
		tok, err := tokens.Create(context.Background(), policy.ApprovalBinding{
			Capability: "create_task", CapabilityVersion: "1", TargetHash: "sha256:ab",
			PrincipalKind: policy.KindHuman, PrincipalID: "web",
		}, expired)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		return tok.ID
	}
	old, young := token(31), token(29)
	left := func(id uuid.UUID) int {
		return scanCount(t, stores.SqliteDB().SqlConn().QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM action_approvals WHERE id = ?`, id.String()))
	}
	if left(old) != 1 || left(young) != 1 {
		t.Fatal("rows missing before the prune")
	}
	runPrunerJob(t, stores, "daily-action_approval_sqlite-prune", func() bool { return left(old) == 0 })
	if left(young) != 1 {
		t.Fatal("the 29 day old token was pruned")
	}
}
