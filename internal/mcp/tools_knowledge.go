package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const maxKnowledgeListLimit = 200

func (s *Server) registerKnowledgeTools(ms *server.MCPServer) {
	ms.AddTool(mcp.NewTool(
		"add_knowledge",
		mcp.WithDescription(
			"CALL to save a new knowledge item (article, TIL, bookmark, zettelkasten). "+
				"Used after Discord bot analysis or manual learning.",
		),
		mcp.WithString("type", mcp.Description("Item type: article, til, bookmark, or zettelkasten"), mcp.Required()),
		mcp.WithString("title", mcp.Description("Item title"), mcp.Required()),
		mcp.WithString("content", mcp.Description("Item body / notes")),
		mcp.WithString("url", mcp.Description("Source URL")),
		mcp.WithString("tags", mcp.Description("Comma-separated tags")),
		mcp.WithString("project_id", mcp.Description("Project UUID this knowledge item relates to")),
		mcp.WithString("task_id", mcp.Description("Task UUID this knowledge item relates to")),
	), s.handleAddKnowledge)

	ms.AddTool(mcp.NewTool(
		"search_knowledge",
		mcp.WithDescription(
			"CALL before fetching/analyzing a URL — check if content is already saved. "+
				"Searches by full-text and vector similarity. "+
				"mode='coarse' = root documents only (quick overview); mode='fine' (default) = "+
				"all rows incl. sections, with heading_path. "+
				"include_atoms=true also returns related memory atoms in a separate 'atoms' array. "+
				"Content is clipped to 800 runes; max 20 results (larger limit clamps to 20).",
		),
		mcp.WithString("query", mcp.Description("Search query"), mcp.Required()),
		mcp.WithNumber("limit", mcp.Description("Max results (default 10, max 20)")),
		mcp.WithString("mode", mcp.Description("Search mode: 'fine' (default, all rows) or 'coarse' (root docs only)")),
		mcp.WithBoolean("include_atoms", mcp.Description("When true, also search memory atoms and return them in a separate 'atoms' array")),
	), s.handleSearchKnowledge)

	ms.AddTool(mcp.NewTool(
		"list_knowledge",
		// [F1210-06]
		mcp.WithDescription("Lists knowledge items ordered by creation date. Returns an object "+
			"{items, returned, limit, offset, has_more, truncated_by_budget}; each item's content is "+
			"clipped to 800 runes and the page stops at an 8000-rune budget (truncated_by_budget=true: "+
			"re-call with a smaller limit, same offset). Use get_knowledge for one item's full content."),
		mcp.WithNumber("limit", mcp.Description("Maximum results to return (default 20)")),
		mcp.WithNumber("offset", mcp.Description("Pagination offset (default 0)")),
	), s.handleListKnowledge)

	// [F1210-07] Hidden (knowledge group): the full-text path for content that
	// list_knowledge / search_knowledge clip.
	ms.AddTool(mcp.NewTool(
		"get_knowledge",
		mcp.WithDescription("Returns ONE knowledge item with its full untrusted content (archived items too). "+
			"Use it when list_knowledge or search_knowledge clipped the content; find ids with those tools."),
		mcp.WithString("knowledge_id", mcp.Description("Knowledge item UUID"), mcp.Required()),
	), s.handleGetKnowledge)

	ms.AddTool(mcp.NewTool(
		"sync_to_notion",
		mcp.WithDescription("Syncs a knowledge item to the configured Notion database and returns the page URL."),
		mcp.WithString("knowledge_id", mcp.Description("Knowledge item UUID"), mcp.Required()),
	), s.handleSyncToNotion)
}

const (
	mcpKnowledgeMaxTitleLen   = 200
	mcpKnowledgeMaxContentLen = 10 * 1024 * 1024 // 10 MB
	mcpKnowledgeMaxTagItemLen = 50
)

// validateKnowledgeArgs checks field-level invariants for add_knowledge tool
// input. It returns a non-empty human-readable message on the first violation.
func validateKnowledgeArgs(itemType, title, content, url string, tags []string) string {
	validTypes := map[string]bool{"article": true, "til": true, "bookmark": true, "zettelkasten": true}
	switch {
	case itemType == "" || title == "":
		return "type and title are required"
	case !validTypes[itemType]:
		return "type must be one of: article, til, bookmark, zettelkasten"
	case len(title) > mcpKnowledgeMaxTitleLen:
		return "title exceeds 200-character limit"
	case len(content) > mcpKnowledgeMaxContentLen:
		return "content exceeds 10 MB limit"
	case url != "" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://"):
		return "url must start with http:// or https://"
	case len(tags) > maxTagCount:
		return "tags array exceeds 20-entry limit"
	}
	for _, tag := range tags {
		if len(tag) > mcpKnowledgeMaxTagItemLen {
			return "each tag must be 50 characters or fewer"
		}
	}
	return ""
}

// splitKnowledgeTags splits a comma-separated "tags" argument into a
// trimmed, non-empty slice. Extracted from handleAddKnowledge to keep it
// under the gocyclo limit.
func splitKnowledgeTags(raw string) []string {
	if raw == "" {
		return nil
	}
	var tags []string
	for _, t := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			tags = append(tags, trimmed)
		}
	}
	return tags
}

// Read-time bounds for db.KnowledgeItem/atom.Atom free-text fields, applied
// by wrapUntrustedKnowledgeItem(s)/wrapUntrustedAtom(s) before jsonText —
// U13. sanitizeKnowledgeText below only
// rejects control characters at write time, never neutralises a forged
// boundary marker — these exist purely to close that read-side gap, sized
// like wrapUntrustedTask's gtdTitleMaxRunes/gtdBodyMaxRunes (tools_gtd.go).
//
// [F170-19] knowledgeTagMaxRunes is sized like atomKeywordMaxRunes
// (tools_atom.go) instead: a tag is a label, not a body.
const (
	knowledgeTitleMaxRunes = gtdTitleMaxRunes
	knowledgeBodyMaxRunes  = gtdBodyMaxRunes
	knowledgeTagMaxRunes   = 200
)

// wrapUntrustedKnowledgeItem returns a copy of item with Title/Content
// clipSafe'd. Mirrors wrapUntrustedTask's (tools_gtd.go) copy-not-mutate
// contract. nil in, nil out.
//
// [F160-06] Url and HeadingPath are clipped too, added to this function:
//   - Url: add_knowledge's write-time check (validateKnowledgeArgs) only
//     requires an http(s):// PREFIX, which does not foreclose a forged
//     marker appearing later in the string.
//   - HeadingPath: derived at write time from caller-supplied markdown
//     heading text (internal/knowledge/markdown.go's HeadingPath builder),
//     so it carries the same risk as Title/Content. tools_knowledge_nav.go's
//     OWN separate response type already clips this identical column
//     (knowledgeNavItem.HeadingPath) for navigate_knowledge/outline_knowledge
//     — this function is the parallel, previously-unwired path for
//     add_knowledge/search_knowledge/list_knowledge.
//
// Type remains untouched: validateKnowledgeArgs validates it against a
// closed set (article/til/bookmark/zettelkasten) at write time.
func wrapUntrustedKnowledgeItem(item *db.KnowledgeItem) *db.KnowledgeItem {
	if item == nil {
		return nil
	}
	out := *item
	out.Title = clipSafe(item.Title, knowledgeTitleMaxRunes)
	out.Content = clipSafe(item.Content, knowledgeBodyMaxRunes)
	if item.Url.Valid {
		out.Url.String = clipSafe(item.Url.String, knowledgeTitleMaxRunes)
	}
	if item.HeadingPath.Valid {
		out.HeadingPath.String = clipSafe(item.HeadingPath.String, knowledgeTitleMaxRunes)
	}
	// [F170-19] Tags is caller-supplied free text (add_knowledge's "tags"
	// argument; validateKnowledgeArgs checks Type against a closed set and
	// Url for an http(s) prefix, but never looks at Tags) and is rendered
	// back by list_knowledge/search_knowledge alongside the fenced fields
	// above. Same escape class as F160-10; found and pinned by [F170-11]'s
	// walker. len()>0 guard preserves nil so `"tags":null` does not silently
	// become `"tags":[]` — see wrapUntrustedConcept for the same note.
	if len(item.Tags) > 0 {
		out.Tags = clipSafeSlice(item.Tags, knowledgeTagMaxRunes)
	}
	// [PR230 SE230-01] Source is caller-supplied too: POST /api/knowledge
	// takes it and validateAddKnowledgeRequest never looks at it, so it can
	// carry a forged fence marker like the fields above.
	out.Source = clipSafe(item.Source, knowledgeTagMaxRunes)
	return &out
}

// wrapUntrustedKnowledgeItems maps wrapUntrustedKnowledgeItem over a slice.
// Always returns a non-nil slice (len 0 for nil/empty input) so callers that
// return it straight to jsonText keep the "[] never null" list contract.
func wrapUntrustedKnowledgeItems(items []db.KnowledgeItem) []db.KnowledgeItem {
	out := make([]db.KnowledgeItem, len(items))
	for i := range items {
		out[i] = *wrapUntrustedKnowledgeItem(&items[i])
	}
	return out
}

// wrapUntrustedAtom / wrapUntrustedAtoms live in tools_atom.go — that file
// owns the atom.Atom type's read surface. This file's include_atoms=true
// branch calls them. The tools_atom.go version also clips Keywords and Tags,
// not just Content, so routing both call sites through it is strictly
// stronger than a knowledge-local copy would be.

// sanitizeKnowledgeText rejects control characters in title (short,
// single-line, rendered in lists) and content (long-form, may be markdown so
// newlines are semantic content and stay allowed). Neither field is silently
// modified — bad input is a hard error, not a stripped write.
func sanitizeKnowledgeText(title, content string) (string, string, error) {
	cleanTitle, err := sanitize.RejectControlChars(title, mcpKnowledgeMaxTitleLen, false)
	if err != nil {
		return "", "", fmt.Errorf("title: %w", err)
	}
	cleanContent, err := sanitize.RejectControlChars(content, mcpKnowledgeMaxContentLen, true)
	if err != nil {
		return "", "", fmt.Errorf("content: %w", err)
	}
	return cleanTitle, cleanContent, nil
}

func (s *Server) handleAddKnowledge(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	itemType := stringArg(args, "type")
	title := stringArg(args, "title")
	content := stringArg(args, "content")
	url := stringArg(args, "url")

	tags := splitKnowledgeTags(stringArg(args, "tags"))

	if msg := validateKnowledgeArgs(itemType, title, content, url, tags); msg != "" {
		return mcp.NewToolResultError(msg), nil
	}

	var ccErr error
	title, content, ccErr = sanitizeKnowledgeText(title, content)
	if ccErr != nil {
		return inputErrorResult("", ccErr), nil
	}

	cleanedTags, reason := sanitizeTags(tags)
	if reason != "" {
		return mcp.NewToolResultError(string(reason)), nil
	}
	tags = cleanedTags

	addParams := knowledge.AddItemParams{
		Type:    itemType,
		Title:   title,
		Content: content,
		URL:     url,
		Tags:    tags,
	}
	if raw := stringArg(args, "project_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return mcp.NewToolResultError(errMsgInvalidProjectIDUUID), nil
		}
		b := [16]byte(id)
		addParams.ProjectID = &b
	}
	if raw := stringArg(args, "task_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return mcp.NewToolResultError(errMsgInvalidTaskIDUUID), nil
		}
		b := [16]byte(id)
		addParams.TaskID = &b
	}
	item, err := s.knowledge.AddItem(ctx, addParams)
	if err != nil {
		// [F1213-68] a duplicate bookmark names the owner's existing item.
		return knowledgeStoreErrorResult("adding knowledge item", err), nil
	}

	atomsQueued := s.atomizer != nil && s.atom != nil
	s.launchAtomize("knowledge_items", item.ID, item.Content)

	// Auto-propose a concept card for review-eligible item types so the spaced
	// repetition queue is fed without an explicit user step. Failure is logged
	// but does not roll back the knowledge item.
	prop, perr := s.proposal.AutoProposeConceptFromKnowledge(ctx, item, "mcp:add_knowledge")
	if perr != nil {
		slog.Warn("auto-propose concept failed", "knowledge_id", item.ID, "err", perr)
	}
	resp := addKnowledgeResult{Item: ackKnowledge(wrapUntrustedKnowledgeItem(item))}
	if prop != nil {
		resp.ConceptProposalID = prop.ID.String()
	}
	if atomsQueued {
		resp.AtomsStatus = "queued"
	}
	return jsonText(resp)
}

// addKnowledgeResult wraps the freshly-created knowledge item with the optional
// concept proposal ID and atoms_status so MCP clients can track background atomization.
type addKnowledgeResult struct {
	Item              any    `json:"item"`
	ConceptProposalID string `json:"concept_proposal_id,omitempty"`
	AtomsStatus       string `json:"atoms_status,omitempty"`
}

// searchKnowledgeResult is returned by search_knowledge when include_atoms=true.
// Items and Atoms are separate arrays; when include_atoms=false the handler
// returns the items array directly (no wrapping) for backward compatibility.
type searchKnowledgeResult struct {
	Items []db.KnowledgeItem `json:"items"`
	Atoms []atom.Atom        `json:"atoms"`
}

// searchContentMaxRunes caps each content field in a search_knowledge /
// search_atoms list row — [F1207-04]. A search hit is a pointer, not the
// document; callers needing the full body read the single item. The cut is
// visible (safetext.ClipMarker) and never drops a row.
const searchContentMaxRunes = 800

// clipKnowledgeSearchContent clips Content on already-sanitised rows. The
// clip runs AFTER wrapUntrustedKnowledgeItems so sanitisation sees the whole
// text first. Items are copied by value; the input slice is not mutated.
func clipKnowledgeSearchContent(items []db.KnowledgeItem) []db.KnowledgeItem {
	out := make([]db.KnowledgeItem, len(items))
	for i := range items {
		out[i] = items[i]
		out[i].Content = clipSafe(items[i].Content, searchContentMaxRunes)
	}
	return out
}

func (s *Server) handleSearchKnowledge(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	query := stringArg(args, "query")
	if query == "" {
		return mcp.NewToolResultError("query is required"), nil
	}

	rawLimit, errResult := optionalIntArg(args, "limit") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}
	limit := int(rawLimit)
	if limit <= 0 {
		limit = 10
	}
	// [F1207-04] was 200; the list now carries content, so the row cap drops
	// with it. The clamp stays silent (bare-array response has no room for a
	// flag), hence the tool description states the max.
	const maxKnowledgeSearchLimit = 20
	if limit > maxKnowledgeSearchLimit {
		limit = maxKnowledgeSearchLimit
	}

	mode := stringArg(args, "mode")
	if mode != "" && mode != "fine" && mode != "coarse" {
		return mcp.NewToolResultError("mode must be 'fine' or 'coarse'"), nil
	}

	includeAtoms := boolArg(args, "include_atoms")

	var (
		items []db.KnowledgeItem
		err   error
	)
	if mode == "coarse" {
		items, err = s.knowledge.SearchCoarse(ctx, query, limit)
	} else {
		items, err = s.knowledge.Search(ctx, query, limit)
	}
	if err != nil {
		return storeErrorResult("searching knowledge", err), nil
	}

	if !includeAtoms {
		return jsonText(clipKnowledgeSearchContent(wrapUntrustedKnowledgeItems(items)))
	}

	// include_atoms=true: also search atoms and return separate arrays.
	var atoms []atom.Atom
	if s.atom != nil {
		wsID := s.workspaceUUID()
		atoms, err = s.atom.Search(ctx, wsID, query, limit)
		if err != nil {
			slog.Warn("search_knowledge: atom search failed", "err", err)
			atoms = []atom.Atom{}
		}
	}
	// [F1207-04] items are clipped on this path too: the tool description
	// promises the 800-rune clip with no exception for include_atoms.
	return jsonText(searchKnowledgeResult{
		Items: clipKnowledgeSearchContent(wrapUntrustedKnowledgeItems(items)),
		Atoms: clipAtomSearchContent(wrapUntrustedAtoms(atoms)),
	})
}

func (s *Server) handleListKnowledge(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()

	rawLimit, errResult := optionalIntArg(args, "limit") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}
	limit := int(rawLimit)
	if limit <= 0 {
		limit = 20
	}
	if limit > maxKnowledgeListLimit {
		slog.Warn("list_knowledge limit clamped", "requested", limit, "max", maxKnowledgeListLimit)
		limit = maxKnowledgeListLimit
	}
	rawOffset, errResult := optionalIntArg(args, "offset") // [F1224-134]
	if errResult != nil {
		return errResult, nil
	}
	offset := int(rawOffset)
	if offset < 0 {
		offset = 0
	}

	// [F1210-06] Ask for one extra row: its presence is has_more.
	items, err := s.knowledge.List(ctx, limit+1, offset)
	if err != nil {
		return storeErrorResult("listing knowledge", err), nil
	}
	return jsonText(buildKnowledgeListEnvelope(items, limit, offset))
}

// knowledgeListEnvelope is list_knowledge's wire shape — the same envelope as
// list_projects. [F1210-06]
type knowledgeListEnvelope struct {
	Items             []db.KnowledgeItem `json:"items"`
	Returned          int                `json:"returned"`
	Limit             int                `json:"limit"`
	Offset            int                `json:"offset"`
	HasMore           bool               `json:"has_more"`
	TruncatedByBudget bool               `json:"truncated_by_budget"`
}

// buildKnowledgeListEnvelope takes the limit+1 rows the store returned and
// applies wrap (neutralise) -> clip content -> rune budget, in that order.
// Items is never nil so an empty page marshals as [] rather than null.
func buildKnowledgeListEnvelope(rows []db.KnowledgeItem, limit, offset int) knowledgeListEnvelope {
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	clipped := clipKnowledgeSearchContent(wrapUntrustedKnowledgeItems(rows))
	kept, truncated := truncateListByRuneBudget(clipped, listRuneBudget)
	return knowledgeListEnvelope{
		Items:             kept,
		Returned:          len(kept),
		Limit:             limit,
		Offset:            offset,
		HasMore:           hasMore || truncated,
		TruncatedByBudget: truncated,
	}
}

// handleGetKnowledge returns one item's full content (content capped at
// knowledgeBodyMaxRunes; every other caller-authored text field gets
// wrapUntrustedKnowledgeItem's caps — Type is left as-is because it is a
// closed set validated at write time). Read-only; archived items are returned
// as-is because GetByID has no archived filter. [F1210-07]
func (s *Server) handleGetKnowledge(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, errResult := requireUUIDArg(req.GetArguments(), "knowledge_id", "invalid knowledge_id UUID")
	if errResult != nil {
		return errResult, nil
	}
	item, err := s.knowledge.GetByID(ctx, id)
	if errors.Is(err, knowledge.ErrNotFound) {
		return mcp.NewToolResultError(fmt.Sprintf("knowledge item %s not found", id)), nil
	}
	if err != nil {
		return storeErrorResult("fetching knowledge item", err), nil
	}
	return jsonText(wrapUntrustedKnowledgeItem(item))
}

func (s *Server) handleSyncToNotion(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	id, errResult := requireUUIDArg(args, "knowledge_id", "invalid knowledge_id UUID")
	if errResult != nil {
		return errResult, nil
	}

	if s.notion == nil {
		return mcp.NewToolResultError("Notion integration not configured (NOTION_INTEGRATION_SECRET not set)"), nil
	}

	item, err := s.knowledge.GetByID(ctx, id)
	if errors.Is(err, knowledge.ErrNotFound) {
		return mcp.NewToolResultError(fmt.Sprintf("knowledge item %s not found", id)), nil
	}
	if err != nil {
		return storeErrorResult("fetching knowledge item", err), nil
	}

	pageURL, err := s.notion.CreatePage(ctx, item.Title, item.Content, item.Type)
	if err != nil {
		return storeErrorResult("creating Notion page", err), nil
	}

	return mcp.NewToolResultText(fmt.Sprintf("Notion page created: %s", pageURL)), nil
}
