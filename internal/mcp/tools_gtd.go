package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// githubPRURLRe and commitSHARe are canonical definitions in the shared
// internal/validator and internal/gtd packages respectively. Package-level
// aliases keep call-sites in this file unchanged while eliminating duplication.
var (
	githubPRURLRe = validator.GitHubPRURLRe
	commitSHARe   = gtd.CommitSHARe
)

// resolveAssignee resolves a raw "assignee" value to a canonical actor via
// gtd.NormalizeActor. Empty input is allowed (many tasks start unowned) and
// resolves to "". Returns a non-empty error message on validation failure —
// whitelist, not blacklist (LLM tool input is adversarial; an unvalidated
// assignee corrupts the "who is working on what" audit trail).
func resolveAssignee(raw string) (string, string) {
	if raw == "" {
		return "", ""
	}
	normalized, err := gtd.NormalizeActor(raw)
	if err != nil {
		// [F170-08] Routed through inputErrorText rather than left as a bare
		// err.Error(): NormalizeActor rejects the caller's OWN assignee
		// argument against a fixed allowlist, so echoing it is correct and
		// deliberate — inputErrorText's contract. The text is byte-identical;
		// what changes is that the judgement is now stated instead of left for
		// the next reader (and for the provenance gate) to infer. This one
		// call site covers add_task, begin_task, plan and worksession, which
		// all reach it through resolveAssigneeArg.
		return "", inputErrorText("", err)
	}
	return normalized, ""
}

// resolveAssigneeArg is the map[string]any-args variant of resolveAssignee,
// kept for the other tools_*.go files (tools_plan.go, tools_worksession.go —
// out of scope for this seam pilot) that still read args via stringArg.
func resolveAssigneeArg(args map[string]any) (string, string) {
	return resolveAssignee(stringArg(args, "assignee"))
}

// parseImportance validates the optional "importance" value (1=high, 2=med,
// 3=low), shared by add_task and update_task so the range check isn't
// duplicated. Returns (nil, "") when raw <= 0 (not provided), or a non-empty
// error message on an out-of-range value.
func parseImportance(raw int32) (*int16, string) {
	if raw <= 0 {
		return nil, ""
	}
	if raw > 3 {
		return nil, "importance must be 1, 2, or 3"
	}
	v := int16(raw)
	return &v, ""
}

// errMsgInvalidPRURL is the shared validation message for pr_url, hoisted to
// a package-level constant because add_task (applyBranchAndPR), update_task
// (applyBranchAndPRUpdate), and begin_task (validateBeginTaskLinkageArgs)
// all enforce the identical rule (goconst). branch_name's own error messages
// come straight from validator.ValidateBranchName — the single shared
// implementation with the HTTP path (gtd_handler.go) — rather than being
// hand-duplicated as constants here (sprint 8-7 gap E).
const errMsgInvalidPRURL = "pr_url must be a valid GitHub PR URL (https://github.com/owner/repo/pull/N)"

// applyBranchAndPR validates and sets branch_name and pr_url on a CreateTaskParams.
// Returns a non-empty error message on validation failure.
func applyBranchAndPR(branchName, prURL string, p *gtd.CreateTaskParams) string {
	if branchName != "" {
		if msg := validator.ValidateBranchName(branchName); msg != "" {
			return msg
		}
		p.BranchName = &branchName
	}
	if prURL != "" {
		if !githubPRURLRe.MatchString(prURL) {
			return errMsgInvalidPRURL
		}
		p.PRUrl = &prURL
	}
	return ""
}

// applyBranchAndPRUpdate validates and sets branch_name and pr_url on an
// UpdateTaskParams. nil means the caller didn't pass the arg at all (leave
// unchanged); a non-nil pointer to an explicit empty string clears the field.
// Returns a non-empty error message on validation failure.
func applyBranchAndPRUpdate(branchName, prURL *string, p *gtd.UpdateTaskParams) string {
	if branchName != nil {
		bn := *branchName
		if bn != "" {
			if msg := validator.ValidateBranchName(bn); msg != "" {
				return msg
			}
		}
		p.BranchName = branchName
	}
	if prURL != nil {
		pu := *prURL
		if pu != "" && !githubPRURLRe.MatchString(pu) {
			return errMsgInvalidPRURL
		}
		p.PRUrl = prURL
	}
	return ""
}

// maxPendingDeletions caps the number of valid (non-expired) delete tokens
// held simultaneously PER KIND — task and project pending
// deletions are counted separately, so filling one kind's 256 slots (e.g.
// with legitimate delete_task previews, every MCP caller has list_tasks
// access) cannot block the other kind's step 1. Combined live entries can
// therefore reach up to 512 (256 task + 256 project) — an accepted
// tradeoff for an in-memory sync.Map of small structs, not a
// memory-constrained resource. Prevents a loop caller from growing the map
// without bound if tokens are issued faster than they expire.
const maxPendingDeletions = 256

func (s *Server) registerGTDTools(ms *server.MCPServer) {
	s.addTool(ms, mcp.NewTool(
		"list_projects",
		// [F170-04] The description no longer says "all": it used to, while
		// the handler now returns a page. A tool whose description overstates
		// what it returns is worse than an uncapped one — the caller stops
		// looking for the rest.
		mcp.WithDescription("Returns one page of active projects, highest priority first. "+
			"Response includes limit/offset/returned/has_more; re-call with offset to page. "+
			"description is projected to 500 runes with description_truncated=true when cut — "+
			"call get_project for the full text before writing it back; NEVER pass a "+
			"truncated list value into update_project (it REPLACES the stored value entirely). "+
			"truncated_by_budget=true means this page also stopped early due to response size, "+
			"independent of has_more — re-call with a smaller limit to keep paging. Read-only."),
		mcp.WithNumber("limit", mcp.Description("Max results per page (default 50, max 200)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), seam(s, "list_projects", s.handleListProjects))

	s.addTool(
		ms, mcp.NewTool(
			"create_project",
			mcp.WithDescription("Creates a new project."),
			mcp.WithString("name", mcp.Description("Short slug identifier"), mcp.Required()),
			mcp.WithString("title", mcp.Description("Display title"), mcp.Required()),
			mcp.WithString("area", mcp.Description("Work area (e.g. engineering, personal)"), mcp.Required()),
			mcp.WithString("description", mcp.Description("Detailed description")),
			mcp.WithString("goal_id", mcp.Description("Parent goal UUID")),
			mcp.WithNumber("priority", mcp.Description("Priority 1-5, lower is higher")),
			mcp.WithString("repo_name", mcp.Description("VCS repository slug to link this project (e.g. wayneblacktea)")),
		), seam(s, "create_project", s.handleCreateProject),
		requiredMsg("name", "name, title and area are required"),
		requiredMsg("title", "name, title and area are required"),
		requiredMsg("area", "name, title and area are required"),
		uuidArgs("goal_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"update_project",
			mcp.WithDescription("Updates mutable fields of a project. All params except project_id are optional. "+
				"Omitted params preserve the existing value. Use update_project_status to change status only."),
			mcp.WithString("project_id", mcp.Description("Project UUID"), mcp.Required()),
			mcp.WithString("title", mcp.Description("Updated display title"), mcp.MaxLength(500)),
			mcp.WithString("description", mcp.Description(
				"Updated description. REPLACES the stored value entirely — no append/merge; "+
					"omit to leave unchanged.",
			), mcp.MaxLength(5000)),
			mcp.WithString("area", mcp.Description("Work area (e.g. engineering, personal)")),
			mcp.WithNumber("priority", mcp.Description("Priority 1-5, lower is higher")),
			mcp.WithString("status",
				mcp.Description("New status: active, completed, archived, or on_hold"),
				mcp.Enum("active", "completed", "archived", "on_hold")),
			mcp.WithString("goal_id", mcp.Description("Parent goal UUID (empty string clears the link)")),
			mcp.WithString("repo_name", mcp.Description("VCS repository slug (empty string clears the link)")),
		), seam(s, "update_project", s.handleUpdateProject),
		uuidArgs("project_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"list_tasks",
			mcp.WithDescription("Lists tasks, optionally filtered by project and status. "+
				"Supports pagination via limit and offset. "+
				"Set summary=false to receive full task objects instead of compact summaries "+
				// [F1210-05]
				"(description/context clipped to 500 runes, flagged description_truncated/context_truncated; no checklist; "+
				"full text: expand_tools gtd, get_task; NEVER update_task with clipped text). "+
				"Response also carries a truncated_by_budget flag, independent of has_more: "+
				"true means this page stopped early due to response size — re-call with a "+
				"smaller limit (same offset) to keep paging; do not assume the returned rows "+
				"are the complete result."),
			mcp.WithString("project_id", mcp.Description("Filter by project UUID")),
			mcp.WithBoolean("summary", mcp.Description("Return compact task summaries (default true); false → full task objects")),
			mcp.WithString("status",
				mcp.Description("Filter by status (default: active = pending + in_progress; all = every status)"),
				mcp.Enum("active", "all", "pending", "in_progress", "completed", "cancelled")),
			mcp.WithNumber("limit", mcp.Description("Max results per page (default 10, max 100)")),
			mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
			// No mcp.Enum here: the vocabulary lives in the task_areas table
			// so that adding one costs an INSERT rather than a redeploy
			// (migration 000079). An enum baked into the schema would put the
			// redeploy straight back.
			mcp.WithString("area", mcp.Description("Filter by area slug; read wayneblacktea://gtd/areas for the list and counts")),
			mcp.WithString("q",
				mcp.Description("Case-insensitive title substring 2-200 chars"),
				mcp.MinLength(2), mcp.MaxLength(200)),
		), seam(s, "list_tasks", s.handleListTasks),
		uuidArgs("project_id"),
	)

	// Description budget: add_task is in the always-visible core tool set
	// (toolgroups.go), so every param description here is paid by every client
	// on every tools/list. Field semantics (priority-vs-importance, kind
	// values, the assignee allowlist) moved to mcpProtocolAppendix ("Per-tool
	// detail", tools_onboarding.go) — keep only the imperative trigger and the
	// bare field meanings here.
	s.addTool(
		ms, mcp.NewTool(
			"add_task",
			mcp.WithDescription(
				"Creates a task optionally under a project. See initial_instructions "+
					"(Per-tool detail) for kind values, the assignee allowlist, and "+
					"priority-vs-importance.",
			),
			mcp.WithString("title", mcp.Description("Task title"), mcp.Required()),
			mcp.WithString("project_id", mcp.Description("Parent project UUID")),
			mcp.WithString("description", mcp.Description("Task details")),
			// mcp.MaxLength(100) is a defensive client-side upper bound
			// (LLM tool input is hostile) against an unbounded assignee string
			// reaching this handler. It is NOT the
			// validation authority: gtd.NormalizeActor's canonical-actor
			// allowlist (handleAddTask below) still rejects any raw value that
			// isn't a known actor/alias regardless of length, so an
			// mcp-go-runtime bypass of this hint (it's advisory-only, per
			// tools_worksession.go's established pattern) still fails closed.
			// noMaxLength("assignee") below keeps the seam from enforcing this
			// hint server-side, preserving that established pattern.
			// [F1126-05] The schema advertises the canonical actors as an enum
			// (single source of truth: gtd.CanonicalActors); noEnum("assignee")
			// below keeps the seam from rejecting the aliases NormalizeActor
			// still accepts. The description is just "Owner" because the enum
			// now carries the values (core schema byte budget).
			mcp.WithString("assignee", mcp.Description("Owner"), mcp.Enum(gtd.CanonicalActors...), mcp.MaxLength(100)),
			mcp.WithNumber("priority", mcp.Description("Priority 1-5, lower runs first")),
			mcp.WithNumber("importance", mcp.Description("Importance 1-3, 1=high")),
			mcp.WithString("context", mcp.Description("Why this task came up")),
			mcp.WithString("kind",
				mcp.Description("Task kind, default general"),
				mcp.Enum("general", "fix-pr", "feature", "refactor", "research", "chore")),
			mcp.WithString("branch_name", mcp.Description("Git branch name")),
			mcp.WithString("pr_url", mcp.Description("GitHub PR URL")),
			mcp.WithString("due_date", mcp.Description("Required. RFC3339, e.g. 2026-12-31T00:00:00Z")),
			// mcp.Required() and not just the word "Required" in the text —
			// due_date one line above says "Required." with no such marker,
			// and 14% of open rows have it empty. A classification that empty
			// cannot answer "how many are left", which is the only reason this
			// column exists.
			mcp.WithString("area", mcp.Description("Area slug; read wayneblacktea://gtd/areas for the list"), mcp.Required()),
		), seam(s, "add_task", s.handleAddTask),
		uuidArgs("project_id"),
		noMaxLength("assignee"),
		noEnum("assignee"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"complete_task",
			mcp.WithDescription(
				"Marks task completed and records artifact. "+
					"If artifact is a GitHub PR URL (https://github.com/.../pull/N) it is also stored as pr_url. "+
					"If artifact is a 40-character hex SHA it is appended to commit_shas.",
			),
			// [F0930-22] core-tool description now names the prefix shortcut
			// directly (used to live only in mcpProtocolAppendix).
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("artifact", mcp.Description("Link or note for the output (PR URL or commit SHA auto-detected)")),
			// [F1224-141] [F1224-143] the enum rejects bad values at the seam,
			// before the task is completed.
			mcp.WithString("result", mcp.Description("Real outcome; omit if unknown"), mcp.Enum("success", "failure", "partial")),
		), seam(s, "complete_task", s.handleCompleteTask),
		uuidArgs("task_id"),
	)

	s.addTool(ms, mcp.NewTool(
		"list_goals",
		// [F170-05] See list_projects above for why "all" had to go.
		mcp.WithDescription("Returns one page of active goals ordered by due date. "+
			"Response includes limit/offset/returned/has_more; re-call with offset to page. "+
			"description is projected to 500 runes with description_truncated=true when cut — "+
			"this is currently the only way to read a goal's description, so a truncated value "+
			"is NOT the full stored text. "+
			"truncated_by_budget=true means this page also stopped early due to response size, "+
			"independent of has_more — re-call with a smaller limit to keep paging. Read-only."),
		mcp.WithNumber("limit", mcp.Description("Max results per page (default 50, max 200)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), seam(s, "list_goals", s.handleListGoals))

	s.addTool(
		ms, mcp.NewTool(
			"create_goal",
			mcp.WithDescription("Creates a new goal."),
			mcp.WithString("title", mcp.Description("Goal title"), mcp.Required()),
			mcp.WithString("area", mcp.Description("Life area (e.g. career, health, personal)"), mcp.Required()),
			mcp.WithString("description", mcp.Description("Detailed description")),
			mcp.WithString("due_date", mcp.Description("Target date in RFC3339 format (e.g. 2026-12-31T00:00:00Z)")),
		), seam(s, "create_goal", s.handleCreateGoal),
		requiredMsg("title", "title and area are required"),
		requiredMsg("area", "title and area are required"),
	)

	s.registerGoalMutationTools(ms)

	// Description budget: update_task is in the always-visible core tool set
	// (toolgroups.go) — same rule as add_task above. Omitted-field semantics
	// and the empty-string-clears convention moved to mcpProtocolAppendix
	// ("Per-tool detail", tools_onboarding.go).
	s.addTool(
		ms, mcp.NewTool(
			"update_task",
			mcp.WithDescription("Updates mutable fields of a task; all params except task_id are optional "+
				"and omitted ones keep their value. Use complete_task, NEVER update_task, to mark a task completed. See "+
				"initial_instructions (Per-tool detail) for the full omission/clear semantics per field."),
			// [F0930-22] core-tool description now names the prefix shortcut
			// directly (used to live only in mcpProtocolAppendix).
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("status",
				mcp.Description("pending | in_progress | cancelled"),
				mcp.Enum("pending", "in_progress", "cancelled")),
			mcp.WithString("title", mcp.Description("Updated title"), mcp.MaxLength(2000)),
			mcp.WithString("description", mcp.Description(
				"Updated details. REPLACES the stored value entirely — no append/merge; "+
					// [F1210-05]
					"omit to leave unchanged. Never truncated list text.",
			), mcp.MaxLength(10000)),
			mcp.WithNumber("priority", mcp.Description("Priority 1-5, lower runs first")),
			mcp.WithNumber("importance", mcp.Description("Importance 1-3, 1=high")),
			// [F1126-05] enum + short description, same reasoning as add_task.
			mcp.WithString("assignee", mcp.Description("Owner"), mcp.Enum(gtd.CanonicalActors...), mcp.MaxLength(200)),
			mcp.WithString("due_date", mcp.Description("RFC3339, e.g. 2026-12-31T00:00:00Z")),
			mcp.WithString("context", mcp.Description("Discussion background. Never truncated list text."), // [F1210-05]
				mcp.MaxLength(10000)),
			mcp.WithString("kind",
				mcp.Description("Task kind"),
				mcp.Enum("general", "fix-pr", "feature", "refactor", "research", "chore")),
			mcp.WithString("branch_name", mcp.Description("Git branch name, empty clears")),
			mcp.WithString("pr_url", mcp.Description("GitHub PR URL, empty clears")),
			mcp.WithString("area", mcp.Description(
				"Reclassify the task. Must name an area from wayneblacktea://gtd/areas; omit to keep it.",
			)),
			// [F1011-14] Not Required: omitting it must stay legal, it leaves
			// the stored project alone. Empty-clears and the must-exist rule
			// live in mcpProtocolAppendix, same split as branch_name / pr_url.
			mcp.WithString("project_id", mcp.Description("Project UUID to move the task into, empty clears")),
		), seam(s, "update_task", s.handleUpdateTask),
		uuidArgs("task_id"),
		// assignee's MaxLength(200) is advisory-only (see add_task's
		// identical rationale above) — gtd.NormalizeActor's allowlist is the
		// real authority regardless of length.
		noMaxLength("assignee"),
		noEnum("assignee"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"update_project_status",
			mcp.WithDescription("Updates the status of a project."),
			mcp.WithString("project_id", mcp.Description("Project UUID"), mcp.Required()),
			mcp.WithString("status",
				mcp.Description("New status: active, completed, archived, or on_hold"),
				mcp.Required(),
				// [F1003-01] Matches update_project's status Enum (tools_gtd.go:190)
				// verbatim, so registerToolSpec's pass B now rejects an invalid value
				// at the seam instead of only at handleUpdateProjectStatus's
				// switch-default below.
				mcp.Enum("active", "completed", "archived", "on_hold")),
		), seam(s, "update_project_status", s.handleUpdateProjectStatus),
		uuidArgs("project_id"),
	)

	s.addTool(ms, mcp.NewTool(
		"get_project",
		mcp.WithDescription("Returns a project by name with its recent decisions."),
		mcp.WithString("name", mcp.Description("Project slug name"), mcp.Required()),
	), seam(s, "get_project", s.handleGetProject))

	s.addTool(
		ms, mcp.NewTool(
			"log_activity",
			mcp.WithDescription("Records an activity log entry for a project."),
			mcp.WithString("actor", mcp.Description("Who did the action (e.g. claude-code, human)"), mcp.Required()),
			mcp.WithString("action", mcp.Description("What was done"), mcp.Required()),
			mcp.WithString("project_id", mcp.Description("Project UUID (optional)")),
			mcp.WithString("notes", mcp.Description("Additional notes")),
		), seam(s, "log_activity", s.handleLogActivity),
		requiredMsg("actor", "actor and action are required"),
		requiredMsg("action", "actor and action are required"),
		uuidArgs("project_id"),
	)

	s.addTool(ms, mcp.NewTool(
		"get_upcoming_work",
		mcp.WithDescription(
			"Returns pending/in-progress tasks grouped into today, tomorrow, day_after, "+
				"upcoming, and unscheduled_important buckets. Use to plan the next work "+
				"session or surface high-importance tasks that have no due date.",
		),
		mcp.WithNumber("days", mcp.Description("How many days ahead to include (1-14, default 7)")),
	), seam(s, "get_upcoming_work", s.handleGetUpcomingWork))

	s.addTool(
		ms, mcp.NewTool(
			"delete_task",
			mcp.WithDescription(
				"Permanently deletes a task. TWO-STEP: first call with only task_id "+
					"returns {deletion_token, expires_at}; second call MUST include "+
					"confirm=true and deletion_token to perform the delete. Tokens "+
					"expire after 60s and MUST be confirmed from the same MCP session "+
					"that issued them — a token cannot be handed off to a different "+
					"session/connection to complete the delete.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithBoolean("confirm", mcp.Description("Set true on the second call to actually delete")),
			mcp.WithString("deletion_token", mcp.Description("Token returned by the first call; required when confirm=true")),
		), seam(s, "delete_task", s.handleDeleteTask),
		uuidArgs("task_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"delete_project",
			mcp.WithDescription(
				"Permanently deletes a project AND every task under it. TWO-STEP: first "+
					"call with only project_id returns {deletion_token, expires_at, "+
					"tasks_to_delete} — check that count before confirming; second call "+
					"MUST include confirm=true and deletion_token to perform the delete. "+
					"Tokens expire after 60s and MUST be confirmed from the same MCP "+
					"session that issued them. References to the project from activity "+
					"log, decisions, knowledge items, session handoffs and work sessions "+
					"are cleared rather than deleted — those outlive the project.",
			),
			mcp.WithString("project_id", mcp.Description("Project UUID"), mcp.Required()),
			mcp.WithBoolean("confirm", mcp.Description("Set true on the second call to actually delete")),
			mcp.WithString("deletion_token", mcp.Description("Token returned by the first call; required when confirm=true")),
		), seam(s, "delete_project", s.handleDeleteProject),
		uuidArgs("project_id"),
	)

	// [F191-07] restore_project — see handleRestoreProject (tools_gtd_restore.go).
	s.addTool(
		ms, mcp.NewTool(
			"restore_project",
			mcp.WithDescription(
				"Restores a project (and its tasks) that delete_project removed within the "+
					"last 30 days. Single-step — nothing is deleted by this call. Fails if the "+
					"id or name is already in use, or if no deletion is found within the "+
					"retention window. Known limitation: does not restore references cleared "+
					"by the original delete (activity log, decisions, knowledge items, session "+
					"handoffs, work sessions, vision items) — only the project and task rows.",
			),
			mcp.WithString("project_id", mcp.Description("Project UUID to restore"), mcp.Required()),
		), seam(s, "restore_project", s.handleRestoreProject),
		uuidArgs("project_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"task_checklist_add_item",
			mcp.WithDescription(
				"Appends a new checklist item to a task. Returns the full updated checklist. "+
					"Use to track sub-steps or acceptance criteria for a task.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("title", mcp.Description("Item title (max 500 chars)"), mcp.Required(), mcp.MaxLength(500)),
			mcp.WithString("file_ref", mcp.Description("Optional file path reference (max 2000 chars)"), mcp.MaxLength(2000)),
			mcp.WithString("notes", mcp.Description("Optional notes (max 2000 chars)"), mcp.MaxLength(2000)),
		), seam(s, "task_checklist_add_item", s.handleChecklistAddItem),
		uuidArgs("task_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"task_checklist_toggle",
			mcp.WithDescription(
				"Partially updates a checklist item (done flag, title, notes, evidence_url). "+
					"Returns the full updated checklist.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("item_id", mcp.Description("Checklist item UUID"), mcp.Required()),
			mcp.WithBoolean("done", mcp.Description("Mark item done (true) or undone (false)"), mcp.Required()),
			mcp.WithString("evidence_url", mcp.Description("Optional URL or note proving the item is done"), mcp.MaxLength(2000)),
		), seam(s, "task_checklist_toggle", s.handleChecklistToggle),
		uuidArgs("task_id", "item_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"task_checklist_complete",
			mcp.WithDescription(
				"DEPRECATED: prefer task_checklist_toggle(item_id, done=true) — same effect, kept "+ // [F0929-61]
					"for compatibility. Shorthand for marking a checklist item done=true and recording "+
					"completed_at=now. Returns the full updated checklist.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("item_id", mcp.Description("Checklist item UUID"), mcp.Required()),
		), seam(s, "task_checklist_complete", s.handleChecklistComplete),
		uuidArgs("task_id", "item_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"get_task",
			mcp.WithDescription(
				"Returns a single task by UUID. Status-agnostic — retrieves pending, "+
					"in_progress, completed, and cancelled tasks. Use list_tasks for "+
					"filtered bulk retrieval.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
		), seam(s, "get_task", s.handleGetTask),
		uuidArgs("task_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"set_task_status",
			mcp.WithDescription(
				"Transitions a task to a new status, including reopen (completed/cancelled → pending/in_progress). "+
					"Same-to-same status is an idempotent no-op. Allowed transitions: "+
					"pending↔in_progress, pending→completed/cancelled, in_progress→completed/cancelled, "+
					"completed/cancelled→pending/in_progress/completed/cancelled. "+
					"IMPORTANT: This tool MUST NOT call record_outcome or evaluate_outcome — "+
					"outcome recording stays exclusively in those tools. Reopen→re-complete records no outcome.",
			),
			mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
			mcp.WithString("status",
				mcp.Description("New status"),
				mcp.Required(),
				mcp.Enum("pending", "in_progress", "completed", "cancelled")),
		), seam(s, "set_task_status", s.handleSetTaskStatus),
		uuidArgs("task_id"),
	)

	s.addTool(ms, mcp.NewTool(
		"begin_task",
		mcp.WithDescription(
			"Atomically marks a task in_progress, logs a work_session_started activity, "+
				"and returns the task with a branch_name_suggestion and work_session_id. "+
				"Call this INSTEAD of update_task when starting work on a task. "+
				"Optionally pass branch_name and/or pr_url to persist the linkage so "+
				"reconcile_merged_prs can auto-close the task on PR merge "+
				"(sprint feature/gtd-enforce-server-side GTD-fix 8/12).",
		),
		mcp.WithString("task_id", mcp.Description("Task UUID (accepts an 8+ char unique prefix)"), mcp.Required()),
		mcp.WithString("branch_name",
			mcp.Description("Optional git branch name to persist on the task (e.g. feature/my-feature). "+
				"Pass this when you already know the branch so the task can be linked for auto-close.")),
		mcp.WithString("pr_url",
			mcp.Description("Optional GitHub PR URL to persist on the task (e.g. https://github.com/org/repo/pull/123). "+
				"Pass this once the PR is open so reconcile_merged_prs can match on merge.")),
		mcp.WithString("assignee",
			mcp.Description("Who is starting this task. Required unless the task already has an assignee — "+
				"a task cannot enter in_progress without a known owner (p6-7)."),
			// [F1126-05] enum from gtd.CanonicalActors; noEnum on the seam call
			// below keeps alias/case-insensitive input accepted.
			mcp.Enum(gtd.CanonicalActors...)),
	// begin_task's task_id is intentionally NOT uuidArgs-marked: handleBeginTask
	// keeps its own inline uuid.Parse so it can embed the parse error verbatim
	// ("invalid task_id: <err>") — the documented exception on requireUUIDArg's
	// doc comment (server.go) for handlers whose message needs the underlying
	// parse error. task_id's pre-existing mcp.Required() still makes the seam
	// reject a wholly-missing/empty task_id with "task_id is required" before
	// the handler runs; only a malformed-but-non-empty task_id now reaches the
	// hand-written uuid.Parse and its dynamic message.
	), seam(s, "begin_task", s.handleBeginTask), noEnum("assignee"))
}

// Read-time bounds for db.Task/db.Project's free-text fields, applied by
// wrapUntrustedTask/wrapUntrustedProject before jsonText — U13.
// Write-time caps on these fields are
// inconsistent across tools today (update_task.title has mcp.MaxLength(500),
// add_task.title has none at all), so these read-time bounds intentionally
// sit ABOVE every existing write cap — they exist to stop marker-stuffing /
// pathological-growth content from reaching an unbounded read, not to
// replicate the session-start token-diet get_today_context enforces via
// taskTitleMaxRunes/projectTitleMaxRunes (tools_context.go, a DIFFERENT,
// much smaller cap for a DIFFERENT, budget-constrained payload). Legitimate
// content on a get_task/get_project-class full read should never hit these.
//
// [F170-19] commitSHAMaxRunes bounds each CommitSHAs entry, sized like
// atomKeywordMaxRunes (tools_atom.go). A real SHA is 40 runes, so this never
// touches a legitimate value.
const (
	gtdTitleMaxRunes  = 2000
	gtdBodyMaxRunes   = contextpack.ModelFieldMaxRunes // one cap for MCP bodies and context pack fields [PR217 R2-S1] [F1204-07]
	commitSHAMaxRunes = 200
)

// wrapUntrustedTask returns a copy of t with every free-text field
// clipSafe'd (bounded + boundary-marker-neutralised) — U13. Mirrors
// wrapUntrustedArchSnapshot's (tools_arch.go) and wrapUntrustedDecision's
// (tools_decision.go) copy-not-mutate contract. nil in, nil out.
//
// Checklist is deliberately NOT touched here: it is raw JSON bytes ([]byte)
// encoding a []gtd.ChecklistItem, so it needs a JSON walk rather than a
// clipSafe(string) call; get_task does that in checklistForResponse. Assignee
// is left as-is: gtd.NormalizeActor is a whitelist, not free text.
//
// [SEC171-19] BranchName/PRUrl are now clipped. A prior version of this
// comment claimed validator.ValidateBranchName/githubPRURLRe shape-constrain
// them at write time and left them untouched on that basis — false:
// ValidateBranchName (internal/validator/branch_name.go) only rejects
// length>255 and control characters, and githubPRURLRe's owner/repo segments
// are `[^/]+`. Neither rejects a printable, no-slash, control-character-free
// forged boundary marker; verified end to end (update_task accepts it,
// get_task echoes it back neutralised) — see
// TestSEC171_19_UpdateTaskThenGetTaskNeutralisesBranchName. [F1124-15]
//
// [SEC171-09] Artifact is clipped for the same class of reason: the claim
// that applyArtifactSideEffects/validateBeginTaskLinkageArgs shape-constrain
// it was also false — complete_task (handleCompleteTask) stores the
// caller's raw artifact string BEFORE applyArtifactSideEffects runs, and
// that function has no rejection branch. See the field's own comment below.
func wrapUntrustedTask(t *db.Task) *db.Task {
	if t == nil {
		return nil
	}
	out := *t
	out.Title = clipSafe(t.Title, gtdTitleMaxRunes)
	if t.Description.Valid {
		out.Description.String = clipSafe(t.Description.String, gtdBodyMaxRunes)
	}
	if t.Context.Valid {
		out.Context.String = clipSafe(t.Context.String, gtdBodyMaxRunes)
	}
	// [SEC171-19] See wrapUntrustedTask's doc comment: write-time validation
	// does not shape-constrain these against a printable, no-slash forged
	// marker. gtdTitleMaxRunes is 2000 and validator.MaxBranchNameLen
	// is 255 (line refs dropped — they rot; find the consts by name) [F1124-16], so for branch_name the
	// write-time cap always binds first and this clip only neutralises.
	if t.BranchName.Valid {
		out.BranchName.String = clipSafe(t.BranchName.String, gtdTitleMaxRunes)
	}
	if t.PRUrl.Valid {
		out.PRUrl.String = clipSafe(t.PRUrl.String, gtdTitleMaxRunes)
	}
	// [SEC171-09] Artifact IS clipped now: complete_task stores the caller's
	// raw artifact string (handleCompleteTask, tools_gtd.go) BEFORE
	// applyArtifactSideEffects ever runs, and that function only decides
	// whether to ALSO set pr_url/commit_shas — it has no rejection path, so a
	// non-matching artifact (anything that isn't a PR URL or a 40-hex SHA)
	// reaches the store completely unconstrained. gtdBodyMaxRunes matches the
	// schema description ("Link or note for the output") rather than
	// gtdTitleMaxRunes, since a legitimate note-shaped value can be longer
	// than a title.
	if t.Artifact.Valid {
		out.Artifact.String = clipSafe(t.Artifact.String, gtdBodyMaxRunes)
	}
	// [F1124-11] clipSafeSlice (tools_atom.go) already returns nil for nil
	// input, so this len()>0 guard is belt-and-braces (defensive, not
	// load-bearing): `"commit_shas":null` stays null either way. Same note
	// as wrapUntrustedAtom (tools_atom.go).
	if len(t.CommitSHAs) > 0 {
		out.CommitSHAs = clipSafeSlice(t.CommitSHAs, commitSHAMaxRunes)
	}
	// Area is clipped too, same rationale as wrapUntrustedProject's Area
	// clip (F160-06): it is a plain, unvalidated field and "write-time
	// validation already constrains it" has been wrong before (SEC171-09).
	out.Area = clipSafe(t.Area, gtdTitleMaxRunes)
	return &out
}

// wrapUntrustedProject is wrapUntrustedTask's sibling for db.Project — see
// its doc comment for the shared rationale. Name is included alongside
// Title: unlike Task, a project's Name doubles as its lookup key
// (get_project(name)) but is still caller-supplied free text at
// create_project time, validated only by validator.IsValidRepoName's
// separate repo_name field, not Name itself.
//
// Area is clipped too — [F160-06]. It is a plain, unvalidated create_project
// argument (handleCreateProject only defaults it to "projects" when empty,
// never checks its content) that this function had silently left
// unprotected; caught by the reflective field-coverage test
// (u13_wrap_field_coverage_test.go), not noticed by hand. Status and
// RepoName are the two OTHER db.Project string fields and remain
// intentionally untouched — Status is a closed ProjectStatus enum
// (validated in handleUpdateProjectStatus) and RepoName is validated at write
// time (validator.IsValidRepoName, whose [A-Za-z0-9._/-] charset admits no
// boundary-marker character) — see that test's exemption list for both.
func wrapUntrustedProject(p *db.Project) *db.Project {
	if p == nil {
		return nil
	}
	out := *p
	out.Name = clipSafe(p.Name, gtdTitleMaxRunes)
	out.Title = clipSafe(p.Title, gtdTitleMaxRunes)
	if p.Description.Valid {
		out.Description.String = clipSafe(p.Description.String, gtdBodyMaxRunes)
	}
	out.Area = clipSafe(p.Area, gtdTitleMaxRunes)
	return &out
}

// wrapUntrustedGoal is wrapUntrustedTask's sibling for db.Goal — U13 Phase B
// (tools_gtd.go:1026/1047). Same
// copy-not-mutate contract, nil in/nil out.
//
// [F160-06] Area is now clipped too. The doc comment this replaces argued
// Area/Status were both safe to leave as-is because "neither list_goals nor
// create_goal's PENDING inventory entries flag them as needing this
// treatment" — that reasoning was itself the bug this dispatch's root-cause
// finding names: deciding whether to protect a field by consulting a
// hand-maintained list, rather than by checking whether the field is
// caller-supplied free text. create_goal's "area" argument has no write-time
// validation at all (gtd.CreateGoal passes it straight through), so it is
// exactly as caller-controlled as Title/Description. Status remains
// untouched: unlike Area, it genuinely is not caller-writable — CreateGoal
// never accepts a status argument and no update-goal-status tool exists, so
// the column stays at its DB default.
func wrapUntrustedGoal(g *db.Goal) *db.Goal {
	if g == nil {
		return nil
	}
	out := *g
	out.Title = clipSafe(g.Title, gtdTitleMaxRunes)
	if g.Description.Valid {
		out.Description.String = clipSafe(g.Description.String, gtdBodyMaxRunes)
	}
	if g.Area.Valid {
		out.Area.String = clipSafe(g.Area.String, gtdTitleMaxRunes)
	}
	return &out
}

// wrapUntrustedGoals maps wrapUntrustedGoal over a slice, mirroring
// wrapUntrustedDecisions' (tools_decision.go) same pattern for a []T sibling.
//
// [F160-03] Guarantees a non-nil return: nil/empty in, non-nil (possibly
// zero-length) []db.Goal out — make([]db.Goal, len(goals)) below returns a
// non-nil slice regardless of whether goals itself is nil, since len(nil)
// is 0. dashboard/overview (resources.go) depends on exactly this to keep
// the wire shape `"goals": []` rather than `"goals": null` when there are no
// goals — the guarantee lives HERE, in the function already producing it as
// a side effect of make(), not in a nil-check at the resource handler (which
// used to duplicate the check redundantly, one layer downstream of where it
// actually takes effect). TestF160_03_WrapUntrustedGoalsReturnsNonNilOnNilInput
// pins this directly.
func wrapUntrustedGoals(goals []db.Goal) []db.Goal {
	out := make([]db.Goal, len(goals))
	for i := range goals {
		out[i] = *wrapUntrustedGoal(&goals[i])
	}
	return out
}

const (
	// listPageDefaultLimit / listPageMaxLimit are the row-cap policy shared by
	// the list tools — the same 50 / 200 handleListTasks (:777) inlines.
	listPageDefaultLimit = 50
	listPageMaxLimit     = 200

	// listTasksDefaultLimit is list_tasks' own default page size — [F1207-02]
	// lowered from 50 to 20, then [F1208-70] to 10 (token diet R3): the 50-row
	// default cost ~12.8k chars per call. An explicit limit is still honoured
	// up to 100.
	listTasksDefaultLimit = 10
)

// listPageBounds applies that policy to a raw limit/offset pair — [F170-04].
//
// A helper rather than three more inline copies because F170-04/05/06 add
// three call sites at once and the three tools have to agree. handleListTasks
// keeps its own inline copy in this dispatch on purpose: it is the template
// two other parallel work-streams are copying from right now, and rewriting it
// underneath them would break all three at merge. Folding it in is a
// follow-up, not a silent drive-by.
// [F170-13] Returns int32, the width the store's paging API takes, so the
// three call sites hand the result straight through with no conversion. The
// earlier version returned int and each caller wrote int32(limit+1) — three
// narrowing conversions that gosec G115 flags as potential overflow, and
// correctly so: nothing in the TYPE said the value was bounded, only this
// function's body did. Returning int32 moves "cannot overflow" from a comment
// into the signature. limit is clamped to listPageMaxLimit here, so limit+1 at
// a call site is at most 201 and cannot wrap.
func listPageBounds(rawLimit, rawOffset int32) (limit, offset int32) {
	limit = rawLimit
	if limit <= 0 {
		limit = listPageDefaultLimit
	}
	if limit > listPageMaxLimit {
		limit = listPageMaxLimit
	}
	offset = rawOffset
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// handleListProjects returns one page of active projects.
//
// [F170-04] It used to return every active project, because neither this
// handler nor ListActiveProjects' SQL had any cap: the response size was
// whatever the projects table happened to be, and a caller could spend an
// arbitrary share of its own context window on one tool call. The response is
// now an OBJECT rather than a bare array — the page is only honest if the
// caller can see limit/offset/returned/has_more, and a truncated bare array
// looks exactly like a complete one.
// projectListItem is list_projects' wire row — [F0930-14]. Every db.Project
// field is spelled out rather than embedding db.Project, mirroring
// repoListItem's (tools_context.go) reasoning: an embedded struct that later
// grows its own MarshalJSON would promote that method here and silently drop
// description_truncated from the wire.
type projectListItem struct {
	ID                   uuid.UUID          `json:"id"`
	GoalID               pgtype.UUID        `json:"goal_id"`
	Name                 string             `json:"name"`
	Title                string             `json:"title"`
	Description          pgtype.Text        `json:"description"`
	DescriptionTruncated bool               `json:"description_truncated,omitempty"`
	Status               string             `json:"status"`
	Area                 string             `json:"area"`
	Priority             int32              `json:"priority"`
	CreatedAt            pgtype.Timestamptz `json:"created_at"`
	UpdatedAt            pgtype.Timestamptz `json:"updated_at"`
	WorkspaceID          pgtype.UUID        `json:"workspace_id"`
	RepoName             pgtype.Text        `json:"repo_name"`
}

// toProjectListItem projects a wrapUntrustedProject'd row into the list_projects
// wire shape, clipping Description a second time down to listDescriptionMaxRunes
// — [F0930-14]. list_projects has no summary mode (unlike list_tasks), so this
// is the only defense against one long-but-legitimate Description eating most
// of listRuneBudget on its own (a risk flagged when this budget was designed).
func toProjectListItem(p *db.Project) projectListItem {
	desc, truncated := clipListDescription(p.Description)
	return projectListItem{
		ID:                   p.ID,
		GoalID:               p.GoalID,
		Name:                 p.Name,
		Title:                p.Title,
		Description:          desc,
		DescriptionTruncated: truncated,
		Status:               p.Status,
		Area:                 p.Area,
		Priority:             p.Priority,
		CreatedAt:            p.CreatedAt,
		UpdatedAt:            p.UpdatedAt,
		WorkspaceID:          p.WorkspaceID,
		RepoName:             p.RepoName,
	}
}

func (s *Server) handleListProjects(ctx context.Context, args ListProjectsArgs) (*mcp.CallToolResult, error) {
	limit, offset := listPageBounds(args.Limit, args.Offset)

	// limit+1 detects has_more without a second COUNT query — same trick as
	// handleListTasks.
	projects, err := s.gtd.ActiveProjectsPage(ctx, limit+1, offset)
	if err != nil {
		return storeErrorResult("loading projects", err), nil
	}
	hasMore := len(projects) > int(limit)
	if hasMore {
		projects = projects[:limit]
	}
	// make() with an explicit length: a nil slice marshals to JSON null, and
	// list tools MUST return [].
	out := make([]projectListItem, len(projects))
	for i := range projects {
		out[i] = toProjectListItem(wrapUntrustedProject(&projects[i]))
	}
	// [F0930-11] Rune-budget pass, same as list_tasks.
	kept, truncatedByBudget := truncateListByRuneBudget(out, listRuneBudget)
	hasMore = hasMore || truncatedByBudget
	return jsonText(map[string]any{
		"projects":            kept,
		"returned":            len(kept),
		"limit":               limit,
		"offset":              offset,
		"has_more":            hasMore,
		"truncated_by_budget": truncatedByBudget,
	})
}

func (s *Server) handleCreateProject(ctx context.Context, args CreateProjectArgs) (*mcp.CallToolResult, error) {
	if !validator.IsValidRepoName(args.RepoName) {
		return mcp.NewToolResultError(validator.RepoNameMessage), nil
	}
	p := gtd.CreateProjectParams{
		Name:        args.Name,
		Title:       args.Title,
		Area:        args.Area,
		Description: args.Description,
		Priority:    args.Priority,
		RepoName:    args.RepoName,
		GoalID:      args.GoalID,
	}

	project, err := s.gtd.CreateProject(ctx, p)
	if errors.Is(err, gtd.ErrConflict) {
		return mcp.NewToolResultError("project name already exists"), nil
	}
	if errors.Is(err, gtd.ErrGoalNotFound) { // [F1224-156]
		return mcp.NewToolResultError(goalNotFoundMsg), nil
	}
	if err != nil {
		return storeErrorResult("creating project", err), nil
	}
	return jsonText(ackProject(wrapUntrustedProject(project)))
}

func (s *Server) handleUpdateProject(ctx context.Context, args UpdateProjectArgs) (*mcp.CallToolResult, error) {
	// Load the existing project to fill omitted fields (preserve-on-omit semantics).
	existing, err := s.gtd.GetProjectByID(ctx, args.ProjectID)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("project not found"), nil
	}
	if err != nil {
		return storeErrorResult("loading project", err), nil
	}

	p, toolErrMsg := buildUpdateProjectParams(args, existing)
	if toolErrMsg != "" {
		return mcp.NewToolResultError(toolErrMsg), nil
	}

	project, err := s.gtd.UpdateProject(ctx, args.ProjectID, p)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("project not found"), nil
	}
	if errors.Is(err, gtd.ErrGoalNotFound) { // [F1224-156]
		return mcp.NewToolResultError(goalNotFoundMsg), nil
	}
	if err != nil {
		return storeErrorResult("updating project", err), nil
	}
	// [GTD c46025c1] update_project has preserve-on-omit semantics, so an
	// omitted description keeps its stored value — but that value is not
	// something this call computed, it is something the caller (or an earlier
	// one) wrote. get_project returns it when it is actually wanted.
	return jsonText(ackProject(wrapUntrustedProject(project)))
}

// buildUpdateProjectParams builds a gtd.UpdateProjectParams from typed
// UpdateProjectArgs, filling omitted fields from the existing project row.
// Returns a non-empty toolErrMsg string on validation failure. status's
// enum-membership (when present+non-empty) is already enforced by the seam
// (update_project's status arg declares mcp.Enum(...) at registration) — no
// hand-written switch-case needed here.
func buildUpdateProjectParams(args UpdateProjectArgs, existing *db.Project) (gtd.UpdateProjectParams, string) {
	title := args.Title
	if title == "" {
		title = existing.Title
	}
	description := args.Description
	if description == "" && existing.Description.Valid {
		description = existing.Description.String
	}
	area := args.Area
	if area == "" {
		area = existing.Area
	}
	priority := args.Priority
	if priority == 0 {
		priority = existing.Priority
	}

	status := gtd.ProjectStatus(args.Status)
	if args.Status == "" {
		status = gtd.ProjectStatus(existing.Status)
	}

	p := gtd.UpdateProjectParams{
		Title:       title,
		Description: description,
		Area:        area,
		Priority:    priority,
		Status:      status,
	}

	// goal_id: explicitly passed (even empty) → overwrite; absent → preserve.
	if goalErr := resolveGoalID(args.GoalID, existing, &p); goalErr != "" {
		return gtd.UpdateProjectParams{}, goalErr
	}

	// repo_name: explicitly passed → overwrite (nil pointer = preserve existing).
	if args.RepoName != nil {
		if !validator.IsValidRepoName(*args.RepoName) {
			return gtd.UpdateProjectParams{}, validator.RepoNameMessage
		}
		p.RepoName = args.RepoName
	}

	return p, ""
}

// resolveGoalID applies goal_id to p, preserving the existing goal when
// goalID is nil (absent from the call). Returns a non-empty string on parse
// failure. goalID != nil but pointing at "" means "explicitly clear".
func resolveGoalID(goalID *string, existing *db.Project, p *gtd.UpdateProjectParams) string {
	if goalID != nil {
		if *goalID == "" {
			p.GoalID = nil // clear the link
			return ""
		}
		gid, parseErr := uuid.Parse(*goalID)
		if parseErr != nil {
			return "invalid goal_id UUID"
		}
		p.GoalID = &gid
		return ""
	}
	if existing.GoalID.Valid {
		gid := uuid.UUID(existing.GoalID.Bytes)
		p.GoalID = &gid
	}
	return ""
}

// taskSummary is the compact representation returned by list_tasks when
// summary=true (the default). [F1208-71] token diet R4: no updated_at (the
// full record via summary=false / get_task still has it) and due_date is the
// UTC date only (YYYY-MM-DD).
type taskSummary struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	Priority   int32  `json:"priority"`
	Importance *int16 `json:"importance,omitempty"`
	DueDate    string `json:"due_date,omitempty"`
	Assignee   string `json:"assignee,omitempty"`
	Kind       string `json:"kind"`
}

// toTaskSummary converts a db.Task to the compact taskSummary wire format.
// Title goes through clipSafe (U13 Phase B, tools_gtd.go:772) — same bound
// wrapUntrustedTask applies to the full-record shape below, since a stored
// title can carry a forged boundary marker regardless of which shape the
// caller asked for (summary=true is the list_tasks default).
func toTaskSummary(t db.Task) taskSummary {
	ts := taskSummary{
		ID:       t.ID.String(),
		Title:    clipSafe(t.Title, gtdTitleMaxRunes),
		Status:   t.Status,
		Priority: t.Priority,
		Kind:     t.Kind,
	}
	if t.Importance.Valid {
		v := t.Importance.Int16
		ts.Importance = &v
	}
	if t.DueDate.Valid {
		ts.DueDate = t.DueDate.Time.UTC().Format(time.DateOnly) // [F1208-71]
	}
	if t.Assignee.Valid && t.Assignee.String != "" {
		ts.Assignee = t.Assignee.String
	}
	return ts
}

// projectTaskListRows converts a fetched page of db.Task rows into
// list_tasks' wire representation — compact taskSummary when summaryMode is
// true, full (wrapUntrustedTask'd) db.Task otherwise — and applies the
// shared rune budget ([F0930-11]). Split out of handleListTasks purely to
// keep that function's cyclomatic complexity under the lint gate's
// threshold; the projection logic and its ordering (summary branch first,
// rune-budget pass last) are unchanged from what handleListTasks inlined
// before this split.
func projectTaskListRows(rows []db.Task, summaryMode bool) (tasks any, returned int, truncatedByBudget bool) {
	if summaryMode {
		summaries := make([]taskSummary, 0, len(rows))
		for _, t := range rows {
			summaries = append(summaries, toTaskSummary(t))
		}
		kept, truncated := truncateListByRuneBudget(summaries, listRuneBudget)
		return kept, len(kept), truncated
	}
	if rows == nil {
		rows = []db.Task{} // list tools MUST return [] not null (a nil slice marshals to JSON null)
	}
	// U13 Phase B (tools_gtd.go:772): summary=false returns full db.Task
	// rows, so each one goes through wrapUntrustedTask the same as
	// get_task's single-record read (line ~793).
	// [F1210-05] description/context are then clipped to listDescriptionMaxRunes
	// with independent *_truncated flags; get_task stays the full-text path.
	wrapped := make([]taskListRow, len(rows))
	for i := range rows {
		wrapped[i] = clipTaskListRow(wrapUntrustedTask(&rows[i]))
	}
	kept, truncated := truncateListByRuneBudget(wrapped, listRuneBudget)
	return kept, len(kept), truncated
}

// taskListRow is list_tasks' summary=false wire row: the full task plus
// independent flags that make a clipped description / context visible.
// [F1210-05]
type taskListRow struct {
	db.Task
	DescriptionTruncated bool `json:"description_truncated,omitempty"`
	ContextTruncated     bool `json:"context_truncated,omitempty"`
	// Checklist shadows db.Task.Checklist and is never assigned: encoding/json
	// takes the shallower field and omitempty drops the nil pointer, so list
	// rows carry no checklist key. get_task returns it in full. [F1224-102]
	Checklist *struct{} `json:"checklist,omitempty"`
}

// clipTaskListRow clips an already-wrapUntrustedTask'd task's description and
// context for the list view. [F1210-05]
func clipTaskListRow(t *db.Task) taskListRow {
	row := taskListRow{Task: *t}
	row.Description, row.DescriptionTruncated = clipListDescription(t.Description)
	row.Context, row.ContextTruncated = clipListDescription(t.Context)
	return row
}

func (s *Server) handleListTasks(ctx context.Context, args ListTasksArgs) (*mcp.CallToolResult, error) {
	// status: enum-membership (when present) already enforced by the seam
	// (list_tasks' status arg declares mcp.Enum(...) at registration);
	// default "active" when absent.
	rawStatus := args.Status
	if rawStatus == "" {
		rawStatus = "active"
	}

	// limit: <=0 → 10 ([F1208-70], was 20 / 50); clamp to 100 — [F0930-12] tightened from 200 (D5): a
	// 200-row page of full-size rows was the measured repro for the
	// rune-budget bug this dispatch fixes, so the
	// row-count cap moved down alongside the new budget rather than relying
	// on the budget alone to catch it.
	limit := int(args.Limit)
	if limit <= 0 {
		limit = listTasksDefaultLimit
	}
	if limit > 100 {
		limit = 100
	}

	// offset: <0 → 0
	offset := int(args.Offset)
	if offset < 0 {
		offset = 0
	}

	// summary: absent → true (default)
	summaryMode := true
	if args.Summary != nil {
		summaryMode = *args.Summary
	}

	// Fetch limit+1 rows to detect has_more without a COUNT query.
	effLimit := limit + 1
	// An unknown area is rejected rather than passed through. Passing it
	// through returns an empty list, and an empty list from a typo is
	// indistinguishable from an area that is genuinely finished — which is
	// the exact class of silent wrong answer this column was added to end.
	if args.Area != "" {
		ok, err := s.gtd.TaskAreaExists(ctx, args.Area)
		if err != nil {
			return storeErrorResult("checking area", err), nil
		}
		if !ok {
			// The rejected value is deliberately not echoed back: it is
			// caller-supplied text, and the caller already knows what it
			// sent. Echoing it would put untrusted input in the response
			// for no informational gain.
			return mcp.NewToolResultError(
				"unknown area; read wayneblacktea://gtd/areas for the current list",
			), nil
		}
	}

	// [F0930-20] q: trim, then 0 < len < 2 -> reject ("too short"); empty
	// after trim -> no filter (byte-identical to today for existing
	// callers); non-empty -> tag-noise screen, same pattern as
	// checkDecisionNoise/record_outcome's notes. Passed through AS-IS
	// (not lowercased here) — case-folding happens in SQL (PG ILIKE,
	// SQLite's driver-default case-insensitive LIKE).
	q := strings.TrimSpace(args.Q)
	if q != "" {
		if len([]rune(q)) < 2 {
			return mcp.NewToolResultError("q must be at least 2 characters"), nil
		}
		if err := sanitize.ValidateNoTagNoise(q); err != nil {
			return inputErrorResult("invalid q", err), nil
		}
	}

	f := gtd.TaskFilter{
		ProjectID: args.ProjectID,
		Status:    rawStatus,
		Limit:     effLimit,
		Offset:    offset,
		Area:      args.Area,
		Q:         q,
	}
	rows, err := s.gtd.TasksFiltered(ctx, f)
	if err != nil {
		return storeErrorResult("loading tasks", err), nil
	}

	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}

	// [F0930-11] The row-count page is further trimmed to fit
	// listRuneBudget; truncatedByBudget folds into has_more (a caller that
	// only checks has_more still knows to re-page) but is also reported
	// separately so a caller can tell "there's a next page" apart from "this
	// page itself was too big, lower limit". Projection split into
	// projectTaskListRows to keep this function's cyclomatic complexity under
	// the lint gate's threshold — behavior unchanged.
	tasks, returned, truncatedByBudget := projectTaskListRows(rows, summaryMode)
	hasMore = hasMore || truncatedByBudget

	return jsonText(map[string]any{
		"tasks":               tasks,
		"returned":            returned,
		"limit":               limit,
		"offset":              offset,
		"has_more":            hasMore,
		"truncated_by_budget": truncatedByBudget,
		"status":              rawStatus,
		"summary":             summaryMode,
	})
}

// taskDetail is get_task's response. Checklist shadows db.Task.Checklist, whose
// []byte type would be encoded as base64. [F1224-221]
type taskDetail struct {
	db.Task
	Checklist json.RawMessage `json:"checklist"`
}

// checklistForResponse turns the stored checklist column into the JSON array
// get_task returns, with every string neutralised and bounded by
// gtd.ChecklistMaxText (no field accepts more on write). Anything that is not
// a JSON array, including empty bytes and null, becomes []. [F1224-221]
func checklistForResponse(raw []byte) json.RawMessage {
	var items []any
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return json.RawMessage("[]")
	}
	return neutralizeJSONBlob(raw, gtd.ChecklistMaxText)
}

// handleGetTask returns a single task by UUID. Status-agnostic — retrieves
// pending, in_progress, completed, and cancelled tasks alike.
func (s *Server) handleGetTask(ctx context.Context, args GetTaskArgs) (*mcp.CallToolResult, error) {
	task, err := s.gtd.GetTaskByID(ctx, args.TaskID)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	if err != nil {
		return storeErrorResult("loading task", err), nil
	}
	safe := wrapUntrustedTask(task)
	return jsonText(taskDetail{Task: *safe, Checklist: checklistForResponse(safe.Checklist)})
}

// allowedTransitions maps each source status to the set of valid target statuses.
// Same-to-same is handled separately as an idempotent no-op.
//
// IMPORTANT: set_task_status MUST NOT call any outcome path. record_outcome and
// evaluate_outcome are the only outcome writers. Reopen→re-complete records no
// outcome — do NOT add an outcome side-effect here in the future.
var allowedTransitions = map[string]map[string]bool{
	"pending":     {"in_progress": true, "completed": true, "cancelled": true},
	"in_progress": {"pending": true, "completed": true, "cancelled": true},
	"completed":   {"pending": true, "in_progress": true, "cancelled": true},
	"cancelled":   {"pending": true, "in_progress": true, "completed": true},
}

// handleSetTaskStatus transitions a task to a new status. Idempotent for
// same-to-same. Covers reopen (completed/cancelled → pending/in_progress).
func (s *Server) handleSetTaskStatus(ctx context.Context, args SetTaskStatusArgs) (*mcp.CallToolResult, error) {
	id := args.TaskID
	rawStatus := args.Status

	cur, err := s.gtd.GetTaskByID(ctx, id)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	if err != nil {
		return storeErrorResult("loading task", err), nil
	}

	// Idempotent no-op: same → same, no write. U13 Phase B
	// (tools_gtd.go:825): wrapUntrustedTask same as the write branch below —
	// this branch returns the raw existing row unchanged, which is a stored
	// (possibly untrusted) read just like get_task's.
	if cur.Status == rawStatus {
		return jsonText(ackTask(wrapUntrustedTask(cur)))
	}

	// Guard invalid transitions.
	if !allowedTransitions[cur.Status][rawStatus] {
		return mcp.NewToolResultError(fmt.Sprintf(
			"invalid transition %s → %s: allowed targets are %v",
			cur.Status, rawStatus, allowedTargets(cur.Status),
		)), nil
	}

	// Guarded write: only applies when the row's current status
	// still equals cur.Status (the value just validated above) — closes the
	// TOCTOU window between the GetTaskByID read and this write.
	updated, err := s.gtd.UpdateTaskStatusGuarded(ctx, id, gtd.TaskStatus(rawStatus), gtd.TaskStatus(cur.Status))
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	if errors.Is(err, gtd.ErrConflict) {
		return mcp.NewToolResultError(fmt.Sprintf(
			"task status changed since it was read (expected %s); call get_task and retry set_task_status",
			cur.Status,
		)), nil
	}
	if err != nil {
		return storeErrorResult("updating task status", err), nil
	}
	return jsonText(ackTask(wrapUntrustedTask(updated))) // U13 Phase B (tools_gtd.go:843)
}

// allowedTargets returns a sorted list of allowed target statuses for errMsg.
func allowedTargets(fromStatus string) []string {
	targets := allowedTransitions[fromStatus]
	out := make([]string, 0, len(targets))
	for t := range targets {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// parseRequiredDueDate validates the RFC3339 due_date argument. Returns the
// parsed time and nil error result on success; returns nil time and a
// non-nil CallToolResult (error) when validation fails.
func parseRequiredDueDate(raw string) (*time.Time, *mcp.CallToolResult) {
	if raw == "" {
		return nil, mcp.NewToolResultError("due_date is required (RFC3339, e.g. 2026-12-31T00:00:00Z)")
	}
	dueTime, parseErr := time.Parse(time.RFC3339, raw)
	if parseErr != nil {
		return nil, mcp.NewToolResultError("invalid due_date: must be RFC3339 (e.g. 2026-12-31T00:00:00Z)")
	}
	return &dueTime, nil
}

// mcpWarningMaxRunes bounds each validator warning on its way out of an MCP
// tool. [F1124-13] Validator warnings are fixed text well under this length;
// the cap only matters if a future warning interpolates caller text.
const mcpWarningMaxRunes = 500

// warningsForWire is the single exit sanitiser for validator warnings
// returned to an MCP caller (JSON "warnings" field and the strict-mode error
// text). [F1124-13] It neutralises boundary markers and bounds each element
// via clipSafeSlice. nil stays nil and an empty slice stays empty, so callers
// keep control of the null-vs-[] wire shape. TestWarningsExitsAreSanitized
// scans tools_gtd.go and tools_vision.go to keep every exit wrapped.
func warningsForWire(w []string) []string {
	return clipSafeSlice(w, mcpWarningMaxRunes)
}

func (s *Server) handleAddTask(ctx context.Context, args AddTaskArgs) (*mcp.CallToolResult, error) {
	kind := args.Kind
	if kind == "" {
		kind = validator.KindGeneral
	}
	if !validator.IsValidKind(kind) {
		return mcp.NewToolResultError("kind must be one of: general, fix-pr, feature, refactor, research, chore"), nil
	}

	// area is schema-required, so an absent one cannot reach here through a
	// conforming client — but the value itself still has to be checked
	// against task_areas. There is no foreign key to do it (red line #9), so
	// this call is the only thing between a typo and a row parked in a
	// bucket that no counts query will ever surface.
	if ok, err := s.gtd.TaskAreaExists(ctx, args.Area); err != nil {
		return storeErrorResult("checking area", err), nil
	} else if !ok {
		return mcp.NewToolResultError(
			"unknown area; read wayneblacktea://gtd/areas for the current list",
		), nil
	}

	// Vagueness and kind-field checks. For MCP, warnings are embedded in the
	// result JSON body (no HTTP headers available). Strict mode → tool error.
	allWarnings := validator.CheckTaskInput(args.Description, kind)
	if len(allWarnings) > 0 && validator.StrictModeEnabled() {
		return mcp.NewToolResultError(fmt.Sprintf("vagueness check failed: %v", warningsForWire(allWarnings))), nil // [F1124-13]
	}

	assignee, assigneeErrMsg := resolveAssignee(args.Assignee)
	if assigneeErrMsg != "" {
		return mcp.NewToolResultError(assigneeErrMsg), nil
	}

	p := gtd.CreateTaskParams{
		Title:       args.Title,
		Description: args.Description,
		Assignee:    assignee,
		Priority:    args.Priority,
		Context:     args.Context,
		Kind:        kind,
		ProjectID:   args.ProjectID,
	}
	imp, impErrMsg := parseImportance(args.Importance)
	if impErrMsg != "" {
		return mcp.NewToolResultError(impErrMsg), nil
	}
	p.Importance = imp
	if msg := applyBranchAndPR(args.BranchName, args.PRUrl, &p); msg != "" {
		return mcp.NewToolResultError(msg), nil
	}

	// due_date is required in add_task (OVERRIDE 1: hard-require at tool layer only).
	// Other CreateTask callers (promote_vision_to_task, reconcile, HTTP, CLI, Discord)
	// call the store directly and are NOT affected by this check.
	dueTime, dueErr := parseRequiredDueDate(args.DueDate)
	if dueErr != nil {
		return dueErr, nil
	}
	p.DueDate = dueTime
	p.Area = args.Area

	task, err := s.gtd.CreateTask(ctx, p)
	if err != nil {
		// Static text, identical to update_task's: the caller's project_id is not
		// echoed and a missing project reads the same as another workspace's.
		// ErrProjectNotFound stays out of callerFacingSentinels (see update_task).
		// [F1203-67] map the create-side project guard
		if errors.Is(err, gtd.ErrProjectNotFound) {
			return mcp.NewToolResultError("project not found"), nil
		}
		// [F1213-45] length only: the caller-given title can carry a credential.
		slog.Warn("add_task: CreateTask failed", "title_len", len(args.Title), "err", err)
		return storeErrorResult("creating task", err), nil
	}

	// Embed warnings in the result body when present. Both return paths
	// answer with ackAddTask — id, status, kind, assignee, priority, no free
	// text — so the caller's Title/Description/Context never come back here
	// [F1208-72]. The ack is still projected from wrapUntrustedTask's row so
	// it stays neutralised if a text field is ever added to it; today the
	// wrap has no visible effect on this response. The read-back paths wrap
	// again on their own (list_tasks tools_gtd.go:1091, get_task :1219).
	if len(allWarnings) > 0 {
		// [F1124-13] [F1208-72]
		return jsonText(map[string]any{"task": ackAddTask(wrapUntrustedTask(task)), "warnings": warningsForWire(allWarnings)})
	}
	return jsonText(ackAddTask(wrapUntrustedTask(task))) // [F1208-72]
}

func (s *Server) handleCompleteTask(ctx context.Context, args CompleteTaskArgs) (*mcp.CallToolResult, error) {
	var artifact *string
	if args.Artifact != "" {
		a := args.Artifact
		artifact = &a
	}

	task, err := s.gtd.CompleteTask(ctx, args.TaskID, artifact)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	if err != nil {
		slog.Warn("complete_task: CompleteTask failed", "task_id", args.TaskID, "err", err)
		return storeErrorResult("completing task", err), nil
	}

	// Auto-parse artifact: PR URL → set pr_url; 40-hex SHA → append to commit_shas.
	// SECURITY: we only store the strings, never fetch the URLs.
	if artifact != nil && *artifact != "" {
		if updated := s.applyArtifactSideEffects(ctx, args.TaskID, strings.TrimSpace(*artifact)); updated != nil {
			task = updated
		}
	}

	// [F1224-142] unknown result keeps the draft; [F1224-141] a given one is
	// written as the real outcome instead.
	if args.Result == "" {
		s.seedDraftOutcome(ctx, args.TaskID)
	} else {
		s.recordTaskResult(ctx, args.TaskID, args.Result)
	}

	return jsonText(ackTask(wrapUntrustedTask(task))) // U13 Phase B (tools_gtd.go:958)
}

// recordTaskResult best-effort writes the caller-supplied result for a task
// that has just been completed. It follows RecordExecutionResult's rules, so an
// open draft is finalized and a different earlier result is superseded.
// Failures are logged only: the task is already completed. [F1224-144]
// [F1224-149]
func (s *Server) recordTaskResult(ctx context.Context, taskID uuid.UUID, result string) {
	if s.outcome == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcome.MergedWriteTimeout)
	defer cancel()
	if _, _, _, err := outcome.RecordExecutionResult(writeCtx, s.outcome, outcome.CreateOutcomeParams{
		WorkspaceID: s.workspaceUUID(),
		EntityType:  "task",
		EntityID:    taskID,
		Result:      result,
	}); err != nil {
		slog.Warn("complete_task: recording outcome failed (non-fatal)", "task_id", taskID, "err", err)
	}
}

// seedDraftOutcome best-effort records a result:"unknown" outcome for a
// just-completed task so the outcome→evaluate_outcome→behavior_governance
// learning loop always has fuel, even when the agent never calls
// record_outcome itself. Idempotent and race-safe via
// outcome.StoreIface.SeedDraft (migration 000074's partial unique index
// idx_outcomes_one_open_draft) rather than the old
// ExistsForEntity-then-CreateOutcome check-then-insert, which had a TOCTOU
// window under concurrent complete_task calls on the same task. Failures are
// logged and swallowed — complete_task has already succeeded by the time
// this runs and must never fail because of it.
func (s *Server) seedDraftOutcome(ctx context.Context, taskID uuid.UUID) {
	if s.outcome == nil {
		return
	}
	wsID := s.workspaceUUID()
	if _, _, err := s.outcome.SeedDraft(ctx, wsID, "task", taskID); err != nil {
		slog.Warn("complete_task: seeding draft outcome failed (non-fatal)", "task_id", taskID, "err", err)
	}
}

// applyArtifactSideEffects detects whether artifact is a GitHub PR URL or a
// 40-hex commit SHA and applies the corresponding side-effect update on the
// task. Returns the updated task on success, nil if no side-effect applied or
// the update failed (caller uses the original completed task in that case).
// SECURITY: only stores the URL string, never makes an HTTP fetch.
//
// commit_shas is appended atomically at the SQL layer via
// gtd.UpdateTaskParams.AppendCommitSHA (P7 fix) — this function no longer
// reads the caller's already-loaded task to compute a merged array in Go,
// which was a TOCTOU race under concurrent complete_task calls on the same
// task (the exact duplicate of gtd/artifact_effects.go's HTTP-path bug this
// PR also fixes).
func (s *Server) applyArtifactSideEffects(ctx context.Context, id uuid.UUID, artifact string) *db.Task {
	var up gtd.UpdateTaskParams
	var artifactKind string
	if githubPRURLRe.MatchString(artifact) {
		up.PRUrl = &artifact
		artifactKind = "pr_url"
	} else if commitSHARe.MatchString(artifact) {
		up.AppendCommitSHA = &artifact
		artifactKind = "commit_sha"
	}
	if up.PRUrl == nil && up.AppendCommitSHA == nil {
		return nil
	}
	updated, updateErr := s.gtd.UpdateTask(ctx, id, up)
	if updateErr != nil {
		// Not propagated to the caller — complete_task already succeeded and
		// returns the pre-side-effect task. Logged so operators can see the
		// artifact link silently failed to attach. Never log artifact itself
		// (may be a URL/SHA); artifactKind is enough to diagnose.
		slog.Warn("applyArtifactSideEffects: UpdateTask failed", "task_id", id, "artifact_kind", artifactKind, "err", updateErr)
		return nil
	}
	return updated
}

// goalListItem is list_goals' wire row — [F0930-14]. Same "spell out every
// field, never embed" reasoning as projectListItem above.
type goalListItem struct {
	ID                   uuid.UUID          `json:"id"`
	Title                string             `json:"title"`
	Description          pgtype.Text        `json:"description"`
	DescriptionTruncated bool               `json:"description_truncated,omitempty"`
	Status               string             `json:"status"`
	Area                 pgtype.Text        `json:"area"`
	DueDate              pgtype.Timestamptz `json:"due_date"`
	CreatedAt            pgtype.Timestamptz `json:"created_at"`
	UpdatedAt            pgtype.Timestamptz `json:"updated_at"`
	WorkspaceID          pgtype.UUID        `json:"workspace_id"`
}

// toGoalListItem is toProjectListItem's sibling for db.Goal — [F0930-14].
func toGoalListItem(g *db.Goal) goalListItem {
	desc, truncated := clipListDescription(g.Description)
	return goalListItem{
		ID:                   g.ID,
		Title:                g.Title,
		Description:          desc,
		DescriptionTruncated: truncated,
		Status:               g.Status,
		Area:                 g.Area,
		DueDate:              g.DueDate,
		CreatedAt:            g.CreatedAt,
		UpdatedAt:            g.UpdatedAt,
		WorkspaceID:          g.WorkspaceID,
	}
}

// handleListGoals returns one page of active goals — [F170-05], same shape and
// same reasoning as handleListProjects above.
func (s *Server) handleListGoals(ctx context.Context, args ListGoalsArgs) (*mcp.CallToolResult, error) {
	limit, offset := listPageBounds(args.Limit, args.Offset)

	goals, err := s.gtd.ActiveGoalsPage(ctx, limit+1, offset)
	if err != nil {
		return storeErrorResult("loading goals", err), nil
	}
	hasMore := len(goals) > int(limit)
	if hasMore {
		goals = goals[:limit]
	}
	// wrapUntrustedGoals is nil-safe and always returns a non-nil slice
	// ([F160-03]), so the [] -not-null contract holds without a guard here.
	wrapped := wrapUntrustedGoals(goals) // U13 Phase B (tools_gtd.go:1026)
	out := make([]goalListItem, len(wrapped))
	for i := range wrapped {
		out[i] = toGoalListItem(&wrapped[i])
	}
	// [F0930-11] Rune-budget pass, same as list_tasks/list_projects.
	kept, truncatedByBudget := truncateListByRuneBudget(out, listRuneBudget)
	hasMore = hasMore || truncatedByBudget
	return jsonText(map[string]any{
		"goals":               kept,
		"returned":            len(kept),
		"limit":               limit,
		"offset":              offset,
		"has_more":            hasMore,
		"truncated_by_budget": truncatedByBudget,
	})
}

func (s *Server) handleCreateGoal(ctx context.Context, args CreateGoalArgs) (*mcp.CallToolResult, error) {
	p := gtd.CreateGoalParams{
		Title:       args.Title,
		Area:        args.Area,
		Description: args.Description,
	}
	if args.DueDate != "" {
		t, err := time.Parse(time.RFC3339, args.DueDate)
		if err != nil {
			return mcp.NewToolResultError("invalid due_date: must be RFC3339 (e.g. 2026-12-31T00:00:00Z)"), nil
		}
		p.DueDate = &t
	}

	goal, err := s.gtd.CreateGoal(ctx, p)
	if err != nil {
		return storeErrorResult("creating goal", err), nil
	}
	return jsonText(ackGoal(wrapUntrustedGoal(goal))) // U13 Phase B (tools_gtd.go:1047)
}

// parseUpdateTaskArgs translates a validated UpdateTaskArgs into
// gtd.UpdateTaskParams. status's enum-membership (when present) is already
// enforced by the seam (update_task's status arg declares mcp.Enum(...) at
// registration) — this function only handles genuine business logic
// (priority/importance ranges, assignee normalisation, due_date parsing,
// branch_name/pr_url validation) that has no schema-derivable equivalent.
// Returns (params, errMsg) — errMsg is non-empty on validation failure.
func parseUpdateTaskArgs(args UpdateTaskArgs) (gtd.UpdateTaskParams, string) {
	p := gtd.UpdateTaskParams{}

	if args.Status != "" {
		st := args.Status
		p.Status = &st
	}

	if args.Title != "" {
		title := args.Title
		p.Title = &title
	}
	if args.Description != "" {
		desc := args.Description
		p.Description = &desc
	}

	if args.Priority > 0 {
		if args.Priority > 5 {
			return p, "priority must be between 1 and 5"
		}
		v := args.Priority
		p.Priority = &v
	}
	imp, impErrMsg := parseImportance(args.Importance)
	if impErrMsg != "" {
		return p, impErrMsg
	}
	p.Importance = imp

	if args.Assignee != "" {
		normalized, normErr := gtd.NormalizeActor(args.Assignee)
		if normErr != nil {
			return p, inputErrorText("", normErr) // [F170-08] see resolveAssignee
		}
		p.Assignee = &normalized
	}
	if args.DueDate != "" {
		t, parseErr := time.Parse(time.RFC3339, args.DueDate)
		if parseErr != nil {
			return p, "invalid due_date: must be RFC3339 (e.g. 2026-12-31T00:00:00Z)"
		}
		p.DueDate = &t
	}
	if args.Context != "" {
		taskCtx := args.Context
		p.Context = &taskCtx
	}
	if msg := applyClassificationUpdate(args, &p); msg != "" {
		return p, msg
	}
	if msg := applyBranchAndPRUpdate(args.BranchName, args.PRUrl, &p); msg != "" {
		return p, msg
	}
	if msg := applyProjectUpdate(args.ProjectID, &p); msg != "" {
		return p, msg
	}

	return p, ""
}

// applyProjectUpdate maps update_task's project_id onto the typed tri-state
// gtd.UpdateTaskParams.Project. [F1011-14]
//
//	key absent          -> Project stays nil: tasks.project_id is left alone
//	""                  -> &ProjectRef{}: clear to NULL
//	any other string    -> must parse as a UUID, then &ProjectRef{ID: &id}
//
// A whitespace-only value is NOT a clear; it fails uuid.Parse like any other
// malformed value, so a stray space cannot silently unlink a task. The nil UUID
// parses fine and is a "set" (a project that does not exist, which the store
// then rejects), never a clear. Whether the project exists in this workspace is
// the store's call, not this function's: it answers with gtd.ErrProjectNotFound.
func applyProjectUpdate(projectID *string, p *gtd.UpdateTaskParams) string {
	if projectID == nil {
		return ""
	}
	if *projectID == "" {
		p.Project = &gtd.ProjectRef{}
		return ""
	}
	id, parseErr := uuid.Parse(*projectID)
	if parseErr != nil {
		return errMsgInvalidProjectIDUUID
	}
	p.Project = &gtd.ProjectRef{ID: &id}
	return ""
}

// applyClassificationUpdate sets the two fields that say what KIND of work a
// task is and WHERE it is counted (kind, area). Area membership in task_areas
// is not checked here — that needs the store, so handleUpdateTask does it.
func applyClassificationUpdate(args UpdateTaskArgs, p *gtd.UpdateTaskParams) string {
	if args.Kind != "" {
		if !validator.IsValidKind(args.Kind) {
			return "kind must be one of: general, fix-pr, feature, refactor, research, chore"
		}
		k := args.Kind
		p.Kind = &k
	}
	if args.Area != "" {
		area := args.Area
		p.Area = &area
	}
	return ""
}

// updateTaskParamsIsEmpty returns true when no field is set in p — the caller
// must reject the request when all fields are nil/empty to avoid a no-op write.
func updateTaskParamsIsEmpty(p gtd.UpdateTaskParams) bool {
	return p.Status == nil && p.Title == nil && p.Description == nil &&
		p.Priority == nil && p.Importance == nil && p.Assignee == nil &&
		p.DueDate == nil && p.Context == nil && p.Kind == nil &&
		p.BranchName == nil && p.PRUrl == nil && p.AppendCommitSHA == nil &&
		p.Area == nil && p.Project == nil
}

// requireAssigneeForInProgress enforces that a task cannot transition to
// in_progress without a known owner (p6-6: multi-AI collaboration needs a
// reliable answer to "who is working on this"). A no-op unless this call is
// actually setting status=in_progress. When the call itself sets assignee,
// that's sufficient — no extra read needed. Otherwise the existing row is
// consulted: a task that already carries a valid assignee may re-enter
// in_progress without repeating it. Returns a non-nil tool-error result when
// neither this call nor the existing row have an assignee.
func (s *Server) requireAssigneeForInProgress(ctx context.Context, id uuid.UUID, p gtd.UpdateTaskParams) *mcp.CallToolResult {
	if p.Status == nil || *p.Status != string(gtd.TaskStatusInProgress) {
		return nil
	}
	if p.Assignee != nil && strings.TrimSpace(*p.Assignee) != "" {
		return nil
	}
	existing, err := s.gtd.GetTaskByID(ctx, id)
	if err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return mcp.NewToolResultError("task not found")
		}
		slog.Warn("update_task: GetTaskByID failed while checking assignee for in_progress", "task_id", id, "err", err)
		return storeErrorResult("checking task before in_progress transition", err)
	}
	if existing.Assignee.Valid && strings.TrimSpace(existing.Assignee.String) != "" {
		return nil
	}
	return mcp.NewToolResultError("assignee is required when moving a task to in_progress; set assignee on this call or beforehand")
}

func (s *Server) handleUpdateTask(ctx context.Context, args UpdateTaskArgs) (*mcp.CallToolResult, error) {
	p, errMsg := parseUpdateTaskArgs(args)
	if errMsg != "" {
		return mcp.NewToolResultError(errMsg), nil
	}
	if updateTaskParamsIsEmpty(p) {
		return mcp.NewToolResultError("at least one field is required"), nil
	}
	if errResult := s.requireAssigneeForInProgress(ctx, args.TaskID, p); errResult != nil {
		return errResult, nil
	}
	// Same gate add_task applies, for the same reason: no foreign key backs
	// tasks.area (red line #9), so this lookup is the only thing between a
	// typo and a task moved into a bucket no counts query will ever surface.
	if p.Area != nil {
		if ok, err := s.gtd.TaskAreaExists(ctx, *p.Area); err != nil {
			return storeErrorResult("checking area", err), nil
		} else if !ok {
			return mcp.NewToolResultError(
				"unknown area; read wayneblacktea://gtd/areas for the current list",
			), nil
		}
	}

	task, err := s.gtd.UpdateTask(ctx, args.TaskID, p)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	// [F1011-14] A project that does not exist and one that belongs to another
	// workspace both land here and get the same text, so the answer is no
	// existence oracle. The sentinel does not wrap ErrNotFound, so the branch
	// above cannot swallow it into "task not found". Static string: the
	// caller's UUID is never echoed, and the sentinel stays out of
	// callerFacingSentinels (NotFound-style sentinels get explicit branches).
	if errors.Is(err, gtd.ErrProjectNotFound) {
		return mcp.NewToolResultError("project not found"), nil
	}
	if err != nil {
		slog.Warn("update_task: UpdateTask failed", "task_id", args.TaskID, "err", err)
		return storeErrorResult("updating task", err), nil
	}
	return jsonText(ackTask(wrapUntrustedTask(task))) // U13 Phase B (tools_gtd.go:1178)
}

// errMsgInvalidProjectStatus is handleUpdateProjectStatus's rejection text
// for a status outside the gtd.ProjectStatus enum — byte-identical to the
// seam's default enum message (toolspec.go's checkArgConstraints) by
// construction, since [F1003-01] gave this field the same mcp.Enum().
const errMsgInvalidProjectStatus = "status must be one of: active, completed, archived, on_hold"

func (s *Server) handleUpdateProjectStatus(ctx context.Context, args UpdateProjectStatusArgs) (*mcp.CallToolResult, error) {
	status := gtd.ProjectStatus(args.Status)
	switch status {
	case gtd.ProjectStatusActive, gtd.ProjectStatusCompleted, gtd.ProjectStatusArchived, gtd.ProjectStatusOnHold:
	default:
		// [F1003-01] Defence-in-depth, not dead code: validateConstraints
		// (toolspec.go pass B) only inspects present, non-empty STRING values,
		// so a non-string status still reaches here even with the schema's
		// new Enum declaration.
		return mcp.NewToolResultError(errMsgInvalidProjectStatus), nil
	}

	project, err := s.gtd.UpdateProjectStatus(ctx, args.ProjectID, status)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("project not found"), nil
	}
	if err != nil {
		return storeErrorResult("updating project", err), nil
	}
	return jsonText(ackProject(wrapUntrustedProject(project))) // U13 Phase B (tools_gtd.go:1196)
}

type projectWithDecisions struct {
	Project   any `json:"project"`
	Decisions any `json:"recent_decisions"`
}

func (s *Server) handleGetProject(ctx context.Context, args GetProjectArgs) (*mcp.CallToolResult, error) {
	project, err := s.gtd.ProjectByName(ctx, args.Name)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError(fmt.Sprintf("project %q not found", clipSafe(args.Name, projectNameMaxRunes))), nil // [F1124-12]
	}
	if err != nil {
		return storeErrorResult("loading project", err), nil
	}

	decisions, err := s.decision.ByProject(ctx, project.ID, 5, 0) // [F1003-10] get_project has no pagination concept
	if err != nil {
		return storeErrorResult("loading decisions", err), nil
	}
	if decisions == nil {
		decisions = []db.Decision{} // embedded list MUST be [] not null (a nil slice marshals to JSON null)
	}

	// U13 Phase B (tools_gtd.go:1221): both nested structs are stored reads
	// unwired before this — Project via wrapUntrustedProject (same helper
	// used at list_projects/create_project/update_project), Decisions via
	// wrapUntrustedDecisions (tools_decision.go, same helper list_decisions
	// already uses).
	return jsonText(projectWithDecisions{
		Project:   wrapUntrustedProject(project),
		Decisions: wrapUntrustedDecisions(decisions),
	})
}

func (s *Server) handleLogActivity(ctx context.Context, args LogActivityArgs) (*mcp.CallToolResult, error) {
	if err := s.gtd.LogActivity(ctx, args.Actor, args.Action, args.ProjectID, args.Notes); err != nil {
		return storeErrorResult("logging activity", err), nil
	}
	return mcp.NewToolResultText("activity logged"), nil
}

// currentSessionID returns the calling MCP client session's ID, or "" when
// ctx carries no tracked session at all (e.g. a transport that doesn't do
// session tracking, or a direct handler call in tests that never went
// through the real MCP server dispatch). mcp-go's real session IDs
// (StreamableHTTP: "mcp-session-"+uuid) never contain ":", which
// issueDeletionToken/deletionTokenMatchesSession below rely on.
func currentSessionID(ctx context.Context) string {
	sess := server.ClientSessionFromContext(ctx)
	if sess == nil {
		return ""
	}
	return sess.SessionID()
}

// auditSessionID returns the identity to stamp on an audit-trail row
// (discipline_events.session_id, decisions.actor_session_id): the calling
// MCP client's tracked session when ctx carries one, and s.sessionID (the
// per-process fallback, see its doc comment on Server) otherwise.
//
// Unlike currentSessionID, this NEVER returns "". An empty actor column
// reads as "the write path failed to record who did this", which is a
// different and strictly worse failure mode than "this call came from a
// transport with no per-client session concept" — the latter is common
// (stdio, direct test calls) and s.sessionID still narrows it to "this
// server process", which is real audit signal. U9's deletion-token binding
// deliberately does NOT use this helper — see issueDeletionToken's doc
// comment for why that one call site needs the raw "" instead.
//
// MUST only ever be called with ctx, never with a caller-supplied session_id
// argument — a tool payload is adversarial input and could otherwise forge
// an actor identity.
func (s *Server) auditSessionID(ctx context.Context) string {
	if id := currentSessionID(ctx); id != "" {
		return id
	}
	return s.sessionID
}

// issueDeletionToken returns the token value returned to the caller in
// delete_task's step 1 and stored server-side as deletionToken.token
// (server.go). It is always a bare random UUID — U9's session binding lives
// in the separate deletionToken.issuedBySession field (set by the caller,
// handleDeleteTask below), not encoded into the token string itself.
//
// Earlier revisions of this mitigation prefixed the token with
// "<sessionID>:", which meant every place a token could be logged, echoed in
// an error message, or re-displayed to the calling LLM also leaked which MCP
// session issued it. The session binding is security bookkeeping the caller
// never needs to see; keeping it purely server-side (deletionToken struct)
// gives the same protection — see deletionTokenMatchesSession below — without
// that leak, and without changing the token's shape for existing callers.
func issueDeletionToken() string {
	return uuid.NewString()
}

// deletionTokenMatchesSession reports whether rec (as stored by
// handleDeleteTask's step 1) may be confirmed from ctx's current session.
//
// ⚠ [F170-20] issuedBySession is a CLIENT-SUPPLIED, UNAUTHENTICATED value —
// the streamable-HTTP transport validates a session id's format but never
// its existence, so a caller can present any well-formed id. Matching it
// proves the caller KNOWS the victim's random session id; it is NOT an
// authentication boundary and MUST NEVER be the only thing guarding a side
// effect. Here the deletion token is the other half and is what actually
// gates the delete. reconcileTokenMatchesSession (tools_reconcile.go) holds
// the full write-up for both call sites — one property, one explanation.
//
// Comparison is plain equality against currentSessionID(ctx) — deliberately
// the RAW value (possibly ""), not auditSessionID's process-level fallback.
// A token issued with no tracked session (rec.issuedBySession == "") is
// U9's original task-id-only protection: it is preserved unchanged because
// it can only match a confirming call that ALSO carries no tracked session,
// which is exactly "same untracked transport" (stdio, direct test calls) —
// currentSessionID never returns "" for a transport that has a real,
// mismatched session, so this is not a wildcard. Using auditSessionID's
// s.sessionID fallback here instead would turn every untracked-transport
// call into a match for every OTHER untracked-transport call sharing the
// same process, which is precisely the universal-key failure mode this
// function exists to avoid — see U15 dispatch's "acceptance ③" note.
func deletionTokenMatchesSession(ctx context.Context, rec deletionToken) bool {
	return currentSessionID(ctx) == rec.issuedBySession
}

// handleDeleteTask implements a 2-step confirmation flow.
//
// First call (confirm absent / false): issue a one-time deletion_token tied
// to task_id, store it in-memory with a 60s TTL, and return
// {deletion_token, expires_at} to the caller. The task is NOT deleted.
//
// Second call (confirm=true + matching deletion_token): verify the token
// matches the stored value, has not expired, AND (when the issuing call had
// a tracked MCP session) comes from that same session — see
// issueDeletionToken/deletionTokenMatchesSession — then call
// store.DeleteTask. The token is consumed (single-use) regardless of
// success.
//
// Rationale: prevent accidental deletion from a hallucinated tool call, AND
// (partial mitigation, U9) narrow deliberate cross-session replay of a
// captured token. An LLM that emits delete_task once gets a token-only
// response back; deleting requires a second deliberate call from the SAME
// session. The token must come from us so a malicious upstream client can't
// synthesize one without first making a "read" call. The full fix for a
// deliberate cross-IDENTITY (not just cross-session) confirm needs
// authenticated actor identity — F16/U15, not yet landed (tracked as
// Category S).
func (s *Server) handleDeleteTask(ctx context.Context, args DeleteTaskArgs) (*mcp.CallToolResult, error) {
	id := args.TaskID
	confirm := args.Confirm
	suppliedToken := args.DeletionToken

	key := taskDeletionKey(id.String())

	if !confirm {
		// Step 1 — issue token, do NOT delete.
		//
		// The existence check runs first so a mistyped id fails
		// with "task not found" instead of handing back a token that can
		// only ever confirm a no-op — mirrors handleDeleteProject's
		// already-correct step 1.
		task, err := s.gtd.GetTaskByID(ctx, id)
		if errors.Is(err, gtd.ErrNotFound) { // [F0929-55]
			return mcp.NewToolResultError("task not found"), nil
		}
		if err != nil {
			return storeErrorResult("loading task", err), nil
		}

		token, expires, refusal := s.issuePendingDeletion(ctx, key, deletionKindTask, "")
		if refusal != nil {
			return refusal, nil
		}
		return jsonText(map[string]any{
			"status":  "confirmation_required",
			"task_id": id.String(),
			// clipSafe: task_title is caller-supplied stored text read back
			// to an LLM, same U13 treatment handleDeleteProject already
			// applies to project_name/project_title.
			"task_title":     clipSafe(task.Title, gtdTitleMaxRunes),
			"task_status":    task.Status,
			"deletion_token": token,
			"expires_at":     expires.UTC().Format(time.RFC3339),
			"message":        "Call delete_task again with confirm=true and the deletion_token to delete this task. Token expires in 60s.",
		})
	}

	// Step 2 — confirm=true. The token must be present, match, be unexpired,
	// and come from the issuing session. spendPendingDeletion consumes it and
	// returns nil only when the delete may proceed; every refusal branch and
	// the reason it does or does not consume the token live there.
	if _, refusal := s.spendPendingDeletion(ctx, "delete_task", "task_id", key, suppliedToken); refusal != nil {
		return refusal, nil
	}

	// [F203-01] The code is spent; a deadlock victim is run again, not handed back for another two-step confirm.
	if _, err := retryDeadlockVictim("delete_task", func() (struct{}, error) {
		return struct{}{}, s.gtd.DeleteTask(ctx, id, s.auditSessionID(ctx))
	}); err != nil {
		slog.Warn("delete_task: DeleteTask failed", "task_id", id, "err", err)
		return storeErrorResult("deleting task", err), nil
	}
	return mcp.NewToolResultText("task deleted"), nil
}

// handleDeleteProject implements the same 2-step confirmation flow as
// handleDeleteTask (see deletion_confirm.go, which both share), over a
// blast radius that is larger by construction: confirming removes every task
// under the project, not one row.
//
// That size is exactly why step 1 reports tasks_to_delete, and why the
// preview is binding [PR #200 SE-01]: step 1 reads the task ids before the
// token is issued and stores their gtd.TaskSetDigest in the token record;
// step 2 passes it to DeleteProjectExpecting, which compares it with the ids
// its DELETE actually removed and rolls the whole delete back on any
// difference. A task created, moved in or moved out between the two calls
// therefore refuses the confirm instead of being deleted or skipped; the
// caller previews again and confirms what it now sees.
func (s *Server) handleDeleteProject(ctx context.Context, args DeleteProjectArgs) (*mcp.CallToolResult, error) {
	id := args.ProjectID
	key := projectDeletionKey(id.String())

	if !args.Confirm {
		// Step 1 — issue token, do NOT delete.
		//
		// The existence check runs first so a mistyped id fails with "project
		// not found" instead of handing back a token that can only ever
		// confirm a no-op.
		project, err := s.gtd.GetProjectByID(ctx, id)
		if errors.Is(err, gtd.ErrNotFound) {
			return mcp.NewToolResultError("project not found"), nil
		}
		if err != nil {
			return storeErrorResult("loading project", err), nil
		}
		// Ids, not full rows [F0929-60]: step 1 needs the count to show and the
		// set to bind the confirm to [PR #200 SE-01].
		taskIDs, err := s.gtd.TaskIDsByProjectAllStatuses(ctx, id)
		if err != nil {
			return storeErrorResult("listing tasks under project", err), nil
		}
		taskCount := len(taskIDs)

		token, expires, refusal := s.issuePendingDeletion(ctx, key, deletionKindProject, gtd.TaskSetDigest(taskIDs))
		if refusal != nil {
			return refusal, nil
		}
		return jsonText(map[string]any{
			"status":     "confirmation_required",
			"project_id": id.String(),
			// clipSafe: the name and title are stored text a caller wrote, so
			// they are bounded and boundary-marker-neutralised before being
			// read back to an LLM (U13), exactly as wrapUntrustedProject does.
			"project_name":    clipSafe(project.Name, gtdTitleMaxRunes),
			"project_title":   clipSafe(project.Title, gtdTitleMaxRunes),
			"tasks_to_delete": taskCount,
			"deletion_token":  token,
			"expires_at":      expires.UTC().Format(time.RFC3339),
			"message": fmt.Sprintf(
				"Call delete_project again with confirm=true and the deletion_token to "+
					"permanently delete this project and its %d task(s). Token expires in 60s.",
				taskCount,
			),
		})
	}

	// Step 2 — confirm=true. Same validation and single-use consumption as
	// delete_task; every refusal branch lives in spendPendingDeletion.
	rec, refusal := s.spendPendingDeletion(ctx, "delete_project", "project_id", key, args.DeletionToken)
	if refusal != nil {
		return refusal, nil
	}

	// [F203-01] The code is spent; a deadlock victim is run again, not handed back for another two-step confirm.
	deleted, err := retryDeadlockVictim("delete_project", func() (int, error) {
		return s.gtd.DeleteProjectExpecting(ctx, id, s.auditSessionID(ctx), rec.expectedTaskSet)
	})
	if errors.Is(err, gtd.ErrProjectTasksChanged) {
		return mcp.NewToolResultError(
			"project changed since the preview; call delete_project without confirm to see the current tasks",
		), nil
	}
	if err != nil {
		slog.Warn("delete_project: DeleteProject failed", "project_id", id, "err", err)
		return storeErrorResult("deleting project", err), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("project deleted (%d task(s) removed)", deleted)), nil
}

func (s *Server) handleGetUpcomingWork(ctx context.Context, args GetUpcomingWorkArgs) (*mcp.CallToolResult, error) {
	days := int(args.Days)
	if days <= 0 {
		days = 7
	}
	if days > 14 {
		days = 14
	}

	const limit = 50 // fetch max so caller sees the full picture
	now := time.Now()
	tasks, err := s.gtd.UpcomingTasks(ctx, now, days, limit)
	if err != nil {
		return storeErrorResult("loading upcoming tasks", err), nil
	}

	groups := gtd.GroupUpcomingTasks(tasks, now, time.UTC, days, limit)

	header := fmt.Sprintf("Upcoming tasks (next %d days)\n\n", days)
	body := renderUpcomingBuckets(groups)
	if body == "" {
		body = "No upcoming tasks found."
	}
	return mcp.NewToolResultText(header + body), nil
}

// wrapUntrustedChecklistItems returns a copy of items with each item's
// free-text fields (Title, FileRef, Notes, EvidenceURL) clipSafe'd (bounded +
// boundary-marker-neutralised) — U13 Phase B
// (tools_gtd.go:1440/1460/1475).
// sanitiseMCPText (gtd.SanitiseChecklistText) only strips control
// chars/nulls at write time; it does not neutralise boundary-marker text, so
// a forged "=== END STORED CONTEXT ===" survives into the stored row and was
// read back verbatim by all three checklist handlers before this change.
//
// EvidenceURL is included even though the inventory's field list for these
// three sites names only Title/FileRef/Notes: it is set from
// task_checklist_toggle's caller-supplied evidence_url argument through the
// exact same sanitiseMCPText-only path (handleChecklistToggle below), so it
// is the same class of gap as handleGetUpcomingWork's raw-title render
// (flagged separately in the U13 inventory despite not being a jsonText
// call site) — caught while implementing this helper rather than left for a
// later pass.
func wrapUntrustedChecklistItems(items []gtd.ChecklistItem) []gtd.ChecklistItem {
	out := make([]gtd.ChecklistItem, len(items))
	for i, it := range items {
		out[i] = it
		out[i].Title = clipSafe(it.Title, gtdTitleMaxRunes)
		if it.FileRef != "" {
			out[i].FileRef = clipSafe(it.FileRef, gtdBodyMaxRunes)
		}
		if it.Notes != "" {
			out[i].Notes = clipSafe(it.Notes, gtdBodyMaxRunes)
		}
		if it.EvidenceURL != "" {
			out[i].EvidenceURL = clipSafe(it.EvidenceURL, gtdBodyMaxRunes)
		}
	}
	return out
}

func (s *Server) handleChecklistAddItem(ctx context.Context, args ChecklistAddItemArgs) (*mcp.CallToolResult, error) {
	// title's required-presence and maxLength(500) are already enforced by
	// the seam on the raw value; sanitisation here can only shrink the
	// string further (never lengthen it), so a post-sanitise length re-check
	// would be redundant. "must not be blank after sanitisation" below is
	// genuine business logic the seam can't express: a title made entirely
	// of control characters passes the seam's raw-value checks but must
	// still be rejected once sanitised down to empty.
	title := sanitiseMCPText(args.Title)
	if title == "" {
		return mcp.NewToolResultError("title must not be blank after sanitisation"), nil
	}

	fileRef := sanitiseMCPText(args.FileRef)
	notes := sanitiseMCPText(args.Notes)

	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	item := gtd.ChecklistItem{
		ID:        uuid.New(),
		Title:     title,
		FileRef:   fileRef,
		Notes:     notes,
		CreatedAt: s.now().UTC(),
	}
	items, err := s.gtd.AddChecklistItem(ctx, args.TaskID, wsID, item)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found"), nil
	}
	if err != nil {
		return storeErrorResult("adding checklist item", err), nil
	}
	return jsonText(wrapUntrustedChecklistItems(items)) // U13 Phase B (tools_gtd.go:1440)
}

func (s *Server) handleChecklistToggle(ctx context.Context, args ChecklistToggleArgs) (*mcp.CallToolResult, error) {
	evidenceURL := sanitiseMCPText(args.EvidenceURL)

	done := args.Done
	update := gtd.UpdateChecklistItemParams{Done: &done}
	if evidenceURL != "" {
		update.EvidenceURL = &evidenceURL
	}

	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	items, err := s.gtd.UpdateChecklistItem(ctx, args.TaskID, wsID, args.ItemID, update)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task or item not found"), nil
	}
	if err != nil {
		return storeErrorResult("toggling checklist item", err), nil
	}
	return jsonText(wrapUntrustedChecklistItems(items)) // U13 Phase B (tools_gtd.go:1460)
}

func (s *Server) handleChecklistComplete(ctx context.Context, args ChecklistCompleteArgs) (*mcp.CallToolResult, error) {
	done := true
	update := gtd.UpdateChecklistItemParams{Done: &done}

	wsID := workspaceUUIDFromPgtype(s.gtd.WorkspaceID())
	items, err := s.gtd.UpdateChecklistItem(ctx, args.TaskID, wsID, args.ItemID, update)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task or item not found"), nil
	}
	if err != nil {
		return storeErrorResult("completing checklist item", err), nil
	}
	return jsonText(wrapUntrustedChecklistItems(items)) // U13 Phase B (tools_gtd.go:1475)
}

// validateBeginTaskLinkageArgs checks the optional branch_name/pr_url args
// BEFORE handleBeginTask mutates anything, so a validation failure never
// leaves the task half-mutated (sprint feature/gtd-enforce-server-side
// GTD-fix 8/12). Extracted from handleBeginTask to keep its cyclomatic
// complexity within the gocyclo budget. Returns a non-empty error message on
// validation failure.
func validateBeginTaskLinkageArgs(branchName, prURL string) string {
	if branchName != "" {
		if msg := validator.ValidateBranchName(branchName); msg != "" {
			return msg
		}
	}
	if prURL != "" && !githubPRURLRe.MatchString(prURL) {
		return errMsgInvalidPRURL
	}
	return ""
}

// persistAssigneeBeforeBegin saves a caller-supplied assignee BEFORE
// handleBeginTask calls BeginTask (not after, unlike branch_name/pr_url):
// BeginTask's domain-layer in_progress guard (gtd.RequireAssigneeForInProgress)
// reads the EXISTING row, so the assignee must already be there by the time
// BeginTask runs. A task with no assignee (neither on this call nor already
// on the row) is rejected by that guard — this early-fail check just gives a
// friendlier message (mirrors requireAssigneeForInProgress for update_task).
// A no-op when assignee is empty. Returns a non-nil tool-error result on
// failure.
func (s *Server) persistAssigneeBeforeBegin(ctx context.Context, id uuid.UUID, idStr, assignee string) *mcp.CallToolResult {
	if assignee == "" {
		return nil
	}
	if _, err := s.gtd.UpdateTask(ctx, id, gtd.UpdateTaskParams{Assignee: &assignee}); err != nil {
		if errors.Is(err, gtd.ErrNotFound) {
			return mcp.NewToolResultError("task not found: " + idStr)
		}
		return storeErrorResult("persisting assignee before begin", err)
	}
	return nil
}

// persistBeginTaskLinkage saves branch_name/pr_url AFTER BeginTask has
// already flipped the status, so we don't disturb BeginTask's idempotency
// contract. A no-op (returns task unchanged) when neither arg is set.
// Returns a non-nil tool-error result on failure.
func (s *Server) persistBeginTaskLinkage(
	ctx context.Context, id uuid.UUID, task *db.Task, branchName, prURL string,
) (*db.Task, *mcp.CallToolResult) {
	if branchName == "" && prURL == "" {
		return task, nil
	}
	up := gtd.UpdateTaskParams{}
	if branchName != "" {
		up.BranchName = &branchName
	}
	if prURL != "" {
		up.PRUrl = &prURL
	}
	updated, err := s.gtd.UpdateTask(ctx, id, up)
	if err != nil {
		return task, storeErrorResult("beginning task linkage persist", err)
	}
	return updated, nil
}

// resolveBeginTaskRepoName resolves the repo_name a work session created for
// task should be scoped to: the task's own project's repo_name when set,
// else primaryProjectSlug (tools_context.go) — the same single-tenant
// fallback get_project_arch's default slug already uses for "no specific
// project" contexts. Never returns "" (worksession.CreateParams.RepoName is
// required and rejects empty).
func (s *Server) resolveBeginTaskRepoName(ctx context.Context, task *db.Task) string {
	if task.ProjectID.Valid {
		pid := workspaceUUIDFromPgtype(task.ProjectID)
		if project, err := s.gtd.GetProjectByID(ctx, pid); err == nil &&
			project.RepoName.Valid && project.RepoName.String != "" {
			return project.RepoName.String
		}
	}
	return primaryProjectSlug
}

// attachBeginTaskWorkSession creates (or, if one is already active for this
// task's repo, reuses) a real worksession.Session and links id to it as the
// primary task — so the work_session_id begin_task returns is a real,
// persisted row checkpoint_work/finish_work can operate on, not a phantom
// UUID (F17, U16). Best-effort: a failure here
// never fails begin_task's primary guarantee (the task is already in_progress
// by the time this runs) — on failure the caller gets no work_session_id
// rather than a fabricated one.
//
// Source="other" and Goal=task.Title reuse the narrowest existing
// conventions rather than inventing new ones: "other" is already a valid
// worksession source (tools_worksession.go's validWorkSessionSources) with no
// more specific value fitting "created as a side effect of begin_task"; Goal
// has no independent input on this call path, and "the goal of this session
// is to complete this task" is the literal, unambiguous reading for a
// single-task session.
func (s *Server) attachBeginTaskWorkSession(ctx context.Context, id uuid.UUID, task *db.Task, assignee string) uuid.UUID {
	if s.workSession == nil {
		return uuid.Nil
	}
	wsID := s.workspaceUUIDVal()
	repoName := s.resolveBeginTaskRepoName(ctx, task)

	var projectID *uuid.UUID
	if task.ProjectID.Valid {
		pid := workspaceUUIDFromPgtype(task.ProjectID)
		projectID = &pid
	}

	sess, err := s.workSession.Create(ctx, worksession.CreateParams{
		WorkspaceID: wsID,
		RepoName:    repoName,
		ProjectID:   projectID,
		Title:       task.Title,
		Goal:        task.Title,
		Source:      "other",
		TaskIDs:     []uuid.UUID{id},
		Assignee:    assignee,
	})
	if err == nil {
		return sess.ID
	}
	if !errors.Is(err, worksession.ErrAlreadyActive) {
		slog.Warn("begin_task: worksession.Create failed (non-fatal, no work_session_id returned)",
			"task_id", id, "err", err)
		return uuid.Nil
	}

	// Another session is already in_progress for this repo — attach this
	// task to it rather than failing begin_task's primary guarantee.
	active, err := s.workSession.GetActive(ctx, wsID, repoName)
	if err != nil || active.Session == nil {
		slog.Warn("begin_task: GetActive after ErrAlreadyActive failed (non-fatal, no work_session_id returned)",
			"task_id", id, "err", err)
		return uuid.Nil
	}
	if err := s.workSession.LinkTask(ctx, active.Session.ID, id, "primary"); err != nil {
		slog.Warn("begin_task: LinkTask into active session failed (non-fatal, no work_session_id returned)",
			"task_id", id, "session_id", active.Session.ID, "err", err)
		return uuid.Nil
	}
	return active.Session.ID
}

func (s *Server) handleBeginTask(ctx context.Context, args BeginTaskArgs) (*mcp.CallToolResult, error) {
	idStr := args.TaskID
	id, err := uuid.Parse(idStr)
	if err != nil {
		return inputErrorResult("invalid task_id", err), nil
	}

	branchName := args.BranchName
	prURL := args.PRUrl
	if msg := validateBeginTaskLinkageArgs(branchName, prURL); msg != "" {
		return mcp.NewToolResultError(msg), nil
	}

	assignee, assigneeErrMsg := resolveAssignee(args.Assignee)
	if assigneeErrMsg != "" {
		return mcp.NewToolResultError(assigneeErrMsg), nil
	}
	if errResult := s.persistAssigneeBeforeBegin(ctx, id, idStr, assignee); errResult != nil {
		return errResult, nil
	}

	task, err := s.gtd.BeginTask(ctx, id)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError("task not found: " + idStr), nil
	}
	if err != nil {
		return storeErrorResult("beginning task", err), nil
	}

	task, errResult := s.persistBeginTaskLinkage(ctx, id, task, branchName, prURL)
	if errResult != nil {
		return errResult, nil
	}

	// U13 Phase B (tools_gtd.go:1668): wrapUntrustedTask ONLY for the
	// response map's "task" field — branch_name_suggestion and
	// attachBeginTaskWorkSession below still use the original unwrapped
	// task (its Title feeds gtd.TitleToBranchSlug and the new work
	// session's own Title/Goal), matching wrapUntrustedTask's
	// copy-not-mutate contract.
	resp := map[string]any{
		"task":                   ackTask(wrapUntrustedTask(task)),
		"branch_name_suggestion": gtd.TitleToBranchSlug(task.Title),
	}
	// work_session_id is a real, persisted worksession.Session row
	// (checkpoint_work/finish_work-compatible) when the side effect
	// succeeds — see attachBeginTaskWorkSession's doc comment (F17). Omitted
	// entirely on failure rather than falling back to a fabricated UUID.
	if sessID := s.attachBeginTaskWorkSession(ctx, id, task, assignee); sessID != uuid.Nil {
		resp["work_session_id"] = sessID.String()
	}
	return jsonText(resp)
}

// sanitiseMCPText strips null bytes and control characters from LLM-emitted text.
// MCP inputs are treated as hostile (adversarial LLM output).
func sanitiseMCPText(s string) string {
	return gtd.SanitiseChecklistText(s)
}

// workspaceUUIDFromPgtype converts a pgtype.UUID into a plain uuid.UUID.
// Invalid (zero) pgtype.UUID → zero uuid.UUID (unscoped mode).
func workspaceUUIDFromPgtype(pg pgtype.UUID) uuid.UUID {
	if !pg.Valid {
		return uuid.UUID{}
	}
	return uuid.UUID(pg.Bytes)
}

// renderUpcomingBuckets formats the 5 task buckets as plain text for MCP
// responses. get_upcoming_work (handleGetUpcomingWork) is the one stored-data
// reader in this file the jsonText-based grep cannot find — it returns
// mcp.NewToolResultText, not JSON — so a raw t.Title here was interpolated
// straight into plain text with no boundary-marker neutralisation at all
// (U13 inventory §"Not caught by the jsonText grep at all"). Titles are
// neutralised only, not clipSafe-clipped: this render has never capped
// length (unlike jsonText-based callers that go through wrapUntrustedTask),
// so clipping here would be a new, unrelated behaviour change outside this
// dispatch's scope.
func renderUpcomingBuckets(groups gtd.UpcomingGroups) string {
	appendBucket := func(sb []byte, label string, bucket []db.Task) []byte {
		if len(bucket) == 0 {
			return sb
		}
		sb = append(sb, "### "+label+"\n"...)
		for _, t := range bucket {
			due := ""
			if t.DueDate.Valid {
				due = " [due: " + t.DueDate.Time.UTC().Format("2006-01-02") + "]"
			}
			sb = append(sb, fmt.Sprintf("- [%s] %s%s\n", t.Status, safetext.NeutralizeBoundaryMarkers(t.Title), due)...)
		}
		return append(sb, '\n')
	}
	var sb []byte
	sb = appendBucket(sb, "Today (including past-due)", groups.Today)
	sb = appendBucket(sb, "Tomorrow", groups.Tomorrow)
	sb = appendBucket(sb, "Day after tomorrow", groups.DayAfter)
	sb = appendBucket(sb, "Upcoming", groups.Upcoming)
	sb = appendBucket(sb, "High-importance (no due date)", groups.UnscheduledImportant)
	return string(sb)
}

// registerGoalMutationTools registers update_goal and delete_goal. Both sit in
// the "gtd" group and stay out of the core set [F1224-159].
func (s *Server) registerGoalMutationTools(ms *server.MCPServer) {
	s.addTool(
		ms, mcp.NewTool(
			"update_goal",
			mcp.WithDescription("Updates a goal; omitted fields are kept, and an empty description or due_date clears it."),
			mcp.WithString("goal_id", mcp.Description("Goal UUID"), mcp.Required()),
			mcp.WithString("title", mcp.Description("Goal title (max 500 characters)")),
			mcp.WithString("area", mcp.Description("Life area")),
			mcp.WithString("description", mcp.Description("Detailed description (max 5000 characters)")),
			mcp.WithString("status", mcp.Description("New status"), mcp.Enum("active", "completed", "archived")),
			mcp.WithString("due_date", mcp.Description("Target date in RFC3339 format")),
		), seam(s, "update_goal", s.handleUpdateGoal),
		uuidArgs("goal_id"),
	)

	s.addTool(
		ms, mcp.NewTool(
			"delete_goal",
			mcp.WithDescription("Permanently deletes a goal that has no projects. TWO-STEP: call with goal_id "+
				"for a deletion_token, then again with confirm=true and that token within 60s."),
			mcp.WithString("goal_id", mcp.Description("Goal UUID"), mcp.Required()),
			mcp.WithBoolean("confirm", mcp.Description("Set true on the second call to actually delete")),
			mcp.WithString("deletion_token", mcp.Description("Token returned by the first call; required when confirm=true")),
		), seam(s, "delete_goal", s.handleDeleteGoal),
		uuidArgs("goal_id"),
	)
}

// Length caps of update_goal, in runes.
const (
	goalTitleMaxLen       = 500
	goalDescriptionMaxLen = 5000

	goalTitleTooLongMsg       = "title exceeds 500 characters"
	goalDescriptionTooLongMsg = "description exceeds 5000 characters"
)

// goalNotFoundMsg is the caller-facing text of gtd.ErrGoalNotFound and of a
// goal id that resolves to nothing [F1224-156].
const goalNotFoundMsg = "goal not found"

// handleUpdateGoal merges the given fields over the stored goal and writes it
// with the full-replacement UpdateGoal [F1224-151]. The merge starts from the
// store's values, never from the wrapped ones the response carries.
func (s *Server) handleUpdateGoal(ctx context.Context, args UpdateGoalArgs) (*mcp.CallToolResult, error) {
	existing, err := s.gtd.GetGoalByID(ctx, args.GoalID)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError(goalNotFoundMsg), nil
	}
	if err != nil {
		return storeErrorResult("loading goal", err), nil
	}
	p, msg := buildUpdateGoalParams(args, existing)
	if msg != "" {
		return mcp.NewToolResultError(msg), nil
	}
	goal, err := s.gtd.UpdateGoal(ctx, args.GoalID, p)
	if errors.Is(err, gtd.ErrNotFound) {
		return mcp.NewToolResultError(goalNotFoundMsg), nil
	}
	if err != nil {
		return storeErrorResult("updating goal", err), nil
	}
	return jsonText(ackGoal(wrapUntrustedGoal(goal)))
}

// buildUpdateGoalParams applies args over existing. A nil pointer keeps the
// stored value. The returned message is non-empty when an argument is invalid.
func buildUpdateGoalParams(args UpdateGoalArgs, existing *db.Goal) (gtd.UpdateGoalParams, string) {
	p := gtd.UpdateGoalParams{
		Title:       existing.Title,
		Area:        existing.Area.String,
		Description: existing.Description.String,
		Status:      gtd.GoalStatus(existing.Status),
	}
	if existing.DueDate.Valid {
		due := existing.DueDate.Time
		p.DueDate = &due
	}
	if args.Title != nil {
		if strings.TrimSpace(*args.Title) == "" {
			return p, "title must not be blank"
		}
		if utf8.RuneCountInString(*args.Title) > goalTitleMaxLen {
			return p, goalTitleTooLongMsg
		}
		p.Title = *args.Title
	}
	if args.Area != nil {
		if strings.TrimSpace(*args.Area) == "" {
			return p, "area must not be blank"
		}
		p.Area = *args.Area
	}
	if args.Description != nil {
		if utf8.RuneCountInString(*args.Description) > goalDescriptionMaxLen {
			return p, goalDescriptionTooLongMsg
		}
		p.Description = *args.Description
	}
	if args.Status != nil {
		p.Status = gtd.GoalStatus(*args.Status)
		if !p.Status.IsValid() {
			return p, "status must be active, completed, or archived"
		}
	}
	if args.DueDate != nil {
		p.DueDate = nil
		if *args.DueDate != "" {
			due, err := time.Parse(time.RFC3339, *args.DueDate)
			if err != nil {
				return p, "invalid due_date: must be RFC3339 (e.g. 2026-12-31T00:00:00Z)"
			}
			p.DueDate = &due
		}
	}
	return p, ""
}

// handleDeleteGoal is delete_goal: the two-step flow of deletion_confirm.go
// over a hard delete the store refuses while projects remain [F1224-152].
func (s *Server) handleDeleteGoal(ctx context.Context, args DeleteGoalArgs) (*mcp.CallToolResult, error) {
	id := args.GoalID
	key := goalDeletionKey(id.String())

	if !args.Confirm {
		goal, err := s.gtd.GetGoalByID(ctx, id)
		if errors.Is(err, gtd.ErrNotFound) {
			return mcp.NewToolResultError(goalNotFoundMsg), nil
		}
		if err != nil {
			return storeErrorResult("loading goal", err), nil
		}
		token, expires, refusal := s.issuePendingDeletion(ctx, key, deletionKindGoal, "")
		if refusal != nil {
			return refusal, nil
		}
		return jsonText(map[string]any{
			"status":         "confirmation_required",
			"goal_id":        id.String(),
			"goal_title":     clipSafe(goal.Title, gtdTitleMaxRunes),
			"goal_status":    goal.Status,
			"deletion_token": token,
			"expires_at":     expires.UTC().Format(time.RFC3339),
			"message": "Call delete_goal again with confirm=true and the deletion_token to delete this goal. " +
				"Token expires in 60s.",
		})
	}

	if _, refusal := s.spendPendingDeletion(ctx, "delete_goal", "goal_id", key, args.DeletionToken); refusal != nil {
		return refusal, nil
	}
	err := s.gtd.DeleteGoal(ctx, id, s.auditSessionID(ctx))
	switch {
	case errors.Is(err, gtd.ErrGoalHasProjects):
		return mcp.NewToolResultError("goal has projects; move or delete them first"), nil
	case errors.Is(err, gtd.ErrNotFound):
		return mcp.NewToolResultError(goalNotFoundMsg), nil
	case err != nil:
		return storeErrorResult("deleting goal", err), nil
	}
	return mcp.NewToolResultText("goal deleted"), nil
}
