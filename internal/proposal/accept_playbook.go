package proposal

// Playbook accept, shared by the MCP and HTTP paths. A playbook is created
// outside AcceptOrchestration: the playbook store has no transactional form,
// and SQLite has a single connection, so creating inside an accept tx would
// deadlock.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/google/uuid"
)

// Length limits of a playbook payload, counted in runes.
const (
	maxPlaybookTriggerRunes = 500
	maxPlaybookActionRunes  = 600
)

// PlaybookCreator is the one playbook store method AcceptPlaybook needs.
type PlaybookCreator interface {
	Create(ctx context.Context, p playbook.CreateParams) (*playbook.Playbook, error)
}

// ProposalResolver is the one proposal store method AcceptPlaybook needs.
type ProposalResolver interface {
	Resolve(ctx context.Context, id uuid.UUID, status Status) (*db.PendingProposal, error)
}

// DecodePlaybookParams turns the payload of a TypePlaybook proposal into the
// row to create. The payload is model-written and untrusted: no error carries
// a value taken from it, except encoding/json's own errors, which callers
// collapse before returning them. [F1224-245]
func DecodePlaybookParams(prop *db.PendingProposal) (playbook.CreateParams, error) {
	var p struct {
		TriggerPattern    string   `json:"trigger_pattern"`
		ActionTemplate    string   `json:"action_template"`
		SourceDecisionIDs []string `json:"source_decision_ids"`
	}
	if err := json.Unmarshal(prop.Payload, &p); err != nil {
		return playbook.CreateParams{}, fmt.Errorf("decoding playbook payload: %w", err)
	}
	if p.TriggerPattern == "" || p.ActionTemplate == "" {
		return playbook.CreateParams{}, errors.New("playbook payload missing trigger_pattern or action_template")
	}
	if len([]rune(p.TriggerPattern)) > maxPlaybookTriggerRunes || len([]rune(p.ActionTemplate)) > maxPlaybookActionRunes {
		return playbook.CreateParams{}, errors.New("playbook payload fields exceed length limits")
	}
	var sourceIDs []uuid.UUID
	for _, raw := range p.SourceDecisionIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			// The uuid package's error quotes its input, so it is not wrapped.
			return playbook.CreateParams{}, errors.New("playbook payload has an invalid source_decision_ids entry")
		}
		sourceIDs = append(sourceIDs, id)
	}
	params := playbook.CreateParams{
		TriggerPattern:    p.TriggerPattern,
		ActionTemplate:    p.ActionTemplate,
		SourceDecisionIDs: sourceIDs,
		Confidence:        0.50,
	}
	if prop.WorkspaceID.Valid {
		wsID := uuid.UUID(prop.WorkspaceID.Bytes)
		params.WorkspaceID = &wsID
	}
	return params, nil
}

// AcceptPlaybook creates the playbook and then resolves proposal id as
// accepted. These are two separate writes, so a failed resolve leaves the
// playbook created and the proposal pending. [F1224-243]
//
// A failed create is an *OpError and nothing is resolved. ErrNotFound from the
// resolve (another request resolved the proposal in between) is returned as
// is; any other resolve failure is an *OpError saying the entity exists.
func AcceptPlaybook(
	ctx context.Context,
	id uuid.UUID,
	params playbook.CreateParams,
	creator PlaybookCreator,
	resolver ProposalResolver,
) (*db.PendingProposal, *playbook.Playbook, error) {
	created, err := creator.Create(ctx, params)
	if err != nil {
		return nil, nil, &OpError{Op: "creating playbook", Err: err}
	}
	resolved, err := resolver.Resolve(ctx, id, StatusAccepted)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, &OpError{Op: "resolving proposal (entity already created)", Err: err}
	}
	return resolved, created, nil
}
