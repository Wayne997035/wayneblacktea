package knowledge

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// itemSource is where pairs and words are looked up. $4 is "root items only".
// [F1224-713] [F1224-732]
var itemSource = textmatch.Source{
	Table: "knowledge_items", Title: "lower(t.title)", Body: "lower(substr(t.content, 1, $2::int4))",
	Strength: "t.importance, t.base_lambda, t.recall_count, COALESCE(t.last_recalled_at, t.created_at) AS seen_at",
	Where:    "t.archived_at IS NULL AND (NOT $4::bool OR (t.parent_id IS NULL AND COALESCE(t.heading_level, 0) = 0))",
}

// textSearch is the search by text, over every item or the root items only.
func (s *Store) textSearch(ctx context.Context, query string, limit int, rootsOnly bool) ([]db.KnowledgeItem, error) {
	return SearchText(ctx, query, limit,
		func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchTerms(ctx, pairs, limit, rootsOnly)
		},
		func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
			return s.ftsSearch(ctx, query, limit, rootsOnly)
		})
}

// orSharedWords is OrSharedWords in this store. [F1224-738]
func (s *Store) orSharedWords(
	ctx context.Context, query string, limit int, rootsOnly bool, found []db.KnowledgeItem,
) ([]db.KnowledgeItem, error) {
	return OrSharedWords(ctx, query, limit, found,
		func(ctx context.Context, words []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchTerms(ctx, words, limit, rootsOnly)
		})
}

// searchTerms returns the items that hold the terms, best first.
func (s *Store) searchTerms(ctx context.Context, terms []string, limit int, rootsOnly bool) ([]db.KnowledgeItem, error) {
	ids, err := textmatch.FindPostgres(ctx, s.pool, itemSource, terms, s.workspaceID, limit, rootsOnly)
	if err != nil {
		return nil, fmt.Errorf("knowledge: %w", err)
	}
	if len(ids) == 0 {
		return []db.KnowledgeItem{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+selectCols+` FROM knowledge_items
		WHERE id = ANY($1::uuid[]) AND ($2::uuid IS NULL OR workspace_id = $2)`, ids, s.workspaceID)
	if err != nil {
		return nil, fmt.Errorf("pair search items: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (db.KnowledgeItem, error) {
		return scanKnowledgeItem(row.Scan)
	})
	if err != nil {
		return nil, fmt.Errorf("reading pair search items: %w", err)
	}
	return textmatch.InOrder(ids, items, func(it db.KnowledgeItem) uuid.UUID { return it.ID }), nil
}
