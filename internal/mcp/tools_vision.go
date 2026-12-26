package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/vision"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// MCP length caps for add_vision_item — mirror the HTTP boundary
// (internal/handler/vision_handler.go:45-66) exactly. The MCP path had no
// caps at all before this change (unbounded write), which is the reverse of
// the usual "MCP is stricter than HTTP" framing for this repo — LLM tool
// input is adversarial and must be bounded regardless of transport.
const (
	mcpVisionMaxTitleRunes      = 255
	mcpVisionMaxWhyBlockedRunes = 2000
)

// visionParentInitiativeMaxRunes / visionContextMDMaxRunes are read-time
// bounds for the two vision.VisionItem free-text fields that have no
// write-time cap of their own (unlike Title/WhyBlocked above) — U13.
// Generous read-time-only backstop
// against marker-stuffing, same rationale as decisionBodyMaxRunes
// (tools_decision.go).
//
// [F170-19] visionDependsOnMaxRunes bounds each DependsOn entry, sized like
// atomKeywordMaxRunes (tools_atom.go): the entries are meant to be task
// references, not prose.
const (
	visionParentInitiativeMaxRunes = mcpVisionMaxTitleRunes
	visionContextMDMaxRunes        = 20000
	visionDependsOnMaxRunes        = 200
)

// wrapUntrustedVisionItem returns a copy of v with every free-text field
// clipSafe'd (bounded + boundary-marker-neutralised) — U13. Mirrors
// wrapUntrustedTask/wrapUntrustedDecision's copy-not-mutate contract. nil
// in, nil out.
//
// Status, PromotedTaskID and the timestamp fields are left untouched — none
// is free text a caller/LLM authored; Status is vision.VisionStatus, a closed
// enum set only by add_vision_item's fixed initial value and
// promote_vision_to_task's fixed terminal value.
//
// [F170-19] DependsOn is NOT in that list any more. The sentence this
// replaces called it "(task IDs)" and grouped it with the genuinely-computed
// fields — but add_vision_item's depends_on argument is plain caller-supplied
// text that nothing validates as an ID, so the description was a claim about
// the write path that the write path never made true. Exactly the same
// mistake this comment block already records for RepoName under [F160-06],
// and found the same way: by the reflective field-coverage test, not by hand.
//
// [F160-06] RepoName is now clipped too — the doc comment this replaces
// listed it alongside the genuinely-computed fields above, but
// add_vision_item's "repo_name" argument is plain caller-supplied text with
// no write-time validation at all (unlike RepoName elsewhere in this
// package, e.g. db.Project's, which IS regex-gated); the claim that it
// carried no free text was wrong, caught by the reflective field-coverage
// test (u13_wrap_field_coverage_test.go), not noticed by hand.
func wrapUntrustedVisionItem(v *vision.VisionItem) *vision.VisionItem {
	if v == nil {
		return nil
	}
	out := *v
	out.Title = clipSafe(v.Title, mcpVisionMaxTitleRunes)
	out.WhyBlocked = clipSafe(v.WhyBlocked, mcpVisionMaxWhyBlockedRunes)
	out.ParentInitiative = clipSafe(v.ParentInitiative, visionParentInitiativeMaxRunes)
	out.ContextMD = clipSafe(v.ContextMD, visionContextMDMaxRunes)
	out.RepoName = clipSafe(v.RepoName, visionParentInitiativeMaxRunes)
	// [F1124-11] clipSafeSlice (tools_atom.go) already returns nil for nil
	// input, so this len()>0 guard is belt-and-braces (defensive, not
	// load-bearing): `"depends_on":null` stays null either way. Same note as
	// wrapUntrustedAtom (tools_atom.go) and wrapUntrustedConcept.
	if len(v.DependsOn) > 0 {
		out.DependsOn = clipSafeSlice(v.DependsOn, visionDependsOnMaxRunes)
	}
	return &out
}

// wrapUntrustedVisionItemSummary is wrapUntrustedVisionItem's sibling for
// vision.VisionItemSummary (the list_vision_items projection, which omits
// ContextMD entirely — see VisionItemSummary's doc comment). RepoName is
// clipped for the same [F160-06] reason as wrapUntrustedVisionItem's above,
// and DependsOn for the same [F170-19] reason: this projection reads the same
// stored slice, so protecting only one of the two would leave the gap open
// through whichever tool used the other.
func wrapUntrustedVisionItemSummary(v vision.VisionItemSummary) vision.VisionItemSummary {
	v.Title = clipSafe(v.Title, mcpVisionMaxTitleRunes)
	v.WhyBlocked = clipSafe(v.WhyBlocked, mcpVisionMaxWhyBlockedRunes)
	v.ParentInitiative = clipSafe(v.ParentInitiative, visionParentInitiativeMaxRunes)
	v.RepoName = clipSafe(v.RepoName, visionParentInitiativeMaxRunes)
	if len(v.DependsOn) > 0 {
		v.DependsOn = clipSafeSlice(v.DependsOn, visionDependsOnMaxRunes)
	}
	return v
}

// wrapUntrustedVisionItemSummaries maps wrapUntrustedVisionItemSummary over
// a slice, preserving order. list_vision_items already normalises nil to
// []vision.VisionItemSummary{} before calling this (list tools MUST return
// [] not null).
func wrapUntrustedVisionItemSummaries(items []vision.VisionItemSummary) []vision.VisionItemSummary {
	out := make([]vision.VisionItemSummary, len(items))
	for i, v := range items {
		out[i] = wrapUntrustedVisionItemSummary(v)
	}
	return out
}

func (s *Server) registerVisionTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"add_vision_item",
		mcp.WithDescription(
			"Records a future idea that cannot be acted on now. "+
				"CALL when user says: '未來想做', '之後再說', '現在還不能', "+
				"'等 X 完成才能做', '記一下以後', or anything that is conceptually "+
				"valuable but currently blocked by dependencies, resources, or timing.",
		),
		mcp.WithString("title", mcp.Description("Short descriptive title of the vision item"), mcp.Required()),
		mcp.WithString("why_blocked", mcp.Description("Why this cannot be acted on now — what is blocking it"), mcp.Required()),
		mcp.WithString("depends_on", mcp.Description("JSON array of task IDs or strings this item depends on (e.g. '[\"task-abc\"]')")),
		mcp.WithString("parent_initiative", mcp.Description("Name of the broader initiative or roadmap this belongs to")),
		mcp.WithString("context_md", mcp.Description("Optional markdown notes with additional context")),
		mcp.WithString("repo_name", mcp.Description("Repository or project slug this idea belongs to")),
	), s.handleAddVisionItem)

	ms.AddTool(mcp.NewTool(
		"list_vision_items",
		mcp.WithDescription("Lists vision items (future ideas). Returns summary view (no context_md) for brevity."),
		mcp.WithString("parent_initiative", mcp.Description("Filter by initiative/roadmap name")),
		mcp.WithString("status", mcp.Description(
			"Filter by status: open, discussing, maturing, promoted, dismissed. Default: all non-dismissed.",
		)),
	), s.handleListVisionItems)

	ms.AddTool(mcp.NewTool(
		"update_vision_item",
		mcp.WithDescription("Updates a vision item's status or context. Auto-sets last_discussed_at to NOW() if not provided."),
		mcp.WithString("id", mcp.Description("Vision item UUID"), mcp.Required()),
		mcp.WithString("status", mcp.Description("New status: open, discussing, maturing, promoted, dismissed")),
		mcp.WithString("context_md", mcp.Description(
			"Updated markdown context notes. REPLACES the stored value entirely — no "+
				"append/merge. Omitting this field (or passing an empty string) leaves "+
				"the stored value unchanged; there is no way to explicitly clear it via "+
				"this tool.",
		)),
		mcp.WithString("last_discussed_at", mcp.Description("Override discussion timestamp in RFC3339 format")),
	), s.handleUpdateVisionItem)

	ms.AddTool(mcp.NewTool(
		"promote_vision_to_task",
		mcp.WithDescription(
			"Promotes a vision item to a real GTD task. "+
				"Creates the GTD task, marks vision item status='promoted', "+
				"and links vision item to the new task via promoted_task_id.",
		),
		mcp.WithString("id", mcp.Description("Vision item UUID to promote"), mcp.Required()),
		mcp.WithString("title", mcp.Description("GTD task title (defaults to vision item title if omitted)")),
		mcp.WithString("description", mcp.Description("GTD task description")),
		mcp.WithNumber("priority", mcp.Description("GTD task priority 1-5 (lower is higher). Default: 3.")),
		mcp.WithString("due_date", mcp.Description("Optional due date for the promoted task in RFC3339 format (e.g. 2026-05-31T00:00:00Z)")),
	), s.handlePromoteVisionToTask)
}

func (s *Server) handleAddVisionItem(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	title := stringArg(args, "title")
	whyBlocked := stringArg(args, "why_blocked")
	if title == "" {
		return mcp.NewToolResultError("title is required"), nil
	}
	if len([]rune(title)) > mcpVisionMaxTitleRunes {
		return mcp.NewToolResultError("title exceeds 255 characters"), nil
	}
	if whyBlocked == "" {
		return mcp.NewToolResultError("why_blocked is required"), nil
	}
	if len([]rune(whyBlocked)) > mcpVisionMaxWhyBlockedRunes {
		return mcp.NewToolResultError("why_blocked exceeds 2000 characters"), nil
	}

	// Vagueness check on title and why_blocked (warn-only, matching the HTTP
	// twin — vision items are intentionally forward-looking and not subject
	// to strict-mode rejection). No HTTP headers are available over MCP, so
	// warnings ride along in the result body instead.
	var allWarnings []string
	allWarnings = append(allWarnings, validator.CheckVagueness("title", title, "general")...)
	allWarnings = append(allWarnings, validator.CheckVagueness("why_blocked", whyBlocked, "general")...)

	var dependsOn []string
	if raw := stringArg(args, "depends_on"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &dependsOn); err != nil {
			return inputErrorResult("depends_on must be a valid JSON array", err), nil
		}
	}

	if errResult := repoNameArgError(stringArg(args, "repo_name")); errResult != nil {
		return errResult, nil
	}
	p := vision.AddVisionParams{
		Title:            title,
		WhyBlocked:       whyBlocked,
		DependsOn:        dependsOn,
		ParentInitiative: stringArg(args, "parent_initiative"),
		ContextMD:        stringArg(args, "context_md"),
		RepoName:         stringArg(args, "repo_name"),
	}
	// Scope to workspace if available.
	if wsID := s.workspaceUUID(); wsID != nil {
		p.WorkspaceID = wsID
	}

	item, err := s.vision.Add(ctx, p)
	if err != nil {
		return storeErrorResult("adding vision item", err), nil
	}
	safeItem := wrapUntrustedVisionItem(item)
	// [F1124-14] One response shape for both branches: {"item":…,"warnings":[…]}.
	// warnings is `[]`, never null, when there is nothing to report.
	// [F1124-13] The value still goes through warningsForWire.
	// Two call sites are kept on purpose: the stored-data reader inventory
	// (u13_stored_data_inventory_test.go) counts jsonText call sites per file.
	if len(allWarnings) > 0 {
		return jsonText(visionAddBody(safeItem, allWarnings))
	}
	return jsonText(visionAddBody(safeItem, nil))
}

// visionAddBody builds the single add_vision_item response shape. [F1124-14]
// warnings marshals as `[]` (never null) when empty; [F1124-13] the only
// warnings exit in this file, always through warningsForWire.
func visionAddBody(item *vision.VisionItem, warnings []string) map[string]any {
	return map[string]any{"item": item, "warnings": nonNilStrings(warningsForWire(warnings))}
}

// nonNilStrings turns a nil slice into an empty one so it marshals as `[]`.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) handleListVisionItems(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	filter := vision.ListVisionFilter{
		ParentInitiative: stringArg(args, "parent_initiative"),
	}
	if raw := stringArg(args, "status"); raw != "" {
		s := vision.VisionStatus(raw)
		switch s {
		case vision.VisionStatusOpen, vision.VisionStatusDiscussing,
			vision.VisionStatusMaturing, vision.VisionStatusPromoted,
			vision.VisionStatusDismissed:
		default:
			return mcp.NewToolResultError("status must be one of: open, discussing, maturing, promoted, dismissed"), nil
		}
		filter.Status = s
	}

	items, err := s.vision.List(ctx, filter)
	if err != nil {
		return storeErrorResult("listing vision items", err), nil
	}
	if items == nil {
		items = []vision.VisionItemSummary{}
	}
	return jsonText(wrapUntrustedVisionItemSummaries(items))
}

func (s *Server) handleUpdateVisionItem(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	id, errResult := requireUUIDArg(args, "id", "invalid id UUID")
	if errResult != nil {
		return errResult, nil
	}

	p := vision.UpdateVisionParams{}

	if raw := stringArg(args, "status"); raw != "" {
		st := vision.VisionStatus(raw)
		switch st {
		case vision.VisionStatusOpen, vision.VisionStatusDiscussing,
			vision.VisionStatusMaturing, vision.VisionStatusPromoted,
			vision.VisionStatusDismissed:
		default:
			return mcp.NewToolResultError("status must be one of: open, discussing, maturing, promoted, dismissed"), nil
		}
		p.Status = &st
	}

	if raw := stringArg(args, "context_md"); raw != "" {
		v := raw
		p.ContextMD = &v
	}

	if raw := stringArg(args, "last_discussed_at"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return mcp.NewToolResultError("invalid last_discussed_at: must be RFC3339"), nil
		}
		p.LastDiscussedAt = &t
	}

	item, err := s.vision.Update(ctx, id, p)
	if errors.Is(err, vision.ErrNotFound) {
		return mcp.NewToolResultError("vision item not found"), nil
	}
	if err != nil {
		return storeErrorResult("updating vision item", err), nil
	}
	return jsonText(ackVision(wrapUntrustedVisionItem(item)))
}

func (s *Server) handlePromoteVisionToTask(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	visionID, errResult := requireUUIDArg(args, "id", "invalid id UUID")
	if errResult != nil {
		return errResult, nil
	}
	// Parsed before the item is read, so a bad value touches no store.
	priority, errResult := optionalIntArg(args, "priority") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}

	// Load vision item to get default title.
	visionItem, err := s.vision.GetByID(ctx, visionID)
	if errors.Is(err, vision.ErrNotFound) {
		return mcp.NewToolResultError("vision item not found"), nil
	}
	if err != nil {
		return storeErrorResult("loading vision item", err), nil
	}

	// Determine GTD task title.
	title := stringArg(args, "title")
	if title == "" {
		title = visionItem.Title
	}

	// Create GTD task, linking back to the vision item (migration 000050).
	if priority == 0 {
		priority = 3
	}
	taskParams := gtd.CreateTaskParams{
		Title:        title,
		Description:  stringArg(args, "description"),
		Priority:     priority,
		VisionItemID: &visionID,
	}
	if rawDue := stringArg(args, "due_date"); rawDue != "" {
		t, parseErr := time.Parse(time.RFC3339, rawDue)
		if parseErr != nil {
			return mcp.NewToolResultError("invalid due_date: must be RFC3339 (e.g. 2026-05-31T00:00:00Z)"), nil
		}
		taskParams.DueDate = &t
	}
	task, err := s.gtd.CreateTask(ctx, taskParams)
	if err != nil {
		return storeErrorResult("creating GTD task", err), nil
	}

	// Mark vision item as promoted.
	taskID := task.ID
	promoted, err := s.vision.Promote(ctx, visionID, vision.PromoteParams{PromotedTaskID: taskID})
	if errors.Is(err, vision.ErrNotFound) {
		return mcp.NewToolResultError("vision item not found after task creation"), nil
	}
	if err != nil {
		return storeErrorResult("promoting vision item", err), nil
	}

	return jsonText(map[string]any{
		"task":        wrapUntrustedTask(task),
		"vision_item": wrapUntrustedVisionItem(promoted),
	})
}
