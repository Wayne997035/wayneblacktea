package mcp

import (
	"context"
	"log/slog"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// [F0930-13] Tightened default 20->10, max 100->40 (D5/D13) — same
// row-count-cap reasoning as list_tasks' 200->100 (tools_gtd.go).
const (
	defaultListDecisionsLimit = 10
	maxListDecisionsLimit     = 40
)

// Read-time bounds for db.Decision's free-text fields, applied by
// wrapUntrustedDecision before jsonText — U13. log_decision/list_decisions
// register no mcp.MaxLength on any of
// these fields today (checkDecisionNoise below only screens for tag-noise,
// not length), so these bounds exist purely to stop marker-stuffing /
// pathological-growth content from reaching an unbounded read. They are
// intentionally generous — this is a full-record read, not the
// session-start token-diet payload get_today_context enforces via
// goalTitleMaxRunes/projectTitleMaxRunes/taskTitleMaxRunes (tools_context.go)
// — legitimate content should never hit these caps.
const (
	decisionTitleMaxRunes = 500
	decisionBodyMaxRunes  = 20000
	// [GTD f8c2dc75] Matches handoffResourceRepoNameMaxRunes (resources.go)
	// and proceduralRepoNameMaxRunes — the three projections of repo_name
	// must not disagree about how much of the column survives.
	decisionRepoNameMaxRunes = 200
)

// wrapUntrustedDecision returns a copy of d with every free-text field
// clipSafe'd (bounded + boundary-marker-neutralised) — U13. Mirrors
// wrapUntrustedArchSnapshot's copy-not-mutate contract (tools_arch.go): the
// caller's row (and any cache holding it) must not end up with
// fence/neutralisation baked into its stored text. nil in, nil out.
//
// ID, ProjectID, CreatedAt, WorkspaceID, Embedding, TaskID and the
// embedding-provenance fields are left untouched — none of them is free text
// an LLM authored, so none carries injection risk.
//
// [GTD f8c2dc75 / 85c5a119] RepoName IS clipSafe'd, and this comment used to
// say it was "validator.IsValidRepoName-gated at every write path in this
// codebase". That regex would indeed foreclose a marker, but grep for its
// non-test callers returns only project create/update (gtd_handler.go:214 and
// :498, tools_gtd.go:737). log_decision never went through it, on either
// backend, so the sentence was true of a path this field does not take.
// Since [F0925-29] log_decision and both decision stores do apply it; the
// clip stays for rows written before that rule and its cleanup migration.
//
// The same sentence, in wrapUntrustedProceduralMemory, exempted that type's
// RepoName from the U13 coverage walker on the same false premise; both are
// fixed together because fixing one would have left the walker's exemption
// list still asserting it about the other.
func wrapUntrustedDecision(d *db.Decision) *db.Decision {
	if d == nil {
		return nil
	}
	out := *d
	if d.RepoName.Valid {
		out.RepoName.String = clipSafe(d.RepoName.String, decisionRepoNameMaxRunes)
	}
	out.Title = clipSafe(d.Title, decisionTitleMaxRunes)
	out.Context = clipSafe(d.Context, decisionBodyMaxRunes)
	out.Decision = clipSafe(d.Decision, decisionBodyMaxRunes)
	out.Rationale = clipSafe(d.Rationale, decisionBodyMaxRunes)
	if d.Alternatives.Valid {
		out.Alternatives.String = clipSafe(d.Alternatives.String, decisionBodyMaxRunes)
	}
	return &out
}

// wrapUntrustedDecisions maps wrapUntrustedDecision over a slice, preserving
// element order and a nil/empty distinction is not needed here — every
// caller of this helper already normalises decisions to a non-nil, possibly
// empty slice before calling it (list tools MUST return [] not null).
func wrapUntrustedDecisions(decisions []db.Decision) []db.Decision {
	out := make([]db.Decision, len(decisions))
	for i := range decisions {
		out[i] = *wrapUntrustedDecision(&decisions[i])
	}
	return out
}

// decisionSummaryMaxRunes caps the decision column in a summary-mode
// list_decisions row — [F1207-01].
const decisionSummaryMaxRunes = 300

// decisionSummary is list_decisions' default (summary=true) row: exactly five
// fields — [F1207-01]. context/rationale/alternatives are the heavy fields a
// caller has to opt into with summary=false. [F1209-06] Source is filled only
// when the caller asked for include_auto=true: that is the only listing where
// manual and system-inferred rows are mixed, so it is the only one where a
// reader needs to tell them apart. omitempty keeps the default row at five keys.
type decisionSummary struct {
	ID        uuid.UUID          `json:"id"`
	Title     string             `json:"title"`
	Decision  string             `json:"decision"`
	RepoName  pgtype.Text        `json:"repo_name"`
	CreatedAt pgtype.Timestamptz `json:"created_at"`
	Source    string             `json:"source,omitempty"`
}

// toDecisionSummaries projects already-sanitised rows (output of
// wrapUntrustedDecisions) down to decisionSummary. Order matters: the clip to
// decisionSummaryMaxRunes MUST run after sanitisation, otherwise a forged
// boundary marker straddling the 300-rune cut could survive neutralisation
// — [F1207-01]. withSource carries each row's source ("manual" / "auto")
// [F1209-06].
func toDecisionSummaries(wrapped []db.Decision, withSource bool) []decisionSummary {
	out := make([]decisionSummary, len(wrapped))
	for i := range wrapped {
		out[i] = decisionSummary{
			ID:        wrapped[i].ID,
			Title:     wrapped[i].Title,
			Decision:  clipSafe(wrapped[i].Decision, decisionSummaryMaxRunes),
			RepoName:  wrapped[i].RepoName,
			CreatedAt: wrapped[i].CreatedAt,
		}
		if withSource {
			out[i].Source = wrapped[i].Source
		}
	}
	return out
}

func (s *Server) registerDecisionTools(ms *server.MCPServer) {
	// [F1208-74] The "CALL when ..." trigger sentence moved out of this
	// description (mcpInstructions carries the trigger); what stays is the
	// "usage convention, not a verified confirmation" warning below —
	// calling-convention guidance for the LLM, not a security control — log_decision has no
	// confirmation gate of its own, so it cannot verify that a human
	// actually said go/start/好啊 (security review round 2, M-2(a); real
	// gate tracked at GTD task 41ef0520-ad5a-4aa0-805b-4ba13ba927fd). See
	// decision.Source's doc comment for the broader provenance caveat.
	ms.AddTool(mcp.NewTool(
		"log_decision",
		mcp.WithDescription(
			"Usage convention, not a verified confirmation (the tool has no confirmation "+
				"gate of its own). Records architectural and design decisions with context and rationale.",
		),
		mcp.WithString("title", mcp.Description("Short decision title"), mcp.Required()),
		mcp.WithString("context", mcp.Description("What problem or situation prompted this decision"), mcp.Required()),
		mcp.WithString("decision", mcp.Description("What was decided"), mcp.Required()),
		mcp.WithString("rationale", mcp.Description("Why this decision was made"), mcp.Required()),
		mcp.WithString("repo_name", mcp.Description("Repository this decision relates to")),
		mcp.WithString("project_id", mcp.Description("Project UUID this decision relates to")),
		// [F0930-22] core-tool description now names the prefix shortcut
		// directly (used to live only in mcpProtocolAppendix).
		mcp.WithString("task_id", mcp.Description("Task UUID this decision relates to (accepts an 8+ char unique prefix)")),
		mcp.WithString("alternatives", mcp.Description("Other options that were considered")),
	), s.handleLogDecision)

	ms.AddTool(mcp.NewTool(
		"list_decisions",
		mcp.WithDescription(
			"Manual decisions by default; include_auto=true adds system-inferred ones. "+
				"Filter by repo_name or project_id (project wins). "+
				"Returns {decisions, returned, limit, offset, has_more, truncated_by_budget}; "+
				"truncated_by_budget=true: cut short by size — keep paging by offset. "+
				"Rows are summaries by default (id, title, decision clipped to 300 runes, repo_name, "+
				"created_at; plus source when include_auto=true); summary=false adds context, rationale, alternatives.",
		),
		mcp.WithBoolean("summary", mcp.Description("Default true. false = full rows")),
		mcp.WithString("repo_name", mcp.Description("Filter by repository name")),
		mcp.WithString("project_id", mcp.Description("Filter by project UUID (wins over repo_name if both given)")),
		mcp.WithBoolean("include_auto", mcp.Description("Include system-inferred (auto) decisions in addition to manual ones. Default false.")),
		mcp.WithNumber("limit", mcp.Description("Max results (default 10, max 40)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), s.handleListDecisions)
}

func (s *Server) handleLogDecision(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	title := stringArg(args, "title")
	decCtx := stringArg(args, "context")
	dec := stringArg(args, "decision")
	rationale := stringArg(args, "rationale")
	// [F1126-04] three-way report (received / missing / empty); the legacy
	// text stays the prefix. A whitespace-only value now counts as empty,
	// matching the seam's TrimSpace semantics.
	if errResult := requireArgs(args, "title, context, decision and rationale are required",
		"title", "context", "decision", "rationale"); errResult != nil {
		return errResult, nil
	}

	if reason := checkDecisionNoise(title, decCtx, dec, rationale); reason != "" {
		return mcp.NewToolResultError("invalid params: " + reason), nil
	}
	if errResult := repoNameArgError(stringArg(args, "repo_name")); errResult != nil {
		return errResult, nil
	}

	p := decision.LogParams{
		Title:          title,
		Context:        decCtx,
		Decision:       dec,
		Rationale:      rationale,
		RepoName:       stringArg(args, "repo_name"),
		Alternatives:   stringArg(args, "alternatives"),
		Source:         decision.SourceManual,
		ActorSessionID: s.auditSessionID(ctx),
		// ConfirmedByHuman is deliberately left at its false zero value: this
		// tool has no confirmation gate of its own (see its description
		// above — "the tool has no confirmation gate of its own"), so
		// calling it does not prove a human confirmed anything. true is
		// reserved for a future real human-confirmation gate (GTD 41ef0520);
		// no MCP path is entitled to set it yet.
	}
	if raw := stringArg(args, "project_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return mcp.NewToolResultError(errMsgInvalidProjectIDUUID), nil
		}
		p.ProjectID = &id
	}
	if raw := stringArg(args, "task_id"); raw != "" {
		id, errResult := s.resolveTaskID(ctx, raw)
		if errResult != nil {
			return errResult, nil
		}
		p.TaskID = &id
		// [F0930-19] Write the resolved full UUID back into args, same D14
		// in-place-mutation contract the seam's pass-0 uses (toolspec.go),
		// applied here by hand: log_decision is a raw ms.AddTool
		// registration and never enters the seam. Without this,
		// autoLogMiddleware's project_id enrichment (middleware_autolog.go,
		// reads args["task_id"] after this handler returns) would still see
		// the caller's raw prefix and silently fail to resolve it.
		args["task_id"] = id.String()
	}

	d, err := s.decision.Log(ctx, p)
	if err != nil {
		return storeErrorResult("logging decision", err), nil
	}
	s.launchAtomize("decisions", d.ID, d.Decision+" "+d.Rationale)
	return jsonText(ackDecision(wrapUntrustedDecision(d)))
}

// handleListDecisions implements the P3.0a Stage B truth table:
//   - invalid project_id UUID -> tool error, store never called
//   - project_id and repo_name both given -> project wins (repo_name dropped)
//   - repo_name only -> filtered by repo
//   - neither -> workspace-wide
//   - project not owned / nonexistent -> [] (store's workspace scoping and
//     the WHERE project_id = ? predicate both fail closed, no error)
//   - include_auto omitted or non-bool -> boolArg fails closed to false
//   - include_auto=true -> manual + auto
func (s *Server) handleListDecisions(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	limit, errResult := optionalIntArg(args, "limit") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}
	if limit <= 0 {
		limit = defaultListDecisionsLimit
	}
	if limit > maxListDecisionsLimit {
		slog.Warn("list_decisions limit clamped", "requested", limit, "max", maxListDecisionsLimit)
		limit = maxListDecisionsLimit
	}
	// [F0930-13] offset: <0 -> 0, mirrors listPageBounds (tools_gtd.go).
	offset, errResult := optionalIntArg(args, "offset") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}
	if offset < 0 {
		offset = 0
	}

	// limit+1 detects has_more without a second COUNT query — same trick as
	// handleListTasks/handleListProjects/handleListGoals.
	p := decision.ListParams{
		RepoName:    stringArg(args, "repo_name"),
		IncludeAuto: boolArg(args, "include_auto"),
		Limit:       limit + 1,
		Offset:      offset,
	}
	if raw := stringArg(args, "project_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return mcp.NewToolResultError(errMsgInvalidProjectIDUUID), nil
		}
		p.ProjectID = &id
		p.RepoName = "" // project wins over repo_name when both are given
	}

	decisions, err := s.decision.List(ctx, p)
	if err != nil {
		return storeErrorResult("loading decisions", err), nil
	}
	hasMore := len(decisions) > int(limit)
	if hasMore {
		decisions = decisions[:limit]
	}
	if decisions == nil {
		decisions = []db.Decision{} // list tools MUST return [] not null — a nil slice serializes to JSON null
	}
	// [F1207-01] summary defaults to true; only an explicit false opts into
	// the full record.
	summaryMode := true
	if v, ok := args["summary"].(bool); ok {
		summaryMode = v
	}
	wrapped := wrapUntrustedDecisions(decisions)
	var kept any
	var returned int
	var truncatedByBudget bool
	if summaryMode {
		rows, truncated := truncateListByRuneBudget(toDecisionSummaries(wrapped, p.IncludeAuto), listRuneBudget)
		kept, returned, truncatedByBudget = rows, len(rows), truncated
	} else {
		// [F0930-11] Rune-budget pass, same as the other three list tools.
		rows, truncated := truncateListByRuneBudget(wrapped, listRuneBudget)
		kept, returned, truncatedByBudget = rows, len(rows), truncated
	}
	hasMore = hasMore || truncatedByBudget
	return jsonText(map[string]any{
		"decisions":           kept,
		"returned":            returned,
		"limit":               limit,
		"offset":              offset,
		"has_more":            hasMore,
		"truncated_by_budget": truncatedByBudget,
	})
}
