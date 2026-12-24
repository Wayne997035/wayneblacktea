package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func (s *Server) registerSessionTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"set_session_handoff",
		mcp.WithDescription("Records what to continue in next session."),
		mcp.WithString("intent", mcp.Description("What to continue next session"), mcp.Required()),
		mcp.WithString("repo_name", mcp.Description("Repository being worked on")),
		mcp.WithString("context_summary", mcp.Description("Current state and relevant context")),
		mcp.WithString("project_id", mcp.Description("Active project UUID")),
		mcp.WithString("next_actions", mcp.Description(
			`Optional JSON array of next-action objects. Each object: `+
				`{"step":1,"title":"<short>","command":"<optional>","expected":"<optional>","status":"pending","ref_task_id":"<optional uuid/prefix>"}`,
		)),
	), s.handleSetSessionHandoff)

	ms.AddTool(mcp.NewTool(
		"resolve_handoff",
		mcp.WithDescription("Marks the pending session handoff as resolved (work resumed)."),
		mcp.WithString("handoff_id", mcp.Description("Handoff UUID to resolve"), mcp.Required()),
	), s.handleResolveHandoff)

	ms.AddTool(mcp.NewTool(
		"mark_next_action_done",
		mcp.WithDescription("Sets next_actions[step].status = 'done' for the given handoff. "+
			"Only works on handoffs that belong to the caller's workspace."),
		mcp.WithString("handoff_id", mcp.Description("Session handoff UUID"), mcp.Required()),
		mcp.WithNumber("step", mcp.Description("Step number (integer) to mark done"), mcp.Required()),
	), s.handleMarkNextActionDone)
}

func (s *Server) handleSetSessionHandoff(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	intent := stringArg(args, "intent")
	// [F1126-04] three-way report; "intent is required" stays the prefix.
	if errResult := requireArgs(args, "intent is required", "intent"); errResult != nil {
		return errResult, nil
	}

	contextSummary := stringArg(args, "context_summary")
	if reason := checkHandoffNoise(intent, contextSummary); reason != "" {
		return mcp.NewToolResultError("invalid params: " + reason), nil
	}

	// repo_name goes through the same checkCommandField gate as
	// next_actions.title/command/expected below (PR #157 round-2 security
	// review m-R2): before this check, repo_name was the only free-text field
	// of this handoff that accepted raw control characters — newline, ESC,
	// NUL, and U+2028 all passed write-time validation unmodified. It renders
	// in the same resource payload as those fields (resources.go
	// handoffResourceRepoNameMaxRunes doc comment) and carries the same
	// prompt-injection risk, so it must be rejected here rather than merely
	// clipped at read time.
	repoName := stringArg(args, "repo_name")
	if reason := checkCommandField("repo_name", repoName); reason != "" {
		return mcp.NewToolResultError("invalid params: " + reason), nil
	}
	if errResult := repoNameArgError(repoName); errResult != nil {
		return errResult, nil
	}

	p := session.HandoffParams{
		Intent:         intent,
		RepoName:       repoName,
		ContextSummary: contextSummary,
	}
	if raw := stringArg(args, "project_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return mcp.NewToolResultError(errMsgInvalidProjectIDUUID), nil
		}
		p.ProjectID = &id
	}

	// Parse optional next_actions JSON array.
	if raw := stringArg(args, "next_actions"); raw != "" {
		actions, errMsg := parseAndValidateNextActions(ctx, s, raw)
		if errMsg != "" {
			return mcp.NewToolResultError(errMsg), nil
		}
		p.NextActions = actions
	}

	h, err := s.session.SetHandoff(ctx, p)
	if err != nil {
		return storeErrorResult("setting handoff", err), nil
	}
	// [F1208-73] token diet R6: answer with the ack only — id, repo_name,
	// created_at, next_actions_total. The text the caller just wrote is not
	// echoed back; the full, fenced record is one read away at the resource
	// wayneblacktea://session/handoff/latest. buildPendingHandoffSummary is the
	// same projection get_today_context uses (repo_name clipSafe'd, count only).
	return jsonText(buildPendingHandoffSummary(h))
}

func (s *Server) handleResolveHandoff(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	id, errResult := requireUUIDArg(args, "handoff_id", "invalid handoff_id UUID")
	if errResult != nil {
		return errResult, nil
	}

	if err := s.session.Resolve(ctx, id); errors.Is(err, session.ErrNotFound) {
		return mcp.NewToolResultError("handoff not found"), nil
	} else if err != nil {
		return storeErrorResult("resolving handoff", err), nil
	}

	return mcp.NewToolResultText("handoff resolved"), nil
}

func (s *Server) handleMarkNextActionDone(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	handoffID, errResult := requireUUIDArg(args, "handoff_id", "invalid handoff_id UUID")
	if errResult != nil {
		return errResult, nil
	}

	// requireIntArg (server.go, U12) rejects a fractional step (e.g. 2.5)
	// instead of numberArg's old silent int32(v) truncation to 2.
	stepN, errResult := requireIntArg(args, "step")
	if errResult != nil {
		return errResult, nil
	}
	if stepN < 0 || stepN > maxNextActionItems {
		return mcp.NewToolResultError(fmt.Sprintf("step out of range: must be 0-%d", maxNextActionItems)), nil
	}
	step := int(stepN)

	h, err := s.session.MarkNextActionDone(ctx, handoffID, step)
	if errors.Is(err, session.ErrNotFound) {
		return mcp.NewToolResultError("handoff not found or step does not exist"), nil
	}
	if err != nil {
		return storeErrorResult("marking next action done", err), nil
	}
	return jsonText(buildHardenedHandoffView(h))
}

// buildHardenedHandoffView renders h through the same clip + fence +
// neutralise + byte-budget treatment the wayneblacktea://session/handoff/latest
// resource applies (resources.go handleResourceHandoffLatest) — mirrored here
// field-for-field rather than shared via a common helper, because
// resources.go is out of scope for this change (PR #158 round-2 security
// review dispatch); every constant and helper called below (clipSafe,
// clipAndFenceStoredContext, appendNextActionsWithinByteBudget,
// safetext.StoredDataNotice, handoffResource*MaxRunes/Bytes) is the existing one that
// file already defines, not a newly chosen number.
//
// handleMarkNextActionDone is the only caller. Its caller supplies only
// handoff_id + step, and the content it returns was written by a possibly
// earlier, possibly untrusted session, so it gets no more trust than the
// read-only resource does. (set_session_handoff returns none of that text: it
// answers with a count-only ack [F1208-73].)
//
// h must be non-nil — handleMarkNextActionDone has already returned on
// session.ErrNotFound before reaching this call.
func buildHardenedHandoffView(h *db.SessionHandoff) handoffResource {
	view := buildPendingHandoffView(h)
	id := h.ID
	// Computed from the FULL decoded list, BEFORE the byte-budget truncation
	// below — same ordering, same reason, as the resource
	// (handoffResourceNextActionsMaxBytes doc comment, resources.go).
	nextActionsTotal := len(view.NextActions)
	out := handoffResource{
		HandoffPresent:   true,
		ID:               &id,
		StoredDataNotice: safetext.StoredDataNotice,
		// clipSafe, not textValue: repo_name rides in the SAME payload as the
		// fenced Intent/ContextSummary below, so an un-neutralised marker here
		// forges an escape for those fences (boundary_markers.go).
		RepoName: clipSafe(textValue(h.RepoName), handoffResourceRepoNameMaxRunes),
		// Fenced, not merely clipped: same threat model as the resource — the
		// reader has earned no trust on this content.
		Intent:           clipAndFenceStoredContext(h.Intent, handoffResourceIntentMaxRunes),
		ContextSummary:   clipAndFenceStoredContext(textValue(h.ContextSummary), handoffResourceSummaryMaxRunes),
		NextActionsTotal: &nextActionsTotal,
	}
	if h.CreatedAt.Valid {
		out.CreatedAt = h.CreatedAt.Time.UTC().Format(time.RFC3339)
	}
	if len(view.NextActions) > 0 {
		out.NextActions = appendNextActionsWithinByteBudget(view.NextActions, handoffResourceNextActionsMaxBytes)
	}
	return out
}

const (
	maxNextActionItems    = 50
	maxNextActionFieldLen = 500
)

// nextActionControlCharFields lists the three free-text fields of a
// NextAction that must reject control characters via checkCommandField —
// title/command/expected. title was the one field of the four (the fourth,
// ref_task_id, is UUID-validated separately) that skipped this check (PR #157
// security review M-2): command and expected both reject embedded newlines so
// a prompt-injected agent cannot smuggle a second instruction line in through
// them (CheckCommandField's doc comment), and the same threat applies to
// title with no principled reason it was exempt. Iterating this list (rather
// than three unrolled if-blocks) is also what keeps
// validateNextActionFields under the project's cyclomatic-complexity gate.
func nextActionControlCharFields(a session.NextAction) []struct{ name, value string } {
	return []struct{ name, value string }{
		{"title", a.Title},
		{"command", a.Command},
		{"expected", a.Expected},
	}
}

// validateNextActionFields checks one NextAction's field-length, control-char,
// ref_task_id and status constraints, returning a bare (index-free) reason so
// parseAndValidateNextActions can attach "next_actions[i]: " once at the call
// site. Extracted from parseAndValidateNextActions to keep that function
// under the project's cyclomatic-complexity gate.
//
// a is a pointer into the caller's actions slice element (not a copy)
// [F0930-19]: on a successful ref_task_id prefix resolution, a.RefTaskID is
// rewritten in place to the resolved full UUID — same D14 in-place-mutation
// contract the seam's pass-0 and log_decision's manual resolution both use,
// so the caller (parseAndValidateNextActions, then handleSetSessionHandoff)
// persists the resolved UUID, not the raw prefix, into session.HandoffParams.
func validateNextActionFields(ctx context.Context, s *Server, a *session.NextAction) string {
	if a.Title == "" {
		return "title is required"
	}
	// F8 (U10): step previously had NO range
	// check at write time, while mark_next_action_done's own step param was
	// already bounded to 0-maxNextActionItems — a step value written here
	// outside that range could never be marked done later. Reusing the same
	// constant closes that mismatch instead of introducing a second number.
	if a.Step < 0 || a.Step > maxNextActionItems {
		return fmt.Sprintf("step must be between 0 and %d", maxNextActionItems)
	}
	for _, f := range nextActionControlCharFields(*a) {
		if len([]rune(f.value)) > maxNextActionFieldLen {
			return fmt.Sprintf("%s exceeds %d characters", f.name, maxNextActionFieldLen)
		}
		if reason := checkCommandField(f.name, f.value); reason != "" {
			return reason
		}
	}
	if a.RefTaskID != nil && *a.RefTaskID != "" {
		id, errResult := s.resolveTaskIDForRefTaskID(ctx, *a.RefTaskID)
		if errResult != nil {
			// extractResultText (middleware_autolog.go): errResult's text is
			// always one of our own constructed messages (errMsgInvalidTaskIDUUID,
			// "task not found", or ambiguousTaskIDPrefixMessage's candidate
			// list) — already bounded (clipSafe'd titles, <=3 candidates), so
			// a generous cap here is just defence in depth, never expected
			// to truncate in practice.
			return extractResultText(errResult, 4000)
		}
		resolved := id.String()
		a.RefTaskID = &resolved
	}
	switch a.Status {
	case session.NextActionPending, session.NextActionDone, session.NextActionSkipped, "":
	default:
		return "status must be pending, done, or skipped"
	}
	return ""
}

// parseAndValidateNextActions parses a JSON array of NextAction objects,
// enforces count/field-length/UUID caps, resolves each element's ref_task_id
// prefix (F0930-19), and defaults empty Status to pending. Returns the
// validated slice and an empty errMsg on success.
func parseAndValidateNextActions(ctx context.Context, s *Server, raw string) ([]session.NextAction, string) {
	var actions []session.NextAction
	if err := json.Unmarshal([]byte(raw), &actions); err != nil {
		return nil, "invalid next_actions: must be a valid JSON array of next-action objects"
	}
	if len(actions) > maxNextActionItems {
		return nil, fmt.Sprintf("next_actions: at most %d items allowed", maxNextActionItems)
	}
	// F8: no uniqueness check previously existed either — two items sharing
	// the same step meant mark_next_action_done's "actions[i].Step == step"
	// scan (session/store.go MarkNextActionDone) would silently only ever
	// reach the first match, and the second item could never be marked done
	// on its own.
	seenSteps := make(map[int]bool, len(actions))
	for i := range actions {
		// &actions[i], not a range-loop value copy: validateNextActionFields
		// must mutate the SAME slice element a resolved ref_task_id lands on
		// (see its own doc comment for why).
		if reason := validateNextActionFields(ctx, s, &actions[i]); reason != "" {
			return nil, fmt.Sprintf("next_actions[%d]: %s", i, reason)
		}
		if seenSteps[actions[i].Step] {
			return nil, fmt.Sprintf("next_actions[%d]: duplicate step %d", i, actions[i].Step)
		}
		seenSteps[actions[i].Step] = true
		if actions[i].Status == "" {
			actions[i].Status = session.NextActionPending
		}
	}
	return actions, ""
}
