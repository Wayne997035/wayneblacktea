package mcp

// Accept tests for the playbook proposal type, which is created outside the
// accept seam (acceptPlaybookProposal), and for an unknown proposal type.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
)

const playbookPayload = `{"trigger_pattern":"when X happens","action_template":"do Y"}`

// forbidSeam fails the test if an accept asks for a seam adapter.
func forbidSeam(t *testing.T, s *Server) {
	t.Helper()
	s.newAcceptAdapter = func(uuid.UUID, string) proposal.AcceptAdapter {
		t.Fatal("playbook accept went through the accept seam")
		return nil
	}
}

// failingPlaybookStore fails Create and delegates everything else.
type failingPlaybookStore struct{ playbook.StoreIface }

func (failingPlaybookStore) Create(context.Context, playbook.CreateParams) (*playbook.Playbook, error) {
	return nil, errors.New(proposalDriverError)
}

// failingResolveStore fails Resolve with err and delegates everything else.
type failingResolveStore struct {
	proposal.StoreIface
	err error
}

func (s failingResolveStore) Resolve(context.Context, uuid.UUID, proposal.Status) (*db.PendingProposal, error) {
	return nil, s.err
}

// bogusTypeStore serves one pending proposal of a type no decoder knows; the
// schema's CHECK constraint keeps such a row out of a real database.
type bogusTypeStore struct{ *stubProposalStore }

func (bogusTypeStore) Get(_ context.Context, id uuid.UUID) (*db.PendingProposal, error) {
	return &db.PendingProposal{ID: id, Type: "bogus", Status: string(proposal.StatusPending)}, nil
}

// [F1223-60] A playbook is created and its proposal resolved, without the seam.
func TestAcceptProposal_Playbook_SQLite(t *testing.T) {
	t.Parallel()
	s, fix := newTestWorkSessionServerWithDB(t)
	forbidSeam(t, s)
	id := baselineSeed(t, s, proposal.TypePlaybook, playbookPayload)

	r := baselineConfirm(context.Background(), t, s, id.String(), baselineActionAccept)
	baselineWantKeys(t, "playbook", baselineCreated(t, r), baselinePgPlaybookKeys...)
	if got := baselineStatus(t, s, id); got != baselineStatusAccept {
		t.Errorf("proposal status = %q, want %q", got, baselineStatusAccept)
	}
	if n := baselineCount(t, fix, "playbooks"); n != 1 {
		t.Errorf("playbooks rows = %d, want 1", n)
	}
}

// [F1223-61] A bad playbook payload creates nothing; the length limits count
// runes, not bytes.
func TestAcceptProposal_Playbook_PayloadGate(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	payload := func(trigger, action string) string {
		return string(mustMarshal(t, map[string]string{"trigger_pattern": trigger, "action_template": action}))
	}
	const tooLong = "playbook payload fields exceed length limits"
	for _, tc := range []struct {
		name, payload, want string
		prefix              bool
		rows                int
	}{
		{
			name: "missing action_template", payload: `{"trigger_pattern":"when X"}`,
			want: "playbook payload missing trigger_pattern or action_template",
		},
		{name: "trigger 501 runes", payload: payload(strings.Repeat("中", 501), "do"), want: tooLong},
		{name: "action 601 runes", payload: payload("when", strings.Repeat("中", 601)), want: tooLong},
		{
			name: "not json", payload: `{not json SECRET-PAYLOAD`,
			want: "decoding playbook payload failed (ref ", prefix: true,
		},
		{name: "exactly 500 and 600 runes", payload: payload(strings.Repeat("中", 500), strings.Repeat("中", 600)), rows: 1},
		{
			// [F1224-245] fixed text: the uuid package's error quotes its input.
			name:    "bad source_decision_ids",
			payload: `{"trigger_pattern":"when X","action_template":"do Y","source_decision_ids":["SECRET-PAYLOAD"]}`,
			want:    "playbook payload has an invalid source_decision_ids entry",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fix := newTestWorkSessionServerWithDB(t)
			id := baselineSeed(t, s, proposal.TypePlaybook, tc.payload)

			text := seamAccept(context.Background(), t, s, id, tc.rows == 0)
			wantStatus := baselineStatusPend
			switch {
			case tc.rows == 1:
				wantStatus = baselineStatusAccept
			case tc.prefix:
				if !strings.HasPrefix(text, tc.want) || strings.Contains(text, "SECRET-PAYLOAD") {
					t.Errorf("text = %q, want prefix %q without the payload", text, tc.want)
				}
			case text != tc.want:
				t.Errorf("text = %q, want %q", text, tc.want)
			}
			if got := baselineStatus(t, s, id); got != wantStatus {
				t.Errorf("proposal status = %q, want %q", got, wantStatus)
			}
			if n := baselineCount(t, fix, "playbooks"); n != tc.rows {
				t.Errorf("playbooks rows = %d, want %d", n, tc.rows)
			}
		})
	}
}

// [F1223-61] Store failures: each has its own text and leaves the proposal
// pending; after a failed resolve the playbook already exists.
func TestAcceptProposal_Playbook_Errors(t *testing.T) {
	// Not parallel: bufferLogger swaps slog.Default().
	_ = bufferLogger(t)
	for _, tc := range []struct {
		name   string
		break_ func(*Server)
		want   string
		prefix bool
		rows   int
	}{
		{
			name:   "no playbook store",
			break_: func(s *Server) { s.playbook = nil },
			want:   "playbook proposal materialisation requires playbook store",
		},
		{
			name:   "create fails",
			break_: func(s *Server) { s.playbook = failingPlaybookStore{s.playbook} },
			want:   "creating playbook failed (ref ", prefix: true,
		},
		{
			name:   "lost race",
			break_: func(s *Server) { s.proposal = failingResolveStore{s.proposal, proposal.ErrNotFound} },
			want:   seamRaceText, rows: 1,
		},
		{
			name:   "resolve fails",
			break_: func(s *Server) { s.proposal = failingResolveStore{s.proposal, errors.New(proposalDriverError)} },
			want:   "resolving proposal (entity already created) failed (ref ", prefix: true, rows: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fix := newTestWorkSessionServerWithDB(t)
			id := baselineSeed(t, s, proposal.TypePlaybook, playbookPayload)
			tc.break_(s)

			text := seamAccept(context.Background(), t, s, id, true)
			if tc.prefix && !strings.HasPrefix(text, tc.want) {
				t.Errorf("text = %q, want prefix %q", text, tc.want)
			}
			if !tc.prefix && text != tc.want {
				t.Errorf("text = %q, want %q", text, tc.want)
			}
			assertNoDriverDetail(t, tc.name, text)
			baselineWantPending(t, s, id)
			if n := baselineCount(t, fix, "playbooks"); n != tc.rows {
				t.Errorf("playbooks rows = %d, want %d", n, tc.rows)
			}
		})
	}
}

// [F1223-62] An unknown proposal type has a fixed text and never reaches the
// seam.
func TestAcceptProposal_UnknownType(t *testing.T) {
	t.Parallel()
	s, _ := newTestWorkSessionServerWithDB(t)
	s.proposal = bogusTypeStore{&stubProposalStore{}}

	got := seamAccept(context.Background(), t, s, uuid.New(), true)
	if want := `unknown proposal type "bogus"`; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}
