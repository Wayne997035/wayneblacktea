package sqlite

import (
	"context"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// itemSource mirrors the one in internal/knowledge. [F1224-714] [F1224-732]
var itemSource = textmatch.Source{
	Table: "knowledge_items", Title: "lower(t.title)", Body: "lower(substr(t.content, 1, ?2))",
	Strength: "t.importance, t.base_lambda, t.recall_count, COALESCE(t.last_recalled_at, t.created_at) AS seen_at",
	Where:    "t.archived_at IS NULL AND (NOT ?4 OR (t.parent_id IS NULL AND COALESCE(t.heading_level, 0) = 0))",
}

// textSearch is the search by text, over every item or the root items only.
func (s *KnowledgeStore) textSearch(
	ctx context.Context, query string, limit int, rootsOnly bool,
) ([]db.KnowledgeItem, error) {
	items, err := knowledge.SearchText(ctx, query, limit,
		func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchTerms(ctx, pairs, limit, rootsOnly)
		},
		func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
			return s.ftsSearch(ctx, query, limit, rootsOnly)
		})
	if err != nil {
		return nil, errWrap("knowledge text search", err)
	}
	items, err = knowledge.OrSharedWords(ctx, query, limit, items, // [F1224-738]
		func(ctx context.Context, words []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchTerms(ctx, words, limit, rootsOnly)
		})
	if err != nil {
		return nil, errWrap("knowledge word search", err)
	}
	return items, nil
}

// searchTerms returns the items that hold the terms, best first.
func (s *KnowledgeStore) searchTerms(
	ctx context.Context, terms []string, limit int, rootsOnly bool,
) ([]db.KnowledgeItem, error) {
	ids, idList, err := s.db.findByTerms(ctx, itemSource, terms, s.db.workspaceArg(), limit, rootsOnly)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []db.KnowledgeItem{}, nil
	}
	items, err := s.list(ctx, "SearchKnowledge items", `SELECT `+knowledgeSelectCols+` FROM knowledge_items
		WHERE id IN (SELECT value FROM json_each(?1)) AND (?2 IS NULL OR workspace_id = ?2)`,
		idList, s.db.workspaceArg())
	if err != nil {
		return nil, err
	}
	return textmatch.InOrder(ids, items, func(it db.KnowledgeItem) uuid.UUID { return it.ID }), nil
}
