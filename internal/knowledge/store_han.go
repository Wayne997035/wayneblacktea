package knowledge

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// hanHitsQ reads every item in scope: a pair of characters has no index in
// either backend. The lateral with OFFSET 0 keeps a long content from being
// decompressed once per pair. [F1224-713]
const hanHitsQ = `SELECT id, title_hits, body_hits, body_len, importance, base_lambda, recall_count,
	seen_at, created_at, items, avg_len
FROM (
	SELECT k.id, k.importance, k.base_lambda, k.recall_count, k.created_at,
		COALESCE(k.last_recalled_at, k.created_at) AS seen_at,
		char_length(b.body) AS body_len,
		ARRAY(SELECT (p.n - 1)::int4 FROM unnest($1::text[]) WITH ORDINALITY AS p(pair, n)
			WHERE strpos(k.title, p.pair) > 0) AS title_hits,
		ARRAY(SELECT (p.n - 1)::int4 FROM unnest($1::text[]) WITH ORDINALITY AS p(pair, n)
			WHERE strpos(b.body, p.pair) > 0) AS body_hits,
		COUNT(*) OVER () AS items,
		(AVG(char_length(b.body)) OVER ())::float8 AS avg_len
	FROM knowledge_items k
	CROSS JOIN LATERAL (SELECT substr(k.content, 1, $2::int4) AS body OFFSET 0) b
	WHERE k.archived_at IS NULL
	  AND ($3::uuid IS NULL OR k.workspace_id = $3)
	  AND (NOT $4::bool OR (k.parent_id IS NULL AND COALESCE(k.heading_level, 0) = 0))
) s
WHERE cardinality(title_hits) + cardinality(body_hits) > 0`

// textSearch is the search by text, over every item or the root items only.
func (s *Store) textSearch(ctx context.Context, query string, limit int, rootsOnly bool) ([]db.KnowledgeItem, error) {
	return SearchText(ctx, query, limit,
		func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchPairs(ctx, pairs, limit, rootsOnly)
		},
		func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
			return s.ftsSearch(ctx, query, limit, rootsOnly)
		})
}

// searchPairs returns the items that hold the pairs, best first.
func (s *Store) searchPairs(ctx context.Context, pairs []string, limit int, rootsOnly bool) ([]db.KnowledgeItem, error) {
	rows, err := s.pool.Query(ctx, hanHitsQ, pairs, textmatch.ScanRunes, s.workspaceID, rootsOnly)
	if err != nil {
		return nil, fmt.Errorf("pair search: %w", err)
	}
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (textmatch.Hit, error) {
		var h textmatch.Hit
		if err := row.Scan(&h.ID, &h.Title, &h.Body, &h.BodyRunes, &h.Importance, &h.BaseLambda, &h.RecallCount,
			&h.SeenAt, &h.CreatedAt, &h.Items, &h.AvgRunes); err != nil {
			return h, fmt.Errorf("scan: %w", err)
		}
		return h, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading pair hits: %w", err)
	}
	ids := textmatch.Rank(hits, time.Now().UTC(), limit)
	if len(ids) == 0 {
		return []db.KnowledgeItem{}, nil
	}
	rows, err = s.pool.Query(ctx, `SELECT `+selectCols+` FROM knowledge_items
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
