package proposal

import (
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/decision"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
)

// This file holds the payload-decode helpers shared by pgAcceptAdapter
// (accept_pg.go, same package), sqliteAcceptAdapter
// (internal/storage/sqlite/accept_proposal.go, which already imports this
// package) and the callers' pre-transaction payload checks. They are exported
// from here so both adapters decode identically; the SQLite adapter lives in a
// different package because of an import-cycle constraint (see accept_pg.go's
// PgAcceptDeps doc comment).

// goalPayload is the JSONB shape stored in pending_proposals when
// type=goal. Mirrors internal/mcp/tools_proposal.go's private goalPayload,
// which propose_goal writes.
type goalPayload struct {
	Title       string `json:"title"`
	Area        string `json:"area"`
	Description string `json:"description,omitempty"`
	DueDate     string `json:"due_date,omitempty"` // RFC3339; empty → no due date
}

// projectPayload is the JSONB shape stored in pending_proposals when
// type=project. Mirrors internal/mcp/tools_proposal.go's private
// projectPayload.
type projectPayload struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Area        string `json:"area"`
	Description string `json:"description,omitempty"`
	GoalID      string `json:"goal_id,omitempty"` // UUID string
	Priority    int32  `json:"priority,omitempty"`
}

// ConceptPayload is the JSONB shape stored in pending_proposals when
// type=concept. Exported (unlike goalPayload/projectPayload above) because
// DecodeConceptPayload returns it directly to the caller, which lives in a
// different package for the SQLite adapter. The stored source_item_id /
// source_item_type keys are omitted — unused by either adapter's materialise
// step.
type ConceptPayload struct {
	Title   string   `json:"title"`
	Content string   `json:"content"`
	Tags    []string `json:"tags,omitempty"`
}

// TaskTitleMaxLen is the longest task title, and its unit is the rune: the two auto-capture paths
// (internal/handler/autolog_handler.go, internal/mcp/middleware_classify.go) truncate to it and the accept
// side (DecodeTaskParams) rejects above it, so both sides count the same thing.
// [F1224-122] [F1224-124] This is the only definition.
const TaskTitleMaxLen = 500

// DecodeGoalParams decodes a type=goal pending_proposals.payload into
// gtd.CreateGoalParams.
func DecodeGoalParams(payload []byte) (gtd.CreateGoalParams, error) {
	var p goalPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return gtd.CreateGoalParams{}, fmt.Errorf("decoding goal payload: %w", err)
	}
	if p.Title == "" {
		return gtd.CreateGoalParams{}, fmt.Errorf("goal payload missing title")
	}
	if len(p.Title) > 512 {
		return gtd.CreateGoalParams{}, fmt.Errorf("goal title exceeds 512 bytes")
	}
	if len(p.Area) > 512 {
		return gtd.CreateGoalParams{}, fmt.Errorf("goal area exceeds 512 bytes")
	}
	if len(p.Description) > 65536 {
		return gtd.CreateGoalParams{}, fmt.Errorf("goal description exceeds 64 KB")
	}
	gp := gtd.CreateGoalParams{
		Title:       p.Title,
		Area:        p.Area,
		Description: p.Description,
	}
	if p.DueDate != "" {
		t, err := time.Parse(time.RFC3339, p.DueDate)
		if err != nil {
			return gtd.CreateGoalParams{}, fmt.Errorf("invalid due_date in payload: %w", err)
		}
		gp.DueDate = &t
	}
	return gp, nil
}

// DecodeProjectParams decodes a type=project pending_proposals.payload into
// gtd.CreateProjectParams.
func DecodeProjectParams(payload []byte) (gtd.CreateProjectParams, error) {
	var p projectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return gtd.CreateProjectParams{}, fmt.Errorf("decoding project payload: %w", err)
	}
	if p.Title == "" {
		return gtd.CreateProjectParams{}, fmt.Errorf("project payload missing title")
	}
	if len(p.Name) > 512 {
		return gtd.CreateProjectParams{}, fmt.Errorf("project name exceeds 512 bytes")
	}
	if len(p.Title) > 512 {
		return gtd.CreateProjectParams{}, fmt.Errorf("project title exceeds 512 bytes")
	}
	if len(p.Area) > 512 {
		return gtd.CreateProjectParams{}, fmt.Errorf("project area exceeds 512 bytes")
	}
	if len(p.Description) > 65536 {
		return gtd.CreateProjectParams{}, fmt.Errorf("project description exceeds 64 KB")
	}
	if p.Priority != 0 && (p.Priority < 1 || p.Priority > 5) {
		return gtd.CreateProjectParams{}, fmt.Errorf("project priority must be 1-5")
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
			return gtd.CreateProjectParams{}, fmt.Errorf("invalid goal_id in payload: %w", err)
		}
		pp.GoalID = &gid
	}
	return pp, nil
}

// DecodeConceptPayload decodes and validates a type=concept
// pending_proposals.payload.
//
// The payload is first decoded into a private struct that also declares
// source_item_id and source_item_type, only so a non-string value for either
// makes json.Unmarshal fail — which is how the HTTP handler's own concept
// decoder behaves. ConceptPayload itself (and so both
// materializeConcept callers) is unchanged: title, content and tags are
// copied out and the two source fields are dropped.
func DecodeConceptPayload(payload []byte) (ConceptPayload, error) {
	var raw struct {
		Title          string   `json:"title"`
		Content        string   `json:"content"`
		Tags           []string `json:"tags,omitempty"`
		SourceItemID   string   `json:"source_item_id"`
		SourceItemType string   `json:"source_item_type"`
	}
	err := json.Unmarshal(payload, &raw)
	if err != nil { // [F205-09] a non-string source_item_* is rejected here, aligned with the handler decoder
		return ConceptPayload{}, fmt.Errorf("decoding concept payload: %w", err)
	}
	if len(raw.Title) > 512 {
		return ConceptPayload{}, fmt.Errorf("concept title exceeds 512 bytes")
	}
	if len(raw.Content) > 65536 {
		return ConceptPayload{}, fmt.Errorf("concept content exceeds 64 KB")
	}
	if len(raw.Tags) > 50 {
		return ConceptPayload{}, fmt.Errorf("too many tags (max 50)")
	}
	return ConceptPayload{Title: raw.Title, Content: raw.Content, Tags: raw.Tags}, nil
}

// DecodeDecisionParams decodes a type=decision pending_proposals.payload
// (DecisionProposerPayload, defined in payload.go, same package) into
// decision.LogParams, appending the alternatives to the rationale.
func DecodeDecisionParams(payload []byte) (decision.LogParams, error) {
	var p DecisionProposerPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return decision.LogParams{}, fmt.Errorf("decoding decision payload: %w", err)
	}
	if p.Title == "" {
		return decision.LogParams{}, fmt.Errorf("decision payload missing title")
	}
	if len(p.Title) > 512 {
		return decision.LogParams{}, fmt.Errorf("decision title exceeds 512 bytes")
	}
	if len(p.Decision) > 65536 {
		return decision.LogParams{}, fmt.Errorf("decision text exceeds 64 KB")
	}
	if len(p.Rationale) > 65536 {
		return decision.LogParams{}, fmt.Errorf("decision rationale exceeds 64 KB")
	}
	if len(p.Alternatives) > 50 {
		return decision.LogParams{}, fmt.Errorf("too many alternatives (max 50)")
	}
	for _, a := range p.Alternatives {
		if len(a) > 100 {
			return decision.LogParams{}, fmt.Errorf("individual alternative exceeds 100 bytes")
		}
	}
	rationale := p.Rationale
	if len(p.Alternatives) > 0 {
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
		// A human accepting a proposal does NOT change its auto origin: the
		// decision was inferred, not confirmed fresh by an operator.
		Source: decision.SourceAuto,
	}, nil
}

// DecodeTaskParams decodes a type=task pending_proposals.payload
// (TaskPayload, defined in payload.go) into gtd.CreateTaskParams, running the
// validator.CheckTaskInput vagueness check handleAddTask runs. strict
// mirrors WBT_STRICT_VAGUENESS (validator.StrictModeEnabled()): true turns
// warnings into a fatal error, false returns them alongside ok params.
func DecodeTaskParams(payload []byte, strict bool) (gtd.CreateTaskParams, []string, error) {
	var tp TaskPayload
	if err := json.Unmarshal(payload, &tp); err != nil {
		return gtd.CreateTaskParams{}, nil, fmt.Errorf("decoding task payload: %w", err)
	}
	if tp.Title == "" {
		return gtd.CreateTaskParams{}, nil, fmt.Errorf("task payload missing title")
	}
	// [F1224-124] Characters, not bytes: a CJK title the capture paths truncated to the cap must be accepted.
	if utf8.RuneCountInString(tp.Title) > TaskTitleMaxLen {
		return gtd.CreateTaskParams{}, nil, fmt.Errorf("task title exceeds %d characters", TaskTitleMaxLen)
	}

	// ResolveTaskKind surfaces an invalid suggested_kind as a warning instead
	// of silently coercing it (GTD f457740e / [F0902-54]) — merged first so
	// strict mode fails on it like any other vagueness warning. [F204-02]
	// Reached in production by the HTTP accept gates
	// (taskPayloadGate and batchTaskMeta in internal/handler/proposal_handler.go)
	// and by both adapters' materializeTask (internal/proposal/accept_pg.go,
	// internal/storage/sqlite/accept_proposal.go).
	//
	// [GTD c761ba5c] The lockstep this comment used to only assert is now
	// enforced: the warning text is bounded and neutralised inside
	// ResolveTaskKind, so all four call sites get it by construction rather
	// than by each remembering to. This seam is wired to production, and the
	// forged-marker escape stays closed because every call site gets the
	// bounded, neutralised warning from ResolveTaskKind.
	kind, kindWarning := validator.ResolveTaskKind(tp.SuggestedKind)
	warnings := validator.CheckTaskInput(tp.Description, kind)
	if kindWarning != "" {
		warnings = append([]string{kindWarning}, warnings...)
	}
	if len(warnings) > 0 && strict {
		return gtd.CreateTaskParams{}, warnings, fmt.Errorf("vagueness check failed: %v", warnings)
	}

	return gtd.CreateTaskParams{
		Title:       tp.Title,
		Description: tp.Description,
		Kind:        kind,
	}, warnings, nil
}

// DecodeConceptStatusPayload decodes a type=concept_status
// pending_proposals.payload and returns the concept it names. The refusals do
// not repeat what they received. [F1224-691]
func DecodeConceptStatusPayload(payload []byte) (uuid.UUID, ConceptStatusPayload, error) {
	var p ConceptStatusPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return uuid.UUID{}, ConceptStatusPayload{}, fmt.Errorf("decoding concept_status payload: %w", err)
	}
	id, err := uuid.Parse(p.SourceEntityID)
	if err != nil {
		return uuid.UUID{}, ConceptStatusPayload{}, fmt.Errorf("concept_status payload has an invalid concept id")
	}
	if p.NewStatus != ConceptStatusMastered && p.NewStatus != ConceptStatusNotHelpful {
		return uuid.UUID{}, ConceptStatusPayload{}, fmt.Errorf("concept_status payload has an unknown status")
	}
	return id, p, nil
}

// DecodeKnowledgePayload decodes and validates a type=knowledge
// pending_proposals.payload (KnowledgePayload, defined in payload.go).
func DecodeKnowledgePayload(payload []byte) (KnowledgePayload, error) {
	var kp KnowledgePayload
	if err := json.Unmarshal(payload, &kp); err != nil {
		return KnowledgePayload{}, fmt.Errorf("decoding knowledge payload: %w", err)
	}
	if kp.Title == "" {
		return KnowledgePayload{}, fmt.Errorf("knowledge payload missing title")
	}
	if len(kp.Title) > 512 {
		return KnowledgePayload{}, fmt.Errorf("knowledge title exceeds 512 bytes")
	}
	if len(kp.Content) > 65536 {
		return KnowledgePayload{}, fmt.Errorf("knowledge content exceeds 64 KB")
	}
	if len(kp.Tags) > 50 {
		return KnowledgePayload{}, fmt.Errorf("too many tags (max 50)")
	}
	for _, tag := range kp.Tags {
		if len(tag) > 100 {
			return KnowledgePayload{}, fmt.Errorf("individual tag exceeds 100 bytes")
		}
	}
	return kp, nil
}
