package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/session"
	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/Wayne997035/wayneblacktea/v2/internal/workspace"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// primaryProjectSlug is the slug used for the primary project's arch snapshot.
const primaryProjectSlug = "wayneblacktea"

func (s *Server) registerContextTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"get_today_context",
		mcp.WithDescription(
			"CALL AT SESSION START. Returns active goals, projects, weekly progress, pending session handoff "+
				"(presence + next_actions_total only, no text), and pulled_forward (up to 5 important tasks not "+
				"yet due, surfaced early so they aren't missed). This is a compact index, not full records: long "+
				"text is clipped with a trailing … and lists are capped (the *_total fields report the real "+
				"counts). To read anything clipped, run expand_tools(group=\"gtd\") first — get_task, get_project "+
				"and list_goals are hidden until then. For the pending handoff's full intent, context_summary "+
				"and next_actions, read the resource wayneblacktea://session/handoff/latest.",
		),
	), s.handleGetTodayContext)

	// [F170-01] limit/offset are advertised here but validated in the handler
	// (parseRepoPagingArgs) rather than by the toolspec seam: this tool keeps
	// its raw mcp.CallToolRequest signature, because migrating it to
	// s.addTool + seam() would change handleListActiveRepos' signature and
	// break its existing caller in u13_phase_b_b4_test.go, a file this
	// dispatch does not own.
	//
	// [F170-02] The description names the *_truncated flags and the
	// full-record path. sync_repo is deliberately labelled a WRITE: it is the
	// only single-repo read this server exposes, but it re-stamps the row
	// (workspace.sql UpsertRepo sets last_activity = EXCLUDED.last_activity
	// and updated_at = NOW()), so an agent must not be led to treat it as a
	// free read to escape truncation.
	ms.AddTool(mcp.NewTool(
		"list_active_repos",
		mcp.WithDescription("Returns active repositories in the workspace, most recent activity first. "+
			"Paginated: pass limit (default 20, max 100) and offset to page; the response reports "+
			"limit, offset, returned and has_more so you can tell whether rows remain. "+
			// [GTD 9b47c5a9] has_more being documented was not enough: the caller that
			// broke (auto-dev-loop's reconcile drain) called once and treated the page
			// as the workspace. Saying the flag exists describes the response; this
			// says what the caller must DO, which is the part that was missing.
			"ONE CALL RETURNS ONE PAGE, NOT THE WORKSPACE: to enumerate every repo — "+
			"reconciling merged PRs across all of them, for instance — keep calling with a "+
			"larger offset until has_more is false. Treating the first response as the whole "+
			"set silently drops every repo past the limit and reports no error. "+
			"This is a LIST VIEW, not the full record: description and next_planned_step are projected "+
			"to 500 runes, name/path/language/current_branch and each known_issues entry to 120, and "+
			"known_issues to 5 entries; any field the projection changed carries its own "+
			"\"<field>_truncated\": true, meaning that field differs from the stored value — either "+
			"it was shortened to fit the cap, or a boundary-marker-like substring inside it was "+
			"neutralised; false means the field is byte-identical to what is stored. "+
			"sync_repo returns the same fields at larger caps than this list view — 2,000 runes per "+
			"short field instead of 120, 20,000 for description/next_planned_step instead of 500 "+
			"— still truncated and marker-neutralised the same way, so it is not a byte-exact copy "+
			"of what is stored; sync_repo is also a WRITE that re-stamps the row, so call it only "+
			"when you also intend to update the repo."),
		mcp.WithNumber("limit", mcp.Description("Max repos per page (default 20, max 100)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), s.handleListActiveRepos)

	ms.AddTool(mcp.NewTool(
		"sync_repo",
		mcp.WithDescription("Creates or updates a repository entry with current state. All params "+
			"except name are optional and preserve their stored value when omitted — pass an "+
			"empty string to explicitly clear one."),
		mcp.WithString("name", mcp.Description("Repository name (unique key): "+validator.RepoNameRule), mcp.Required()),
		mcp.WithString("path", mcp.Description("Local filesystem path")),
		mcp.WithString("description", mcp.Description("Short description")),
		mcp.WithString("language", mcp.Description("Primary programming language")),
		mcp.WithString("current_branch", mcp.Description("Current git branch")),
		mcp.WithString("next_planned_step", mcp.Description("What to work on next")),
		mcp.WithString("github_slug", mcp.Description("GitHub owner/repo used by reconcile; empty string clears")),
	), s.handleSyncRepo)
}

// ---------------------------------------------------------------------------
// get_today_context payload budget
// ---------------------------------------------------------------------------

// Rune caps for the free-text fields get_today_context returns. Every client
// calls this tool once per session, so its payload is pure prompt overhead:
// it has to stay a compact index rather than a data dump. Nothing is lost —
// each clipped field has a named follow-up tool in the tool description above.
//
// All caps live in this one block so the budget can be retuned in a single
// place; TestHandleGetTodayContext_PayloadBudget asserts the size for a
// production-shaped dataset and TestHandleGetTodayContext_AdversarialBudget
// asserts the size when every one of these caps is saturated at once.
//
// EVERY free-text field projected into the payload must go through one of
// these caps. Leaving one uncapped makes the tool description's "long text is
// clipped" claim false for that field and hands any writer an unbounded
// session-start payload (PR #156 security review M-1: the three title fields
// were uncapped, measured at 200,000 runes out for 200,000 runes in).
const (
	sprintSummaryMaxRunes = 250
	// Title caps. Titles are short by convention but nothing enforces that at
	// write time (add_task / create_goal / create_project take an unbounded
	// title and the columns are TEXT), so the read side caps them like every
	// other free-text field. The caps are generous relative to real titles
	// (production max: 82 runes for a task, 26 for a goal, 15 for a project)
	// so clipping a legitimate title stays a non-event.
	goalTitleMaxRunes = 120
	taskTitleMaxRunes = 150
	// projectNameMaxRunes caps projects.name, which doubles as the lookup key
	// for get_project(name). A clipped name will not resolve there — accepted:
	// a name longer than this is already outside any legitimate use, and
	// list_projects still returns the row.
	projectNameMaxRunes  = 80
	projectTitleMaxRunes = 120
	// maxContextGoals / maxContextProjects cap how many rows ride along.
	// ActiveGoals / ListActiveProjects have no SQL LIMIT, so without these the
	// payload grows linearly with the number of active rows — the second half
	// of M-1, and the reason a per-field rune cap alone is not a bound.
	//
	// The cap is applied HERE rather than in the query on purpose: both
	// lookups are shared with the web UI, the MCP resource, list_goals /
	// list_projects and the weekly-goal-review scheduler job, and a LIMIT in
	// the shared SQL would silently truncate all of them — including
	// list_goals, which this tool's own description names as the way to read
	// what it clipped. Real counts ride along as goals_total / projects_total.
	maxContextGoals    = 10
	maxContextProjects = 10
)

// storedDataNotice is the single in-payload statement that everything
// get_today_context returns is stored data rather than instructions. It is
// shared with the wayneblacktea://session/handoff/latest resource
// (resources.go handoffResource.StoredDataNotice) — both readers of
// neutralised-but-unfenced free text apply it, so a wording fix here also
// closes the gap for that resource.
//
// Field disposition (PR #156 security review M-3, updated by W3 token-diet,
// wording tightened by PR #157 round-2 security review M-R1): every free-text
// field either reader projects without an individual fence — get_today_
// context's goal/project/pulled_forward titles, plus the handoff resource's
// repo_name and next_actions.title/command/expected — is neutralised against
// forged markers and relies on this notice instead of a per-field fence; they
// repeat per row, and a three-line fence around each one would cost more than
// the field itself on payloads every session pays for. The notice text names
// command/expected explicitly (not just "titles and summaries") because those
// two are the highest-risk unfenced fields — command reads as a shell
// instruction and expected can be worded as a directive to the reading agent,
// neither of which the previous "titles and summaries" framing covered (PR
// #157 round-2 finding: the notice said "titles and summaries" while the
// payload it captioned also carried an un-fenced command field). The one
// field that used to warrant an individual fence, pending_handoff's
// intent/context_summary, no longer rides in get_today_context's payload at
// all (W3): pending_handoff here is presence-only, and the full, individually
// fenced text lives at the read-only resource
// wayneblacktea://session/handoff/latest instead, which fences
// intent/context_summary and uses this notice for its own unfenced fields.
const storedDataNotice = safetext.StoredDataNotice

// clipMarker is the single-rune (U+2026) marker appended to clipped text. One
// rune, so a clipped field costs cap+1 runes and the marker can never be split
// across a truncation boundary.
const clipMarker = "…"

// clipRunes returns s capped at maxRunes, appending clipMarker if — and only
// if — s was actually shortened. Rune-based via truncateRunes
// (middleware_classify.go), so multi-byte text (CJK) is never cut mid-rune
// and the result is always valid UTF-8.
func clipRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return truncateRunes(s, maxRunes) + clipMarker
}

// textValue unwraps a nullable pgtype.Text; SQL NULL becomes "".
func textValue(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}

// clipSafe is the projection helper every free-text field in this payload goes
// through: clip to the field's cap, strip any boundary marker the content
// carries (boundary_markers.go), then clip again.
//
// Without the neutralisation step, stored text could carry a verbatim
// "=== END STORED CONTEXT ===" and make whatever follows it look like it sits
// outside the fence wrapped around pending_handoff's free text.
//
// The clip is applied on BOTH sides of the neutralisation on purpose. Clipping
// first keeps the replacement scan off a 200,000-rune input; clipping again
// afterwards is what makes maxRunes a hard bound, because one marker in the
// set is a rune shorter than the placeholder that replaces it and marker-dense
// content would otherwise grow back past the cap.
func clipSafe(s string, maxRunes int) string {
	return clipRunes(neutralizeBoundaryMarkers(clipRunes(s, maxRunes)), maxRunes)
}

// ---------------------------------------------------------------------------
// slim wire types
// ---------------------------------------------------------------------------

type weeklyProgress struct {
	Completed int64 `json:"completed"`
	Total     int64 `json:"total"`
}

type latestStatusSnapshot struct {
	GeneratedAt    string `json:"generated_at"`
	SprintSummary  string `json:"sprint_summary"`
	SotaCatchupPct int    `json:"sota_catchup_pct"`
}

// goalSummary is the slim projection of db.Goal for get_today_context.
// Timestamps other than due_date, the workspace id and the description are
// dropped entirely (W4, token-diet) — list_goals returns the complete
// record, and is reachable via expand_tools(group="gtd") per this tool's own
// description.
type goalSummary struct {
	ID      uuid.UUID          `json:"id"`
	Title   string             `json:"title"`
	Status  string             `json:"status"`
	Area    string             `json:"area,omitempty"`
	DueDate pgtype.Timestamptz `json:"due_date"`
}

// projectSummary is the slim projection of db.Project for get_today_context.
// get_project(name) returns the complete record, including description
// (dropped here entirely as of W4).
type projectSummary struct {
	ID       uuid.UUID   `json:"id"`
	Name     string      `json:"name"`
	Title    string      `json:"title"`
	Status   string      `json:"status"`
	Area     string      `json:"area,omitempty"`
	Priority int32       `json:"priority"`
	GoalID   pgtype.UUID `json:"goal_id"`
	RepoName string      `json:"repo_name,omitempty"`
}

// pulledForwardTask is the slim projection of db.Task for the pulled_forward
// field. The task's `context` column is deliberately not exposed at all (it is
// the single largest text column on the row); description is dropped
// entirely too as of W4 — get_task(task_id) returns both.
type pulledForwardTask struct {
	ID         uuid.UUID          `json:"id"`
	ProjectID  pgtype.UUID        `json:"project_id"`
	Title      string             `json:"title"`
	Status     string             `json:"status"`
	Priority   int32              `json:"priority"`
	Importance pgtype.Int2        `json:"importance"`
	DueDate    pgtype.Timestamptz `json:"due_date"`
	Kind       string             `json:"kind"`
}

// nextActionSummary is the neutralised projection of session.NextAction used
// by the wayneblacktea://session/handoff/latest resource (resources.go).
// pendingHandoffSummary (get_today_context) no longer carries next_actions
// rows at all as of W3 — only next_actions_total.
type nextActionSummary struct {
	Step      int    `json:"step"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Command   string `json:"command,omitempty"`
	Expected  string `json:"expected,omitempty"`
	RefTaskID string `json:"ref_task_id,omitempty"`
}

// pendingHandoffSummary is the presence-only, session-start-sized view of a
// session handoff (W3, token-diet). It intentionally carries no free text at
// all: intent, context_summary and next_actions all used to ride here
// (fenced/clipped) but the only thing a session-start payload actually needs
// is "is there a handoff to resolve, and how many next actions does it
// have" — the full text is one read away at the read-only resource
// wayneblacktea://session/handoff/latest (resources.go), which fences it the
// same way this type used to.
//
// It is intentionally a SEPARATE type from pendingHandoffView rather than a
// slimming of it: set_session_handoff (tools_session.go) echoes the CALLER'S
// OWN just-written text straight back through buildPendingHandoffView, and
// this type must never do that. (mark_next_action_done used to share that
// echo-back too, but its caller only supplies handoff_id + step — the
// content being read back was written by a possibly earlier, possibly
// untrusted session, so PR #158 round-2 security review moved it onto
// buildHardenedHandoffView (tools_session.go), the same clip+fence+
// neutralise+byte-budget view the read-only resource uses.) Only
// get_today_context uses this type.
type pendingHandoffSummary struct {
	ID               uuid.UUID          `json:"id"`
	RepoName         string             `json:"repo_name,omitempty"`
	CreatedAt        pgtype.Timestamptz `json:"created_at"`
	NextActionsTotal int                `json:"next_actions_total"`
}

// pendingHandoffView is the JSON-friendly view of a session handoff returned
// in get_today_context. next_actions is decoded from raw JSON bytes to a typed
// slice so callers see a proper array (not base64-encoded bytes).
type pendingHandoffView struct {
	ID             uuid.UUID            `json:"id"`
	ProjectID      pgtype.UUID          `json:"project_id"`
	RepoName       pgtype.Text          `json:"repo_name"`
	Intent         string               `json:"intent"`
	ContextSummary pgtype.Text          `json:"context_summary"`
	ResolvedAt     pgtype.Timestamptz   `json:"resolved_at"`
	CreatedAt      pgtype.Timestamptz   `json:"created_at"`
	WorkspaceID    pgtype.UUID          `json:"workspace_id"`
	NextActions    []session.NextAction `json:"next_actions"`
}

// buildPendingHandoffView converts a db.SessionHandoff into a pendingHandoffView,
// decoding the raw next_actions bytes into a typed slice.
//
// Do NOT add clipping here: tools_session.go's handleSetSessionHandoff
// returns this view verbatim, where the response is an echo-back of what the
// CALLER JUST WROTE in this same turn and must stay byte-exact — that trust
// premise does not hold for a handoff written by a different, possibly
// untrusted, earlier session, which is why handleMarkNextActionDone
// (tools_session.go) no longer returns this view directly; it passes the
// same *db.SessionHandoff through buildHardenedHandoffView instead (PR #158
// round-2 security review), which still calls this function internally for
// the next_actions decode but clips/fences/neutralises/byte-budgets
// everything before it leaves the process.
func buildPendingHandoffView(h *db.SessionHandoff) *pendingHandoffView {
	if h == nil {
		return nil
	}
	v := &pendingHandoffView{
		ID:             h.ID,
		ProjectID:      h.ProjectID,
		RepoName:       h.RepoName,
		Intent:         h.Intent,
		ContextSummary: h.ContextSummary,
		ResolvedAt:     h.ResolvedAt,
		CreatedAt:      h.CreatedAt,
		WorkspaceID:    h.WorkspaceID,
		NextActions:    []session.NextAction{},
	}
	if len(h.NextActions) > 0 && string(h.NextActions) != "[]" {
		var actions []session.NextAction
		if err := json.Unmarshal(h.NextActions, &actions); err != nil {
			slog.Warn("buildPendingHandoffView: corrupt next_actions column", "handoff_id", h.ID, "err", err)
		} else {
			v.NextActions = actions
		}
	}
	return v
}

// buildPendingHandoffSummary converts a db.SessionHandoff into the
// presence-only session-start view. It reuses buildPendingHandoffView purely
// for the next_actions decode (so there is exactly one place that handles a
// corrupt column) — none of the decoded content itself rides in the result,
// only its count.
func buildPendingHandoffSummary(h *db.SessionHandoff) *pendingHandoffSummary {
	if h == nil {
		return nil
	}
	full := buildPendingHandoffView(h)
	return &pendingHandoffSummary{
		ID: h.ID,
		// clipSafe, not textValue: same pre-existing gap as resources.go's
		// handoffResource.RepoName (PR #157 security review C-1) — repo_name
		// had no read-time bound or marker neutralisation here either, and
		// this payload is read at the start of every session. Shares
		// handoffResourceRepoNameMaxRunes with the resource so both readers
		// of RepoName enforce the same bound.
		RepoName:         clipSafe(textValue(h.RepoName), handoffResourceRepoNameMaxRunes),
		CreatedAt:        h.CreatedAt,
		NextActionsTotal: len(full.NextActions),
	}
}

// slimGoals projects at most maxContextGoals rows. Area is a controlled
// vocabulary and the remaining fields are ids/enums/timestamps, so only
// title needs clipping and neutralising (description is dropped entirely —
// W4).
func slimGoals(goals []db.Goal) []goalSummary {
	out := make([]goalSummary, 0, min(len(goals), maxContextGoals))
	for i := range goals {
		if i >= maxContextGoals {
			break
		}
		g := &goals[i]
		out = append(out, goalSummary{
			ID:      g.ID,
			Title:   clipSafe(g.Title, goalTitleMaxRunes),
			Status:  g.Status,
			Area:    textValue(g.Area),
			DueDate: g.DueDate,
		})
	}
	return out
}

// slimProjects projects at most maxContextProjects rows.
func slimProjects(projects []db.Project) []projectSummary {
	out := make([]projectSummary, 0, min(len(projects), maxContextProjects))
	for i := range projects {
		if i >= maxContextProjects {
			break
		}
		p := &projects[i]
		out = append(out, projectSummary{
			ID:       p.ID,
			Name:     clipSafe(p.Name, projectNameMaxRunes),
			Title:    clipSafe(p.Title, projectTitleMaxRunes),
			Status:   p.Status,
			Area:     p.Area,
			Priority: p.Priority,
			GoalID:   p.GoalID,
			RepoName: textValue(p.RepoName),
		})
	}
	return out
}

// slimPulledForward needs no row cap of its own: PullForwardTasks already
// applies LIMIT gtd.PullForwardCap in SQL.
func slimPulledForward(tasks []db.Task) []pulledForwardTask {
	out := make([]pulledForwardTask, 0, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		out = append(out, pulledForwardTask{
			ID:         t.ID,
			ProjectID:  t.ProjectID,
			Title:      clipSafe(t.Title, taskTitleMaxRunes),
			Status:     t.Status,
			Priority:   t.Priority,
			Importance: t.Importance,
			DueDate:    t.DueDate,
			Kind:       t.Kind,
		})
	}
	return out
}

type todayContext struct {
	// StoredDataNotice is always storedDataNotice. It leads the payload so a
	// reader meets it before any stored text.
	StoredDataNotice string        `json:"stored_data_notice"`
	Goals            []goalSummary `json:"goals"`
	// GoalsTotal / ProjectsTotal report how many active rows exist, so a
	// truncated list is visible rather than silent — same contract as
	// next_actions_total.
	GoalsTotal           int                    `json:"goals_total"`
	Projects             []projectSummary       `json:"projects"`
	ProjectsTotal        int                    `json:"projects_total"`
	WeeklyProgress       weeklyProgress         `json:"weekly_progress"`
	PendingHandoff       *pendingHandoffSummary `json:"pending_handoff"`
	LatestStatusSnapshot *latestStatusSnapshot  `json:"latest_status_snapshot,omitempty"`
	// PulledForward holds up to gtd.PullForwardCap important (importance=1)
	// tasks not yet due, auto-surfaced into today's context (2026-07-19 user
	// decision: automatic, data-only, no manual pull tool). Always a non-nil
	// slice — empty array, never null, so clients don't need a presence check.
	PulledForward []pulledForwardTask `json:"pulled_forward"`
	// AreasSummary is one line like "wbt 166 / ai-arch 113 / unsorted 103".
	// It lives here, rather than only in the gtd/areas resource, because the
	// protocol makes get_today_context the one call every session actually
	// starts with — a resource nobody remembers to read answers nothing, and
	// the caller falls back to eyeballing list_tasks, which is the behaviour
	// the area column was added to stop. A flat string, not nested objects:
	// the full breakdown is one resource read away, and this line is paid by
	// every session whether it needs it or not.
	AreasSummary string `json:"areas_summary"`
}

// ---------------------------------------------------------------------------
// parallel fetch
// ---------------------------------------------------------------------------

// todayContextRaw collects the results of the parallel store lookups behind
// get_today_context. Every goroutine writes to its own distinct set of fields
// (distinct memory locations, so no mutex is required) and wg.Wait()
// establishes the happens-before edge that publishes those writes to the
// reader.
type todayContextRaw struct {
	goals       []db.Goal
	goalsErr    error
	projects    []db.Project
	projectsErr error
	completed   int64
	total       int64
	progressErr error
	handoff     *db.SessionHandoff
	handoffErr  error
	pulled      []db.Task
	pulledErr   error
	latestSnap  *latestStatusSnapshot
	areas       []gtd.AreaCount
	areasErr    error
}

// fetchTodayContext runs the six independent store lookups behind
// get_today_context concurrently, turning ~6 serial round trips into one.
//
// sync.WaitGroup, deliberately NOT errgroup:
//   - Error reporting must stay positional (goals → projects → progress →
//     handoff → pull-forward) so a multi-failure response is deterministic.
//     errgroup.Wait returns whichever goroutine happened to fail first, which
//     would make that contract depend on the scheduler.
//   - errgroup.WithContext cancels the sibling goroutines on the first error,
//     which would turn the best-effort snapshot lookup into a spurious
//     context.Canceled slog.Warn — a behaviour regression, not a speed-up.
//
// ctx is passed through unmodified: these are read-only lookups performed on
// behalf of the caller, so the caller's deadline and cancellation are exactly
// the right ones (no detached background writes here).
func (s *Server) fetchTodayContext(ctx context.Context) *todayContextRaw {
	raw := &todayContextRaw{}

	var wg sync.WaitGroup
	wg.Add(7)

	// The area breakdown is the seventh lookup. Its error is deliberately
	// NOT added to the positional error contract below: a failure here must
	// degrade the summary line, never fail the whole session-start call that
	// goals, projects and the handoff depend on. toContext turns areasErr
	// into a visible "unavailable" marker rather than an empty string, so a
	// broken lookup cannot be mistaken for "no areas".
	go func() {
		defer wg.Done()
		raw.areas, raw.areasErr = s.gtd.TaskAreaCounts(ctx)
	}()

	go func() {
		defer wg.Done()
		raw.goals, raw.goalsErr = s.gtd.ActiveGoals(ctx)
	}()

	go func() {
		defer wg.Done()
		raw.projects, raw.projectsErr = s.gtd.ListActiveProjects(ctx)
	}()

	// WeeklyProgress issues two queries internally; they stay inside this one
	// goroutine so the store keeps owning their ordering.
	go func() {
		defer wg.Done()
		raw.completed, raw.total, raw.progressErr = s.gtd.WeeklyProgress(ctx)
	}()

	go func() {
		defer wg.Done()
		h, err := s.session.LatestHandoff(ctx)
		if err != nil && !errors.Is(err, session.ErrNotFound) {
			raw.handoffErr = err
			return
		}
		raw.handoff = h
	}()

	go func() {
		defer wg.Done()
		raw.pulled, raw.pulledErr = s.gtd.PullForwardTasks(ctx, time.Now())
	}()

	go func() {
		defer wg.Done()
		raw.latestSnap = s.fetchLatestStatusSnapshot(ctx)
	}()

	wg.Wait()
	return raw
}

// fetchLatestStatusSnapshot is the best-effort latest-status-snapshot lookup
// (age < 24 h) for the primary project. An unwired store, a missing row or a
// stale row all yield nil; any other failure is logged at warn level and the
// field is simply omitted, so session start never fails on it. Full text is
// available via generate_project_status.
func (s *Server) fetchLatestStatusSnapshot(ctx context.Context) *latestStatusSnapshot {
	if s.snapshotStore == nil {
		return nil
	}
	snap, err := s.snapshotStore.LatestFresh(ctx, primaryProjectSlug, 24*time.Hour)
	if err != nil {
		if !snapshot.IsNotFound(err) {
			slog.Warn("get_today_context: loading latest snapshot", "err", err)
		}
		return nil
	}
	return &latestStatusSnapshot{
		GeneratedAt:    snap.GeneratedAt.UTC().Format(time.RFC3339),
		SprintSummary:  clipSafe(snap.SprintSummary, sprintSummaryMaxRunes),
		SotaCatchupPct: snap.SotaCatchupPct,
	}
}

// toolError returns the first store failure in the documented priority order
// (goals → projects → progress → handoff → pull-forward), or nil when every
// required lookup succeeded. Fixed order = deterministic message even when
// several lookups fail in the same call.
func (r *todayContextRaw) toolError() *mcp.CallToolResult {
	switch {
	case r.goalsErr != nil:
		return storeErrorResult("loading goals", r.goalsErr)
	case r.projectsErr != nil:
		return storeErrorResult("loading projects", r.projectsErr)
	case r.progressErr != nil:
		return storeErrorResult("loading progress", r.progressErr)
	case r.handoffErr != nil:
		return storeErrorResult("loading handoff", r.handoffErr)
	case r.pulledErr != nil:
		return storeErrorResult("loading pull-forward tasks", r.pulledErr)
	default:
		return nil
	}
}

// toContext projects the raw store results into the slim wire payload.
func (r *todayContextRaw) toContext() todayContext {
	return todayContext{
		StoredDataNotice:     storedDataNotice,
		Goals:                slimGoals(r.goals),
		GoalsTotal:           len(r.goals),
		Projects:             slimProjects(r.projects),
		ProjectsTotal:        len(r.projects),
		WeeklyProgress:       weeklyProgress{Completed: r.completed, Total: r.total},
		PendingHandoff:       buildPendingHandoffSummary(r.handoff),
		LatestStatusSnapshot: r.latestSnap,
		PulledForward:        slimPulledForward(r.pulled),
		AreasSummary:         areasSummaryLine(r.areas, r.areasErr),
	}
}

// areasSummaryLine renders the one-line area breakdown, e.g.
// "wbt 166 / ai-arch 113 / unsorted 103".
//
// Areas with zero open tasks are omitted from the LINE (not from the
// gtd/areas resource, which always lists them): this string is paid by every
// session, and a run of "… / foo 0 / bar 0" costs bytes to say nothing. An
// error becomes "unavailable" rather than "" so that a failed lookup and a
// genuinely empty board stay distinguishable.
func areasSummaryLine(areas []gtd.AreaCount, err error) string {
	if err != nil {
		return "unavailable"
	}
	parts := make([]string, 0, len(areas))
	for _, a := range areas {
		if a.Open == 0 {
			continue
		}
		parts = append(parts, a.Area+" "+strconv.Itoa(a.Open))
	}
	if len(parts) == 0 {
		return "none open"
	}
	return strings.Join(parts, " / ")
}

func (s *Server) handleGetTodayContext(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	raw := s.fetchTodayContext(ctx)
	if errResult := raw.toolError(); errResult != nil {
		return errResult, nil
	}
	return jsonText(raw.toContext())
}

// Read-time bounds for db.Repo's free-text fields, applied by
// wrapUntrustedRepo before jsonText — U13.
// sync_repo's args declare no mcp.MaxLength on any of them, so these exist
// purely to stop marker-stuffing / pathological-growth content from
// reaching an unbounded read, sized like wrapUntrustedTask/wrapUntrustedProject's
// gtdTitleMaxRunes/gtdBodyMaxRunes (tools_gtd.go) rather than this file's own
// small session-start caps above (a different, budget-constrained payload).
const (
	repoShortFieldMaxRunes = gtdTitleMaxRunes // path, language, current_branch, each known_issues entry
	repoLongFieldMaxRunes  = gtdBodyMaxRunes  // description, next_planned_step
)

// Row and field bounds for list_active_repos' LIST VIEW — [F170-01],
// [F170-02]. These are separate from wrapUntrustedRepo's caps above on
// purpose: those bound a SINGLE record read (sync_repo) and are sized to keep
// a legitimate description intact, while these bound a response that carries
// many records at once and is paid for by the caller's context window on
// every call.
//
// Applied in the handler rather than as a SQL LIMIT on ListActiveRepos, for
// the same reason maxContextGoals/maxContextProjects are (see their comment
// above): workspace.StoreIface.ActiveRepos is shared with the web UI's
// GET /api/workspace/repos (internal/handler/workspace_handler.go ListRepos)
// and, through it, with `wbt reconcile`, which enumerates every repo slug to
// decide what to reconcile (internal/cli/reconcile.go fetchActiveRepos). A
// LIMIT in the shared query would silently shorten both — reconcile would
// skip repos with no error — which is a worse bug than the one being fixed.
//
// Worst-case arithmetic, pinned by TestHandleListActiveRepos_AdversarialBudget:
// 4 short fields and repoListMaxKnownIssues entries at
// repoListShortFieldMaxRunes, plus description and next_planned_step at
// repoListFieldMaxRunes, is (4 + 5) * 121 + 2 * 501 ≈ 2,091 runes of text and
// ~400 of keys, ids, timestamps and truncation flags — ~2,500 runes per row,
// against a row with no upper bound at all today. The default limit of 20 is
// what keeps the realistic ceiling five times below the 100-row clamp.
const (
	// listActiveReposDefaultLimit / listActiveReposMaxLimit mirror
	// handleListTasks' (tools_gtd.go) limit<=0 → default, clamp-to-max
	// contract with this tool's own, smaller numbers: a repo row carries far
	// more free text than a task summary, so 20/100 rather than 50/200.
	listActiveReposDefaultLimit = 20
	listActiveReposMaxLimit     = 100

	// repoListFieldMaxRunes is the list view's projection for the two fields
	// that legitimately hold prose: description and next_planned_step.
	repoListFieldMaxRunes = 500
	// repoListShortFieldMaxRunes projects the fields that are short by nature
	// — name, path, language, current_branch and each known_issues entry.
	// Nothing enforces that at write time (sync_repo declares no
	// mcp.MaxLength on any of them and the columns are TEXT), so read-side is
	// where it gets enforced; wrapUntrustedRepo's repoShortFieldMaxRunes
	// (2,000) is the single-record bound and would otherwise make four
	// incidental fields the dominant term in a payload whose entire purpose
	// is to be a compact index. 120 runes is several times the longest real
	// value of any of them (a repo slug, a filesystem path, "Go", a branch
	// name, a one-line known issue).
	repoListShortFieldMaxRunes = 120
	// repoListMaxKnownIssues caps the ELEMENT COUNT of known_issues. Per
	// element wrapUntrustedRepo already clips the text, but nothing bounded
	// how many elements a row may carry, so a single repo record could grow
	// the response without limit even under a row cap.
	repoListMaxKnownIssues = 5
)

// wrapUntrustedRepo returns a copy of r with every free-text field
// clipSafe'd (bounded + boundary-marker-neutralised) — U13. Mirrors
// wrapUntrustedTask/wrapUntrustedProject's (tools_gtd.go) copy-not-mutate
// contract. nil in, nil out.
//
// Both list_active_repos and sync_repo route through this (Phase A
// inventory corrected the dispatch's original "already wired" assumption
// for this file): sync_repo's own echo of the caller's just-written value is
// deliberately NOT given buildPendingHandoffView's echo exemption here —
// the repo row is workspace-shared and re-read later by list_active_repos in
// a different, possibly untrusted session, so wiring both call sites the
// same way avoids a silent asymmetry between them.
// [F160-06] Name is clipped too, added to this function. sync_repo's "name"
// argument has no write-time validation at all (handleSyncRepo only rejects
// the empty string) — it is caller-controlled free text exactly like Path/
// Description/Language/CurrentBranch/NextPlannedStep below, and this
// function had silently left it out; caught by the reflective field-
// coverage test (u13_wrap_field_coverage_test.go), not noticed by hand.
// Status remains untouched: it is DB-managed and not a field of
// workspace.UpsertRepoParams, so sync_repo cannot set it at all.
func wrapUntrustedRepo(r *db.Repo) *db.Repo {
	if r == nil {
		return nil
	}
	out := *r
	out.Name = clipSafe(r.Name, repoShortFieldMaxRunes)
	if r.Path.Valid {
		out.Path.String = clipSafe(r.Path.String, repoShortFieldMaxRunes)
	}
	if r.Description.Valid {
		out.Description.String = clipSafe(r.Description.String, repoLongFieldMaxRunes)
	}
	if r.Language.Valid {
		out.Language.String = clipSafe(r.Language.String, repoShortFieldMaxRunes)
	}
	if r.CurrentBranch.Valid {
		out.CurrentBranch.String = clipSafe(r.CurrentBranch.String, repoShortFieldMaxRunes)
	}
	if r.NextPlannedStep.Valid {
		out.NextPlannedStep.String = clipSafe(r.NextPlannedStep.String, repoLongFieldMaxRunes)
	}
	// [F0925-31] github_slug is validated at write time, but RepoSlugRe has
	// no length cap, so it is clipped like the other short fields.
	if r.GithubSlug.Valid {
		out.GithubSlug.String = clipSafe(r.GithubSlug.String, repoShortFieldMaxRunes)
	}
	if len(r.KnownIssues) > 0 {
		issues := make([]string, len(r.KnownIssues))
		for i, iss := range r.KnownIssues {
			issues[i] = clipSafe(iss, repoShortFieldMaxRunes)
		}
		out.KnownIssues = issues
	}
	return &out
}

// repoListItem is list_active_repos' wire row — [F170-02]. Every db.Repo
// field is spelled out rather than embedding db.Repo, for the same reason
// decisionJSON (internal/db/models_custom.go) spells out db.Decision: an
// embedded struct that later grows its own MarshalJSON would promote that
// method onto this type and make the *_truncated flags silently vanish from
// the wire.
//
// The flags are the whole point of the type. A projection that shortens a
// field without saying so turns a bounded payload into silent data loss —
// the caller cannot tell "this repo has no next step" from "the next step
// was cut", and there is no error anywhere to notice. Each flag is
// omitempty, so an untruncated row pays nothing for them.
type repoListItem struct {
	ID                       uuid.UUID          `json:"id"`
	Name                     string             `json:"name"`
	Path                     pgtype.Text        `json:"path"`
	Description              pgtype.Text        `json:"description"`
	Language                 pgtype.Text        `json:"language"`
	Status                   string             `json:"status"`
	CurrentBranch            pgtype.Text        `json:"current_branch"`
	KnownIssues              []string           `json:"known_issues"`
	NextPlannedStep          pgtype.Text        `json:"next_planned_step"`
	LastActivity             pgtype.Timestamptz `json:"last_activity"`
	CreatedAt                pgtype.Timestamptz `json:"created_at"`
	UpdatedAt                pgtype.Timestamptz `json:"updated_at"`
	WorkspaceID              pgtype.UUID        `json:"workspace_id"`
	NameTruncated            bool               `json:"name_truncated,omitempty"`
	PathTruncated            bool               `json:"path_truncated,omitempty"`
	DescriptionTruncated     bool               `json:"description_truncated,omitempty"`
	LanguageTruncated        bool               `json:"language_truncated,omitempty"`
	CurrentBranchTruncated   bool               `json:"current_branch_truncated,omitempty"`
	KnownIssuesTruncated     bool               `json:"known_issues_truncated,omitempty"`
	NextPlannedStepTruncated bool               `json:"next_planned_step_truncated,omitempty"`
	GithubSlug               pgtype.Text        `json:"github_slug"`
	GithubSlugTruncated      bool               `json:"github_slug_truncated,omitempty"`
}

// clipRepoListField projects one free-text field to maxRunes, reporting
// whether the projected value differs from the stored value — [F170-02],
// [F0902-53].
//
// The flag compares OUTPUT to INPUT rather than measuring the input's rune
// count against maxRunes. That rune-count check under-reported: a short
// field carrying a forged boundary marker is rewritten by clipSafe (via
// neutralizeBoundaryMarkers) even though it was never over the cap, so the
// caller's copy stopped being byte-identical to what is stored while the
// flag still read false — breaking the "false means you have the whole
// value" contract this flag exists for. Comparing output to input is a
// deliberate high-report instead ([F0902-53]): it also flags the marker-
// neutralisation case. The asymmetry is what justifies it: over-reporting
// costs the caller a check that turns up unchanged text, while
// under-reporting is silent and unrecoverable, because the caller never
// learns anything was touched. sync_repo is not the recovery path either —
// it returns the record at larger caps (2,000 / 20,000 runes) but still
// truncated and marker-neutralised, so it is not a byte-exact copy of what
// is stored.
func clipRepoListField(s string, maxRunes int) (string, bool) {
	out := clipSafe(s, maxRunes)
	return out, out != s
}

// clipRepoListText is clipRepoListField over a nullable column. SQL NULL is
// left as NULL and never reported as truncated.
func clipRepoListText(t pgtype.Text, maxRunes int) (pgtype.Text, bool) {
	if !t.Valid {
		return t, false
	}
	clipped, truncated := clipRepoListField(t.String, maxRunes)
	t.String = clipped
	return t, truncated
}

// clipRepoListIssues bounds known_issues on both axes — element count and
// per-element length — and reports truncation if EITHER applied. [F170-02]
func clipRepoListIssues(issues []string) ([]string, bool) {
	if len(issues) == 0 {
		return issues, false
	}
	truncated := len(issues) > repoListMaxKnownIssues
	kept := issues
	if truncated {
		kept = issues[:repoListMaxKnownIssues]
	}
	out := make([]string, len(kept))
	for i, issue := range kept {
		clipped, cut := clipRepoListField(issue, repoListShortFieldMaxRunes)
		out[i] = clipped
		truncated = truncated || cut
	}
	return out, truncated
}

// repoListIssuesTruncated reports whether the projected known_issues slice
// differs from raw's stored slice — either count-truncated past
// repoListMaxKnownIssues, or a kept element's content changed relative to
// its raw entry. len(projected) <= len(raw) always holds here: projected
// comes from clipRepoListIssues(r.KnownIssues), and wrapUntrustedRepo never
// changes KnownIssues' length, only wrapped.KnownIssues[i]'s content — so
// raw and r start at the same length and projected can only be shorter.
// [F173-01]
func repoListIssuesTruncated(projected, raw []string) bool {
	if len(raw) > repoListMaxKnownIssues {
		return true
	}
	for i, issue := range projected {
		if issue != raw[i] {
			return true
		}
	}
	return false
}

// toRepoListItem projects one repo into the list view. r is raw's
// wrapUntrustedRepo copy — U13's per-field clipSafe pass still runs first,
// so the boundary-marker neutralisation contract that function pins for
// every field holds regardless of what this projection does — but every
// *_truncated flag below compares the projected value to raw, the row
// BEFORE wrapUntrustedRepo, not to r. [F173-01]
//
// Comparing to r instead of raw is the bug this fixes: wrapUntrustedRepo's
// clipSafe already neutralises a forged boundary marker before this
// projection ever runs, so when clipRepoListField/clipRepoListText/
// clipRepoListIssues clip r's already-neutralised copy again at the list
// cap, they see no further change and report false — even though the value
// the caller receives is not what raw has stored. Comparing the final
// projected value to raw catches that case too, because raw still carries
// the un-neutralised marker the wrap layer already rewrote. [F170-02]
func toRepoListItem(raw, r *db.Repo) repoListItem {
	name, _ := clipRepoListField(r.Name, repoListShortFieldMaxRunes)
	nameTruncated := name != raw.Name

	path, _ := clipRepoListText(r.Path, repoListShortFieldMaxRunes)
	pathTruncated := raw.Path.Valid && path.String != raw.Path.String

	description, _ := clipRepoListText(r.Description, repoListFieldMaxRunes)
	descriptionTruncated := raw.Description.Valid && description.String != raw.Description.String

	language, _ := clipRepoListText(r.Language, repoListShortFieldMaxRunes)
	languageTruncated := raw.Language.Valid && language.String != raw.Language.String

	branch, _ := clipRepoListText(r.CurrentBranch, repoListShortFieldMaxRunes)
	branchTruncated := raw.CurrentBranch.Valid && branch.String != raw.CurrentBranch.String

	step, _ := clipRepoListText(r.NextPlannedStep, repoListFieldMaxRunes)
	stepTruncated := raw.NextPlannedStep.Valid && step.String != raw.NextPlannedStep.String

	issues, _ := clipRepoListIssues(r.KnownIssues)
	issuesTruncated := repoListIssuesTruncated(issues, raw.KnownIssues)

	// [F0925-31] RepoSlugRe has no length cap, so github_slug is clipped.
	slug, _ := clipRepoListText(r.GithubSlug, repoListShortFieldMaxRunes)
	slugTruncated := raw.GithubSlug.Valid && slug.String != raw.GithubSlug.String

	return repoListItem{
		ID:                       r.ID,
		Name:                     name,
		Path:                     path,
		Description:              description,
		Language:                 language,
		Status:                   r.Status,
		CurrentBranch:            branch,
		KnownIssues:              issues,
		NextPlannedStep:          step,
		LastActivity:             r.LastActivity,
		CreatedAt:                r.CreatedAt,
		UpdatedAt:                r.UpdatedAt,
		WorkspaceID:              r.WorkspaceID,
		NameTruncated:            nameTruncated,
		PathTruncated:            pathTruncated,
		DescriptionTruncated:     descriptionTruncated,
		LanguageTruncated:        languageTruncated,
		CurrentBranchTruncated:   branchTruncated,
		KnownIssuesTruncated:     issuesTruncated,
		NextPlannedStepTruncated: stepTruncated,
		GithubSlug:               slug,
		GithubSlugTruncated:      slugTruncated,
	}
}

// optionalIntArg extracts an optional integer argument, applying the same
// whole-number guard requireIntArg (server.go) applies to required ones: an
// absent key yields 0 with no error, but a present-but-fractional or
// non-numeric value is REJECTED rather than silently truncated the way
// numberArg would (F9). Declared here rather than alongside its siblings in
// server.go because this dispatch does not own that file. [F170-01]
func optionalIntArg(args map[string]any, key string) (int32, *mcp.CallToolResult) {
	raw, present := args[key]
	if !present {
		return 0, nil
	}
	v, ok := raw.(float64)
	if !ok {
		return 0, mcp.NewToolResultError(key + " must be a number")
	}
	if !isWholeNumber(v) {
		return 0, mcp.NewToolResultError(key + " must be a whole number")
	}
	return int32(v), nil
}

// parseRepoPagingArgs reads and clamps list_active_repos' limit/offset:
// limit <= 0 → listActiveReposDefaultLimit, clamped to listActiveReposMaxLimit;
// offset < 0 → 0. Same contract as handleListTasks (tools_gtd.go). [F170-01]
func parseRepoPagingArgs(args map[string]any) (limit, offset int, errResult *mcp.CallToolResult) {
	rawLimit, errResult := optionalIntArg(args, "limit")
	if errResult != nil {
		return 0, 0, errResult
	}
	rawOffset, errResult := optionalIntArg(args, "offset")
	if errResult != nil {
		return 0, 0, errResult
	}

	limit = int(rawLimit)
	if limit <= 0 {
		limit = listActiveReposDefaultLimit
	}
	if limit > listActiveReposMaxLimit {
		limit = listActiveReposMaxLimit
	}
	offset = int(rawOffset)
	if offset < 0 {
		offset = 0
	}
	return limit, offset, nil
}

// sliceRepoPage returns the [offset, offset+limit) window of repos plus
// whether any rows remain past it. An offset past the end yields an empty
// window and has_more=false rather than an error — the caller paged off the
// end, which is how it learns to stop. [F170-01]
func sliceRepoPage(repos []db.Repo, limit, offset int) (page []db.Repo, hasMore bool) {
	total := len(repos)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	return repos[start:end], end < total
}

// handleListActiveRepos returns one bounded page of the workspace's active
// repos. Both bounds are new in [F170-01]/[F170-02]: before them this handler
// returned every active row with every free-text field at its full
// single-record cap, which is the most expensive response this server can
// produce and had no upper bound at all.
func (s *Server) handleListActiveRepos(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit, offset, errResult := parseRepoPagingArgs(req.GetArguments())
	if errResult != nil {
		return errResult, nil
	}

	repos, err := s.workspace.ActiveRepos(ctx)
	if err != nil {
		return storeErrorResult("loading repos", err), nil
	}

	page, hasMore := sliceRepoPage(repos, limit, offset)
	out := make([]repoListItem, len(page))
	for i := range page {
		out[i] = toRepoListItem(&page[i], wrapUntrustedRepo(&page[i]))
	}

	return jsonText(map[string]any{
		"repos":    out,
		"returned": len(out),
		"limit":    limit,
		"offset":   offset,
		"has_more": hasMore,
	})
}

// syncRepoOptionalStringArgs extracts sync_repo's 5 optional fields using
// optionalStringArg's presence semantics (Ω6):
// a nil *string means the field was entirely absent from the call and the
// stored value must be preserved, not wiped to "". Bundled into one struct
// (rather than 5 separate local vars) purely to keep handleSyncRepo under the
// gocyclo threshold with an early-return per field.
type syncRepoOptionalStringArgs struct {
	path, description, language, currentBranch, nextPlannedStep, githubSlug *string
}

// parseSyncRepoOptionalArgs runs optionalStringArg over sync_repo's 5
// optional fields, short-circuiting on the first type-mismatch error.
func parseSyncRepoOptionalArgs(args map[string]any) (syncRepoOptionalStringArgs, *mcp.CallToolResult) {
	var out syncRepoOptionalStringArgs
	var errResult *mcp.CallToolResult
	out.path, errResult = optionalStringArg(args, "path")
	if errResult != nil {
		return out, errResult
	}
	out.description, errResult = optionalStringArg(args, "description")
	if errResult != nil {
		return out, errResult
	}
	out.language, errResult = optionalStringArg(args, "language")
	if errResult != nil {
		return out, errResult
	}
	out.currentBranch, errResult = optionalStringArg(args, "current_branch")
	if errResult != nil {
		return out, errResult
	}
	out.nextPlannedStep, errResult = optionalStringArg(args, "next_planned_step")
	if errResult != nil {
		return out, errResult
	}
	out.githubSlug, errResult = optionalStringArg(args, "github_slug")
	if errResult != nil {
		return out, errResult
	}
	// [F0925-31] github_slug reaches `gh -R`; "" clears it.
	if out.githubSlug != nil && *out.githubSlug != "" && !validator.ValidGitHubSlug(*out.githubSlug) {
		return out, mcp.NewToolResultError(validator.GitHubSlugMessage)
	}
	return out, nil
}

// repoNameArgError is the entry check for an optional repo_name tool
// argument ([F0925-29]): nil when it is empty or follows the workspace repo
// name rule, otherwise a static tool error naming the rule. Tools call it
// before any store write so the caller learns the rule instead of a store
// error. A value carrying tool-call serialization noise is left to the
// store, whose ValidateNoTagNoise check runs before its repo name backstop
// and reports the field with a bounded excerpt of the offending text; the
// value is rejected either way.
func repoNameArgError(name string) *mcp.CallToolResult {
	if validator.IsValidRepoName(name) || sanitize.ValidateNoTagNoise(name) != nil {
		return nil
	}
	return mcp.NewToolResultError(validator.RepoNameMessage)
}

func (s *Server) handleSyncRepo(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	name := stringArg(args, "name")
	if name == "" {
		return mcp.NewToolResultError("name is required"), nil
	}
	// [F0925-29] Same workspace repo name rule as the HTTP path and both
	// stores; rejected before the store so the error names the rule.
	if !validator.ValidRepoPath(name) {
		return mcp.NewToolResultError(validator.RepoNameMessage), nil
	}

	opt, errResult := parseSyncRepoOptionalArgs(args)
	if errResult != nil {
		return errResult, nil
	}

	repo, err := s.workspace.UpsertRepo(ctx, workspace.UpsertRepoParams{
		Name:            name,
		Path:            opt.path,
		Description:     opt.description,
		Language:        opt.language,
		CurrentBranch:   opt.currentBranch,
		NextPlannedStep: opt.nextPlannedStep,
		GitHubSlug:      opt.githubSlug,
	})
	if err != nil {
		return storeErrorResult("syncing repo", err), nil
	}
	return jsonText(wrapUntrustedRepo(repo))
}
