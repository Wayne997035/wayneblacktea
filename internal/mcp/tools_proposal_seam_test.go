package mcp

// Tests for the accept-seam scaffolding in tools_proposal.go: goal / project
// go through proposal.AcceptOrchestration. The adapter helpers here wrap the
// real per-backend adapter so later proposal types can reuse them; the
// Postgres half is tools_proposal_seam_pg_test.go.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

const (
	seamRaceText     = "proposal already resolved by concurrent request"
	seamGenericText  = "accepting proposal failed (ref "
	seamGoalPayload  = `{"title":"seam goal","area":"engineering"}`
	seamSessionActor = "S2a-A"
)

// seamStats is what a recording adapter observed across every accept on one
// Server. Tests drive accepts sequentially, so it is not locked.
type seamStats struct {
	actors          []string
	beginTx         int
	materialize     int
	materializeErrs []error
	resolve         int
}

// seamFault makes a recording adapter fail one step; nil fields pass through
// to the real adapter.
type seamFault struct {
	materialize error
	resolve     error
}

// recordingAcceptAdapter counts the calls made on a real adapter and applies
// the configured fault.
type recordingAcceptAdapter struct {
	proposal.AcceptAdapter
	stats *seamStats
	fault seamFault
}

func (a *recordingAcceptAdapter) BeginTx(ctx context.Context) error {
	a.stats.beginTx++
	return a.AcceptAdapter.BeginTx(ctx)
}

func (a *recordingAcceptAdapter) Materialize(ctx context.Context, prop *db.PendingProposal, prepared any) (any, error) {
	a.stats.materialize++
	if a.fault.materialize != nil {
		return nil, a.fault.materialize
	}
	created, err := a.AcceptAdapter.Materialize(ctx, prop, prepared)
	a.stats.materializeErrs = append(a.stats.materializeErrs, err)
	return created, err
}

func (a *recordingAcceptAdapter) ResolveAccepted(ctx context.Context) (*db.PendingProposal, error) {
	a.stats.resolve++
	if a.fault.resolve != nil {
		return nil, a.fault.resolve
	}
	return a.AcceptAdapter.ResolveAccepted(ctx)
}

// recordSeam installs a recording wrapper around the adapter s would build by
// itself. The inner factory runs on a Server holding only the backend fields,
// so the production seamAdapter is what gets wrapped.
func recordSeam(s *Server, fault seamFault) *seamStats {
	stats := &seamStats{}
	backend := &Server{
		pool:            s.pool,
		pgGTD:           s.pgGTD,
		pgProposal:      s.pgProposal,
		pgLearning:      s.pgLearning,
		pgDecision:      s.pgDecision,
		pgKnowledge:     s.pgKnowledge,
		sqliteGTD:       s.sqliteGTD,
		sqliteProposal:  s.sqliteProposal,
		sqliteLearning:  s.sqliteLearning,
		sqliteDecision:  s.sqliteDecision,
		sqliteKnowledge: s.sqliteKnowledge,
	}
	s.newAcceptAdapter = func(id uuid.UUID, actorSessionID string) proposal.AcceptAdapter {
		stats.actors = append(stats.actors, actorSessionID)
		return &recordingAcceptAdapter{
			AcceptAdapter: backend.seamAdapter(id, actorSessionID),
			stats:         stats,
			fault:         fault,
		}
	}
	return stats
}

// fakeAcceptAdapter is a storage-free adapter for Servers with no backend: it
// serves prop and fails Materialize with materializeErr.
type fakeAcceptAdapter struct {
	proposal.BaseAcceptAdapter
	prop           *db.PendingProposal
	materializeErr error
}

func (a *fakeAcceptAdapter) ReadPending(context.Context) (*db.PendingProposal, error) {
	return a.prop, nil
}

func (a *fakeAcceptAdapter) BeginTx(context.Context) error { return nil }

func (a *fakeAcceptAdapter) Materialize(context.Context, *db.PendingProposal, any) (any, error) {
	return nil, a.materializeErr
}

func (a *fakeAcceptAdapter) ResolveAccepted(context.Context) (*db.PendingProposal, error) {
	return a.prop, nil
}

func (a *fakeAcceptAdapter) Commit(context.Context) error { return nil }

func (a *fakeAcceptAdapter) Rollback(context.Context) {}

// failingGetProposalStore fails the pre-read with a non-NotFound error.
type failingGetProposalStore struct{ *stubProposalStore }

func (failingGetProposalStore) Get(context.Context, uuid.UUID) (*db.PendingProposal, error) {
	return nil, errors.New(proposalDriverError)
}

// seamAccept runs confirm_proposal accept and returns the tool-result text,
// failing the test if the result's error flag is not wantErr.
func seamAccept(ctx context.Context, t *testing.T, s *Server, id uuid.UUID, wantErr bool) string {
	t.Helper()
	r := baselineConfirm(ctx, t, s, id.String(), baselineActionAccept)
	if r.IsError != wantErr {
		t.Fatalf("accept IsError = %v, want %v: %s", r.IsError, wantErr, resultText(r))
	}
	return resultText(r)
}

// assertNoConstraintDetail fails if text names the schema object that rejected
// a write.
func assertNoConstraintDetail(t *testing.T, text string) {
	t.Helper()
	for _, fragment := range []string{"constraint", "UNIQUE", "SQLSTATE", "projects_", "projects."} {
		if strings.Contains(text, fragment) {
			t.Errorf("client text discloses %q: %q", fragment, text)
		}
	}
}

// [F1223-20] A goal proposal is accepted through the seam and keeps the
// SQLite created shape.
func TestAcceptProposal_Seam_Goal_SQLite(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})
	id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "seam goal", baselineCreated(t, r), "id", "title")
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselineCount(t, fix, "goals"); n != 1 {
		t.Errorf("goals rows = %d, want 1", n)
	}
}

// [F1223-21] A project proposal is accepted through the seam; a duplicate name
// fails without naming the constraint and leaves the proposal pending.
func TestAcceptProposal_Seam_Project_SQLite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})
	payload := `{"name":"seam-proj","title":"Seam project","area":"engineering"}`

	first := baselineSeed(t, s, proposal.TypeProject, payload)
	r := baselineConfirm(ctx, t, s, first.String(), baselineActionAccept)
	baselineWantKeys(t, "seam project", baselineCreated(t, r), "id", "name", "title")
	if stats.materialize != 1 {
		t.Errorf("adapter Materialize calls = %d, want 1", stats.materialize)
	}

	second := baselineSeed(t, s, proposal.TypeProject, payload)
	text := seamAccept(ctx, t, s, second, true)
	if !strings.HasPrefix(text, "creating project failed (ref ") {
		t.Errorf("duplicate name text = %q, want prefix %q", text, "creating project failed (ref ")
	}
	assertNoConstraintDetail(t, text)
	baselineWantPending(t, s, second)
	if n := baselineCount(t, fix, "projects"); n != 1 {
		t.Errorf("projects rows = %d, want 1", n)
	}
}

// [F1223-22] A failed resolve rolls the materialised goal back.
func TestAcceptProposal_Seam_Goal_ResolveFailureRollsBack_SQLite(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{resolve: errors.New("boom")})
	id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)

	text := seamAccept(context.Background(), t, s, id, true)
	if !strings.HasPrefix(text, seamGenericText) {
		t.Errorf("text = %q, want prefix %q", text, seamGenericText)
	}
	if stats.materialize != 1 || len(stats.materializeErrs) != 1 || stats.materializeErrs[0] != nil {
		t.Errorf("Materialize calls = %d errs = %v, want one successful call", stats.materialize, stats.materializeErrs)
	}
	if stats.resolve != 1 {
		t.Errorf("ResolveAccepted calls = %d, want 1", stats.resolve)
	}
	if n := baselineCount(t, fix, "goals"); n != 0 {
		t.Errorf("goals rows = %d, want 0 after rollback", n)
	}
	baselineWantPending(t, s, id)
}

// [F1223-23] Each class of seam error has its own client text, and no driver
// detail reaches the client on the single or the batch path.
func TestAcceptProposal_Seam_ErrorMapping(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	buf := bufferLogger(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		fault seamFault
		exact string
	}{
		{"lost race, not found", seamFault{resolve: proposal.ErrNotFound}, seamRaceText},
		{"lost race, already resolved", seamFault{resolve: proposal.ErrAlreadyResolved}, seamRaceText},
		{"other error", seamFault{resolve: errors.New("x")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestWorkSessionServerWithDB(t)
			recordSeam(s, tc.fault)
			text := seamAccept(ctx, t, s, baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload), true)
			if tc.exact != "" && text != tc.exact {
				t.Errorf("text = %q, want %q", text, tc.exact)
			}
			if tc.exact == "" && !strings.HasPrefix(text, seamGenericText) {
				t.Errorf("text = %q, want prefix %q", text, seamGenericText)
			}
		})
	}

	t.Run("store error keeps the operation only", func(t *testing.T) {
		s, _ := newTestWorkSessionServerWithDB(t)
		recordSeam(s, seamFault{materialize: &proposal.OpError{Op: "creating goal", Err: errors.New(proposalDriverError)}})
		id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)

		single := seamAccept(ctx, t, s, id, true)
		res, err := s.batchAccept(ctx, []uuid.UUID{id})
		if err != nil {
			t.Fatalf("batchAccept: %v", err)
		}
		for where, text := range map[string]string{"single": single, "batch": resultText(res)} {
			assertNoDriverDetail(t, where, text)
			if !strings.Contains(text, "creating goal") {
				t.Errorf("%s text = %q, want the failed operation", where, text)
			}
		}
		if !strings.HasPrefix(single, "creating goal failed (ref ") {
			t.Errorf("single text = %q, want the generic store-error form", single)
		}
		if !strings.Contains(buf.String(), "host=db-prod.internal.example") {
			t.Errorf("server log did not retain the full error: %q", buf.String())
		}
	})
}

// [F1223-24] The pre-read keeps the not-found, already-resolved and
// fetch-failure texts.
func TestAcceptProposal_Seam_PreRead(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	ctx := context.Background()
	s, _ := newTestWorkSessionServerWithDB(t)

	if got := seamAccept(ctx, t, s, uuid.New(), true); got != "proposal not found" {
		t.Errorf("unknown id text = %q", got)
	}

	id := baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload)
	seamAccept(ctx, t, s, id, false)
	if got := seamAccept(ctx, t, s, id, true); got != "proposal already accepted" {
		t.Errorf("accepted proposal text = %q", got)
	}

	broken := &Server{proposal: failingGetProposalStore{&stubProposalStore{}}}
	got := seamAccept(ctx, t, broken, uuid.New(), true)
	if !strings.HasPrefix(got, "fetching proposal failed (ref ") {
		t.Errorf("read failure text = %q", got)
	}
	assertNoDriverDetail(t, "pre-read", got)
}

// [F1223-25] A bad payload is rejected before any transaction opens.
func TestAcceptProposal_Seam_PayloadGate(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	cases := []struct {
		name    string
		typ     proposal.Type
		payload string
		want    string
		prefix  bool
	}{
		{"not json", proposal.TypeGoal, `{not json`, "decoding goal payload failed (ref ", true},
		{"missing title", proposal.TypeGoal, `{"title":""}`, "goal payload missing title", false},
		{
			"long title", proposal.TypeGoal, `{"title":"` + strings.Repeat("a", 513) + `"}`,
			"goal title exceeds 512 bytes", false,
		},
		{
			"bad due_date", proposal.TypeGoal, `{"title":"t","due_date":"not-a-date"}`,
			"parsing due_date in payload failed (ref ", true,
		},
		{"bad goal_id", proposal.TypeProject, `{"title":"t","goal_id":"xyz"}`, "invalid goal_id in payload: ", true},
		{"bad priority", proposal.TypeProject, `{"title":"t","priority":9}`, "project priority must be 1-5", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, fix := newTestWorkSessionServerWithDB(t)
			stats := recordSeam(s, seamFault{})
			id := baselineSeed(t, s, tc.typ, tc.payload)

			text := seamAccept(context.Background(), t, s, id, true)
			if tc.prefix && !strings.HasPrefix(text, tc.want) {
				t.Errorf("text = %q, want prefix %q", text, tc.want)
			}
			if !tc.prefix && text != tc.want {
				t.Errorf("text = %q, want %q", text, tc.want)
			}
			if stats.beginTx != 0 {
				t.Errorf("BeginTx calls = %d, want 0", stats.beginTx)
			}
			baselineWantPending(t, s, id)
			for _, table := range []string{"goals", "projects"} {
				if n := baselineCount(t, fix, table); n != 0 {
					t.Errorf("%s rows = %d, want 0", table, n)
				}
			}
		})
	}
}

// [F1223-26] The adapter factory receives the caller's audit session, falling
// back to the server's own id.
func TestAcceptProposal_Seam_PassesAuditSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newTestWorkSessionServerWithDB(t)
	stats := recordSeam(s, seamFault{})

	withSession := s.MCPServer().WithContext(ctx, fakeClientSession{id: seamSessionActor})
	seamAccept(withSession, t, s, baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload), false)
	seamAccept(ctx, t, s, baselineSeed(t, s, proposal.TypeGoal, seamGoalPayload), false)

	want := []string{seamSessionActor, s.sessionID}
	if s.sessionID == "" || len(stats.actors) != 2 || stats.actors[0] != want[0] || stats.actors[1] != want[1] {
		t.Errorf("actor session ids = %q, want %q", stats.actors, want)
	}
}

// [F1223-27] With no backend wired the accept fails cleanly instead of
// panicking.
func TestAcceptProposal_Seam_NoBackend(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	s := &Server{proposal: pendingGoalProposalStore{
		stubProposalStore: &stubProposalStore{},
		prop: &db.PendingProposal{
			ID:      id,
			Type:    string(proposal.TypeGoal),
			Status:  string(proposal.StatusPending),
			Payload: []byte(seamGoalPayload),
		},
	}}
	got := seamAccept(context.Background(), t, s, id, true)
	if got != "proposal accept requires a configured storage backend" {
		t.Errorf("text = %q", got)
	}
}

// [F1223-28] New() wires the concrete SQLite knowledge store.
func TestNewServer_WiresConcreteKnowledgeStore(t *testing.T) {
	t.Parallel()
	stores, err := storage.NewServerStores(context.Background(), storage.FactoryConfig{
		Backend:    storage.BackendSQLite,
		SQLitePath: newMigratedSQLitePath(t, "wire.db"),
	})
	if err != nil {
		t.Fatalf("NewServerStores: %v", err)
	}
	t.Cleanup(func() { _ = stores.Close() })
	s, err := New(stores)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	concrete, ok := stores.Knowledge().(*wbtsqlite.KnowledgeStore)
	if !ok {
		t.Fatalf("stores.Knowledge() = %T, want *sqlite.KnowledgeStore", stores.Knowledge())
	}
	if s.sqliteKnowledge == nil || s.sqliteKnowledge != concrete {
		t.Errorf("sqliteKnowledge = %p, want %p", s.sqliteKnowledge, concrete)
	}
	if s.pgKnowledge != nil {
		t.Errorf("pgKnowledge = %p, want nil on SQLite", s.pgKnowledge)
	}
}
