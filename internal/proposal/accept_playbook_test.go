package proposal_test

// [F1224-245] The shared playbook decoder and accept pair used by the MCP and
// HTTP accept paths.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestDecodePlaybookParams(t *testing.T) {
	t.Parallel()
	src := uuid.New()
	payload := func(trigger, action string, ids ...string) string {
		b, err := json.Marshal(map[string]any{
			"trigger_pattern": trigger, "action_template": action, "source_decision_ids": ids,
		})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b)
	}
	const (
		missing = "playbook payload missing trigger_pattern or action_template"
		tooLong = "playbook payload fields exceed length limits"
		badID   = "playbook payload has an invalid source_decision_ids entry"
	)
	for _, tc := range []struct {
		name, payload, wantErr string
		wantIDs                []uuid.UUID
	}{
		{name: "valid", payload: payload("when X", "do Y", src.String()), wantIDs: []uuid.UUID{src}},
		{name: "no source ids", payload: `{"trigger_pattern":"when X","action_template":"do Y"}`},
		{name: "exactly 500 and 600 runes", payload: payload(strings.Repeat("中", 500), strings.Repeat("中", 600))},
		{name: "missing trigger_pattern", payload: `{"action_template":"do Y"}`, wantErr: missing},
		{name: "missing action_template", payload: `{"trigger_pattern":"when X"}`, wantErr: missing},
		{name: "trigger 501 runes", payload: payload(strings.Repeat("中", 501), "do"), wantErr: tooLong},
		{name: "action 601 runes", payload: payload("when", strings.Repeat("中", 601)), wantErr: tooLong},
		{name: "not json", payload: `{not json`, wantErr: "decoding playbook payload: invalid character"},
		{name: "number source id", payload: `{"source_decision_ids":[1]}`, wantErr: "decoding playbook payload: json:"},
		{name: "bad source id", payload: payload("when", "do", "SECRET-ID"), wantErr: badID},
		{name: "second source id bad", payload: payload("when", "do", src.String(), "SECRET-ID"), wantErr: badID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wsID := uuid.New()
			got, err := proposal.DecodePlaybookParams(&db.PendingProposal{
				Payload:     []byte(tc.payload),
				WorkspaceID: pgtype.UUID{Bytes: wsID, Valid: true},
			})
			if tc.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want prefix %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "SECRET-ID") {
					t.Errorf("error echoes the payload: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Confidence != 0.50 {
				t.Errorf("confidence = %v, want 0.50", got.Confidence)
			}
			if got.WorkspaceID == nil || *got.WorkspaceID != wsID {
				t.Errorf("workspace = %v, want %s", got.WorkspaceID, wsID)
			}
			if !slices.Equal(got.SourceDecisionIDs, tc.wantIDs) {
				t.Errorf("source ids = %v, want %v", got.SourceDecisionIDs, tc.wantIDs)
			}
		})
	}
}

// pbRecorder records the order of the two writes and injects their failures.
type pbRecorder struct {
	calls      []string
	createErr  error
	resolveErr error
}

func (r *pbRecorder) Create(context.Context, playbook.CreateParams) (*playbook.Playbook, error) {
	r.calls = append(r.calls, "create")
	if r.createErr != nil {
		return nil, r.createErr
	}
	return &playbook.Playbook{ID: uuid.New()}, nil
}

func (r *pbRecorder) Resolve(_ context.Context, id uuid.UUID, status proposal.Status) (*db.PendingProposal, error) {
	r.calls = append(r.calls, "resolve:"+string(status))
	if r.resolveErr != nil {
		return nil, r.resolveErr
	}
	return &db.PendingProposal{ID: id, Status: string(status)}, nil
}

// [F1224-243] [F1224-245] Create comes first; each failure has its own shape.
func TestAcceptPlaybook(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, tc := range []struct {
		name                  string
		createErr, resolveErr error
		wantCalls             []string
		wantOp                string
		wantErr               error
	}{
		{name: "ok", wantCalls: []string{"create", "resolve:accepted"}},
		{
			name: "create fails", createErr: boom, wantCalls: []string{"create"},
			wantOp: "creating playbook", wantErr: boom,
		},
		{
			name: "lost race", resolveErr: proposal.ErrNotFound, wantCalls: []string{"create", "resolve:accepted"},
			wantErr: proposal.ErrNotFound,
		},
		{
			name: "resolve fails", resolveErr: boom, wantCalls: []string{"create", "resolve:accepted"},
			wantOp: "resolving proposal (entity already created)", wantErr: boom,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &pbRecorder{createErr: tc.createErr, resolveErr: tc.resolveErr}
			id := uuid.New()
			resolved, created, err := proposal.AcceptPlaybook(context.Background(), id, playbook.CreateParams{}, rec, rec)
			if !slices.Equal(rec.calls, tc.wantCalls) {
				t.Errorf("calls = %v, want %v", rec.calls, tc.wantCalls)
			}
			if tc.wantErr == nil {
				if err != nil || resolved == nil || created == nil || resolved.ID != id {
					t.Fatalf("resolved=%v created=%v err=%v", resolved, created, err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			var opErr *proposal.OpError
			if isOp := errors.As(err, &opErr); isOp != (tc.wantOp != "") || (isOp && opErr.Op != tc.wantOp) {
				t.Errorf("err = %#v, want OpError op %q", err, tc.wantOp)
			}
		})
	}
}
