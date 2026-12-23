package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// goalPayload is the JSONB shape stored in pending_proposals when type=goal.
type goalPayload struct {
	Title       string `json:"title"`
	Area        string `json:"area"`
	Description string `json:"description,omitempty"`
	DueDate     string `json:"due_date,omitempty"` // RFC3339; empty → no due date
}

// projectPayload is the JSONB shape stored in pending_proposals when type=project.
type projectPayload struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Area        string `json:"area"`
	Description string `json:"description,omitempty"`
	GoalID      string `json:"goal_id,omitempty"` // UUID string
	Priority    int32  `json:"priority,omitempty"`
}

const (
	maxBatchConfirmIDs = 100
	minBatchConfirmIDs = 1

	// proposalIDEchoMaxRunes bounds the caller-supplied id echoed in the
	// "not a valid UUID" error. [F1124-12] A UUID is 36 runes.
	proposalIDEchoMaxRunes = 64

	actionAccept = "accept"
	actionReject = "reject"
)

// ---------------------------------------------------------------------------
// U13 Phase B — boundary-marker neutralisation for tools_proposal.go.
// ---------------------------------------------------------------------------

// proposalPayloadFieldMaxRunes bounds each individual string value found
// while neutralising a JSON blob (pending_proposals.payload here; watchdog
// Findings[].Detail and outcome.Outcome.Metrics/Evaluation.Lessons/
// ImprovementSuggestions reuse the same walker from their own files).
// Mirrors decisionBodyMaxRunes/gtdBodyMaxRunes: generous, read-time-only,
// above every existing write-time cap (proposal.DecodeGoalParams et al. already
// cap field sizes in bytes at accept time) — exists purely to
// stop marker-stuffing / pathological growth on read.
const proposalPayloadFieldMaxRunes = 20000

// wrapUntrustedProposal returns a copy of p with Payload run through
// neutralizeJSONBlob — U13. Mirrors wrapUntrustedDecision/wrapUntrustedTask's
// copy-not-mutate contract (never mutates the caller's row or any cache
// holding it). nil in, nil out.
//
// [F160-06] ProposedBy and Reason are neutralised too, added to this
// function. ProposedBy is a plain, unvalidated propose_goal/propose_project
// argument (stringArg(args, "proposed_by") — no allowlist, unlike Type/
// Status below); Reason has no write path in this codebase today (the
// column is never populated by anything that currently runs), but nothing
// stops a future write path from doing so without revisiting this function,
// so it gets the same defence-in-depth treatment rather than being silently
// exempted on the strength of "nothing writes it yet". Type and Status
// remain untouched — both are closed proposal.Type/proposal.Status enums,
// validated at write time.
func wrapUntrustedProposal(p *db.PendingProposal) *db.PendingProposal {
	if p == nil {
		return nil
	}
	out := *p
	out.Payload = neutralizeJSONBlob(p.Payload, proposalPayloadFieldMaxRunes)
	if p.ProposedBy.Valid {
		out.ProposedBy.String = neutralizeBoundaryMarkers(p.ProposedBy.String)
	}
	if p.Reason.Valid {
		out.Reason.String = neutralizeBoundaryMarkers(p.Reason.String)
	}
	return &out
}

// wrapUntrustedProposals maps wrapUntrustedProposal over a slice, preserving
// element order — mirrors wrapUntrustedDecisions.
func wrapUntrustedProposals(props []db.PendingProposal) []db.PendingProposal {
	out := make([]db.PendingProposal, len(props))
	for i := range props {
		out[i] = *wrapUntrustedProposal(&props[i])
	}
	return out
}

// neutralizeCreatedEntity neutralises the free-text fields of the
// materialised entity confirm_proposal/confirm_proposals return under
// confirmResult.Created — U13. created's concrete type varies by
// proposal.Type AND by backend (the two accept adapters, plus
// acceptPlaybookProposal), so this is a type switch over every shape they
// produce, not a single wrapUntrusted* call. Reuses wrapUntrustedProject/wrapUntrustedTask/
// wrapUntrustedDecision (tools_gtd.go / tools_decision.go) where a shared
// helper already exists. [F1213-09] db.KnowledgeItem goes through
// wrapUntrustedKnowledgeItem (tools_knowledge.go); db.Goal, db.Concept and
// playbook.Playbook go through neutralizeProposalGoal / neutralizeProposalConcept
// / neutralizeProposalPlaybook (below). This changes only the copy embedded in
// confirm_proposal's response, not those tools' own jsonText call sites.
func neutralizeCreatedEntity(created any) any {
	switch v := created.(type) {
	case nil:
		return nil
	case *db.Goal:
		return neutralizeProposalGoal(v)
	case *db.Project:
		return wrapUntrustedProject(v)
	case *db.Task:
		return wrapUntrustedTask(v)
	case *db.Decision:
		return wrapUntrustedDecision(v)
	case *db.Concept:
		return neutralizeProposalConcept(v)
	case *db.KnowledgeItem:
		// [PR230 525b65a6] the shared wrapper uses the same Title/Content caps
		// and also covers Url/HeadingPath/Tags/Source.
		return wrapUntrustedKnowledgeItem(v)
	case *playbook.Playbook:
		return neutralizeProposalPlaybook(v)
	case map[string]string:
		// The SQLite accept adapter returns {"id": ..., "title": ...} /
		// {"id": ..., "name": ..., "title": ...} for goal/project instead of a
		// typed struct.
		out := make(map[string]string, len(v))
		for k, val := range v {
			if k == "id" {
				out[k] = val
				continue
			}
			out[k] = clipSafe(val, proposalPayloadFieldMaxRunes)
		}
		return out
	case map[string]any:
		return neutralizeTaskWarningsField(v)
	default:
		// Every case above is exhaustive over what the accept paths can
		// currently return — a new materialiser branch
		// landing here without updating this switch is exactly the kind of
		// silent gap U13 exists to prevent, so this is loud (slog.Warn), not
		// a silent pass-through.
		slog.Warn("neutralizeCreatedEntity: unrecognised type for confirm_proposal Created field",
			"go_type", fmt.Sprintf("%T", created))
		return created
	}
}

// neutralizeTaskWarningsField sanitises the accept adapters'
// task-with-warnings
// {"task": *db.Task, "warnings": []string} shape (add_task-style vagueness
// warnings). validator.CheckTaskInput's warnings are fixed text, but
// validator.ResolveTaskKind's warning (internal/validator/task_kind.go:57)
// interpolates the caller-supplied suggested_kind value via %q — untrusted
// LLM tool input, the same class of content every other branch in
// neutralizeCreatedEntity neutralises — so "warnings" is no longer left
// as-is. [F173-04]
//
// Extracted out of neutralizeCreatedEntity's map[string]any case to keep
// that function's cyclomatic complexity under the gocyclo threshold — this
// changes only where the two `if` checks live, not what they do or their
// order.
func neutralizeTaskWarningsField(v map[string]any) map[string]any {
	out := make(map[string]any, len(v))
	for k, val := range v {
		out[k] = val
	}
	if t, ok := out["task"].(*db.Task); ok {
		out["task"] = wrapUntrustedTask(t)
	}
	if w, ok := out["warnings"].([]string); ok {
		out["warnings"] = clipSafeSlice(w, proposalPayloadFieldMaxRunes)
	}
	return out
}

// neutralizeProposalGoal/neutralizeProposalConcept/neutralizeProposalPlaybook
// are neutralizeCreatedEntity's per-type helpers for the domain structs that
// don't yet have a shared wrapUntrusted* in this package (see
// neutralizeCreatedEntity's doc comment). Suffixed "Proposal" to avoid
// colliding with a future dedicated wrapUntrustedGoal/... in tools_gtd.go /
// tools_playbook.go once Phase B reaches those files. Knowledge items use the
// shared wrapUntrustedKnowledgeItem directly [PR230 525b65a6].
func neutralizeProposalGoal(g *db.Goal) *db.Goal {
	if g == nil {
		return nil
	}
	out := *g
	out.Title = clipSafe(g.Title, gtdTitleMaxRunes)
	if g.Description.Valid {
		out.Description.String = clipSafe(g.Description.String, gtdBodyMaxRunes)
	}
	return &out
}

func neutralizeProposalConcept(c *db.Concept) *db.Concept {
	if c == nil {
		return nil
	}
	out := *c
	out.Title = clipSafe(c.Title, gtdTitleMaxRunes)
	out.Content = clipSafe(c.Content, gtdBodyMaxRunes)
	return &out
}

func neutralizeProposalPlaybook(p *playbook.Playbook) *playbook.Playbook {
	if p == nil {
		return nil
	}
	out := *p
	out.TriggerPattern = clipSafe(p.TriggerPattern, gtdTitleMaxRunes)
	out.ActionTemplate = clipSafe(p.ActionTemplate, gtdBodyMaxRunes)
	return &out
}

func (s *Server) registerProposalTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"confirm_proposals",
		mcp.WithDescription(
			"Batch accept or reject multiple pending proposals in a single call. "+
				"Accepts 1–100 proposal UUIDs and a single action ('accept' or 'reject'). "+
				"On Postgres the batch is atomic — any single failure rolls back all. "+
				"On SQLite each proposal is processed independently (best-effort).",
		),
		mcp.WithArray("ids", mcp.Description("Array of proposal UUID strings to resolve (1–100)"), mcp.Required()),
		mcp.WithString("action", mcp.Description("'accept' or 'reject'"), mcp.Required()),
	), s.handleConfirmProposals)

	ms.AddTool(mcp.NewTool(
		"propose_goal",
		mcp.WithDescription(
			"Propose a new goal for user confirmation. Stays pending until confirm_proposal "+
				"is called with action='accept'. Use this when an agent suggests a goal "+
				"rather than creating one directly (proposal gate).",
		),
		// [GTD 795efe59] Advisory hints, not the guard — see proposeFieldTooLong.
		// They are here so a well-behaved client can stop before sending, and so
		// the declared limit is visible in the schema rather than only in an
		// error message after the fact.
		mcp.WithString("title", mcp.Description("Goal title"), mcp.Required(),
			mcp.MaxLength(proposeShortMaxBytes)),
		mcp.WithString("area", mcp.Description("Life area (e.g. career, health, personal)"), mcp.Required(),
			mcp.MaxLength(proposeShortMaxBytes)),
		mcp.WithString("description", mcp.Description("Detailed description"),
			mcp.MaxLength(proposeTextMaxBytes)),
		mcp.WithString("due_date", mcp.Description("Target date in RFC3339 (e.g. 2026-12-31T00:00:00Z)")),
		mcp.WithString("proposed_by", mcp.Description("Agent identity (e.g. claude-code, discord-bot)")),
	), s.handleProposeGoal)

	ms.AddTool(mcp.NewTool(
		"propose_project",
		mcp.WithDescription(
			"Propose a new project for user confirmation. Stays pending until confirm_proposal "+
				"is called with action='accept'.",
		),
		// [GTD 795efe59] Advisory hints, same as propose_goal above.
		mcp.WithString("name", mcp.Description("Short slug identifier"), mcp.Required(),
			mcp.MaxLength(proposeShortMaxBytes)),
		mcp.WithString("title", mcp.Description("Display title"), mcp.Required(),
			mcp.MaxLength(proposeShortMaxBytes)),
		mcp.WithString("area", mcp.Description("Work area (e.g. engineering, personal)"), mcp.Required(),
			mcp.MaxLength(proposeShortMaxBytes)),
		mcp.WithString("description", mcp.Description("Detailed description"),
			mcp.MaxLength(proposeTextMaxBytes)),
		mcp.WithString("goal_id", mcp.Description("Parent goal UUID")),
		mcp.WithNumber("priority", mcp.Description("Priority 1-5, lower is higher")),
		mcp.WithString("proposed_by", mcp.Description("Agent identity")),
	), s.handleProposeProject)

	ms.AddTool(mcp.NewTool(
		"list_pending_proposals",
		// [F170-06] "all" removed: the handler pages now, and a description
		// promising everything would make a caller stop at the first page
		// believing it had seen the queue.
		mcp.WithDescription("Lists one page of proposals awaiting user resolution, newest first. "+
			"Response includes limit/offset/returned/has_more; re-call with offset to page. "+
			"Read-only — resolving a proposal still requires confirm_proposal."),
		mcp.WithNumber("limit", mcp.Description("Max results per page (default 50, max 200)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), s.handleListPendingProposals)

	ms.AddTool(mcp.NewTool(
		"confirm_proposal",
		mcp.WithDescription(
			"Resolves a pending proposal. action='accept' materializes the entity (goal/project/concept) "+
				"atomically; action='reject' marks the proposal rejected without materializing.",
		),
		mcp.WithString("proposal_id", mcp.Description("Proposal UUID"), mcp.Required()),
		mcp.WithString("action", mcp.Description("'accept' or 'reject'"), mcp.Required()),
	), s.handleConfirmProposal)
}

// [GTD 795efe59] Length guards for the propose_* entry points.
//
// Before these, propose_goal / propose_project accepted a description of any
// size: the handler marshalled it into the payload and the first thing that
// said no was Store.Create's MaxPayloadBytes backstop, after the whole string
// had been materialised. The decoders already refuse >65,536 at ACCEPT time
// (proposal.DecodeGoalParams / DecodeProjectParams), so an oversized description
// was stored as a pending proposal that could never be accepted — rejected
// eventually, by a different error, in a different session.
//
// ⚠ The mcp.MaxLength hints added to the schemas are NOT what enforces this.
// mcp-go's server runtime does not apply them — tools_worksession.go:38 says
// so and these two tools are registered with raw ms.AddTool rather than the
// typed s.addTool seam, so nothing between the caller and this function
// checks. The checks below are the binding ones.
//
// Bytes, not runes, because that is what the accept-time decoders count. The
// schema hint necessarily counts code points instead, so for multibyte text
// the hint is the looser of the two and the server check is what a caller
// actually hits. Keeping both at the same number means the hint never rejects
// something the server would have taken.
const (
	proposeTextMaxBytes  = 65536
	proposeShortMaxBytes = 512
)

// proposeFieldTooLong returns a caller-facing message naming the field, the
// limit and what was actually sent, or "" when the value fits. An agent that
// is told only "too large" has to guess which field and by how much.
func proposeFieldTooLong(field, value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return ""
	}
	return fmt.Sprintf("%s is %d bytes, over the %d-byte limit", field, len(value), maxBytes)
}

func (s *Server) handleProposeGoal(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	title, area := stringArg(args, "title"), stringArg(args, "area")
	if title == "" || area == "" {
		return mcp.NewToolResultError("title and area are required"), nil
	}

	dueDate := stringArg(args, "due_date")
	if dueDate != "" {
		if _, err := time.Parse(time.RFC3339, dueDate); err != nil {
			return mcp.NewToolResultError("invalid due_date: must be RFC3339"), nil
		}
	}

	description := stringArg(args, "description")
	for _, msg := range []string{
		proposeFieldTooLong("title", title, proposeShortMaxBytes),
		proposeFieldTooLong("area", area, proposeShortMaxBytes),
		proposeFieldTooLong("description", description, proposeTextMaxBytes),
	} {
		if msg != "" {
			return mcp.NewToolResultError(msg), nil
		}
	}

	payload, err := json.Marshal(goalPayload{
		Title:       title,
		Area:        area,
		Description: description,
		DueDate:     dueDate,
	})
	if err != nil {
		return storeErrorResult("encoding payload", err), nil
	}

	row, err := s.proposal.Create(ctx, proposal.CreateParams{
		Type:       proposal.TypeGoal,
		Payload:    payload,
		ProposedBy: stringArg(args, "proposed_by"),
	})
	if err != nil {
		return storeErrorResult("creating proposal", err), nil
	}
	return jsonText(ackProposal(wrapUntrustedProposal(row)))
}

func (s *Server) handleProposeProject(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	name, title, area := stringArg(args, "name"), stringArg(args, "title"), stringArg(args, "area")
	if name == "" || title == "" || area == "" {
		return mcp.NewToolResultError("name, title and area are required"), nil
	}

	priority := numberArg(args, "priority")
	if priority != 0 && (priority < 1 || priority > 5) {
		return mcp.NewToolResultError("priority must be between 1 and 5"), nil
	}

	goalID := stringArg(args, "goal_id")
	if goalID != "" {
		if _, err := uuid.Parse(goalID); err != nil {
			return mcp.NewToolResultError("invalid goal_id UUID"), nil
		}
	}

	description := stringArg(args, "description")
	for _, msg := range []string{
		proposeFieldTooLong("name", name, proposeShortMaxBytes),
		proposeFieldTooLong("title", title, proposeShortMaxBytes),
		proposeFieldTooLong("area", area, proposeShortMaxBytes),
		proposeFieldTooLong("description", description, proposeTextMaxBytes),
	} {
		if msg != "" {
			return mcp.NewToolResultError(msg), nil
		}
	}

	payload, err := json.Marshal(projectPayload{
		Name:        name,
		Title:       title,
		Area:        area,
		Description: description,
		GoalID:      goalID,
		Priority:    priority,
	})
	if err != nil {
		return storeErrorResult("encoding payload", err), nil
	}

	row, err := s.proposal.Create(ctx, proposal.CreateParams{
		Type:       proposal.TypeProject,
		Payload:    payload,
		ProposedBy: stringArg(args, "proposed_by"),
	})
	if err != nil {
		return storeErrorResult("creating proposal", err), nil
	}
	return jsonText(ackProposal(wrapUntrustedProposal(row)))
}

// handleListPendingProposals returns one page of pending proposals.
//
// [F170-06] It used to return every pending row, and a pending proposal
// carries a whole JSON payload — so this was the largest per-row list tool on
// the surface with no cap on either side of it. Response is now an object:
// limit/offset/returned/has_more, because a truncated bare array is
// indistinguishable from a complete one.
func (s *Server) handleListPendingProposals(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	// [F1003-02] optionalIntArg (tools_context.go), not numberArg: a fractional
	// or non-numeric limit/offset is now REJECTED instead of silently
	// truncated (F9/U12 bug class) — matches list_active_repos
	// (parseRepoPagingArgs), the one sibling that, like this tool, is not
	// seam-migrated.
	rawLimit, errResult := optionalIntArg(args, "limit")
	if errResult != nil {
		return errResult, nil
	}
	rawOffset, errResult := optionalIntArg(args, "offset")
	if errResult != nil {
		return errResult, nil
	}
	limit, offset := listPageBounds(rawLimit, rawOffset)

	rows, err := s.proposal.ListPendingPage(ctx, limit+1, offset)
	if err != nil {
		return storeErrorResult("listing pending proposals", err), nil
	}
	hasMore := len(rows) > int(limit)
	if hasMore {
		rows = rows[:limit]
	}
	return jsonText(map[string]any{
		// wrapUntrustedProposals allocates with make(), so an empty page
		// still marshals as [] rather than null.
		"proposals": wrapUntrustedProposals(rows),
		"returned":  len(rows),
		"limit":     limit,
		"offset":    offset,
		"has_more":  hasMore,
	})
}

func (s *Server) handleConfirmProposals(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	action := stringArg(args, "action")
	if action != actionAccept && action != actionReject {
		return mcp.NewToolResultError("action must be 'accept' or 'reject'"), nil
	}

	rawIDs, _ := args["ids"].([]any)
	if len(rawIDs) < minBatchConfirmIDs {
		return mcp.NewToolResultError("ids must contain at least 1 proposal UUID"), nil
	}
	if len(rawIDs) > maxBatchConfirmIDs {
		return mcp.NewToolResultError(fmt.Sprintf("ids must contain at most %d proposal UUIDs", maxBatchConfirmIDs)), nil
	}

	ids := make([]uuid.UUID, 0, len(rawIDs))
	for i, raw := range rawIDs {
		rawStr, ok := raw.(string)
		if !ok {
			return mcp.NewToolResultError(fmt.Sprintf("ids[%d] is not a string", i)), nil
		}
		id, err := uuid.Parse(rawStr)
		if err != nil {
			// [F1124-12] caller text: clipped before it is echoed back.
			safeID := clipSafe(rawStr, proposalIDEchoMaxRunes)
			return mcp.NewToolResultError(fmt.Sprintf("ids[%d] %q is not a valid UUID", i, safeID)), nil
		}
		ids = append(ids, id)
	}

	if action == actionAccept {
		// Accept path MUST go through acceptProposal so TypeDecision rows are
		// materialised into the decisions table (same data-loss class as C-1
		// from round-1: BatchConfirm flips status='accepted' but never inserts
		// the decisions row). Per-id dispatch preserves uniform behaviour
		// with the singular handleConfirmProposal flow at the cost of one tx
		// per id instead of one tx per batch — acceptable for personal-OS
		// scale (max 100 ids).
		return s.batchAccept(ctx, ids)
	}

	// Reject path stays on BatchConfirm — no materialiser to run.
	result, err := s.proposal.BatchConfirm(ctx, ids, proposal.StatusRejected)
	if err != nil {
		return storeErrorResult("batch confirm", err), nil
	}
	return jsonText(result)
}

// batchAccept runs acceptProposal once per id and aggregates the per-id
// outcomes into a BatchConfirmResult shape. Errors from individual ids are
// captured in the result entry (not fatal to the batch); only a result-level
// failure (e.g. JSON encoding the summary) propagates as a tool error.
func (s *Server) batchAccept(ctx context.Context, ids []uuid.UUID) (*mcp.CallToolResult, error) {
	results := make([]proposal.BatchItemResult, 0, len(ids))
	accepted, failed := 0, 0
	for _, id := range ids {
		res, err := s.acceptProposal(ctx, id)
		if err != nil {
			// [F170-08] BatchItemResult.ErrMsg reaches the client through
			// jsonText below, not through mcp.NewToolResultError — so U14's
			// original needle never saw this line, and U13's inventory
			// explicitly deferred it to U14 as "a store error string, U14's
			// jurisdiction" (u13_stored_data_inventory_test.go's
			// storedDataComputedExclusions). Each gate assumed the other held
			// it; err.Error() therefore shipped the raw driver text here.
			// storeErrorText applies the same redaction the singular path
			// gets; id is the caller's own just-supplied argument, so naming
			// it in the op keeps the log entry attributable per batch item.
			results = append(results, proposal.BatchItemResult{
				ID:     id.String(),
				OK:     false,
				ErrMsg: storeErrorText(fmt.Sprintf("accepting proposal %s", id), err),
			})
			failed++
			continue
		}
		if res.IsError {
			// resultErrorText reads back a message acceptProposal already
			// produced, which [F170-07] made redaction-safe at its source —
			// re-redacting here would only double the "failed" suffix.
			results = append(results, proposal.BatchItemResult{
				ID:     id.String(),
				OK:     false,
				ErrMsg: resultErrorText(res),
			})
			failed++
			continue
		}
		results = append(results, proposal.BatchItemResult{ID: id.String(), OK: true})
		accepted++
	}
	return jsonText(proposal.BatchConfirmResult{
		Results:  results,
		Accepted: accepted,
		Failed:   failed,
	})
}

// resultErrorText extracts the first text content from an error CallToolResult
// for inclusion in a batch-aggregate error message. Empty if the result has no
// text content (defensive — acceptProposal always includes a message).
func resultErrorText(r *mcp.CallToolResult) string {
	for _, c := range r.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			return tc.Text
		}
	}
	return "unknown error"
}

// confirmResult is what confirm_proposal returns when an entity is materialized.
type confirmResult struct {
	Proposal any `json:"proposal"`
	Created  any `json:"created,omitempty"` // the materialized entity (goal/project/concept), nil for rejection
}

func (s *Server) handleConfirmProposal(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	rawID, action := stringArg(args, "proposal_id"), stringArg(args, "action")
	if rawID == "" || action == "" {
		return mcp.NewToolResultError("proposal_id and action are required"), nil
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return mcp.NewToolResultError("invalid proposal_id UUID"), nil
	}

	switch action {
	case actionReject:
		row, err := s.proposal.Resolve(ctx, id, proposal.StatusRejected)
		if errors.Is(err, proposal.ErrNotFound) {
			return mcp.NewToolResultError("proposal not found or already resolved"), nil
		}
		if err != nil {
			return storeErrorResult("rejecting", err), nil
		}
		return jsonText(confirmResult{Proposal: wrapUntrustedProposal(row)})
	case actionAccept:
		return s.acceptProposal(ctx, id)
	default:
		return mcp.NewToolResultError("action must be 'accept' or 'reject'"), nil
	}
}

// acceptProposal pre-reads the proposal, then dispatches by type: playbook to
// acceptPlaybookProposal, every other known type to proposal.AcceptOrchestration.
func (s *Server) acceptProposal(ctx context.Context, id uuid.UUID) (*mcp.CallToolResult, error) {
	// [F1223-24] The pre-read owns the "not found" / "already <status>" texts,
	// so the same errors coming out of the seam can only mean a lost race.
	prop, err := s.proposal.Get(ctx, id)
	if errors.Is(err, proposal.ErrNotFound) {
		return mcp.NewToolResultError("proposal not found"), nil
	}
	if err != nil {
		return storeErrorResult("fetching proposal", err), nil
	}
	if prop.Status != string(proposal.StatusPending) {
		return mcp.NewToolResultError(fmt.Sprintf("proposal already %s", prop.Status)), nil
	}

	switch proposal.Type(prop.Type) {
	case proposal.TypePlaybook:
		return s.acceptPlaybookProposal(ctx, prop) // [F1223-60]
	case proposal.TypeGoal, proposal.TypeProject, // [F1223-20] [F1223-21]
		proposal.TypeConcept, proposal.TypeDecision, // [F1223-30] [F1223-31]
		proposal.TypeTask,      // [F1223-50]
		proposal.TypeKnowledge: // [F1223-54] one row per proposal, no heading fan-out
		return s.acceptViaSeam(ctx, prop)
	default: // [F1223-62]
		return mcp.NewToolResultError(fmt.Sprintf("unknown proposal type %q", prop.Type)), nil
	}
}

// acceptViaSeam runs one pending proposal through proposal.AcceptOrchestration,
// which materialises the entity and resolves the proposal in one transaction.
func (s *Server) acceptViaSeam(ctx context.Context, prop *db.PendingProposal) (*mcp.CallToolResult, error) {
	// [F1223-25] A bad payload is rejected before any transaction opens.
	if rejected := seamPayloadGate(prop); rejected != nil {
		return rejected, nil
	}
	// [F1223-26] The audit session travels with the adapter.
	adapter := s.seamAdapter(prop.ID, s.auditSessionID(ctx))
	if adapter == nil { // [F1223-27]
		return mcp.NewToolResultError("proposal accept requires a configured storage backend"), nil
	}
	// [F1223-22] Any failure in here rolls back the entity with the resolve.
	resolved, created, err := proposal.AcceptOrchestration(ctx, prop.ID, adapter)
	if err != nil {
		return seamErrorResult(err), nil
	}
	return acceptedResult(resolved, created)
}

// seamAdapter builds the single-use accept adapter for one proposal from
// whichever backend is wired, or returns nil when neither is.
func (s *Server) seamAdapter(id uuid.UUID, actorSessionID string) proposal.AcceptAdapter {
	if s.newAcceptAdapter != nil {
		return s.newAcceptAdapter(id, actorSessionID)
	}
	if s.pool != nil {
		return proposal.NewPgAcceptAdapter(id, proposal.PgAcceptDeps{
			Pool:           s.pool,
			Proposal:       s.pgProposal,
			GTD:            s.pgGTD,
			Learning:       s.pgLearning,
			Decision:       s.pgDecision,
			Knowledge:      s.pgKnowledge,
			ActorSessionID: actorSessionID,
		})
	}
	if s.sqliteProposal != nil {
		return wbtsqlite.NewAcceptAdapter(id, wbtsqlite.AcceptDeps{
			Proposal:       s.sqliteProposal,
			GTD:            s.sqliteGTD,
			Learning:       s.sqliteLearning,
			Decision:       s.sqliteDecision,
			Knowledge:      s.sqliteKnowledge,
			ActorSessionID: actorSessionID,
		})
	}
	return nil
}

// seamPayloadGate decodes the payload of a seam-routed type ahead of the seam
// and returns the tool error for an undecodable one, or nil when it is usable.
// [F1223-25] [F1223-34] [F1223-52] [F1223-56]
func seamPayloadGate(prop *db.PendingProposal) *mcp.CallToolResult {
	var err error
	switch proposal.Type(prop.Type) {
	case proposal.TypeGoal:
		_, err = proposal.DecodeGoalParams(prop.Payload)
	case proposal.TypeProject:
		_, err = proposal.DecodeProjectParams(prop.Payload)
	case proposal.TypeConcept:
		_, err = proposal.DecodeConceptPayload(prop.Payload)
	case proposal.TypeDecision:
		_, err = proposal.DecodeDecisionParams(prop.Payload)
	case proposal.TypeTask:
		// [F1223-52] Strict mode rejects a vague task here too. The caller's
		// kind text in that message is already bounded and neutralised by
		// validator.ResolveTaskKind.
		_, _, err = proposal.DecodeTaskParams(prop.Payload, validator.StrictModeEnabled())
	case proposal.TypeKnowledge:
		_, err = proposal.DecodeKnowledgePayload(prop.Payload) // [F1223-56]
	default:
	}
	if err == nil {
		return nil
	}
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
		timeErr   *time.ParseError
	)
	switch {
	case errors.As(err, &syntaxErr), errors.As(err, &typeErr):
		return storeErrorResult("decoding "+prop.Type+" payload", err)
	case errors.As(err, &timeErr):
		return storeErrorResult("parsing due_date in payload", err)
	default:
		// The remaining failures are the decoder's own validation messages
		// about the caller's values.
		return inputErrorResult("", err)
	}
}

// seamErrorResult maps a proposal.AcceptOrchestration failure to client text.
// The seam returns raw driver errors, so nothing here may echo err. [F1223-23]
func seamErrorResult(err error) *mcp.CallToolResult {
	if errors.Is(err, proposal.ErrNotFound) || errors.Is(err, proposal.ErrAlreadyResolved) {
		return mcp.NewToolResultError("proposal already resolved by concurrent request")
	}
	var opErr *proposal.OpError
	if errors.As(err, &opErr) {
		// [F1223-57] A duplicate knowledge item names the existing one; every
		// other error takes storeErrorText's redacted form.
		return knowledgeStoreErrorResult(opErr.Op, err)
	}
	return storeErrorResult("accepting proposal", err)
}

// acceptedResult is the success response of a seam accept. [F1223-20]
// [F1223-21] [F1223-30] [F1223-31] [F1223-50] [F1223-54]
func acceptedResult(resolved *db.PendingProposal, created any) (*mcp.CallToolResult, error) {
	return jsonText(confirmResult{Proposal: wrapUntrustedProposal(resolved), Created: neutralizeCreatedEntity(created)})
}

// acceptPlaybookProposal creates the playbook and then resolves the proposal as
// two separate writes: the playbook store has no transactional form, and SQLite
// has a single connection, so creating inside an accept tx would deadlock. A
// failed resolve therefore leaves the playbook created and the proposal
// pending, and the error text says the entity already exists. [F1223-60]
func (s *Server) acceptPlaybookProposal(ctx context.Context, prop *db.PendingProposal) (*mcp.CallToolResult, error) {
	cp, errMsg := decodePlaybookPayload(prop.Payload, proposalWorkspaceID(prop)) // [F1223-61]
	if errMsg != "" {
		return mcp.NewToolResultError(errMsg), nil
	}
	if s.playbook == nil {
		return mcp.NewToolResultError("playbook proposal materialisation requires playbook store"), nil
	}
	created, err := s.playbook.Create(ctx, cp)
	if err != nil {
		return storeErrorResult("creating playbook", err), nil
	}
	resolved, err := s.proposal.Resolve(ctx, prop.ID, proposal.StatusAccepted)
	if errors.Is(err, proposal.ErrNotFound) {
		return mcp.NewToolResultError("proposal already resolved by concurrent request"), nil
	}
	if err != nil {
		return storeErrorResult("resolving proposal (entity already created)", err), nil
	}
	return acceptedResult(resolved, created)
}

// proposalWorkspaceID safely unpacks the optional workspace UUID from a
// pending_proposals row.
func proposalWorkspaceID(prop *db.PendingProposal) *uuid.UUID {
	if !prop.WorkspaceID.Valid {
		return nil
	}
	id := uuid.UUID(prop.WorkspaceID.Bytes)
	return &id
}

// decodePlaybookPayload extracts a playbook.CreateParams from a proposal payload JSON.
func decodePlaybookPayload(payload []byte, wsID *uuid.UUID) (playbook.CreateParams, string) {
	var p struct {
		TriggerPattern    string      `json:"trigger_pattern"`
		ActionTemplate    string      `json:"action_template"`
		SourceDecisionIDs []uuid.UUID `json:"source_decision_ids"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return playbook.CreateParams{}, storeErrorText("decoding playbook payload", err)
	}
	if p.TriggerPattern == "" || p.ActionTemplate == "" {
		return playbook.CreateParams{}, "playbook payload missing trigger_pattern or action_template"
	}
	const maxTriggerLen = 500
	const maxContentLen = 600
	if len([]rune(p.TriggerPattern)) > maxTriggerLen || len([]rune(p.ActionTemplate)) > maxContentLen {
		return playbook.CreateParams{}, "playbook payload fields exceed length limits"
	}
	return playbook.CreateParams{
		WorkspaceID:       wsID,
		TriggerPattern:    p.TriggerPattern,
		ActionTemplate:    p.ActionTemplate,
		SourceDecisionIDs: p.SourceDecisionIDs,
		Confidence:        0.50,
	}, ""
}
