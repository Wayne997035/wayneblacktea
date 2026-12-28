package handler_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
	"github.com/google/uuid"
)

// Accepting a concept_status proposal, identically on both backends: cases are
// written once here and run by proposal_handler_concept_status_sqlite_test.go
// and proposal_handler_concept_status_pg_test.go over the real stores and the
// real accept adapters. Unlike newSQLiteConceptBackend / newPGConceptBackend
// these give the stores a workspace id, otherwise the workspace condition on
// the status update could not be seen to do anything.

const (
	csActive     = "active"
	csMastered   = proposal.ConceptStatusMastered
	csNotHelpful = proposal.ConceptStatusNotHelpful

	csGoneText    = "concept no longer exists"
	csChangedText = "concept status already changed"
	csSkippedText = "not found or already resolved"
)

type csBackend struct {
	newHandler func(t *testing.T, wrap func(proposal.AcceptAdapter) proposal.AcceptAdapter) *handler.ProposalHandler
	// seed creates a concept (with its review schedule) in the store's
	// workspace, or in another one, with the given status and an old
	// updated_at.
	seed func(t *testing.T, status string, otherWorkspace bool) uuid.UUID
	// snapshot and schedule return every column of the concept / its schedule.
	snapshot func(t *testing.T, id uuid.UUID) string
	schedule func(t *testing.T, id uuid.UUID) string
	remove   func(t *testing.T, id uuid.UUID)
	archive  func(t *testing.T, id uuid.UUID)
	reviewed func(t *testing.T, id uuid.UUID)
	create   func(t *testing.T, typ proposal.Type, payload []byte) uuid.UUID
	status   func(t *testing.T, id uuid.UUID) string
}

func (be csBackend) propose(t *testing.T, conceptID uuid.UUID, newStatus string) uuid.UUID {
	t.Helper()
	return be.create(t, proposal.TypeConceptStatus, mustMarshal(t, proposal.ConceptStatusPayload{
		SourceEntityID: conceptID.String(), Title: "t", NewStatus: newStatus, ReviewCount: 6,
	}))
}

type csRow struct {
	ID        string  `json:"id"`
	Status    string  `json:"status"`
	UpdatedAt *string `json:"updated_at"`
}

func csConceptOf(t *testing.T, rec *httptest.ResponseRecorder) csRow {
	t.Helper()
	var resp struct {
		Proposal struct {
			Status string `json:"status"`
		} `json:"proposal"`
		Concept *csRow `json:"concept"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	if resp.Concept == nil || resp.Proposal.Status != proposalAccepted {
		t.Fatalf("want an accepted proposal with a concept, got %s", rec.Body.String())
	}
	return *resp.Concept
}

func requireErrorBody(t *testing.T, rec *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("want %d, got %d: %s", code, rec.Code, rec.Body.String())
	}
	want := string(mustMarshal(t, map[string]string{"error": text}))
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

type csAcceptCase struct {
	name      string
	status    string // the concept's status when the user presses accept
	newStatus string
	other     bool // the concept belongs to another workspace
	prepare   func(be csBackend, t *testing.T, id uuid.UUID)
	wantCode  int
	wantErr   string
	changes   bool // the concept row must end up with newStatus
}

func csAcceptCases() []csAcceptCase {
	ok := http.StatusOK
	no := http.StatusConflict
	return []csAcceptCase{
		{name: "active becomes mastered", status: csActive, newStatus: csMastered, wantCode: ok, changes: true},
		{name: "active becomes not_helpful", status: csActive, newStatus: csNotHelpful, wantCode: ok, changes: true},
		{name: "already the suggested status", status: csMastered, newStatus: csMastered, wantCode: ok},
		{name: "changed to something else", status: csNotHelpful, newStatus: csMastered, wantCode: no, wantErr: csChangedText},
		{
			name: "row is gone", status: csActive, newStatus: csMastered, wantCode: no, wantErr: csGoneText,
			prepare: func(be csBackend, t *testing.T, id uuid.UUID) { be.remove(t, id) },
		},
		{name: "another workspace", status: csActive, newStatus: csMastered, other: true, wantCode: no, wantErr: csGoneText},
		{
			name: "reviewed since the suggestion", status: csActive, newStatus: csMastered, wantCode: ok, changes: true,
			prepare: func(be csBackend, t *testing.T, id uuid.UUID) { be.reviewed(t, id) },
		},
		{
			name: "archived", status: csActive, newStatus: csMastered, wantCode: ok, changes: true,
			prepare: func(be csBackend, t *testing.T, id uuid.UUID) { be.archive(t, id) },
		},
	}
}

func runCSAcceptCase(t *testing.T, be csBackend, tc csAcceptCase) {
	h := be.newHandler(t, nil)
	id := be.seed(t, tc.status, tc.other)
	if tc.prepare != nil {
		tc.prepare(be, t, id)
	}
	propID := be.propose(t, id, tc.newStatus)
	gone := tc.wantErr == csGoneText && !tc.other
	var before, schedule string
	if !gone {
		before, schedule = be.snapshot(t, id), be.schedule(t, id)
	}

	rec := postConfirm(h, propID, acceptBody)

	wantProposal := proposalAccepted
	if tc.wantErr != "" {
		requireErrorBody(t, rec, tc.wantCode, tc.wantErr)
		wantProposal = proposalPending
	} else {
		if rec.Code != tc.wantCode {
			t.Fatalf("want %d, got %d: %s", tc.wantCode, rec.Code, rec.Body.String())
		}
		got := csConceptOf(t, rec)
		if got.ID != id.String() || got.Status != tc.newStatus {
			t.Errorf("response concept = %+v, want id %s status %s", got, id, tc.newStatus)
		}
	}
	if got := be.status(t, propID); got != wantProposal {
		t.Errorf("proposal status = %q, want %q", got, wantProposal)
	}
	if !gone {
		requireCSRow(t, be, id, tc, before, schedule)
	}
	if tc.wantErr != "" {
		// What cannot be applied can still be turned down.
		if rej := postConfirm(h, propID, `{"action":"reject"}`); rej.Code != http.StatusOK {
			t.Errorf("reject: want 200, got %d: %s", rej.Code, rej.Body.String())
		}
		return
	}
	after := be.snapshot(t, id)
	requireErrorBody(t, postConfirm(h, propID, acceptBody), http.StatusConflict, conceptAlreadyDone)
	if got := be.snapshot(t, id); got != after {
		t.Errorf("a second accept touched the concept:\n%s\n%s", after, got)
	}
}

func requireCSRow(t *testing.T, be csBackend, id uuid.UUID, tc csAcceptCase, before, schedule string) {
	t.Helper()
	after := be.snapshot(t, id)
	if got := be.schedule(t, id); got != schedule {
		t.Errorf("review_schedule changed:\n%s\n%s", schedule, got)
	}
	if !tc.changes {
		if after != before {
			t.Errorf("concept changed:\nbefore %s\nafter  %s", before, after)
		}
		return
	}
	var was, now map[string]any
	if err := json.Unmarshal([]byte(before), &was); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := json.Unmarshal([]byte(after), &now); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if now["status"] != tc.newStatus || now["updated_at"] == was["updated_at"] {
		t.Errorf("status/updated_at = %v/%v, want %s and a new time", now["status"], now["updated_at"], tc.newStatus)
	}
	delete(was, "status")
	delete(was, "updated_at")
	delete(now, "status")
	delete(now, "updated_at")
	if string(mustMarshal(t, was)) != string(mustMarshal(t, now)) {
		t.Errorf("other columns changed (archived_at included):\n%s\n%s", before, after)
	}
}

// [F1224-695]
func runCSAccept(t *testing.T, newBackend func(*testing.T) csBackend) {
	for _, tc := range csAcceptCases() {
		t.Run(tc.name, func(t *testing.T) { runCSAcceptCase(t, newBackend(t), tc) })
	}
	t.Run("a failed resolve rolls the status back", func(t *testing.T) {
		be := newBackend(t)
		h := be.newHandler(t, injectResolveErr(errors.New(errBoomText)))
		id := be.seed(t, csActive, false)
		propID := be.propose(t, id, csMastered)
		before := be.snapshot(t, id)

		rec := postConfirm(h, propID, acceptBody)

		requireErrorBody(t, rec, http.StatusInternalServerError, taskBatchInternalError)
		if got := be.snapshot(t, id); got != before {
			t.Errorf("concept changed:\nbefore %s\nafter  %s", before, got)
		}
		if got := be.status(t, propID); got != proposalPending {
			t.Errorf("proposal status = %q, want pending", got)
		}
	})
	t.Run("reject leaves the concept alone", func(t *testing.T) {
		be := newBackend(t)
		h := be.newHandler(t, nil)
		id := be.seed(t, csActive, false)
		propID := be.propose(t, id, csMastered)
		before := be.snapshot(t, id)

		rec := postConfirm(h, propID, `{"action":"reject"}`)

		if rec.Code != http.StatusOK {
			t.Fatalf("reject: %d %s", rec.Code, rec.Body.String())
		}
		if got := be.snapshot(t, id); got != before {
			t.Errorf("concept changed:\nbefore %s\nafter  %s", before, got)
		}
		if got := be.status(t, propID); got != string(proposal.StatusRejected) {
			t.Errorf("proposal status = %q, want rejected", got)
		}
	})
}

// [F1224-696] one batch of four: applies, concept gone, status changed, and the
// first id again.
func runCSBatch(t *testing.T, be csBackend) {
	h := be.newHandler(t, nil)
	good := be.seed(t, csActive, false)
	gone := be.seed(t, csActive, false)
	changed := be.seed(t, csNotHelpful, false)
	goodProp := be.propose(t, good, csMastered)
	goneProp := be.propose(t, gone, csMastered)
	changedProp := be.propose(t, changed, csMastered)
	be.remove(t, gone)

	rec := postConfirmBatch(t, h, batchActionAccept, goodProp, goneProp, changedProp, goodProp)

	var resp struct {
		Results []struct {
			ID      string `json:"id"`
			OK      bool   `json:"ok"`
			Skipped bool   `json:"skipped"`
			Error   string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Results) != 4 {
		t.Fatalf("want 4 results, got %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	want := []struct {
		ok, skipped bool
		text        string
	}{{ok: true}, {text: csGoneText}, {text: csChangedText}, {skipped: true, text: csSkippedText}}
	for i, w := range want {
		g := resp.Results[i]
		if g.OK != w.ok || g.Skipped != w.skipped || g.Error != w.text {
			t.Errorf("result %d = %+v, want %+v", i, g, w)
		}
	}
	for id, wantStatus := range map[uuid.UUID]string{
		goodProp: proposalAccepted, goneProp: proposalPending, changedProp: proposalPending,
	} {
		if got := be.status(t, id); got != wantStatus {
			t.Errorf("proposal %s status = %q, want %q", id, got, wantStatus)
		}
	}
}
