package policy_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	migrationfs "github.com/Wayne997035/wayneblacktea/v2/migrations"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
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

// approvalBackend is one store plus a direct look at its table.
type approvalBackend struct {
	store policy.ApprovalStore
	clock *testClock
	ids   func(t *testing.T) []string
}

func openSQLiteApprovals(t *testing.T, path string, clock *testClock) (*sqlite.DB, approvalBackend) {
	t.Helper()
	d, err := sqlite.Open(context.Background(), path, "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ids := func(t *testing.T) []string {
		t.Helper()
		rows, err := d.SqlConn().QueryContext(context.Background(), `SELECT id FROM action_approvals ORDER BY id`)
		if err != nil {
			t.Fatalf("list ids: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan id: %v", err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("list ids: %v", err)
		}
		return out
	}
	return d, approvalBackend{store: sqlite.NewApprovalStore(d, clock.now), clock: clock, ids: ids}
}

func newSQLiteApprovals(t *testing.T) approvalBackend {
	t.Helper()
	_, b := openSQLiteApprovals(t, filepath.Join(t.TempDir(), "approval.db"), newTestClock())
	return b
}

var (
	approvalPGOnce sync.Once
	approvalPool   *pgxpool.Pool
	errApprovalPG  error
)

// startApprovalPostgres runs postgres:16-alpine and applies only 000094: the
// table has no FK and depends on no other table.
func startApprovalPostgres() (*pgxpool.Pool, error) {
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("wbt_approval"),
		tcpostgres.WithUsername("wbt"),
		tcpostgres.WithPassword("wbt"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	// up, down, up: the down file has to undo the up file completely.
	for _, f := range []string{
		"000094_action_approvals.up.sql", "000094_action_approvals.down.sql", "000094_action_approvals.up.sql",
	} {
		body, err := migrationfs.FS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

func newPGApprovals(t *testing.T) approvalBackend {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode (requires Docker)")
	}
	approvalPGOnce.Do(func() { approvalPool, errApprovalPG = startApprovalPostgres() })
	if errApprovalPG != nil {
		t.Fatalf("start postgres: %v", errApprovalPG)
	}
	if _, err := approvalPool.Exec(context.Background(), `TRUNCATE action_approvals`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	clock := newTestClock()
	ids := func(t *testing.T) []string {
		t.Helper()
		rows, err := approvalPool.Query(context.Background(), `SELECT id::text FROM action_approvals ORDER BY 1`)
		if err != nil {
			t.Fatalf("list ids: %v", err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect ids: %v", err)
		}
		return out
	}
	return approvalBackend{store: policy.NewPGApprovalStore(approvalPool, clock.now), clock: clock, ids: ids}
}

func testBinding() policy.ApprovalBinding {
	return policy.ApprovalBinding{
		Capability: "repo.write", CapabilityVersion: "1",
		TargetHash:    policy.TargetHash([]byte(`{"repo":"A"}`)),
		PrincipalKind: policy.KindHuman, PrincipalID: "id-a",
	}
}

func mustCreate(t *testing.T, b approvalBackend, bind policy.ApprovalBinding) policy.ApprovalToken {
	t.Helper()
	tok, err := b.store.Create(context.Background(), bind, b.clock.now().Add(time.Hour))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return tok
}

func wantRejected(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, policy.ErrApprovalRejected) {
		t.Errorf("%s: err = %v, want ErrApprovalRejected", what, err)
	}
}

func wantOK(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: err = %v, want nil", what, err)
	}
}

// [F1224-41]
func checkSingleUse(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()

	tok := mustCreate(t, b, bind)
	wantOK(t, "first consume", b.store.Consume(ctx, tok.ID, bind))
	wantRejected(t, "second consume", b.store.Consume(ctx, tok.ID, bind))

	raced := mustCreate(t, b, bind)
	const n = 20
	errs := make(chan error, n)
	start := make(chan struct{})
	for range n {
		go func() {
			<-start
			errs <- b.store.Consume(ctx, raced.ID, bind)
		}()
	}
	close(start)
	ok := 0
	for range n {
		if err := <-errs; err == nil {
			ok++
		} else {
			wantRejected(t, "losing consume", err)
		}
	}
	if ok != 1 {
		t.Errorf("concurrent consume succeeded %d times, want exactly 1", ok)
	}
}

// [F1224-43]
func checkExpired(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()

	early := mustCreate(t, b, bind)
	late := mustCreate(t, b, bind)
	b.clock.set(early.ExpiresAt.Add(-time.Millisecond))
	wantOK(t, "one millisecond before expiry", b.store.Consume(ctx, early.ID, bind))
	b.clock.set(late.ExpiresAt)
	wantRejected(t, "at expiry", b.store.Consume(ctx, late.ID, bind))
	// The rejection must not have written consumed_at.
	b.clock.set(late.ExpiresAt.Add(-time.Minute))
	wantOK(t, "same token with the clock wound back", b.store.Consume(ctx, late.ID, bind))
}

// rejectThenConsume changes one field per case; the original binding must
// still work afterwards.
func rejectThenConsume(t *testing.T, b approvalBackend, mutate map[string]func(*policy.ApprovalBinding)) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()
	for name, change := range mutate {
		tok := mustCreate(t, b, bind)
		other := bind
		change(&other)
		wantRejected(t, name, b.store.Consume(ctx, tok.ID, other))
		wantOK(t, "original binding after "+name, b.store.Consume(ctx, tok.ID, bind))
	}
}

// [F1224-44]
func checkTargetHashMismatch(t *testing.T, b approvalBackend) {
	t.Helper()
	rejectThenConsume(t, b, map[string]func(*policy.ApprovalBinding){
		"other hash": func(x *policy.ApprovalBinding) { x.TargetHash = policy.TargetHash([]byte(`{"repo":"B"}`)) },
	})
}

// [F1224-46]
func checkCapabilityMismatch(t *testing.T, b approvalBackend) {
	t.Helper()
	rejectThenConsume(t, b, map[string]func(*policy.ApprovalBinding){
		"other capability": func(x *policy.ApprovalBinding) { x.Capability = "repo.delete" },
		"other version":    func(x *policy.ApprovalBinding) { x.CapabilityVersion = "2" },
	})
}

// [F1224-45]
func checkConfusedDeputy(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()
	tok := mustCreate(t, b, bind)

	operator := bind
	operator.PrincipalKind, operator.PrincipalID = policy.KindOperator, "id-op"
	operator.TargetHash = policy.TargetHash([]byte(`{"repo":"B"}`))
	kind := bind
	kind.PrincipalKind = policy.KindOperator
	id := bind
	id.PrincipalID = "id-b"

	wantRejected(t, "operator on repo B", b.store.Consume(ctx, tok.ID, operator))
	wantRejected(t, "kind only", b.store.Consume(ctx, tok.ID, kind))
	wantRejected(t, "id only", b.store.Consume(ctx, tok.ID, id))
	wantRejected(t, "random token id", b.store.Consume(ctx, uuid.New(), bind))
	wantRejected(t, "random token id validate", b.store.Validate(ctx, uuid.New(), bind))
	wantOK(t, "owner", b.store.Consume(ctx, tok.ID, bind))
}

// [F1224-47]
func checkValidateDoesNotConsume(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()

	tok := mustCreate(t, b, bind)
	wantOK(t, "validate 1", b.store.Validate(ctx, tok.ID, bind))
	wantOK(t, "validate 2", b.store.Validate(ctx, tok.ID, bind))
	wantOK(t, "consume", b.store.Consume(ctx, tok.ID, bind))
	wantRejected(t, "validate after consume", b.store.Validate(ctx, tok.ID, bind))

	other := mustCreate(t, b, bind)
	for name, change := range map[string]func(*policy.ApprovalBinding){
		"capability":         func(x *policy.ApprovalBinding) { x.Capability = "repo.delete" },
		"capability_version": func(x *policy.ApprovalBinding) { x.CapabilityVersion = "2" },
		"target_hash":        func(x *policy.ApprovalBinding) { x.TargetHash = policy.TargetHash(nil) },
		"principal_kind":     func(x *policy.ApprovalBinding) { x.PrincipalKind = policy.KindOperator },
		"principal_id":       func(x *policy.ApprovalBinding) { x.PrincipalID = "id-b" },
	} {
		changed := bind
		change(&changed)
		wantRejected(t, "validate with other "+name, b.store.Validate(ctx, other.ID, changed))
	}
	b.clock.set(other.ExpiresAt)
	wantRejected(t, "validate at expiry", b.store.Validate(ctx, other.ID, bind))
	b.clock.set(other.ExpiresAt.Add(-time.Millisecond))
	wantOK(t, "validate one millisecond before expiry", b.store.Validate(ctx, other.ID, bind))
}

// Binding values Postgres would refuse to store are a rejection, not a
// database error, on both backends.
func checkInvalidBinding(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()
	tok := mustCreate(t, b, bind)

	nul, utf := bind, bind
	nul.PrincipalID = "id\x00a"
	utf.Capability = "repo\xff"
	for name, bad := range map[string]policy.ApprovalBinding{"NUL": nul, "bad UTF-8": utf} {
		wantRejected(t, name+" consume", b.store.Consume(ctx, tok.ID, bad))
		wantRejected(t, name+" validate", b.store.Validate(ctx, tok.ID, bad))
	}

	before := b.ids(t)
	if _, err := b.store.Create(ctx, nul, b.clock.now().Add(time.Hour)); !errors.Is(err, policy.ErrInvalidApproval) {
		t.Errorf("Create with NUL: err = %v, want ErrInvalidApproval", err)
	}
	if after := b.ids(t); len(after) != len(before) {
		t.Errorf("rows after rejected Create = %d, want %d", len(after), len(before))
	}
	wantOK(t, "original binding", b.store.Consume(ctx, tok.ID, bind))
}

// checkPrune needs an empty table: it asserts exactly which row survives.
func checkPrune(t *testing.T, b approvalBackend) {
	t.Helper()
	ctx, bind := context.Background(), testBinding()
	today := b.clock.now()

	b.clock.set(today.Add(-40 * 24 * time.Hour))
	if _, err := b.store.Create(ctx, bind, today.Add(-31*24*time.Hour)); err != nil {
		t.Fatalf("Create old: %v", err)
	}
	keep, err := b.store.Create(ctx, bind, today)
	if err != nil {
		t.Fatalf("Create current: %v", err)
	}
	b.clock.set(today)

	n, err := b.store.PruneOlderThan(ctx, today.Add(-30*24*time.Hour))
	if err != nil || n != 1 {
		t.Errorf("PruneOlderThan = %d, %v, want 1, nil", n, err)
	}
	if got, want := b.ids(t), []string{keep.ID.String()}; !slices.Equal(got, want) {
		t.Errorf("remaining rows = %v, want %v", got, want)
	}
}

// [F1224-41]
func TestApprovalToken_SingleUse_SecondConsumeRejected(t *testing.T) {
	checkSingleUse(t, newSQLiteApprovals(t))
}

// [F1224-42] The outcome is the same after the database file is reopened.
func TestApprovalToken_SingleUse_SurvivesProcessRestart(t *testing.T) {
	ctx, bind := context.Background(), testBinding()
	path, clock := filepath.Join(t.TempDir(), "restart.db"), newTestClock()

	d, b := openSQLiteApprovals(t, path, clock)
	used := mustCreate(t, b, bind)
	unused := mustCreate(t, b, bind)
	wantOK(t, "consume before restart", b.store.Consume(ctx, used.ID, bind))
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	_, reopened := openSQLiteApprovals(t, path, clock)
	wantRejected(t, "used token after restart", reopened.store.Consume(ctx, used.ID, bind))
	wantOK(t, "unused token after restart", reopened.store.Consume(ctx, unused.ID, bind))
}

// [F1224-43]
func TestApprovalToken_ExpiredRejected(t *testing.T) {
	checkExpired(t, newSQLiteApprovals(t))
}

// [F1224-44]
func TestApprovalToken_TargetHashMismatchRejected(t *testing.T) {
	checkTargetHashMismatch(t, newSQLiteApprovals(t))
}

// [F1224-45]
func TestApprovalToken_ConfusedDeputy_OperatorCannotReuseHumanGrantOnDifferentTarget(t *testing.T) {
	checkConfusedDeputy(t, newSQLiteApprovals(t))
}

// [F1224-46]
func TestApprovalToken_CapabilityMismatchRejected(t *testing.T) {
	checkCapabilityMismatch(t, newSQLiteApprovals(t))
}

// [F1224-47] Validate agrees with Consume and never spends the token. A broken
// database is an error that is not ErrApprovalRejected.
func TestApprovalToken_ValidateDoesNotConsume(t *testing.T) {
	checkValidateDoesNotConsume(t, newSQLiteApprovals(t))

	ctx, bind := context.Background(), testBinding()
	d, b := openSQLiteApprovals(t, filepath.Join(t.TempDir(), "closed.db"), newTestClock())
	tok := mustCreate(t, b, bind)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	for name, err := range map[string]error{
		"Validate": b.store.Validate(ctx, tok.ID, bind),
		"Consume":  b.store.Consume(ctx, tok.ID, bind),
	} {
		if err == nil || errors.Is(err, policy.ErrApprovalRejected) {
			t.Errorf("%s on a closed database: err = %v, want a database error", name, err)
		}
	}
}

// [F1224-48] Both backends behave the same; prune removes only old rows.
func TestApprovalStore_DualBackendParity(t *testing.T) {
	checks := []struct {
		name string
		run  func(*testing.T, approvalBackend)
	}{
		{"single use", checkSingleUse},
		{"expired", checkExpired},
		{"target hash", checkTargetHashMismatch},
		{"capability", checkCapabilityMismatch},
		{"confused deputy", checkConfusedDeputy},
		{"validate", checkValidateDoesNotConsume},
		{"invalid binding", checkInvalidBinding},
		{"prune", checkPrune},
	}
	backends := []struct {
		name string
		open func(*testing.T) approvalBackend
	}{{"sqlite", newSQLiteApprovals}, {"postgres", newPGApprovals}}

	for _, be := range backends {
		for _, c := range checks {
			t.Run(be.name+"/"+c.name, func(t *testing.T) { c.run(t, be.open(t)) })
		}
	}

	t.Run("postgres/database error", func(t *testing.T) {
		b, bind := newPGApprovals(t), testBinding()
		tok := mustCreate(t, b, bind)
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		for name, err := range map[string]error{
			"Validate": b.store.Validate(cancelled, tok.ID, bind),
			"Consume":  b.store.Consume(cancelled, tok.ID, bind),
		} {
			if err == nil || errors.Is(err, policy.ErrApprovalRejected) {
				t.Errorf("%s with a cancelled context: err = %v, want a database error", name, err)
			}
		}
		wantOK(t, "consume afterwards", b.store.Consume(context.Background(), tok.ID, bind))
	})
}
