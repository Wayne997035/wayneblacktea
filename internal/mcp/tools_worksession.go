package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// validWorkSessionSources is the allowlist for the source field.
// "other" is included as a fallback for callers that cannot determine the exact trigger.
var validWorkSessionSources = map[string]bool{
	"manual":       true,
	"confirm_plan": true,
	"hook":         true,
	"other":        true,
}

// maxWorkSessionListLimit mirrors outcome's maxOutcomeLimit — the hard cap
// applied by list_recent_work_sessions regardless of what the caller requests.
// worksession.StoreIface.ListRecent enforces the same cap independently
// (defence in depth), so this constant only governs the MCP-layer default.
const maxWorkSessionListLimit = worksession.MaxListRecentLimit

// maxVerificationCommandLen / maxVerificationOutputExcerptLen are server-side
// length guards for finish_work. mcp.MaxLength() on the tool schema is
// client-side advisory only and is not enforced by the mcp-go server runtime
// (see existing title/goal/summary guards below). branch_name's own limit
// (start_work) is validator.MaxBranchNameLen — the single shared rune-counted
// cap enforced by parseOptionalBranchName below, not a standalone constant
// here (sprint 8-7 gap E).
const (
	maxVerificationCommandLen       = 500
	maxVerificationOutputExcerptLen = 2000
)

// maxEvidenceItems caps the number of items accepted per finish_work's
// evidence array (resource guard against an LLM-emitted unbounded array).
// Mirrors maxRelatedRuleIDs
// (internal/mcp/tools_outcome.go) in spirit; evidence rows carry heavier text
// payloads (up to maxVerificationOutputExcerptLen each) so the cap is smaller
// than task_ids/completed_task_ids' 50.
const maxEvidenceItems = 20

// maxEvidenceArtifactLen is the server-side length guard for each evidence
// item's artifact field (PR URL or similar reference) — matches
// maxVerificationCommandLen in spirit (short single-line reference).
const maxEvidenceArtifactLen = 500

// maxEvidenceJSONLen is the outer mcp.MaxLength() hint for the evidence JSON
// array string (client-side advisory only, matching the existing pattern —
// real enforcement is parseFinishWorkEvidence's per-item + array-length
// checks below). Sized for maxEvidenceItems items each carrying up to
// maxVerificationOutputExcerptLen + maxVerificationCommandLen +
// maxEvidenceArtifactLen chars plus JSON overhead.
const maxEvidenceJSONLen = 65536

func (s *Server) registerWorkSessionTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"start_work",
		mcp.WithDescription(
			"Start a new work session for a repository. "+
				"Call this when beginning focused work on a repo that doesn't already have an active session. "+
				"Links the supplied task_ids as primary tasks and sets current_task_id to the first one.",
		),
		mcp.WithString("repo_name", mcp.Description("Repository name (required)"), mcp.Required()),
		mcp.WithString("title", mcp.Description("Short title for this work session (required)"), mcp.Required()),
		mcp.WithString("goal", mcp.Description("One-paragraph goal for this session (required)"), mcp.Required()),
		mcp.WithString("task_ids",
			mcp.Description(`JSON array of task UUIDs to link as primary (e.g. ["uuid1","uuid2"]) — max 50`),
			mcp.MaxLength(8192)),
		mcp.WithString("project_id", mcp.Description("Project UUID (optional)")),
		mcp.WithString("source", mcp.Description("Source trigger: 'manual', 'confirm_plan', 'hook', or 'other'. Defaults to 'manual'.")),
		mcp.WithString("branch_name",
			mcp.Description("Git branch this session is working on (optional)"),
			mcp.MaxLength(validator.MaxBranchNameLen)),
		mcp.WithString("assignee", mcp.Description(
			"Canonical actor initiating this session (one of: claude, codex, human — or a recognized alias). "+
				"Stamped onto any linked task_id that currently has no assignee when it flips to in_progress. "+
				"Optional, but a linked task_id with neither an existing assignee nor this value stays pending "+
				"instead of flipping (P6.8 assignee gate).",
		)),
	), s.handleStartWork)

	ms.AddTool(mcp.NewTool(
		"get_active_work",
		mcp.WithDescription(
			"Get the current in_progress work session for a repository. "+
				"Returns {active:false} when no session exists. "+
				"Check implementation_allowed before editing code.",
		),
		mcp.WithString("repo_name", mcp.Description("Repository name (required)"), mcp.Required()),
	), s.handleGetActiveWork)

	ms.AddTool(mcp.NewTool(
		"checkpoint_work",
		mcp.WithDescription(
			"Save progress on the current work session without ending it. "+
				"Sets status=checkpointed and records last_checkpoint_at. "+
				"Use when taking a break or switching context temporarily.",
		),
		mcp.WithString("session_id", mcp.Description("Work session UUID (required)"), mcp.Required()),
		mcp.WithString("summary", mcp.Description("What was accomplished since last checkpoint (required)"), mcp.Required()),
	), s.handleCheckpointWork)

	ms.AddTool(mcp.NewTool(
		"finish_work",
		mcp.WithDescription(
			"Close the current work session as completed. "+
				"Sets status=completed, records completed_at and final_summary. "+
				"Always call this when work on a session is done, even if tasks remain. "+
				"Optionally attach an evidence chain (command output, PR/CI links, Railway "+
				"deploy logs, manual notes) via the evidence parameter — get_work_session_trace "+
				"reads these rows back to reconstruct what was actually verified.",
		),
		mcp.WithString("session_id", mcp.Description("Work session UUID (required)"), mcp.Required()),
		mcp.WithString("summary", mcp.Description("Final summary of what was accomplished (required)"), mcp.Required()),
		mcp.WithString("completed_task_ids", mcp.Description(
			"JSON array of task UUIDs completed. Omitting this (or sending []) completes NONE of the "+
				"tasks linked to this session by default — set complete_all_linked_tasks=true to mark every "+
				"linked task completed instead of enumerating IDs.",
		)),
		mcp.WithBoolean("complete_all_linked_tasks", mcp.Description(
			"When completed_task_ids is omitted or empty, set true to mark every task linked to this "+
				"session as completed. Defaults to false (omitting completed_task_ids completes none). "+
				"Ignored when completed_task_ids is non-empty.",
		)),
		mcp.WithString("deferred_task_ids", mcp.Description(`JSON array of task UUIDs deferred to next session`)),
		mcp.WithString("artifact", mcp.Description("PR URL or artifact reference (optional)")),
		mcp.WithString("new_decisions", mcp.Description(`JSON array of decision titles to log`)),
		mcp.WithString("verification_status",
			mcp.Description("How this session's work was verified: not_run | passed | failed | unknown")),
		mcp.WithString("verification_command",
			mcp.Description("Command used to verify the work (e.g. 'cd build && task check')"),
			mcp.MaxLength(maxVerificationCommandLen)),
		mcp.WithString("verification_output_excerpt",
			mcp.Description("Excerpt of the verification command's output (redacted + capped at 2000 chars server-side)"),
			mcp.MaxLength(maxVerificationOutputExcerptLen)),
		mcp.WithString("final_result",
			mcp.Description("Terminal result of this session: success | failure | partial | unknown | regressed")),
		mcp.WithString("evidence",
			mcp.Description(fmt.Sprintf(
				`JSON array of evidence items to attach (max %d), e.g. `+
					`[{"evidence_type":"command","status":"passed","command":"cd build && task check","output_excerpt":"0 issues"},`+
					`{"evidence_type":"pr","status":"passed","artifact":"https://github.com/org/repo/pull/1"}]. `+
					`Each item: evidence_type (required) one of command|pr|ci|railway|manual_note; `+
					`status (required) one of passed|failed|unknown; `+
					`command/artifact (optional, single-line, max %d/%d chars); `+
					`output_excerpt (optional, max %d chars, redacted + capped server-side).`,
				maxEvidenceItems, maxVerificationCommandLen, maxEvidenceArtifactLen, maxVerificationOutputExcerptLen,
			)),
			mcp.MaxLength(maxEvidenceJSONLen)),
	), s.handleFinishWork)

	ms.AddTool(mcp.NewTool(
		"list_recent_work_sessions",
		mcp.WithDescription(
			"List recent work sessions ordered by created_at DESC. "+
				"Optionally filter by repo_name. Returns lightweight summaries — "+
				"call get_work_session_trace for full evidence detail on one session.",
		),
		mcp.WithString("repo_name", mcp.Description("Optional: filter to this repository")),
		mcp.WithNumber("limit",
			mcp.Description(fmt.Sprintf("Max results (default 20, max %d)", maxWorkSessionListLimit))),
	), s.handleListRecentWorkSessions)

	ms.AddTool(mcp.NewTool(
		"get_work_session_trace",
		mcp.WithDescription(
			"Get a work session plus its full evidence chain (command output, PR/CI links, "+
				"manual notes recorded at finish_work). Use to reconstruct what was actually "+
				"verified for a session.",
		),
		mcp.WithString("session_id", mcp.Description("Work session UUID (required)"), mcp.Required()),
	), s.handleGetWorkSessionTrace)
}

// ---- handleStartWork ----

// parseOptionalUUID parses an optional UUID field from args. Returns (nil, nil)
// when the field is absent, and (nil, errResult) when the value is present but invalid.
func parseOptionalUUID(args map[string]any, field string) (*uuid.UUID, *mcp.CallToolResult) {
	raw := stringArg(args, field)
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, inputErrorResultf(err, "invalid %s UUID", field)
	}
	return &id, nil
}

// parseTaskIDsFromField parses a JSON UUID array from the named field (max 50
// elements). Returns (nil, nil) when the field is absent or empty.
func parseTaskIDsFromField(args map[string]any, field string) ([]uuid.UUID, *mcp.CallToolResult) {
	raw := stringArg(args, field)
	if raw == "" {
		return nil, nil
	}
	var rawIDs []string
	if err := json.Unmarshal([]byte(raw), &rawIDs); err != nil {
		return nil, inputErrorResultf(err, "invalid %s JSON", field)
	}
	if len(rawIDs) > 50 {
		return nil, mcp.NewToolResultError(fmt.Sprintf("%s exceeds limit: got %d, max 50", field, len(rawIDs)))
	}
	ids := make([]uuid.UUID, 0, len(rawIDs))
	for _, rawID := range rawIDs {
		id, err := uuid.Parse(rawID)
		if err != nil {
			return nil, inputErrorResultf(err, "invalid UUID in %s %q", field, rawID)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// parseTaskIDs parses the task_ids JSON array (max 50 elements) from args.
// Returns (nil, errResult) on validation error.
func parseTaskIDs(args map[string]any) ([]uuid.UUID, *mcp.CallToolResult) {
	return parseTaskIDsFromField(args, "task_ids")
}

// parseOptionalBranchName extracts and validates the optional branch_name
// field from start_work's arguments. Returns (nil, nil) when the field is
// absent. Delegates to validator.ValidateBranchName — the same 255-rune,
// control-character-rejecting implementation add_task/update_task
// (tools_gtd.go) and the HTTP path (gtd_handler.go) already share — instead
// of a standalone byte-length check, so start_work's branch_name is no
// longer the one writer sprint 8-7 gap E left un-migrated (a byte cap here
// rejected CJK branch names the rune-counted writers accepted, leaving the
// same branch unrecordable via start_work while add_task took it fine).
func parseOptionalBranchName(args map[string]any) (*string, *mcp.CallToolResult) {
	branchName := stringArg(args, "branch_name")
	if branchName == "" {
		return nil, nil
	}
	if msg := validator.ValidateBranchName(branchName); msg != "" {
		return nil, mcp.NewToolResultError(msg)
	}
	return &branchName, nil
}

// assembleStartWorkContext calls the context assembler immediately after a
// session is created so the caller gets a compact brief without a second
// round-trip. Non-fatal: a failed/unconfigured assembler must never fail
// start_work — the session is already committed by the time this runs.
// context_pack_id stays NULL always: Phase 2 does not persist Packs yet
// (contextpack.Request.Persist is not wired here), so there is nothing to
// link the column to.
func (s *Server) assembleStartWorkContext(
	ctx context.Context, sessionID uuid.UUID, goal, repoName string, taskIDs []uuid.UUID,
) *contextpack.Pack {
	if s.contextAssembler == nil {
		return nil
	}
	var taskIDPtr *uuid.UUID
	if len(taskIDs) > 0 {
		taskIDPtr = &taskIDs[0]
	}
	pack, err := s.contextAssembler.Assemble(ctx, contextpack.Request{
		Objective: goal,
		RepoName:  repoName,
		TaskID:    taskIDPtr,
	})
	if err != nil {
		slog.Warn("start_work: assemble_context failed (non-fatal)", "session_id", sessionID, "err", err)
		return nil
	}
	return pack
}

// startWorkArgs holds handleStartWork's validated required fields.
type startWorkArgs struct {
	repoName string
	title    string
	goal     string
	source   string
}

// validateStartWorkArgs applies handleStartWork's required-field, length,
// and source guards. Extracted only to bring handleStartWork's cyclomatic
// complexity back under the gocyclo threshold — the checks and their error
// messages are unchanged, just relocated.
func validateStartWorkArgs(args map[string]any) (startWorkArgs, *mcp.CallToolResult) {
	repoName := stringArg(args, "repo_name")
	title := stringArg(args, "title")
	goal := stringArg(args, "goal")
	if repoName == "" || title == "" || goal == "" {
		return startWorkArgs{}, mcp.NewToolResultError("repo_name, title, and goal are required")
	}
	if errResult := repoNameArgError(repoName); errResult != nil {
		return startWorkArgs{}, errResult
	}

	// Server-side length guards: mcp.MaxLength() is client-side advisory only
	// and is not enforced by the mcp-go server runtime.
	// [F1126-13] len() counts bytes, so the limits and messages are in bytes;
	// a CJK character is 3 bytes in UTF-8. The schema declares no maxLength,
	// which would count characters (decision ac0bcbda, same as summary).
	if len(title) > 200 {
		return startWorkArgs{}, mcp.NewToolResultError(fmt.Sprintf(
			"title exceeds 200-byte limit (got %d bytes; about 66 CJK chars max)", len(title)))
	}
	if len(goal) > 2000 {
		return startWorkArgs{}, mcp.NewToolResultError(fmt.Sprintf(
			"goal exceeds 2000-byte limit (got %d bytes; about 666 CJK chars max)", len(goal)))
	}

	source := stringArg(args, "source")
	if source == "" {
		source = "manual"
	}
	if !validWorkSessionSources[source] {
		return startWorkArgs{}, mcp.NewToolResultError(
			fmt.Sprintf("invalid source %q: must be one of manual, confirm_plan, hook, other", source),
		)
	}
	return startWorkArgs{repoName: repoName, title: title, goal: goal, source: source}, nil
}

func (s *Server) handleStartWork(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()

	swArgs, errResult := validateStartWorkArgs(args)
	if errResult != nil {
		return errResult, nil
	}

	projectID, errRes := parseOptionalUUID(args, "project_id")
	if errRes != nil {
		return errRes, nil
	}

	taskIDs, errRes := parseTaskIDs(args)
	if errRes != nil {
		return errRes, nil
	}

	branchNamePtr, errRes := parseOptionalBranchName(args)
	if errRes != nil {
		return errRes, nil
	}

	// P6.8: assignee is optional but, when present, MUST resolve through
	// gtd.NormalizeActor's whitelist (LLM tool input is adversarial).
	// resolveAssigneeArg is the same helper
	// add_task/update_task already use (internal/mcp/tools_gtd.go).
	assignee, assigneeErrMsg := resolveAssigneeArg(args)
	if assigneeErrMsg != "" {
		return mcp.NewToolResultError(assigneeErrMsg), nil
	}

	sess, err := s.workSession.Create(ctx, worksession.CreateParams{
		WorkspaceID: s.workspaceUUIDVal(),
		RepoName:    swArgs.repoName,
		ProjectID:   projectID,
		Title:       swArgs.title,
		Goal:        swArgs.goal,
		Source:      swArgs.source,
		TaskIDs:     taskIDs,
		BranchName:  branchNamePtr,
		Assignee:    assignee,
	})
	if err != nil {
		if errors.Is(err, worksession.ErrAlreadyActive) {
			return mcp.NewToolResultError(
				"another session is already in_progress for this repo — call finish_work or get_active_work first",
			), nil
		}
		return storeErrorResult("start_work failed", err), nil
	}

	slog.Info("start_work", "session_id", sess.ID, "workspace_id", s.workspaceUUIDVal(), "repo_name", swArgs.repoName)

	pack := s.assembleStartWorkContext(ctx, sess.ID, swArgs.goal, swArgs.repoName, taskIDs)

	// U13 Phase B (tools_worksession.go:365): title/goal/repo_name are this
	// same call's own just-supplied arguments (same-turn echo, exempt — see
	// wrapUntrustedContextPack's doc comment); context_pack is NOT exempt —
	// it aggregates other sessions'/domains' stored text via
	// contextpack.Assemble.
	return jsonText(map[string]any{
		"session_id":   sess.ID,
		"status":       sess.Status,
		"title":        sess.Title,
		"goal":         sess.Goal,
		"repo_name":    sess.RepoName,
		"started_at":   sess.StartedAt,
		"linked_tasks": len(taskIDs),
		"context_pack": wrapUntrustedContextPack(pack),
	})
}

// ---- handleGetActiveWork ----

func (s *Server) handleGetActiveWork(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()
	repoName := stringArg(args, "repo_name")
	if repoName == "" {
		return mcp.NewToolResultError("repo_name is required"), nil
	}

	wsID := s.workspaceUUIDVal()
	result, err := s.workSession.GetActive(ctx, wsID, repoName)
	if err != nil {
		return storeErrorResult("get_active_work failed", err), nil
	}
	// U13: result.Session is read back from
	// a session that may have been started by an earlier, possibly
	// untrusted, call — unlike start_work's own response below (which only
	// ever echoes what THIS call just wrote), so it needs the same
	// treatment get_work_session_trace already applies to the same
	// *worksession.Session type. LastCheckpoint is the free-text summary
	// argument checkpoint_work persists (5000 bytes, no boundary-marker
	// screening at write time) — neutralizePtr (boundary_markers.go) is the
	// shared helper for exactly this "optional *string, nil-safe" shape.
	if result != nil {
		result.Session = wrapUntrustedVerificationOutputExcerpt(result.Session)
		result.Session = wrapUntrustedFinalSummary(result.Session)
		result.Session = neutralizeSessionMetadataFields(result.Session)
		if result.LastCheckpoint != nil {
			neutralized := neutralizePtr(result.LastCheckpoint)
			result.LastCheckpoint = &neutralized
		}
	}
	return jsonText(result)
}

// ---- handleCheckpointWork ----

func (s *Server) handleCheckpointWork(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()

	rawSessID := stringArg(args, "session_id")
	summary := stringArg(args, "summary")
	if rawSessID == "" || summary == "" {
		return mcp.NewToolResultError("session_id and summary are required"), nil
	}

	// Server-side length guard: mcp.MaxLength() is client-side advisory only.
	if len(summary) > 5000 {
		// [F1126-06] bytes, not characters; same wording as validator.CheckField.
		return mcp.NewToolResultError(validator.ByteLimitMessage("summary", len(summary))), nil
	}

	sessID, err := uuid.Parse(rawSessID)
	if err != nil {
		return mcp.NewToolResultError("invalid session_id UUID"), nil
	}

	slog.Info("checkpoint_work", "session_id", sessID, "workspace_id", s.workspaceUUIDVal())
	sess, err := s.workSession.Checkpoint(ctx, worksession.CheckpointParams{
		SessionID: sessID,
		Summary:   summary,
	})
	if err != nil {
		if errors.Is(err, worksession.ErrNotFound) {
			return mcp.NewToolResultError("session not found or not in checkpointable state"), nil
		}
		return storeErrorResult("checkpoint_work failed", err), nil
	}

	return jsonText(map[string]any{
		"session_id":    sess.ID,
		"status":        sess.Status,
		"checkpoint_at": sess.LastCheckpointAt,
	})
}

// ---- handleFinishWork ----

// finishWorkEvidenceParams holds the optional P2.3 evidence-chain fields
// parsed and validated from finish_work's arguments.
type finishWorkEvidenceParams struct {
	verificationStatus        *string
	verificationCommand       *string
	verificationOutputExcerpt *string
	finalResult               *string
}

// parseFinishWorkEvidenceParams validates the optional evidence-chain fields
// on finish_work. Enum values are checked against worksession's allowed sets
// so invalid input returns a tool error instead of a raw DB CHECK-constraint
// violation (never delegate validation solely to the DB constraint — bad
// UX and silent acceptance of combinations the constraint can't catch).
// Length limits are enforced here because
// mcp.MaxLength() on the tool schema is client-side advisory only.
func parseFinishWorkEvidenceParams(args map[string]any) (finishWorkEvidenceParams, *mcp.CallToolResult) {
	var p finishWorkEvidenceParams

	if v := stringArg(args, "verification_status"); v != "" {
		if !worksession.AllowedVerificationStatuses[v] {
			return p, mcp.NewToolResultError(fmt.Sprintf(
				"invalid verification_status %q: must be one of not_run, passed, failed, unknown", v,
			))
		}
		p.verificationStatus = &v
	}
	if v := stringArg(args, "verification_command"); v != "" {
		if len(v) > maxVerificationCommandLen {
			return p, mcp.NewToolResultError(
				fmt.Sprintf("verification_command exceeds %d character limit", maxVerificationCommandLen),
			)
		}
		p.verificationCommand = &v
	}
	if v := stringArg(args, "verification_output_excerpt"); v != "" {
		if len(v) > maxVerificationOutputExcerptLen {
			return p, mcp.NewToolResultError(
				fmt.Sprintf("verification_output_excerpt exceeds %d character limit", maxVerificationOutputExcerptLen),
			)
		}
		p.verificationOutputExcerpt = &v
	}
	if v := stringArg(args, "final_result"); v != "" {
		if !worksession.AllowedFinalResults[v] {
			return p, mcp.NewToolResultError(fmt.Sprintf(
				"invalid final_result %q: must be one of success, failure, partial, unknown, regressed", v,
			))
		}
		p.finalResult = &v
	}
	return p, nil
}

// finishWorkEvidenceItem is the wire shape of one element of finish_work's
// evidence JSON array.
type finishWorkEvidenceItem struct {
	EvidenceType  string  `json:"evidence_type"`
	Status        string  `json:"status"`
	Command       *string `json:"command,omitempty"`
	Artifact      *string `json:"artifact,omitempty"`
	OutputExcerpt *string `json:"output_excerpt,omitempty"`
}

// parseFinishWorkEvidence parses and validates the optional evidence JSON
// array on finish_work (wbt-2.0 P2 review F1 — the schema previously had no
// input path for evidence rows even though the store layer supported them
// end to end). Each item's evidence_type/status are checked against
// worksession's allowed sets, mirroring the DB CHECK constraints (never
// delegate validation solely to the DB constraint: a raw `pq: violates
// check constraint` is unhelpful and,
// since AddEvidence's insertion inside Finish is intentionally best-effort/
// non-fatal, a constraint violation there would silently drop the evidence
// row instead of surfacing an error to the caller).
//
// command/artifact are single-line reference fields validated with
// worksession.CheckControlChars (LLM tool input is adversarial; a
// prompt-injected agent must not be able to smuggle
// a second shell instruction via an embedded newline) and length-capped.
// output_excerpt is length-capped here too (defence in depth) but is
// intentionally NOT CheckControlChars'd — it holds multi-line command output
// and is unconditionally redacted + capped again in the store layer
// (worksession.RedactAndCapOutputExcerpt), matching how
// verification_output_excerpt is already treated a few lines above.
func parseFinishWorkEvidence(args map[string]any) ([]worksession.EvidenceInput, *mcp.CallToolResult) {
	raw := stringArg(args, "evidence")
	if raw == "" {
		return nil, nil
	}
	var items []finishWorkEvidenceItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, inputErrorResult("invalid evidence JSON", err)
	}
	if len(items) > maxEvidenceItems {
		return nil, mcp.NewToolResultError(
			fmt.Sprintf("evidence exceeds limit: got %d, max %d", len(items), maxEvidenceItems),
		)
	}

	out := make([]worksession.EvidenceInput, 0, len(items))
	for i, item := range items {
		if !worksession.AllowedEvidenceTypes[item.EvidenceType] {
			return nil, mcp.NewToolResultError(fmt.Sprintf(
				"evidence[%d]: invalid evidence_type %q: must be one of command, pr, ci, railway, manual_note", i, item.EvidenceType,
			))
		}
		if !worksession.AllowedEvidenceStatuses[item.Status] {
			return nil, mcp.NewToolResultError(fmt.Sprintf(
				"evidence[%d]: invalid status %q: must be one of passed, failed, unknown", i, item.Status,
			))
		}
		if item.Command != nil {
			if len(*item.Command) > maxVerificationCommandLen {
				return nil, mcp.NewToolResultError(fmt.Sprintf(
					"evidence[%d]: command exceeds %d character limit", i, maxVerificationCommandLen,
				))
			}
			if reason := worksession.CheckControlChars("command", *item.Command); reason != "" {
				return nil, mcp.NewToolResultError(fmt.Sprintf("evidence[%d]: %s", i, reason))
			}
		}
		if item.Artifact != nil {
			if len(*item.Artifact) > maxEvidenceArtifactLen {
				return nil, mcp.NewToolResultError(fmt.Sprintf(
					"evidence[%d]: artifact exceeds %d character limit", i, maxEvidenceArtifactLen,
				))
			}
			if reason := worksession.CheckControlChars("artifact", *item.Artifact); reason != "" {
				return nil, mcp.NewToolResultError(fmt.Sprintf("evidence[%d]: %s", i, reason))
			}
		}
		if item.OutputExcerpt != nil && len(*item.OutputExcerpt) > maxVerificationOutputExcerptLen {
			return nil, mcp.NewToolResultError(fmt.Sprintf(
				"evidence[%d]: output_excerpt exceeds %d character limit", i, maxVerificationOutputExcerptLen,
			))
		}
		out = append(out, worksession.EvidenceInput{
			EvidenceType:  item.EvidenceType,
			Status:        item.Status,
			Command:       item.Command,
			Artifact:      item.Artifact,
			OutputExcerpt: item.OutputExcerpt,
		})
	}
	return out, nil
}

// neutralizeProvenanceMap returns a copy of prov with EVERY key and EVERY
// value boundary-marker-neutralised. nil in, nil out (an empty map and a
// missing map are different things on the wire and both are meaningful to a
// reader).
//
// [F170-09] Key-side neutralisation is not theatre-for-symmetry: encoding/json
// emits a map key verbatim into the response text, so a forged marker sitting
// in a KEY escapes exactly as well as one in a value. Today every key
// contextpack writes is a server literal (retrieval.go's itemFromX helpers use
// "source_table"/"recent"/"repo_name"/"task_id"/"project_id"/"files"/
// "success_count"/"confidence"/"result" and nothing else), so this half is
// defence in depth against a future itemFromX that derives a key from stored
// text — the same judgement wrapUntrustedArchSnapshot's FileMap loop
// (tools_arch.go) already made, and this is deliberately the same shape so the
// two cannot drift into two different answers for the same problem.
//
// Values are neutralised, NOT clipped, for the same reason FileMap's are:
// clipping a key can collapse two distinct keys into one and silently drop an
// entry, and the values here are short by construction (UUID strings, a repo
// name, a joined file list already bounded at write time). Bounding the whole
// response is the payload-cap layer's job, not this function's.
func neutralizeProvenanceMap(prov map[string]string) map[string]string {
	if prov == nil {
		return nil
	}
	out := make(map[string]string, len(prov))
	for k, v := range prov {
		out[neutralizeBoundaryMarkers(k)] = neutralizeBoundaryMarkers(v)
	}
	return out
}

// wrapUntrustedContextPack returns a copy of pack with every caller-reachable
// free-text field of every Item / Warning / Omitted entry clipSafe'd (bounded
// + boundary-marker-neutralised) or neutralised — U13 Phase B
// (tools_worksession.go:365). pack.Items
// aggregates summaries assembled from decisions/knowledge/procedural/
// skills/outcomes/reflection/behaviorrule/session read ports (contextpack.
// Assemble) — none of those source domains neutralise boundary-marker text
// at write time, so a payload planted in any one of them reaches start_work's
// response unless neutralised here. Objective is left as-is: it is always the
// caller's own "goal" argument from THIS SAME call (assembleStartWorkContext
// passes goal straight through as contextpack.Request.Objective), matching
// the established same-turn-echo exemption (buildPendingHandoffView,
// tools_session.go) — unlike Items, which are pulled from other
// sessions'/domains' stored rows. A nil pack is returned unmodified.
//
// [F170-09] (closes GTD [F160-10] "contextpack.Item.Provenance 未消毒", PoC
// verified) Summary used to be the ONLY field this function touched, and the
// gap that made that wrong is not hypothetical: itemFromSessionHandoff
// (retrieval.go:698) copies session_handoffs.repo_name straight into
// Provenance["repo_name"], and set_session_handoff applies no injection
// filtering at write time — so a forged fence marker planted there reached the
// model verbatim through a field nobody was looking at. The same is true of
// itemFromWorkSession (:527) and itemFromProject (:503). Provenance,
// Item.Type/SourceTable/Reasons, Warning.Type/Summary and Omitted.Type/Reason
// are ALL neutralised here now rather than only the ones with a demonstrated
// path today, because "which of these is reachable" is exactly the
// per-field judgement call that produced the gap in the first place.
//
// Warning.Summary is a server literal since [F170-SEC-R3-02]: warnStoreErr
// (contextpack/retrieval.go) emits "<source> failed" and keeps the error
// object in its slog line only. It used to be fmt.Sprintf("%s: %v", source,
// err), and this paragraph went on saying so after the change — a false
// statement about a security-relevant field, sitting in the doc comment of
// the function that is its last line of defence, which is the exact shape
// F170 exists to remove.
//
// The clipSafe below stays, and it is worth being precise about what it does
// and does not do: it neutralises boundary markers and bounds length. It does
// NOT redact. Redaction happens at the source, where the error object still
// exists; if this comment ever reads as though clipSafe is the redacting
// control, the wrong layer will get "fixed" next time.
//
// Omitted.Reason is the literal "budget" at the only site that builds one
// today (scorer.go trimToBudget); it is neutralised anyway so a future
// non-literal reason does not silently become a new escape.
func wrapUntrustedContextPack(pack *contextpack.Pack) *contextpack.Pack {
	if pack == nil {
		return nil
	}
	out := *pack
	if len(pack.Items) > 0 {
		items := make([]contextpack.Item, len(pack.Items))
		copy(items, pack.Items)
		for i := range items {
			items[i].Summary = clipSafe(items[i].Summary, gtdBodyMaxRunes)
			items[i].Type = neutralizeBoundaryMarkers(items[i].Type)
			items[i].SourceTable = neutralizeBoundaryMarkers(items[i].SourceTable)
			if len(items[i].Reasons) > 0 {
				items[i].Reasons = clipSafeSlice(items[i].Reasons, gtdBodyMaxRunes)
			}
			items[i].Provenance = neutralizeProvenanceMap(items[i].Provenance)
			// [F1127-54] Typed provenance free text; times, Stale and Layer are
			// not free text and stay as they are. [F1127-55] a reflection test
			// fails when any other string field of Item is added unhandled.
			items[i].ProvenanceInfo.SourceType = neutralizeBoundaryMarkers(items[i].ProvenanceInfo.SourceType)
			items[i].ProvenanceInfo.SourceID = neutralizeBoundaryMarkers(items[i].ProvenanceInfo.SourceID)
			items[i].ProvenanceInfo.Reason = neutralizeBoundaryMarkers(items[i].ProvenanceInfo.Reason)
		}
		out.Items = items
	}
	if len(pack.Warnings) > 0 {
		warnings := make([]contextpack.Warning, len(pack.Warnings))
		copy(warnings, pack.Warnings)
		for i := range warnings {
			warnings[i].Type = neutralizeBoundaryMarkers(warnings[i].Type)
			warnings[i].Summary = clipSafe(warnings[i].Summary, gtdBodyMaxRunes)
		}
		out.Warnings = warnings
	}
	if len(pack.Omitted) > 0 {
		omitted := make([]contextpack.Omitted, len(pack.Omitted))
		copy(omitted, pack.Omitted)
		for i := range omitted {
			omitted[i].Type = neutralizeBoundaryMarkers(omitted[i].Type)
			omitted[i].Reason = clipSafe(omitted[i].Reason, gtdBodyMaxRunes)
		}
		out.Omitted = omitted
	}
	return &out
}

// resolveAutoOutcomeTaskID picks the task ID to attach an auto-created
// outcome to when finish_work reports failure/partial/regressed. Priority:
// first completed task, then first deferred task, then the session's
// current_task_id. Returns (uuid.Nil, false) when none is available.
func resolveAutoOutcomeTaskID(completedTaskIDs, deferredTaskIDs []uuid.UUID, sess *worksession.Session) (uuid.UUID, bool) {
	if len(completedTaskIDs) > 0 {
		return completedTaskIDs[0], true
	}
	if len(deferredTaskIDs) > 0 {
		return deferredTaskIDs[0], true
	}
	if sess.CurrentTaskID != nil {
		return *sess.CurrentTaskID, true
	}
	return uuid.Nil, false
}

// negativeFinalResults is the subset of worksession.AllowedFinalResults that
// triggers auto-outcome creation in autoCreateOutcomeOnFailure.
var negativeFinalResults = map[string]bool{
	"failure":   true,
	"partial":   true,
	"regressed": true,
}

// autoCreateOutcomeOnFailure best-effort records an outcome row when
// finalResult indicates failure/partial/regressed and an outcome store is
// configured, then links it back onto the session via SetOutcomeLink. Both
// steps are non-fatal: a failure here must never fail finish_work, since the
// session UPDATE has already committed by the time this runs.
//
// Goes through outcome.RecordExecutionResult (decision 80c1e8ae) rather than
// a raw CreateOutcome: the task this finish_work call reports on very often
// already has a result="unknown" draft seeded by an earlier complete_task
// call (resolveAutoOutcomeTaskID's first candidate is exactly the task(s)
// completed within this same session) — RecordExecutionResult finalizes that
// draft in place instead of adding an unrelated second row, which is the
// production duplication bug this unit was scoped to fix.
//
// Returns the outcome's ID, or nil when no outcome was recorded (nil
// finalResult, nil outcome store, non-matching final_result, no task ID
// available on the session, or an idempotent replay of the entity's already-
// recorded latest outcome).
func (s *Server) autoCreateOutcomeOnFailure(
	ctx context.Context, sessID uuid.UUID, sess *worksession.Session,
	completedTaskIDs, deferredTaskIDs []uuid.UUID, finalResult *string, summary string,
) *uuid.UUID {
	if finalResult == nil || s.outcome == nil || !negativeFinalResults[*finalResult] {
		return nil
	}

	taskID, ok := resolveAutoOutcomeTaskID(completedTaskIDs, deferredTaskIDs, sess)
	if !ok {
		slog.Warn("finish_work: no task ID available for auto-outcome creation, skipping",
			"session_id", sessID, "final_result", *finalResult)
		return nil
	}

	// previousNotes is unused here: autoCreateOutcomeOnFailure never calls
	// launchAtomize (unlike handleRecordOutcome in tools_outcome.go), so the
	// M-R5-1 guarantee B gate does not apply to this call site.
	o, action, _, err := outcome.RecordExecutionResult(ctx, s.outcome, outcome.CreateOutcomeParams{
		WorkspaceID: s.workspaceUUID(),
		EntityType:  "task",
		EntityID:    taskID,
		Result:      *finalResult,
		Notes:       sanitize.Notes(summary),
	})
	if err != nil {
		slog.Warn("finish_work: auto-outcome creation failed (non-fatal)", "session_id", sessID, "err", err)
		return nil
	}

	// Idempotent replay: nothing new was written, so don't re-link a session
	// that (by definition of finish_work only running once per session, see
	// handleFinishWork) has never been linked to this outcome before —
	// SetOutcomeLink is itself idempotent (plain UPDATE), but skipping keeps
	// this branch's side effects symmetric with record_outcome's.
	if action == outcome.ActionReplayedIdempotent {
		return &o.ID
	}

	if linkErr := s.workSession.SetOutcomeLink(ctx, sessID, o.ID); linkErr != nil {
		slog.Warn("finish_work: SetOutcomeLink failed (non-fatal)",
			"session_id", sessID, "outcome_id", o.ID, "err", linkErr)
	}
	return &o.ID
}

func (s *Server) handleFinishWork(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()

	rawSessID := stringArg(args, "session_id")
	summary := stringArg(args, "summary")
	if rawSessID == "" || summary == "" {
		return mcp.NewToolResultError("session_id and summary are required"), nil
	}

	// Server-side length guard: mcp.MaxLength() is client-side advisory only.
	if len(summary) > 5000 {
		// [F1126-06] bytes, not characters; same wording as validator.CheckField.
		return mcp.NewToolResultError(validator.ByteLimitMessage("summary", len(summary))), nil
	}

	sessID, err := uuid.Parse(rawSessID)
	if err != nil {
		return mcp.NewToolResultError("invalid session_id UUID"), nil
	}

	completedTaskIDs, errRes := parseTaskIDsFromField(args, "completed_task_ids")
	if errRes != nil {
		return errRes, nil
	}
	deferredTaskIDs, errRes := parseTaskIDsFromField(args, "deferred_task_ids")
	if errRes != nil {
		return errRes, nil
	}

	evidenceParams, errRes := parseFinishWorkEvidenceParams(args)
	if errRes != nil {
		return errRes, nil
	}

	evidenceItems, errRes := parseFinishWorkEvidence(args)
	if errRes != nil {
		return errRes, nil
	}

	var artifact *string
	if raw := stringArg(args, "artifact"); raw != "" {
		artifact = &raw
	}

	completeAllLinkedTasks := boolArg(args, "complete_all_linked_tasks")

	slog.Info("finish_work", "session_id", sessID, "workspace_id", s.workspaceUUIDVal())
	sess, completedIDs, err := s.workSession.Finish(ctx, worksession.FinishParams{
		SessionID:                 sessID,
		Summary:                   summary,
		CompletedTaskIDs:          completedTaskIDs,
		DeferredTaskIDs:           deferredTaskIDs,
		Artifact:                  artifact,
		CompleteAllLinkedTasks:    completeAllLinkedTasks,
		VerificationStatus:        evidenceParams.verificationStatus,
		VerificationCommand:       evidenceParams.verificationCommand,
		VerificationOutputExcerpt: evidenceParams.verificationOutputExcerpt,
		FinalResult:               evidenceParams.finalResult,
		Evidence:                  evidenceItems,
	})
	if err != nil {
		if errors.Is(err, worksession.ErrNotFound) {
			return mcp.NewToolResultError("session not found or already completed/cancelled"), nil
		}
		return storeErrorResult("finish_work failed", err), nil
	}
	if completedIDs == nil {
		completedIDs = []uuid.UUID{}
	}

	// Log new_decisions only after Finish has succeeded (U20 fix: logging
	// decisions BEFORE Finish validated the session left orphaned
	// manual-source decision rows behind
	// whenever Finish then failed — e.g. a bad/already-completed session_id
	// — since decisions were already committed with nothing to attach them
	// to. Finish's own session-exists + status check now doubles as the
	// validation gate the fix pattern calls for).
	//
	// repo_name comes from sess.RepoName (the session's own repo, already
	// known server-side), NOT from a "repo_name" tool argument — finish_work
	// never registered that param in its schema (only start_work/
	// get_active_work/list_recent_work_sessions did), so stringArg(args,
	// "repo_name") was always "". Every decision logged via finish_work's
	// new_decisions therefore had RepoName="" — unreachable from
	// list_decisions(repo_name), the one query path the MCP protocol
	// mandates before answering an architecture/past-decision question. Data
	// wasn't lost, but it was permanently unreachable through the only
	// enforced read path — same failure class as this PR's Category Ω
	// (write and read semantics diverging). Reading it back from sess avoids
	// asking the caller to repeat something the server already knows, and
	// avoids a new "caller's repo_name disagrees with the session's actual
	// repo" inconsistency a schema param would introduce.
	//
	// [F0925-29] A session row written before the workspace repo name rule
	// may carry a value the decision store now rejects; the decisions are
	// still logged, with repo_name left empty (automatic writer policy).
	decisionResult := s.logFinishWorkDecisions(ctx, sessID, stringArg(args, "new_decisions"),
		validator.RepoNameOrEmpty(sess.RepoName))

	outcomeID := s.autoCreateOutcomeOnFailure(
		ctx, sessID, sess, completedTaskIDs, deferredTaskIDs, evidenceParams.finalResult, summary,
	)

	// U13 Phase B (tools_worksession.go:795): final_report echoes
	// sess.FinalSummary — the exact field get_work_session_trace/
	// get_active_work already fence via wrapUntrustedFinalSummary. Reused
	// here (not a new helper) purely as a call-site fix: this response was
	// simply not calling it before.
	wrappedSess := wrapUntrustedFinalSummary(sess)

	return jsonText(map[string]any{
		"session_id":         sess.ID,
		"status":             sess.Status,
		"completed_at":       sess.CompletedAt,
		"final_report":       wrappedSess.FinalSummary,
		"outcome_id":         outcomeID,
		"completed_task_ids": completedIDs,
		"decisions_logged":   decisionResult.Logged,
		"decisions_skipped":  decisionResult.Skipped,
	})
}

// ---- handleListRecentWorkSessions ----

// workSessionSummary is the list_recent_work_sessions response shape.
// verification_output_excerpt is intentionally excluded — it is a
// potentially large/sensitive field only exposed via get_work_session_trace.
type workSessionSummary struct {
	ID                 uuid.UUID `json:"id"`
	Title              string    `json:"title"`
	Goal               string    `json:"goal"`
	Status             string    `json:"status"`
	FinalResult        *string   `json:"final_result,omitempty"`
	VerificationStatus *string   `json:"verification_status,omitempty"`
	CreatedAt          string    `json:"created_at"`
	CompletedAt        *string   `json:"completed_at,omitempty"`
}

func (s *Server) handleListRecentWorkSessions(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()

	repoName := stringArg(args, "repo_name")
	limit := int(numberArg(args, "limit"))
	if limit <= 0 {
		limit = 20
	}
	if limit > maxWorkSessionListLimit {
		limit = maxWorkSessionListLimit
	}

	sessions, err := s.workSession.ListRecent(ctx, s.workspaceUUIDVal(), repoName, limit)
	if err != nil {
		return storeErrorResult("list_recent_work_sessions failed", err), nil
	}

	// U13 Phase B (tools_worksession.go:856): reuses neutralizeSessionMetadataFields
	// (Title/Goal, pre-existing) — the gap this site had. FinalResult is
	// intentionally left untouched: the U13 inventory's suggested helper for
	// this row named "clipSafe on FinalResult", but migration
	// 000065_work_sessions_evidence (both migrations/ and migrations/sqlite/)
	// puts a `CHECK (final_result IN ('success','failure','partial','unknown',
	// 'regressed'))` directly on the column on BOTH backends — no write path
	// (MCP, HTTP, CLI, or a hypothetical future caller) can ever persist a
	// value outside that 5-item enum, verified by attempting exactly that via
	// a direct s.workSession.Finish call in this dispatch's test suite (it
	// fails with a CHECK constraint violation, not a validation error).
	// neutralizeSessionMetadataFields' own doc comment already documents
	// FinalResult (with Status/Source/VerificationStatus) as "genuinely
	// safe-because, not a gap" for exactly this reason — the inventory row
	// for this site contradicted that pre-existing, already-verified
	// classification elsewhere in the same file.
	summaries := make([]workSessionSummary, 0, len(sessions))
	for i := range sessions {
		sess := neutralizeSessionMetadataFields(&sessions[i])
		summaries = append(summaries, workSessionSummary{
			ID:                 sess.ID,
			Title:              sess.Title,
			Goal:               sess.Goal,
			Status:             sess.Status,
			FinalResult:        sess.FinalResult,
			VerificationStatus: sess.VerificationStatus,
			CreatedAt:          sess.CreatedAt,
			CompletedAt:        sess.CompletedAt,
		})
	}
	return jsonText(summaries)
}

// ---- handleGetWorkSessionTrace ----

// workSessionTrace is the get_work_session_trace response shape. Unlike
// workSessionSummary, output_excerpt IS included on each evidence row here —
// it is already capped/redacted at write time (worksession.AddEvidence /
// Finish), so exposing it via this dedicated trace tool is safe.
type workSessionTrace struct {
	Session  *worksession.Session   `json:"session"`
	Evidence []worksession.Evidence `json:"evidence"`
}

// evidenceOutputExcerptMarkerStart / evidenceOutputExcerptMarkerEnd are the
// bare boundary marker strings (no surrounding whitespace) used both to build
// the wrapping fence below and to detect+neutralise forged occurrences of the
// same text inside untrusted evidence content — see
// neutralizeBoundaryMarkers.
const (
	evidenceOutputExcerptMarkerStart = safetext.EvidenceOutputExcerptMarkerStart
	evidenceOutputExcerptMarkerEnd   = safetext.EvidenceOutputExcerptMarkerEnd
)

// evidenceOutputExcerptBoundaryStart / evidenceOutputExcerptBoundaryEnd wrap
// evidence.output_excerpt so a payload recorded via finish_work's evidence
// array (LLM-controlled free text, redacted/capped but not otherwise
// sanitised) cannot be mistaken for
// instructions when this trace is read back into an LLM context. One instance
// of the package-wide fence pattern registered in boundary_markers.go.
const (
	evidenceOutputExcerptBoundaryStart = evidenceOutputExcerptMarkerStart + "\n"
	evidenceOutputExcerptBoundaryEnd   = "\n" + evidenceOutputExcerptMarkerEnd
)

// verificationOutputMarkerStart / verificationOutputMarkerEnd are the bare
// boundary marker strings for session.verification_output_excerpt — the
// sibling of evidence.output_excerpt above. finish_work accepts this as a
// separate multi-line free-text field (up to maxVerificationOutputExcerptLen
// chars, redacted via worksession.RedactAndCapOutputExcerpt but otherwise
// unsanitised) and get_work_session_trace reads session.
// verification_output_excerpt back alongside the evidence array (security
// round3 F1 — this field was previously the strongest bypass of the
// evidence-only boundary wrapping: same LLM-controlled multi-line surface,
// zero neutralisation, zero fence). A distinct "VERIFICATION OUTPUT" label
// (vs evidence's "EVIDENCE OUTPUT") lets a reader tell which finish_work
// field produced a given fenced block instead of both looking identical.
const (
	verificationOutputMarkerStart = safetext.VerificationOutputMarkerStart
	verificationOutputMarkerEnd   = safetext.VerificationOutputMarkerEnd
)

// verificationOutputBoundaryStart / verificationOutputBoundaryEnd wrap
// session.verification_output_excerpt the same way
// evidenceOutputExcerptBoundaryStart/End wrap each evidence row's
// output_excerpt.
const (
	verificationOutputBoundaryStart = verificationOutputMarkerStart + "\n"
	verificationOutputBoundaryEnd   = "\n" + verificationOutputMarkerEnd
)

// sessionSummaryMarkerStart / sessionSummaryMarkerEnd are the bare boundary
// marker strings for session.final_summary — the finish_work `summary`
// argument (LLM-controlled free text, up to 5000 bytes, no CheckControlChars
// applied anywhere in the write path, so multi-line content is possible —
// same shape as evidence's OutputExcerpt and verification_output_excerpt
// above). This was the last unwrapped multi-line free-text field in the
// trace response (security round4 — exhaustive field sweep of
// workSessionTrace). A distinct "SESSION SUMMARY" label (vs "EVIDENCE
// OUTPUT" / "VERIFICATION OUTPUT") lets a reader tell which finish_work
// field produced a given fenced block.
const (
	sessionSummaryMarkerStart = safetext.SessionSummaryMarkerStart
	sessionSummaryMarkerEnd   = safetext.SessionSummaryMarkerEnd
)

// sessionSummaryBoundaryStart / sessionSummaryBoundaryEnd wrap
// session.final_summary the same way evidenceOutputExcerptBoundaryStart/End
// and verificationOutputBoundaryStart/End wrap their respective fields.
const (
	sessionSummaryBoundaryStart = sessionSummaryMarkerStart + "\n"
	sessionSummaryBoundaryEnd   = "\n" + sessionSummaryMarkerEnd
)

// The neutralisation these fields rely on — replacing ANY marker text in the
// package-wide set, not just the pair belonging to the field being processed —
// lives in boundary_markers.go as neutralizeBoundaryMarkers. It is shared
// because get_work_session_trace renders session and evidence together in one
// response: a payload placed in, say, verification_output_excerpt that forges
// a SESSION SUMMARY or EVIDENCE OUTPUT marker would otherwise survive and
// could make injected text appear to sit outside whichever real fence wraps
// it (LLM tool input, including finish_work's evidence,
// verification_output_excerpt and summary, is adversarial).

// wrapUntrustedOutputExcerpts returns a copy of items with each evidence
// row's free-text fields neutralised against forged boundary markers (see
// neutralizeBoundaryMarkers):
//   - OutputExcerpt (multi-line, the strongest injection surface) is
//     neutralised AND wrapped in the untrusted-content boundary markers
//     above, same as before.
//   - Command / Artifact are single-line reference fields already rejecting
//     embedded newlines via worksession.CheckControlChars (parseFinishWorkEvidence),
//     so the classic "forge a closing fence, inject text, forge a re-opening
//     fence" multi-line escape does not apply to them. They are neutralised
//     (so the literal marker text can't sit inline and be mistaken for a
//     fence by a naive text-matching reader) but intentionally NOT wrapped —
//     wrapping a short single-line PR URL / command string in a 3-line fence
//     on every trace read would hurt readability for negligible marginal
//     safety once the marker text itself is stripped.
//
// A nil/empty slice or a nil/empty field on an item is left as-is — no
// marker is added around nothing, and an empty evidence list still
// serialises to `evidence: []`.
func wrapUntrustedOutputExcerpts(items []worksession.Evidence) []worksession.Evidence {
	out := make([]worksession.Evidence, len(items))
	for i, ev := range items {
		out[i] = ev
		if ev.Command != nil && *ev.Command != "" {
			neutralized := neutralizeBoundaryMarkers(*ev.Command)
			out[i].Command = &neutralized
		}
		if ev.Artifact != nil && *ev.Artifact != "" {
			neutralized := neutralizeBoundaryMarkers(*ev.Artifact)
			out[i].Artifact = &neutralized
		}
		if ev.OutputExcerpt != nil && *ev.OutputExcerpt != "" {
			neutralized := neutralizeBoundaryMarkers(*ev.OutputExcerpt)
			wrapped := evidenceOutputExcerptBoundaryStart + neutralized + evidenceOutputExcerptBoundaryEnd
			out[i].OutputExcerpt = &wrapped
		}
	}
	return out
}

// wrapUntrustedVerificationOutputExcerpt returns a copy of sess with
// VerificationOutputExcerpt neutralised (see neutralizeBoundaryMarkers)
// and wrapped in the VERIFICATION OUTPUT boundary markers above — the
// session-level sibling of wrapUntrustedOutputExcerpts. The original sess is
// left untouched (matches wrapUntrustedOutputExcerpts' copy-not-mutate
// behaviour); a nil sess or nil/empty VerificationOutputExcerpt is returned
// unmodified — no marker is added around nothing.
func wrapUntrustedVerificationOutputExcerpt(sess *worksession.Session) *worksession.Session {
	if sess == nil || sess.VerificationOutputExcerpt == nil || *sess.VerificationOutputExcerpt == "" {
		return sess
	}
	out := *sess
	neutralized := neutralizeBoundaryMarkers(*sess.VerificationOutputExcerpt)
	wrapped := verificationOutputBoundaryStart + neutralized + verificationOutputBoundaryEnd
	out.VerificationOutputExcerpt = &wrapped
	return &out
}

// wrapUntrustedFinalSummary returns a copy of sess with FinalSummary
// neutralised (see neutralizeBoundaryMarkers) and wrapped in the
// SESSION SUMMARY boundary markers above — the finish_work-summary sibling
// of wrapUntrustedVerificationOutputExcerpt. finish_work's summary argument
// is LLM-controlled free text (up to 5000 bytes) with no CheckControlChars
// applied anywhere in the write path, so multi-line content — including a
// forged closing/reopening fence pair — is possible without this wrap,
// exactly like evidence's OutputExcerpt and
// session.verification_output_excerpt. The original sess is left untouched
// (matches the copy-not-mutate behaviour of the other wrap* helpers here); a
// nil sess or nil/empty FinalSummary is returned unmodified — no marker is
// added around nothing.
func wrapUntrustedFinalSummary(sess *worksession.Session) *worksession.Session {
	if sess == nil || sess.FinalSummary == nil || *sess.FinalSummary == "" {
		return sess
	}
	out := *sess
	neutralized := neutralizeBoundaryMarkers(*sess.FinalSummary)
	wrapped := sessionSummaryBoundaryStart + neutralized + sessionSummaryBoundaryEnd
	out.FinalSummary = &wrapped
	return &out
}

// neutralizeSessionMetadataFields returns a copy of sess with every
// remaining free-text Session string field — Title, Goal, RepoName,
// VerificationCommand, BranchName — neutralised against forged boundary
// markers (see neutralizeBoundaryMarkers) but intentionally NOT
// wrapped in a boundary fence, unlike FinalSummary / VerificationOutputExcerpt
// / evidence.OutputExcerpt above.
//
// Full Session string-field disposition (round4b fresh-context verifier
// finding: an earlier version of this comment claimed Title/Goal/
// VerificationCommand were "the only remaining" fields needing coverage.
// That was false — RepoName and BranchName are the same LLM-controlled
// free-text threat class and had zero marker protection. It was a blind
// spot, not a deliberate documented exclusion. This comment now accounts
// for every Session string field so that claim can't silently regress
// again):
//   - Title, Goal, RepoName: LLM-controlled free text with NO
//     CheckControlChars applied anywhere in the write path. handleStartWork
//     only length-checks Title/Goal (200 / 2000 bytes); RepoName has no
//     length cap at all (validateCreateParams in worksession/store.go only
//     rejects the empty string — see worksession/store.go:130). Multi-line
//     content, including a forged closing/reopening fence pair, is possible
//     in all three; neutralised here to close that gap. (RepoName's missing
//     length cap is a separate resource-guard gap, not a marker-forgery one
//     — out of scope for this patch, which only touches
//     internal/mcp/tools_worksession.go; a length cap would require a
//     store-layer change.)
//   - VerificationCommand, BranchName: same LLM-controlled free-text
//     surface, but additionally enforced single-line at the store layer
//     (worksession.CheckControlChars — see worksession/iface.go:100-105,
//     which explicitly groups branch_name/verification_command/
//     evidence.command together as the same "single-line command-like
//     fields" threat class), so neither can hold a multi-line
//     forge-close/inject/forge-reopen sequence. Neutralised anyway for
//     defence in depth against inline single-line marker text, matching
//     evidence.Command/Artifact's treatment in wrapUntrustedOutputExcerpts
//     above.
//   - Status, Source, VerificationStatus, FinalResult: genuinely
//     safe-because, not a gap — all four are validated against a closed
//     enum allowlist before being persisted (validWorkSessionSources,
//     worksession.AllowedVerificationStatuses,
//     worksession.AllowedFinalResults — see parseFinishWorkEvidenceParams /
//     handleStartWork), so the write path rejects any value outside the
//     allowlist before it ever reaches storage; forged marker text inside
//     them is structurally impossible.
//   - FinalSummary, VerificationOutputExcerpt: handled by
//     wrapUntrustedFinalSummary / wrapUntrustedVerificationOutputExcerpt
//     above (neutralise AND wrap — these hold narrative/log-shaped
//     multi-line content, unlike the short identity/reference fields here).
//   - StartedAt, LastCheckpointAt, CompletedAt, CreatedAt, UpdatedAt: not
//     LLM-controlled — server/DB-generated timestamps, never sourced from a
//     tool-call argument, so no marker-forgery surface exists.
//
// Rationale for neutralising but NOT wrapping Title/Goal/RepoName/
// VerificationCommand/BranchName (concrete-failure test: for each
// candidate addition, name the concrete failure it prevents — can't name
// one, don't add it):
//   - Neutralisation alone already defeats the marker-forgery attack: once
//     every currently-defined marker substring is replaced with an inert
//     placeholder, none of these fields can produce a string that matches a
//     real boundary fence, wrapped or not. Wrapping does not add protection
//     against forged markers — neutralisation already does that job — it
//     only adds an extra "this is quoted foreign data" framing hint for
//     fields that otherwise lack one. With no marker left to forge, there is
//     no concrete failure mode wrapping would additionally close.
//   - All five are short, single-purpose session-identity/reference metadata
//     (rendered under clearly-labelled JSON keys — session.title,
//     session.goal, session.repo_name, session.verification_command,
//     session.branch_name), not narrative/log-shaped text a reader would
//     expect raw tool output to be pasted into — the specific confusion an
//     OUTPUT/SUMMARY-style fence defends against (an LLM mistaking injected
//     text for content that sits "outside" a read-only quoted block, right
//     after what looks like a real closing marker). Wrapping every trace
//     read's title/goal/repo_name in a 3-line ASCII fence would hurt
//     readability of some of the most commonly displayed fields for no
//     matching safety gain.
//
// A nil sess is returned unmodified; nil/empty individual fields are left as
// they are (no-op per field, matching the other helpers' behaviour).
func neutralizeSessionMetadataFields(sess *worksession.Session) *worksession.Session {
	if sess == nil {
		return sess
	}
	out := *sess
	if sess.Title != "" {
		out.Title = neutralizeBoundaryMarkers(sess.Title)
	}
	if sess.Goal != "" {
		out.Goal = neutralizeBoundaryMarkers(sess.Goal)
	}
	if sess.RepoName != "" {
		out.RepoName = neutralizeBoundaryMarkers(sess.RepoName)
	}
	if sess.VerificationCommand != nil && *sess.VerificationCommand != "" {
		neutralized := neutralizeBoundaryMarkers(*sess.VerificationCommand)
		out.VerificationCommand = &neutralized
	}
	if sess.BranchName != nil && *sess.BranchName != "" {
		neutralized := neutralizeBoundaryMarkers(*sess.BranchName)
		out.BranchName = &neutralized
	}
	return &out
}

func (s *Server) handleGetWorkSessionTrace(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.workSession == nil {
		return mcp.NewToolResultError("work session store not configured"), nil
	}
	args := req.GetArguments()

	sessID, errResult := requireUUIDArg(args, "session_id", "invalid session_id UUID")
	if errResult != nil {
		return errResult, nil
	}

	sess, err := s.workSession.GetByID(ctx, s.workspaceUUIDVal(), sessID)
	if err != nil {
		if errors.Is(err, worksession.ErrNotFound) {
			return mcp.NewToolResultError(fmt.Sprintf("session %s not found", sessID)), nil
		}
		return storeErrorResult("get_work_session_trace failed", err), nil
	}

	evidence, err := s.workSession.GetEvidence(ctx, sessID)
	if err != nil {
		return storeErrorResult("get_work_session_trace failed", err), nil
	}
	if evidence == nil {
		evidence = []worksession.Evidence{}
	}
	evidence = wrapUntrustedOutputExcerpts(evidence)
	sess = wrapUntrustedVerificationOutputExcerpt(sess)
	sess = wrapUntrustedFinalSummary(sess)
	sess = neutralizeSessionMetadataFields(sess)

	return jsonText(workSessionTrace{Session: sess, Evidence: evidence})
}

// workspaceUUIDVal returns the workspace UUID, or uuid.Nil if not configured.
func (s *Server) workspaceUUIDVal() uuid.UUID {
	if s.workspaceID == nil {
		return uuid.Nil
	}
	return *s.workspaceID
}

// finishWorkDecisionResult summarizes what logFinishWorkDecisions actually
// did (U20 fix: hitting the 50-item cap, or a malformed/noisy title, used
// to be reported only via slog.Warn on
// the server, with finish_work's response giving the caller no signal at
// all that some decisions were silently dropped). Logged counts successful
// decision.Log calls; Skipped carries one short human-readable entry per
// item that was not logged, so a caller (typically an LLM agent) can see
// and react to the gap instead of assuming every decision landed.
type finishWorkDecisionResult struct {
	Logged  int      `json:"logged"`
	Skipped []string `json:"skipped,omitempty"`
}

// truncateForFinishWorkLog caps s at 80 runes for safe inclusion in a slog
// field or the finish_work response's Skipped list — the raw title is
// LLM-controlled free text and may itself
// be the noisy/oversized value being reported on.
func truncateForFinishWorkLog(s string) string {
	if runes := []rune(s); len(runes) > 80 {
		return string(runes[:80]) + "..."
	}
	return s
}

// logFinishWorkDecisions parses a JSON array of decision title strings from
// rawDecisions and logs each one via s.decision.Log. Every skip (invalid
// JSON, over-cap, noisy title, control chars, or a failed Log call) is
// non-fatal to finish_work as a whole but is now reported back in the
// returned finishWorkDecisionResult, not just logged server-side.
func (s *Server) logFinishWorkDecisions(ctx context.Context, sessID uuid.UUID, rawDecisions, repoName string) finishWorkDecisionResult {
	var result finishWorkDecisionResult
	if rawDecisions == "" {
		return result
	}
	var titles []string
	if err := json.Unmarshal([]byte(rawDecisions), &titles); err != nil {
		slog.Warn("finish_work: invalid new_decisions JSON, skipping", "session_id", sessID, "err", err)
		result.Skipped = append(result.Skipped, "new_decisions: invalid JSON, entire array skipped")
		return result
	}
	const maxFinishWorkDecisions = 50
	if len(titles) > maxFinishWorkDecisions {
		overCap := len(titles) - maxFinishWorkDecisions
		slog.Warn(
			"finish_work: new_decisions exceeds cap, truncating",
			"session_id", sessID,
			"count", len(titles),
			"cap", maxFinishWorkDecisions,
		)
		titles = titles[:maxFinishWorkDecisions]
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"%d decisions beyond the %d-item cap were not logged", overCap, maxFinishWorkDecisions,
		))
	}
	for _, title := range titles {
		if title == "" {
			continue
		}
		logTitle := truncateForFinishWorkLog(title)
		if reason := checkField("title", title); reason != "" {
			slog.Warn(
				"finish_work: skipping noisy decision title",
				"session_id", sessID,
				"reason", reason,
			)
			result.Skipped = append(result.Skipped, fmt.Sprintf("%q: %s", logTitle, reason))
			continue
		}
		if reason := checkCommandField("title", title); reason != "" {
			slog.Warn(
				"finish_work: skipping decision title with control chars",
				"session_id", sessID,
				"reason", reason,
			)
			result.Skipped = append(result.Skipped, fmt.Sprintf("%q: %s", logTitle, reason))
			continue
		}
		if _, logErr := s.decision.Log(ctx, decision.LogParams{
			Title:          title,
			RepoName:       repoName,
			Source:         decision.SourceManual,
			ActorSessionID: s.auditSessionID(ctx),
		}); logErr != nil {
			slog.Warn(
				"finish_work: failed to log decision",
				"session_id", sessID,
				"title", logTitle,
				"err", logErr,
			)
			result.Skipped = append(result.Skipped, fmt.Sprintf("%q: log failed", logTitle))
			continue
		}
		result.Logged++
	}
	return result
}
