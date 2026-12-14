package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/sanitize"
	"github.com/Wayne997035/wayneblacktea/v2/internal/validator"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// KnowledgeHandler handles all Knowledge-domain endpoints.
type KnowledgeHandler struct {
	store     knowledgeStore
	proposal  proposalStore                   // optional; nil disables auto-propose-concept
	atomizeFn func(string, uuid.UUID, string) // optional; nil skips background atomization
}

// NewKnowledgeHandler creates a KnowledgeHandler. proposal may be nil to opt
// out of the auto-propose-concept-card behaviour (mainly for tests).
func NewKnowledgeHandler(s knowledgeStore, p proposalStore) *KnowledgeHandler {
	return &KnowledgeHandler{store: s, proposal: p}
}

// WithAtomizer injects a background atomization function so HTTP-added knowledge
// enters the same digestion pipeline as MCP-added knowledge.
func (h *KnowledgeHandler) WithAtomizer(fn func(string, uuid.UUID, string)) *KnowledgeHandler {
	h.atomizeFn = fn
	return h
}

// ListKnowledge returns knowledge items with optional pagination.
func (h *KnowledgeHandler) ListKnowledge(c echo.Context) error {
	limit, err := strconv.Atoi(c.QueryParam("limit"))
	if err != nil || limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	offset, err := strconv.Atoi(c.QueryParam("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}

	items, err := h.store.List(c.Request().Context(), limit, offset)
	if err != nil {
		c.Logger().Errorf("ListKnowledge: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, items)
}

type addKnowledgeRequest struct {
	Type          string   `json:"type"`
	Title         string   `json:"title"`
	Content       string   `json:"content"`
	URL           string   `json:"url"`
	Tags          []string `json:"tags"`
	Source        string   `json:"source"`
	LearningValue int      `json:"learning_value"`
}

const (
	knowledgeMaxTitleLen   = 200
	knowledgeMaxContentLen = 1 * 1024 * 1024 // 1 MB — matches global BodyLimit("1M") middleware; raising requires per-route override
	knowledgeMaxTagCount   = 20
	knowledgeMaxTagItemLen = 50
)

// validateAddKnowledgeRequest checks field-level invariants for AddKnowledge.
// It returns a non-empty human-readable message on the first violation, or an
// empty string when all fields are valid.
func validateAddKnowledgeRequest(req addKnowledgeRequest) string {
	validTypes := map[string]bool{"article": true, "til": true, "bookmark": true, "zettelkasten": true}
	switch {
	case req.Type == "" || req.Title == "":
		return "type and title are required"
	case !validTypes[req.Type]:
		return "type must be one of: article, til, bookmark, zettelkasten"
	case req.LearningValue != 0 && (req.LearningValue < 1 || req.LearningValue > 5):
		return "learning_value must be between 1 and 5"
	case len(req.Title) > knowledgeMaxTitleLen:
		return "title exceeds 200-character limit"
	case len(req.Content) > knowledgeMaxContentLen:
		return "content exceeds 1 MB limit"
	case req.URL != "" && !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://"):
		return "url must start with http:// or https://"
	case len(req.Tags) > knowledgeMaxTagCount:
		return "tags array exceeds 20-entry limit"
	}
	for _, tag := range req.Tags {
		if len(tag) > knowledgeMaxTagItemLen {
			return "each tag must be 50 characters or fewer"
		}
	}
	return ""
}

// sanitizeKnowledgeControlChars rejects control characters in title (short,
// single-line, rendered in lists) and content (long-form, may be markdown so
// newlines are semantic content and stay allowed). Neither field is silently
// modified — bad input is a hard error, not a stripped write. Mirrors
// internal/mcp/tools_knowledge.go's sanitizeKnowledgeText via the same shared
// sanitize.RejectControlChars function (sprint 8-7 gap A: this check
// previously existed only on the MCP path).
func sanitizeKnowledgeControlChars(title, content string) error {
	if _, err := sanitize.RejectControlChars(title, knowledgeMaxTitleLen, false); err != nil {
		return fmt.Errorf("title: %w", err)
	}
	if _, err := sanitize.RejectControlChars(content, knowledgeMaxContentLen, true); err != nil {
		return fmt.Errorf("content: %w", err)
	}
	return nil
}

// AddKnowledge creates a new knowledge item.
func (h *KnowledgeHandler) AddKnowledge(c echo.Context) error {
	var req addKnowledgeRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}
	if msg := validateAddKnowledgeRequest(req); msg != "" {
		return c.JSON(http.StatusBadRequest, errResp(msg))
	}
	if err := sanitizeKnowledgeControlChars(req.Title, req.Content); err != nil {
		return c.JSON(http.StatusBadRequest, errResp(err.Error()))
	}

	cleanedTags, reason := validator.SanitizeTags(req.Tags)
	if reason != "" {
		return c.JSON(http.StatusBadRequest, errResp(reason))
	}
	req.Tags = cleanedTags

	item, err := h.store.AddItem(c.Request().Context(), knowledge.AddItemParams{
		Type:          req.Type,
		Title:         req.Title,
		Content:       req.Content,
		URL:           req.URL,
		Tags:          req.Tags,
		Source:        req.Source,
		LearningValue: req.LearningValue,
	})
	if err != nil {
		var dupErr knowledge.ErrDuplicate
		if errors.As(err, &dupErr) {
			// [F1213-59] The owner sees which item they already saved; Error()
			// no longer carries the title because it also reaches logs.
			return c.JSON(http.StatusConflict, errResp(dupErr.UserMessage()))
		}
		c.Logger().Errorf("AddKnowledge: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}

	if h.atomizeFn != nil {
		h.atomizeFn("knowledge_items", item.ID, item.Content)
	}

	// Best-effort auto-propose: failure here must not roll back the freshly
	// created knowledge item. The proposal can be retried by the agent.
	if h.proposal != nil {
		if _, err := h.proposal.AutoProposeConceptFromKnowledge(
			c.Request().Context(), item, "http:add_knowledge",
		); err != nil {
			c.Logger().Errorf("auto-propose concept (knowledge_id=%s): %v", item.ID, err)
		}
	}
	return c.JSON(http.StatusCreated, item)
}

type updateLearningValueRequest struct {
	LearningValue int `json:"learning_value"`
}

// UpdateLearningValue handles PATCH /api/knowledge/:id.
// Body: { "learning_value": N } where 1 ≤ N ≤ 5.
func (h *KnowledgeHandler) UpdateLearningValue(c echo.Context) error {
	rawID := c.Param("id")
	id, err := uuid.Parse(rawID)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid knowledge id"))
	}

	var req updateLearningValueRequest
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errResp("invalid request body"))
	}

	if req.LearningValue < 1 || req.LearningValue > 5 {
		return c.JSON(http.StatusBadRequest, errResp("learning_value must be between 1 and 5"))
	}

	if err := h.store.UpdateLearningValue(c.Request().Context(), id, req.LearningValue); err != nil {
		if errors.Is(err, knowledge.ErrNotFound) {
			return c.JSON(http.StatusNotFound, errResp("knowledge item not found"))
		}
		c.Logger().Errorf("UpdateLearningValue %s: %v", id, err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, map[string]int{"learning_value": req.LearningValue})
}

// SearchKnowledge searches knowledge items by full-text query.
func (h *KnowledgeHandler) SearchKnowledge(c echo.Context) error {
	query := strings.TrimSpace(c.QueryParam("q"))
	if query == "" {
		return c.JSON(http.StatusBadRequest, errResp("q parameter is required"))
	}

	limit, err := strconv.Atoi(c.QueryParam("limit"))
	if err != nil || limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}

	items, err := h.store.Search(c.Request().Context(), query, limit)
	if err != nil {
		c.Logger().Errorf("SearchKnowledge: %v", err)
		return c.JSON(http.StatusInternalServerError, errResp("internal server error"))
	}
	return c.JSON(http.StatusOK, items)
}
