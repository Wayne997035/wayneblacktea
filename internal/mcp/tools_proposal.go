package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// errTaskProposalNotMaterialized was the pre-TASK-3 placeholder error message.
// Retained as a fallback constant only — TypeTask proposals are now
// materialised by decodeTaskProposalParams + the per-backend gtd.CreateTask
// branch (TASK 3 of feature/gtd-enforce-server-side). The string is returned
// only when the gtd store is unavailable at materialise time.
const errTaskProposalNotMaterialized = "task proposal materialisation requires gtd store; verify confirm_proposal wiring"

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

// conceptPayload is the JSONB shape stored when add_knowledge auto-proposes
// a spaced-repetition concept card.
type conceptPayload struct {
	Title          string   `json:"title"`
	Content        string   `json:"content"`
	Tags           []string `json:"tags,omitempty"`
	SourceItemID   string   `json:"source_item_id,omitempty"`   // knowledge_items.id that triggered the proposal
	SourceItemType string   `json:"source_item_type,omitempty"` // "article" / "til" / etc.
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
// above every existing write-time cap (decodeGoalParams et al. already cap
// total payload size in bytes at write/materialise time) — exists purely to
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
// proposal.Type AND by which of the three materialise paths
// (materializeFromPayloadPg / ...Iface / ...SQLiteTx) ran, so this is a type
// switch over every shape those functions actually produce, not a single
// wrapUntrusted* call. Reuses wrapUntrustedProject/wrapUntrustedTask/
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
		// SQLite-tx materialise path (materializeFromPayloadSQLiteTx) returns
		// {"id": ..., "title": ...} / {"id": ..., "name": ..., "title": ...}
		// for goal/project/concept/decision instead of a typed struct.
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
		// Every case above is exhaustive over what materializeFromPayload{Pg,
		// Iface,SQLiteTx} can currently return — a new materialiser branch
		// landing here without updating this switch is exactly the kind of
		// silent gap U13 exists to prevent, so this is loud (slog.Warn), not
		// a silent pass-through.
		slog.Warn("neutralizeCreatedEntity: unrecognised type for confirm_proposal Created field",
			"go_type", fmt.Sprintf("%T", created))
		return created
	}
}

// neutralizeTaskWarningsField sanitises materializeTaskPg/Iface's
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
// (decodeGoalParams / decodeProjectParams below), so an oversized description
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

// acceptProposal pre-reads the proposal, then dispatches by type: goal,
// project, concept, decision, task and knowledge go through
// proposal.AcceptOrchestration, playbook through the per-backend paths below.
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
	case proposal.TypeGoal, proposal.TypeProject, // [F1223-20] [F1223-21]
		proposal.TypeConcept, proposal.TypeDecision, // [F1223-30] [F1223-31]
		proposal.TypeTask,      // [F1223-50]
		proposal.TypeKnowledge: // [F1223-54] one row per proposal, no heading fan-out
		return s.acceptViaSeam(ctx, prop)
	case proposal.TypePlaybook:
		// Not behind the seam yet: handled by the per-backend paths below.
	}

	if s.pool != nil {
		return s.acceptProposalPg(ctx, id)
	}
	if s.sqliteProposal != nil {
		return s.acceptProposalSQLite(ctx, id)
	}
	return s.acceptProposalSequential(ctx, id)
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
	case proposal.TypePlaybook:
		// acceptProposal does not route these to the seam.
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

// acceptProposalPg runs the materialise + resolve sequence inside a single
// pgx.Tx so partial failures don't leave a half-materialised proposal in the
// accepted state. Postgres-only path.
func (s *Server) acceptProposalPg(ctx context.Context, id uuid.UUID) (*mcp.CallToolResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return storeErrorResult("beginning tx", err), nil
	}
	defer func() { _ = tx.Rollback(ctx) }() // safe: no-op if already committed

	prop, err := s.pgProposal.WithTx(tx).Get(ctx, id)
	if errors.Is(err, proposal.ErrNotFound) {
		return mcp.NewToolResultError("proposal not found"), nil
	}
	if err != nil {
		return storeErrorResult("fetching proposal", err), nil
	}
	if prop.Status != string(proposal.StatusPending) {
		return mcp.NewToolResultError(fmt.Sprintf("proposal already %s", prop.Status)), nil
	}

	// [F170-07] errMsg is redaction-safe by construction now: every producer
	// inside materializeFromPayload{Pg,Iface,SQLiteTx} routes its store error
	// through storeErrorText, so what lands here is "<op> failed (ref <8 hex>)"
	// (or a reviewed caller-facing sentinel) while the pgx text — host, port,
	// database name, the violated constraint's name — goes to the server log
	// only. The ref is random, so never compare it for equality. Before that
	// this line handed the driver's message straight to an LLM's context
	// (CWE-209).
	created, errMsg := s.materializeFromPayloadPg(ctx, tx, prop)
	if errMsg != "" {
		_ = tx.Rollback(ctx)
		return mcp.NewToolResultError(errMsg), nil
	}

	resolved, err := s.pgProposal.WithTx(tx).Resolve(ctx, id, proposal.StatusAccepted)
	if err != nil {
		return storeErrorResult("resolving proposal", err), nil
	}
	if err := tx.Commit(ctx); err != nil {
		return storeErrorResult("committing", err), nil
	}
	return jsonText(confirmResult{Proposal: wrapUntrustedProposal(resolved), Created: neutralizeCreatedEntity(created)})
}

// acceptProposalSequential is the SQLite-backed best-effort path. modernc.org/
// sqlite supports transactions but the StoreIface does not expose a WithTx
// hook for either backend, so this path materialises the entity first and
// then resolves the proposal as two separate writes. If the second write
// fails the entity is created but the proposal stays pending — callers
// re-invoke confirm_proposal which will reject due to the duplicate. The
// audit-trail compromise is acceptable for the friend-grade self-host path
// and is documented in ServerStores doc.
func (s *Server) acceptProposalSequential(ctx context.Context, id uuid.UUID) (*mcp.CallToolResult, error) {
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

	created, errMsg := s.materializeFromPayloadIface(ctx, prop) // [F170-07] see acceptProposalPg
	if errMsg != "" {
		return mcp.NewToolResultError(errMsg), nil
	}

	resolved, err := s.proposal.Resolve(ctx, id, proposal.StatusAccepted)
	if err != nil {
		return storeErrorResult("resolving proposal (entity already created)", err), nil
	}
	return jsonText(confirmResult{Proposal: wrapUntrustedProposal(resolved), Created: neutralizeCreatedEntity(created)})
}

// acceptProposalSQLite runs the materialise + resolve sequence inside a single
// *sql.Tx begun on the shared SQLite connection. This eliminates the race
// condition in acceptProposalSequential where two goroutines calling accept on
// the same proposal can each see status='pending' and materialise the entity,
// resulting in a duplicate with one proposal remaining pending.
//
// With this path:
//   - The entity is written inside the tx.
//   - ResolveTx atomically flips the proposal to accepted (WHERE status='pending').
//   - If a concurrent goroutine already committed first, ResolveTx returns
//     ErrNotFound and the whole tx is rolled back — no orphan entity is left.
func (s *Server) acceptProposalSQLite(ctx context.Context, id uuid.UUID) (*mcp.CallToolResult, error) {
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

	tx, err := s.sqliteProposal.DB().BeginTx(ctx)
	if err != nil {
		return storeErrorResult("beginning transaction", err), nil
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	created, errMsg := s.materializeFromPayloadSQLiteTx(ctx, tx, prop) // [F170-07] see acceptProposalPg
	if errMsg != "" {
		return mcp.NewToolResultError(errMsg), nil
	}

	if err := s.sqliteProposal.ResolveTx(ctx, tx, id, proposal.StatusAccepted); err != nil {
		if errors.Is(err, proposal.ErrNotFound) {
			return mcp.NewToolResultError("proposal already resolved by concurrent request"), nil
		}
		return storeErrorResult("resolving proposal", err), nil
	}

	if err := tx.Commit(); err != nil {
		return storeErrorResult("committing transaction", err), nil
	}

	created = s.runSQLitePostCommitMaterialisers(ctx, id, prop, created)

	// Fetch the resolved proposal for the response (committed tx is closed).
	resolved, err := s.proposal.Get(ctx, id)
	if err != nil {
		// Commit succeeded — return partial result rather than an error.
		return jsonText(confirmResult{Created: neutralizeCreatedEntity(created)})
	}
	return jsonText(confirmResult{Proposal: wrapUntrustedProposal(resolved), Created: neutralizeCreatedEntity(created)})
}

// runSQLitePostCommitMaterialisers runs the post-commit materialise step for
// types that cannot share the SQLite tx (knowledge / task) — see
// acceptProposalSQLite for why. Returns the updated created value (or the
// original if no post-commit step applies). Errors are logged but never
// surfaced to the caller because the tx already committed; the proposal is
// already accepted.
func (s *Server) runSQLitePostCommitMaterialisers(
	ctx context.Context, id uuid.UUID, prop *db.PendingProposal, created any,
) any {
	if created != nil {
		return created
	}
	switch proposal.Type(prop.Type) {
	case proposal.TypeKnowledge:
		postCreated, errMsg := s.materializeKnowledgeIface(ctx, prop)
		if errMsg != "" {
			slog.Warn("acceptProposalSQLite: knowledge post-commit materialise failed",
				"proposal_id", id, "err", errMsg)
			return created
		}
		return postCreated
	case proposal.TypeTask:
		postCreated, errMsg := s.materializeTaskIface(ctx, prop)
		if errMsg != "" {
			slog.Warn("acceptProposalSQLite: task post-commit materialise failed",
				"proposal_id", id, "err", errMsg)
			return created
		}
		return postCreated
	default:
		return created
	}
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

// materializeFromPayloadSQLiteTx creates the concrete entity for a proposal
// inside the provided *sql.Tx, using the Tx-aware store methods. Returns the
// created entity (or nil for types with no materialisation) plus an error
// message string (empty = success). All writes go through the open tx so the
// caller can atomically commit entity + proposal-resolve in one transaction.
//
//nolint:gocyclo // each case dispatches to an extracted sub-function; switch over proposal.Type is inherently branchy
func (s *Server) materializeFromPayloadSQLiteTx(ctx context.Context, tx *sql.Tx, prop *db.PendingProposal) (any, string) {
	switch proposal.Type(prop.Type) {
	case proposal.TypeDecision:
		return s.materializeDecisionSQLite(ctx, tx, prop)
	case proposal.TypeGoal:
		gp, errMsg := decodeGoalParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		goalID, err := s.sqliteGTD.CreateGoalTx(ctx, tx, gp)
		if err != nil {
			return nil, storeErrorText("creating goal", err)
		}
		return map[string]string{"id": goalID.String(), "title": gp.Title}, ""
	case proposal.TypeProject:
		pp, errMsg := decodeProjectParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		projectID, err := s.sqliteGTD.CreateProjectTx(ctx, tx, pp)
		if err != nil {
			return nil, storeErrorText("creating project", err)
		}
		return map[string]string{"id": projectID.String(), "name": pp.Name, "title": pp.Title}, ""
	case proposal.TypeConcept:
		cp, errMsg := decodeConceptPayload(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		conceptID, err := s.sqliteLearning.CreateConceptTx(ctx, tx, cp.Title, cp.Content, cp.Tags)
		if err != nil {
			return nil, storeErrorText("creating concept", err)
		}
		return map[string]string{"id": conceptID.String(), "title": cp.Title}, ""
	case proposal.TypeKnowledge:
		// Validate payload inside the tx so a bad payload aborts cleanly.
		// Actual AddItem write happens after tx.Commit (post-commit path in
		// acceptProposalSQLite) because knowledge.Store does not expose a
		// tx-aware variant and SQLite is single-writer — calling AddItem with
		// the same db.conn while a tx is open would deadlock. Per A3 the
		// sequential fallback is acceptable at personal-OS scale.
		if _, errMsg := decodeKnowledgePayload(prop.Payload); errMsg != "" {
			return nil, errMsg
		}
		return nil, "" // signals tx can commit; post-commit path does AddItem
	case proposal.TypeTask:
		return s.materializeTaskSQLite(ctx, tx, prop)
	case proposal.TypePlaybook:
		cp, errMsg := decodePlaybookPayload(prop.Payload, proposalWorkspaceID(prop))
		if errMsg != "" {
			return nil, errMsg
		}
		pb, err := s.playbook.Create(ctx, cp)
		if err != nil {
			return nil, storeErrorText("creating playbook", err)
		}
		return pb, ""
	default:
		return nil, fmt.Sprintf("unknown proposal type %q", prop.Type)
	}
}

// materializeTaskSQLite validates a TypeTask payload inside the open tx so a
// bad payload aborts cleanly. The actual gtd.CreateTask write happens AFTER
// tx.Commit in the post-commit path of acceptProposalSQLite — matching the
// TypeKnowledge pattern. SQLite is single-writer, so calling gtd.CreateTask
// inside the open tx would deadlock on the shared connection.
//
// The "nil, "" return signals "tx may commit; do post-commit materialise".
// The post-commit step is keyed off prop.Type == TypeTask plus created == nil
// (same dispatch as TypeKnowledge).
func (s *Server) materializeTaskSQLite(_ context.Context, _ *sql.Tx, prop *db.PendingProposal) (any, string) {
	if _, _, errMsg := decodeTaskProposalParams(prop.Payload, validator.StrictModeEnabled()); errMsg != "" {
		return nil, errMsg
	}
	return nil, "" // signals tx can commit; post-commit path does CreateTask
}

// materializeDecisionSQLite is the per-type SQLite-Tx materialiser for
// TypeDecision. Extracted from the switch to keep gocyclo low; the decision
// path is the only one that requires the dedicated *DecisionStore handle.
func (s *Server) materializeDecisionSQLite(ctx context.Context, tx *sql.Tx, prop *db.PendingProposal) (any, string) {
	dp, errMsg := decodeDecisionParams(prop.Payload, s.auditSessionID(ctx))
	if errMsg != "" {
		return nil, errMsg
	}
	if s.sqliteDecision == nil {
		return nil, "decision proposal materialisation requires SQLite decision store"
	}
	decisionID, err := s.sqliteDecision.LogTx(ctx, tx, dp)
	if err != nil {
		return nil, storeErrorText("creating decision", err)
	}
	return map[string]string{"id": decisionID.String(), "title": dp.Title}, ""
}

// materializeFromPayloadPg decodes the proposal's payload and creates the
// concrete entity inside the given pgx transaction. Returns the created
// entity or an error message string (empty = success). Postgres-only.
//
//nolint:gocyclo // each case dispatches to an extracted sub-function; switch over proposal.Type is inherently branchy
func (s *Server) materializeFromPayloadPg(ctx context.Context, tx pgx.Tx, prop *db.PendingProposal) (any, string) {
	switch proposal.Type(prop.Type) {
	case proposal.TypeDecision:
		return s.materializeDecisionPg(ctx, tx, prop)
	case proposal.TypeGoal:
		gp, errMsg := decodeGoalParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		goal, err := s.pgGTD.WithTx(tx).CreateGoal(ctx, gp)
		if err != nil {
			return nil, storeErrorText("creating goal", err)
		}
		return goal, ""
	case proposal.TypeProject:
		pp, errMsg := decodeProjectParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		project, err := s.pgGTD.WithTx(tx).CreateProject(ctx, pp)
		if err != nil {
			return nil, storeErrorText("creating project", err)
		}
		return project, ""
	case proposal.TypeConcept:
		cp, errMsg := decodeConceptPayload(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		concept, err := s.pgLearning.WithTx(tx).CreateConcept(ctx, cp.Title, cp.Content, cp.Tags)
		if err != nil {
			return nil, storeErrorText("creating concept", err)
		}
		return concept, ""
	case proposal.TypeKnowledge:
		return s.materializeKnowledgePg(ctx, prop)
	case proposal.TypeTask:
		return s.materializeTaskPg(ctx, tx, prop)
	case proposal.TypePlaybook:
		cp, errMsg := decodePlaybookPayload(prop.Payload, proposalWorkspaceID(prop))
		if errMsg != "" {
			return nil, errMsg
		}
		pb, err := s.playbook.Create(ctx, cp)
		if err != nil {
			return nil, storeErrorText("creating playbook", err)
		}
		return pb, ""
	default:
		return nil, fmt.Sprintf("unknown proposal type %q", prop.Type)
	}
}

// materializeTaskPg validates a TypeTask payload and creates the task row
// inside the given pgx transaction so create + proposal-resolve commit
// atomically. Strict-mode validator failures return errMsg → tx rolls back.
// Warn mode returns a {task, warnings} map so the response surfaces them.
func (s *Server) materializeTaskPg(ctx context.Context, tx pgx.Tx, prop *db.PendingProposal) (any, string) {
	params, warnings, errMsg := decodeTaskProposalParams(prop.Payload, validator.StrictModeEnabled())
	if errMsg != "" {
		return nil, errMsg
	}
	if s.pgGTD == nil {
		return nil, errTaskProposalNotMaterialized
	}
	task, err := s.pgGTD.WithTx(tx).CreateTask(ctx, params)
	if err != nil {
		return nil, storeErrorText("creating task", err)
	}
	if len(warnings) > 0 {
		return map[string]any{"task": task, "warnings": warnings}, ""
	}
	return task, ""
}

// materializeDecisionPg is the per-type Postgres-Tx materialiser for
// TypeDecision. Extracted from the switch to keep gocyclo low.
func (s *Server) materializeDecisionPg(ctx context.Context, tx pgx.Tx, prop *db.PendingProposal) (any, string) {
	dp, errMsg := decodeDecisionParams(prop.Payload, s.auditSessionID(ctx))
	if errMsg != "" {
		return nil, errMsg
	}
	if s.pgDecision == nil {
		return nil, "decision proposal materialisation requires PG decision store"
	}
	dec, err := s.pgDecision.WithTx(tx).Log(ctx, dp)
	if err != nil {
		return nil, storeErrorText("creating decision", err)
	}
	return dec, ""
}

// materializeFromPayloadIface is the SQLite-backed counterpart that calls
// through the backend-agnostic StoreIface methods. No tx — see
// acceptProposalSequential doc for the ordering / failure tradeoff.
//
//nolint:gocyclo // each case dispatches to an extracted sub-function; switch over proposal.Type is inherently branchy
func (s *Server) materializeFromPayloadIface(ctx context.Context, prop *db.PendingProposal) (any, string) {
	switch proposal.Type(prop.Type) {
	case proposal.TypeDecision:
		return s.materializeDecisionIface(ctx, prop)
	case proposal.TypeGoal:
		gp, errMsg := decodeGoalParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		goal, err := s.gtd.CreateGoal(ctx, gp)
		if err != nil {
			return nil, storeErrorText("creating goal", err)
		}
		return goal, ""
	case proposal.TypeProject:
		pp, errMsg := decodeProjectParams(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		project, err := s.gtd.CreateProject(ctx, pp)
		if err != nil {
			return nil, storeErrorText("creating project", err)
		}
		return project, ""
	case proposal.TypeConcept:
		cp, errMsg := decodeConceptPayload(prop.Payload)
		if errMsg != "" {
			return nil, errMsg
		}
		concept, err := s.learning.CreateConcept(ctx, cp.Title, cp.Content, cp.Tags)
		if err != nil {
			return nil, storeErrorText("creating concept", err)
		}
		return concept, ""
	case proposal.TypeKnowledge:
		return s.materializeKnowledgeIface(ctx, prop)
	case proposal.TypeTask:
		return s.materializeTaskIface(ctx, prop)
	case proposal.TypePlaybook:
		cp, errMsg := decodePlaybookPayload(prop.Payload, proposalWorkspaceID(prop))
		if errMsg != "" {
			return nil, errMsg
		}
		pb, err := s.playbook.Create(ctx, cp)
		if err != nil {
			return nil, storeErrorText("creating playbook", err)
		}
		return pb, ""
	default:
		return nil, fmt.Sprintf("unknown proposal type %q", prop.Type)
	}
}

// materializeTaskIface is the backend-agnostic materialiser for TypeTask used
// by acceptProposalSequential and (post-commit) acceptProposalSQLite. Runs
// validator → calls s.gtd.CreateTask (no tx — see TypeKnowledge pattern).
// Strict mode errMsg aborts; warn mode wraps the task with warnings.
func (s *Server) materializeTaskIface(ctx context.Context, prop *db.PendingProposal) (any, string) {
	params, warnings, errMsg := decodeTaskProposalParams(prop.Payload, validator.StrictModeEnabled())
	if errMsg != "" {
		return nil, errMsg
	}
	if s.gtd == nil {
		return nil, errTaskProposalNotMaterialized
	}
	task, err := s.gtd.CreateTask(ctx, params)
	if err != nil {
		return nil, storeErrorText("creating task", err)
	}
	if len(warnings) > 0 {
		return map[string]any{"task": task, "warnings": warnings}, ""
	}
	return task, ""
}

// materializeDecisionIface is the per-type backend-agnostic materialiser for
// TypeDecision. Extracted from the switch to keep gocyclo low.
func (s *Server) materializeDecisionIface(ctx context.Context, prop *db.PendingProposal) (any, string) {
	dp, errMsg := decodeDecisionParams(prop.Payload, s.auditSessionID(ctx))
	if errMsg != "" {
		return nil, errMsg
	}
	if s.decision == nil {
		return nil, "decision proposal materialisation requires decision store"
	}
	dec, err := s.decision.Log(ctx, dp)
	if err != nil {
		return nil, storeErrorText("creating decision", err)
	}
	return dec, ""
}

// materializeKnowledgePg creates a knowledge_items row inside the given pgx
// transaction. Uses the backend-agnostic knowledge.StoreIface (not WithTx)
// because knowledge.Store does not expose a tx-aware variant; per A3 the
// sequential fallback is acceptable at personal-OS scale.
func (s *Server) materializeKnowledgePg(ctx context.Context, prop *db.PendingProposal) (any, string) {
	return s.materializeKnowledgeIface(ctx, prop)
}

// materializeKnowledgeIface decodes a TypeKnowledge proposal payload and
// calls knowledge.StoreIface.AddItem. The item type is fixed to "til"
// (TypeTIL) per Lead decision A1 — closest semantic match for reflection
// distillations.
func (s *Server) materializeKnowledgeIface(ctx context.Context, prop *db.PendingProposal) (any, string) {
	kp, errMsg := decodeKnowledgePayload(prop.Payload)
	if errMsg != "" {
		return nil, errMsg
	}
	if s.knowledge == nil {
		return nil, "knowledge proposal materialisation requires knowledge store"
	}
	item, err := s.knowledge.AddItem(ctx, knowledge.AddItemParams{
		Type:    string(knowledge.TypeTIL),
		Title:   kp.Title,
		Content: kp.Content,
		Tags:    kp.Tags,
		Source:  prop.ProposedBy.String,
	})
	if err != nil {
		// [F1213-68] same helper as add_knowledge: a duplicate names the
		// owner's existing item instead of "failed (ref ...)".
		return nil, knowledgeStoreErrorText("creating knowledge item", err)
	}
	return item, ""
}

// decodeKnowledgePayload decodes the JSON stored in pending_proposals.payload
// for type='knowledge', applying the same length caps as concept payloads.
func decodeKnowledgePayload(payload []byte) (proposal.KnowledgePayload, string) {
	var kp proposal.KnowledgePayload
	if err := json.Unmarshal(payload, &kp); err != nil {
		return proposal.KnowledgePayload{}, storeErrorText("decoding knowledge payload", err)
	}
	if kp.Title == "" {
		return proposal.KnowledgePayload{}, "knowledge payload missing title"
	}
	if len(kp.Title) > 512 {
		return proposal.KnowledgePayload{}, "knowledge title exceeds 512 bytes"
	}
	if len(kp.Content) > 65536 {
		return proposal.KnowledgePayload{}, "knowledge content exceeds 64 KB"
	}
	if len(kp.Tags) > 50 {
		return proposal.KnowledgePayload{}, "too many tags (max 50)"
	}
	for _, tag := range kp.Tags {
		if len(tag) > 100 {
			return proposal.KnowledgePayload{}, "individual tag exceeds 100 bytes"
		}
	}
	return kp, ""
}

// decisionMaterialiseLogParams converts the proposer payload (from
// internal/proposal/payload.go) into the decision.LogParams shape used by all
// three backends. Any payload-level validation (length caps, control-char
// strip) is the drafter's job — by the time the proposal is on the queue
// the user has reviewed it. Empty title still produces an error so the
// proposal stays pending instead of materialising garbage.
// actorSessionID identifies whose MCP session called confirm_proposal (the
// materialising call) — not the (unknown) origin of the auto-drafted
// proposal itself. Threaded in as a parameter rather than set post-decode by
// each of the 3 call sites so the returned decision.LogParams value stays
// self-contained (U15; also keeps this struct literal visible to the
// structural test in u15_actor_session_test.go).
func decodeDecisionParams(payload []byte, actorSessionID string) (decision.LogParams, string) {
	var p proposal.DecisionProposerPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return decision.LogParams{}, storeErrorText("decoding decision payload", err)
	}
	if p.Title == "" {
		return decision.LogParams{}, "decision payload missing title"
	}
	if len(p.Title) > 512 {
		return decision.LogParams{}, "decision title exceeds 512 bytes"
	}
	if len(p.Decision) > 65536 {
		return decision.LogParams{}, "decision text exceeds 64 KB"
	}
	if len(p.Rationale) > 65536 {
		return decision.LogParams{}, "decision rationale exceeds 64 KB"
	}
	if len(p.Alternatives) > 50 {
		return decision.LogParams{}, "too many alternatives (max 50)"
	}
	for _, a := range p.Alternatives {
		if len(a) > 100 {
			return decision.LogParams{}, "individual alternative exceeds 100 bytes"
		}
	}
	rationale := p.Rationale
	if len(p.Alternatives) > 0 {
		// Stash alternatives at the tail of rationale — the decisions table
		// has a free-form alternatives column but the model often produces
		// short-list strings; concatenating is lossless and keeps the
		// existing list_decisions UI unchanged.
		rationale += "\n\nAlternatives considered:"
		for _, a := range p.Alternatives {
			rationale += "\n- " + a
		}
	}
	return decision.LogParams{
		Title:     p.Title,
		Context:   fmt.Sprintf("auto-proposed by trigger_tool=%s session=%s", p.TriggerTool, p.SessionID),
		Decision:  p.Decision,
		Rationale: rationale,
		// A human accepting a proposal does NOT change its auto origin — the
		// decision was inferred by a TypeDecision materialiser, not confirmed
		// fresh by an operator (P3.0a Step 6).
		Source:         decision.SourceAuto,
		ActorSessionID: actorSessionID,
	}, ""
}

// decodeGoalParams centralises the goal-payload JSON decode + RFC3339 parse
// so the pg-tx and iface paths don't drift.
func decodeGoalParams(payload []byte) (gtd.CreateGoalParams, string) {
	var p goalPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return gtd.CreateGoalParams{}, storeErrorText("decoding goal payload", err)
	}
	// [F981-05] aligns with the seam-side accept_decode.go's DecodeGoalParams,
	// which already rejected an empty title; this mcp-side decoder did not.
	if p.Title == "" {
		return gtd.CreateGoalParams{}, "goal payload missing title"
	}
	if len(p.Title) > 512 {
		return gtd.CreateGoalParams{}, "goal title exceeds 512 bytes"
	}
	if len(p.Area) > 512 {
		return gtd.CreateGoalParams{}, "goal area exceeds 512 bytes"
	}
	if len(p.Description) > 65536 {
		return gtd.CreateGoalParams{}, "goal description exceeds 64 KB"
	}
	gp := gtd.CreateGoalParams{
		Title:       p.Title,
		Area:        p.Area,
		Description: p.Description,
	}
	if p.DueDate != "" {
		t, err := time.Parse(time.RFC3339, p.DueDate)
		if err != nil {
			return gtd.CreateGoalParams{}, storeErrorText("parsing due_date in payload", err)
		}
		gp.DueDate = &t
	}
	return gp, ""
}

func decodeProjectParams(payload []byte) (gtd.CreateProjectParams, string) {
	var p projectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return gtd.CreateProjectParams{}, storeErrorText("decoding project payload", err)
	}
	// [F981-05] aligns with the seam-side accept_decode.go's DecodeProjectParams,
	// which already rejected an empty title; this mcp-side decoder did not.
	if p.Title == "" {
		return gtd.CreateProjectParams{}, "project payload missing title"
	}
	if len(p.Name) > 512 {
		return gtd.CreateProjectParams{}, "project name exceeds 512 bytes"
	}
	if len(p.Title) > 512 {
		return gtd.CreateProjectParams{}, "project title exceeds 512 bytes"
	}
	if len(p.Area) > 512 {
		return gtd.CreateProjectParams{}, "project area exceeds 512 bytes"
	}
	if len(p.Description) > 65536 {
		return gtd.CreateProjectParams{}, "project description exceeds 64 KB"
	}
	// [F981-05] aligns with accept_decode.go's priority range check (projects.priority
	// has a CHECK (priority BETWEEN 1 AND 5)): 0 means "unset" and is allowed through,
	// matching gtd.CreateProjectParams' own zero-value-defaults-to-3 convention.
	if p.Priority != 0 && (p.Priority < 1 || p.Priority > 5) {
		return gtd.CreateProjectParams{}, "project priority must be 1-5"
	}
	pp := gtd.CreateProjectParams{
		Name:        p.Name,
		Title:       p.Title,
		Area:        p.Area,
		Description: p.Description,
		Priority:    p.Priority,
	}
	if p.GoalID != "" {
		gid, err := uuid.Parse(p.GoalID)
		if err != nil {
			return gtd.CreateProjectParams{}, storeErrorText("parsing goal_id in payload", err)
		}
		pp.GoalID = &gid
	}
	return pp, ""
}

func decodeConceptPayload(payload []byte) (conceptPayload, string) {
	var p conceptPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return conceptPayload{}, storeErrorText("decoding concept payload", err)
	}
	if len(p.Title) > 512 {
		return conceptPayload{}, "concept title exceeds 512 bytes"
	}
	if len(p.Content) > 65536 {
		return conceptPayload{}, "concept content exceeds 64 KB"
	}
	if len(p.Tags) > 50 {
		return conceptPayload{}, "too many tags (max 50)"
	}
	return p, ""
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

// decodeTaskProposalParams decodes a TypeTask payload into gtd.CreateTaskParams
// and runs the SAME validator (CheckVagueness + CheckKindFields) that
// handleAddTask runs at the MCP layer — closing the bypass identified by SA
// decision 42e0b783 for the confirm_proposal path.
//
// Returns:
//   - params:   ready-to-pass gtd.CreateTaskParams
//   - warnings: non-empty when description / kind fields trigger vagueness
//   - errMsg:   non-empty fatal error (malformed JSON, missing title, or
//     strict-mode rejection). When errMsg is non-empty params is zero-value
//     and warnings carries the validator output for callers that want to
//     surface the reason.
//
// Strict mode (WBT_STRICT_VAGUENESS=true) → warnings convert to errMsg so
// the per-backend materialiser aborts. Warn mode → warnings are returned
// alongside ok params; the caller embeds them in the response body.
func decodeTaskProposalParams(payload []byte, strict bool) (gtd.CreateTaskParams, []string, string) {
	var tp proposal.TaskPayload
	if err := json.Unmarshal(payload, &tp); err != nil {
		return gtd.CreateTaskParams{}, nil, storeErrorText("decoding task payload", err)
	}
	if tp.Title == "" {
		return gtd.CreateTaskParams{}, nil, "task payload missing title"
	}
	if len(tp.Title) > mcpTaskMaxTitle {
		return gtd.CreateTaskParams{}, nil, "task title exceeds 500 characters"
	}

	// ResolveTaskKind surfaces an invalid suggested_kind as a warning instead
	// of silently coercing it (GTD f457740e / [F0902-54]) — merged first so
	// strict mode fails on it like any other vagueness warning. This one
	// helper backs all three MCP backends (materializeTaskPg,
	// materializeTaskIface, and materializeTaskSQLite's pre-commit gate).
	kind, kindWarning := validator.ResolveTaskKind(tp.SuggestedKind)
	warnings := validator.CheckTaskInput(tp.Description, kind)
	if kindWarning != "" {
		warnings = append([]string{kindWarning}, warnings...)
	}
	if len(warnings) > 0 && strict {
		// [F173-08] Single construction point for all three MCP accept
		// backends' NewToolResultError(errMsg): materializeTaskPg (Pg),
		// materializeTaskIface (Iface), and materializeTaskSQLite's
		// pre-commit gate (SQLiteTx) all just propagate this string
		// upward unchanged, so neutralising it once here — before the
		// caller-supplied kind value (validator.ResolveTaskKind,
		// task_kind.go:57) can reach any of the three — covers all of them.
		// Same untrusted-content class as the "warnings" field sanitised in
		// neutralizeCreatedEntity's map[string]any case (F173-04) above.
		errMsg := fmt.Sprintf("vagueness check failed: %v", warnings)
		return gtd.CreateTaskParams{}, warnings, neutralizeBoundaryMarkers(errMsg)
	}

	return gtd.CreateTaskParams{
		Title:       tp.Title,
		Description: tp.Description,
		Kind:        kind,
	}, warnings, ""
}
