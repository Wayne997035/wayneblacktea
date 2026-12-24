package handler_test

// HTTP accept of TypePlaybook proposals, single and batch, over real SQLite
// stores, and the refusal to mark a proposal of an unknown type.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/google/uuid"
)

const (
	pbMarker       = "SECRET-MARK"
	pbBackendError = "BACKEND-DETAIL"
)

// pbFixture is one SQLite database with the two stores a playbook accept uses.
type pbFixture struct {
	sdb   *wbtsqlite.DB
	props *wbtsqlite.ProposalStore
	books *wbtsqlite.PlaybookStore
}

func newPBFixture(t *testing.T) pbFixture {
	t.Helper()
	_, props, sdb := openGoalProjectSQLiteHandler(t)
	return pbFixture{sdb: sdb, props: props, books: wbtsqlite.NewPlaybookStore(sdb)}
}

func (f pbFixture) seed(t *testing.T, payload string) uuid.UUID {
	t.Helper()
	p, err := f.props.Create(context.Background(), proposal.CreateParams{
		Type: proposal.TypePlaybook, Payload: []byte(payload),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return p.ID
}

func (f pbFixture) status(t *testing.T, id uuid.UUID) string {
	t.Helper()
	p, err := f.props.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return p.Status
}

func (f pbFixture) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.sdb.QueryRowContext(context.Background(), "SELECT count(*) FROM playbooks").Scan(&n); err != nil {
		t.Fatalf("count playbooks: %v", err)
	}
	return n
}

func pbPayload(t *testing.T, trigger, action string, ids ...string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"trigger_pattern": trigger, "action_template": action, "source_decision_ids": ids,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func pbConfirm(h *handler.ProposalHandler, id uuid.UUID, action string) (int, string) {
	e := newEcho()
	e.POST("/api/proposals/:id/confirm", h.ConfirmProposal)
	rec := performRequest(e, http.MethodPost, "/api/proposals/"+id.String()+"/confirm", `{"action":"`+action+`"}`)
	return rec.Code, rec.Body.String()
}

func pbBatch(t *testing.T, h *handler.ProposalHandler, action string, ids ...uuid.UUID) ([]batchResultEntry, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ids": ids, "action": action})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	e := newEcho()
	e.POST("/api/proposals/confirm-batch", h.ConfirmBatch)
	rec := performRequest(e, http.MethodPost, "/api/proposals/confirm-batch", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Results []batchResultEntry `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Results) != len(ids) {
		t.Fatalf("results = %d, want %d: %s", len(resp.Results), len(ids), rec.Body.String())
	}
	return resp.Results, rec.Body.String()
}

// failingPBStore fails Create and delegates everything else.
type failingPBStore struct{ playbook.StoreIface }

func (failingPBStore) Create(context.Context, playbook.CreateParams) (*playbook.Playbook, error) {
	return nil, errors.New(pbBackendError)
}

// failingPBResolve fails Resolve and delegates everything else.
type failingPBResolve struct {
	*wbtsqlite.ProposalStore
	err error
}

func (s failingPBResolve) Resolve(context.Context, uuid.UUID, proposal.Status) (*db.PendingProposal, error) {
	return nil, s.err
}

// pbBreakages are the ways the accept can fail with a valid payload. rows is
// how many playbooks exist afterwards: a failed resolve follows the create.
var pbBreakages = []struct {
	name      string
	handler   func(pbFixture) *handler.ProposalHandler
	code      int
	errText   string
	skipped   bool
	rows      int
	batchText string
}{
	{
		name:    "no playbook store",
		handler: func(f pbFixture) *handler.ProposalHandler { return handler.NewProposalHandler(f.props) },
		code:    http.StatusInternalServerError, errText: taskBatchInternalError, batchText: taskBatchInternalError,
	},
	{
		name: "create fails",
		handler: func(f pbFixture) *handler.ProposalHandler {
			return handler.NewProposalHandler(f.props).WithPlaybookStore(failingPBStore{f.books})
		},
		code: http.StatusInternalServerError, errText: taskBatchInternalError, batchText: taskBatchInternalError,
	},
	{
		name: "resolve fails",
		handler: func(f pbFixture) *handler.ProposalHandler {
			return handler.NewProposalHandler(failingPBResolve{f.props, errors.New(pbBackendError)}).
				WithPlaybookStore(f.books)
		},
		code: http.StatusInternalServerError, errText: taskBatchInternalError, batchText: taskBatchInternalError, rows: 1,
	},
	{
		name: "lost race",
		handler: func(f pbFixture) *handler.ProposalHandler {
			return handler.NewProposalHandler(failingPBResolve{f.props, proposal.ErrNotFound}).
				WithPlaybookStore(f.books)
		},
		code: http.StatusConflict, errText: "proposal already resolved",
		batchText: "not found or already resolved", skipped: true, rows: 1,
	},
}

// [F1224-243] An accepted playbook proposal is a playbooks row with the
// proposal's content.
func TestConfirmProposal_Playbook_CreatesRow_SQLite(t *testing.T) {
	f := newPBFixture(t)
	src := uuid.New()
	id := f.seed(t, pbPayload(t, "when X", "do Y", src.String()))
	h := handler.NewProposalHandler(f.props).WithPlaybookStore(f.books)

	code, body := pbConfirm(h, id, "accept")
	if code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", code, body)
	}
	if got := f.status(t, id); got != string(proposal.StatusAccepted) {
		t.Errorf("proposal status = %q, want accepted", got)
	}
	books, err := f.books.List(context.Background(), playbook.ListParams{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(books) != 1 {
		t.Fatalf("playbooks = %d, want 1", len(books))
	}
	got := books[0]
	if got.TriggerPattern != "when X" || got.ActionTemplate != "do Y" ||
		!slices.Equal(got.SourceDecisionIDs, []uuid.UUID{src}) {
		t.Errorf("playbook = %q / %q / %v", got.TriggerPattern, got.ActionTemplate, got.SourceDecisionIDs)
	}

	// A second accept is a conflict and creates nothing.
	if code, body := pbConfirm(h, id, "accept"); code != http.StatusConflict {
		t.Errorf("second accept: want 409, got %d: %s", code, body)
	}
	if n := f.rows(t); n != 1 {
		t.Errorf("playbooks rows = %d, want 1", n)
	}
}

// [F1224-245] Each failure has its own status, leaves the proposal pending and
// returns neither payload text nor the backend's error.
func TestConfirmProposal_Playbook_Failures(t *testing.T) {
	const (
		missing = "playbook payload missing trigger_pattern or action_template"
		tooLong = "playbook payload fields exceed length limits"
	)
	runes := func(n int) string { return pbMarker + strings.Repeat("中", n-len(pbMarker)) }
	for _, tc := range []struct{ name, payload, want string }{
		{name: "missing action_template", payload: `{"trigger_pattern":"SECRET-MARK"}`, want: missing},
		{name: "missing trigger_pattern", payload: `{"action_template":"SECRET-MARK"}`, want: missing},
		{name: "trigger 501 runes", payload: pbPayload(t, runes(501), "do"), want: tooLong},
		{name: "action 601 runes", payload: pbPayload(t, "when", runes(601)), want: tooLong},
		{name: "not json", payload: `{not json SECRET-MARK`, want: "decoding playbook payload: malformed JSON"},
		{
			name: "bad source_decision_ids", payload: pbPayload(t, "when", "do", pbMarker),
			want: "playbook payload has an invalid source_decision_ids entry",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed(t, tc.payload)
			code, body := pbConfirm(handler.NewProposalHandler(f.props).WithPlaybookStore(f.books), id, "accept")
			pbWantError(t, code, body, http.StatusBadRequest, tc.want)
			pbWantState(t, f, id, 0)
		})
	}

	for _, tc := range pbBreakages {
		t.Run(tc.name, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed(t, pbPayload(t, pbMarker, "do Y"))
			code, body := pbConfirm(tc.handler(f), id, "accept")
			pbWantError(t, code, body, tc.code, tc.errText)
			pbWantState(t, f, id, tc.rows)
		})
	}

	t.Run("exactly 500 and 600 runes", func(t *testing.T) {
		f := newPBFixture(t)
		id := f.seed(t, pbPayload(t, strings.Repeat("中", 500), strings.Repeat("中", 600)))
		code, body := pbConfirm(handler.NewProposalHandler(f.props).WithPlaybookStore(f.books), id, "accept")
		if code != http.StatusOK || f.rows(t) != 1 {
			t.Errorf("code=%d rows=%d body=%s", code, f.rows(t), body)
		}
	})
}

func pbWantError(t *testing.T, code int, body string, wantCode int, wantText string) {
	t.Helper()
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if code != wantCode || resp.Error != wantText {
		t.Errorf("got %d %q, want %d %q", code, resp.Error, wantCode, wantText)
	}
	if strings.Contains(body, pbMarker) || strings.Contains(body, pbBackendError) {
		t.Errorf("response leaks payload or backend detail: %s", body)
	}
}

func pbWantState(t *testing.T, f pbFixture, id uuid.UUID, rows int) {
	t.Helper()
	if got := f.status(t, id); got != string(proposal.StatusPending) {
		t.Errorf("proposal status = %q, want pending", got)
	}
	if n := f.rows(t); n != rows {
		t.Errorf("playbooks rows = %d, want %d", n, rows)
	}
}

// [F1224-244] A batch creates one row per good proposal; a bad one does not
// affect the others.
func TestConfirmBatch_Playbook_PerRow(t *testing.T) {
	t.Run("bad row in the middle", pbBatchBadRowInMiddle)
	t.Run("repeated and already resolved ids create once", pbBatchRepeatedIDs)
	for _, tc := range pbBreakages {
		t.Run(tc.name, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed(t, pbPayload(t, pbMarker, "do Y"))
			res, body := pbBatch(t, tc.handler(f), "accept", id)
			if res[0].OK || res[0].Skipped != tc.skipped || res[0].Error != tc.batchText {
				t.Errorf("row = %+v, want skipped=%v error=%q", res[0], tc.skipped, tc.batchText)
			}
			if strings.Contains(body, pbMarker) || strings.Contains(body, pbBackendError) {
				t.Errorf("response leaks payload or backend detail: %s", body)
			}
			pbWantState(t, f, id, tc.rows)
		})
	}
}

func pbBatchBadRowInMiddle(t *testing.T) {
	f := newPBFixture(t)
	first := f.seed(t, pbPayload(t, "when A", "do A"))
	bad := f.seed(t, `{"trigger_pattern":"SECRET-MARK"}`)
	last := f.seed(t, pbPayload(t, "when B", "do B"))
	h := handler.NewProposalHandler(f.props).WithPlaybookStore(f.books)

	res, body := pbBatch(t, h, "accept", first, bad, last)
	if !res[0].OK || !res[2].OK {
		t.Errorf("good rows not ok: %s", body)
	}
	if res[1].OK || res[1].Error != "playbook payload missing trigger_pattern or action_template" {
		t.Errorf("bad row = %+v", res[1])
	}
	if strings.Contains(body, pbMarker) {
		t.Errorf("response leaks the payload: %s", body)
	}
	if f.rows(t) != 2 || f.status(t, bad) != string(proposal.StatusPending) {
		t.Errorf("rows = %d, bad status = %s", f.rows(t), f.status(t, bad))
	}
	for _, id := range []uuid.UUID{first, last} {
		if got := f.status(t, id); got != string(proposal.StatusAccepted) {
			t.Errorf("proposal %s status = %q, want accepted", id, got)
		}
	}
}

// The pre-fetch sees both copies as pending, and an already accepted proposal
// is still readable: neither may create a second row.
func pbBatchRepeatedIDs(t *testing.T) {
	f := newPBFixture(t)
	id := f.seed(t, pbPayload(t, "when A", "do A"))
	h := handler.NewProposalHandler(f.props).WithPlaybookStore(f.books)

	res, body := pbBatch(t, h, "accept", id, id)
	if !res[0].OK || res[1].OK || !res[1].Skipped {
		t.Errorf("results: %s", body)
	}
	res, body = pbBatch(t, h, "accept", id)
	if res[0].OK || !res[0].Skipped {
		t.Errorf("results: %s", body)
	}
	if n := f.rows(t); n != 1 {
		t.Errorf("playbooks rows = %d, want 1", n)
	}
}

// [F1224-246] A proposal of a type the handler does not know is never marked
// accepted; it can still be rejected.
func TestConfirmProposal_UnknownType_NotResolved(t *testing.T) {
	seed := func() (uuid.UUID, *fakeProposalStore, *handler.ProposalHandler) {
		id := uuid.New()
		store := newFakeProposalStore(db.PendingProposal{
			ID: id, Type: "bogus", Status: string(proposal.StatusPending), Payload: []byte(`{}`),
		})
		return id, store, handler.NewProposalHandler(store)
	}
	t.Run("single", func(t *testing.T) {
		id, store, h := seed()
		code, body := pbConfirm(h, id, "accept")
		pbWantError(t, code, body, http.StatusInternalServerError, taskBatchInternalError)
		if len(store.resolved) != 0 {
			t.Errorf("Resolve called: %v", store.resolved)
		}
		if code, body := pbConfirm(h, id, "reject"); code != http.StatusOK || store.resolvedAs != proposal.StatusRejected {
			t.Errorf("reject: %d %s (%s)", code, body, store.resolvedAs)
		}
	})
	t.Run("batch", func(t *testing.T) {
		id, store, h := seed()
		res, body := pbBatch(t, h, "accept", id)
		if res[0].OK || res[0].Error != taskBatchInternalError {
			t.Errorf("results: %s", body)
		}
		if len(store.resolved) != 0 {
			t.Errorf("Resolve called: %v", store.resolved)
		}
		if res, body := pbBatch(t, h, "reject", id); !res[0].OK || store.resolvedAs != proposal.StatusRejected {
			t.Errorf("reject: %s (%s)", body, store.resolvedAs)
		}
	})
}
