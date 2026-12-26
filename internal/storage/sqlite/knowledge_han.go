package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// hanHitsQ mirrors the query of the same name in internal/knowledge. The hits
// are a JSON list of pair indexes, and the pairs go in as one JSON argument.
// [F1224-714]
const hanHitsQ = `WITH p AS MATERIALIZED (SELECT key AS n, value AS pair FROM json_each(?1))
SELECT id, title_hits, body_hits, body_len, importance, base_lambda, recall_count, seen_at, created_at, items, avg_len
FROM (
	SELECT k.id, k.importance, k.base_lambda, k.recall_count, k.seen_at, k.created_at,
		length(k.body) AS body_len,
		(SELECT json_group_array(p.n) FROM p WHERE instr(k.title, p.pair) > 0) AS title_hits,
		(SELECT json_group_array(p.n) FROM p WHERE instr(k.body, p.pair) > 0) AS body_hits,
		COUNT(*) OVER () AS items,
		AVG(length(k.body)) OVER () AS avg_len
	FROM (
		SELECT id, title, substr(content, 1, ?2) AS body, importance, base_lambda, recall_count,
			COALESCE(last_recalled_at, created_at) AS seen_at, created_at
		FROM knowledge_items
		WHERE archived_at IS NULL
		  AND (?3 IS NULL OR workspace_id = ?3)
		  AND (NOT ?4 OR (parent_id IS NULL AND COALESCE(heading_level, 0) = 0))
	) k
)
WHERE title_hits <> '[]' OR body_hits <> '[]'`

// textSearch is the search by text, over every item or the root items only.
func (s *KnowledgeStore) textSearch(
	ctx context.Context, query string, limit int, rootsOnly bool,
) ([]db.KnowledgeItem, error) {
	items, err := knowledge.SearchText(ctx, query, limit,
		func(ctx context.Context, pairs []string, limit int) ([]db.KnowledgeItem, error) {
			return s.searchPairs(ctx, pairs, limit, rootsOnly)
		},
		func(ctx context.Context, query string, limit int) ([]db.KnowledgeItem, error) {
			return s.ftsSearch(ctx, query, limit, rootsOnly)
		})
	if err != nil {
		return nil, errWrap("knowledge text search", err)
	}
	return items, nil
}

// searchPairs returns the items that hold the pairs, best first.
func (s *KnowledgeStore) searchPairs(
	ctx context.Context, pairs []string, limit int, rootsOnly bool,
) ([]db.KnowledgeItem, error) {
	hits, err := s.pairHits(ctx, pairs, rootsOnly)
	if err != nil {
		return nil, err
	}
	ids := textmatch.Rank(hits, time.Now().UTC(), limit)
	if len(ids) == 0 {
		return []db.KnowledgeItem{}, nil
	}
	arg, err := json.Marshal(ids)
	if err != nil {
		return nil, errWrap("SearchKnowledge ids", err)
	}
	items, err := s.list(ctx, "SearchKnowledge items", `SELECT `+knowledgeSelectCols+` FROM knowledge_items
		WHERE id IN (SELECT value FROM json_each(?1)) AND (?2 IS NULL OR workspace_id = ?2)`,
		string(arg), s.db.workspaceArg())
	if err != nil {
		return nil, err
	}
	return textmatch.InOrder(ids, items, func(it db.KnowledgeItem) uuid.UUID { return it.ID }), nil
}

// pairHits reads all hits before it returns: the one connection must be free
// for the next query.
func (s *KnowledgeStore) pairHits(ctx context.Context, pairs []string, rootsOnly bool) ([]textmatch.Hit, error) {
	arg, err := json.Marshal(pairs)
	if err != nil {
		return nil, errWrap("SearchKnowledge pairs", err)
	}
	rows, err := s.db.conn.QueryContext(ctx, hanHitsQ,
		string(arg), textmatch.ScanRunes, s.db.workspaceArg(), rootsOnly)
	if err != nil {
		return nil, errWrap("SearchKnowledge pairs", err)
	}
	defer func() { _ = rows.Close() }()
	var hits []textmatch.Hit
	for rows.Next() {
		h, err := scanPairHit(rows)
		if err != nil {
			return nil, errWrap("SearchKnowledge pairs scan", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("SearchKnowledge pairs iter", err)
	}
	return hits, nil
}

func scanPairHit(rows *sql.Rows) (h textmatch.Hit, err error) {
	var id, title, body string
	var seen, created sql.NullString
	if err = rows.Scan(&id, &title, &body, &h.BodyRunes, &h.Importance, &h.BaseLambda, &h.RecallCount,
		&seen, &created, &h.Items, &h.AvgRunes); err != nil {
		return h, fmt.Errorf("row: %w", err)
	}
	if h.ID, err = uuid.Parse(id); err != nil {
		return h, fmt.Errorf("id: %w", err)
	}
	if err = json.Unmarshal([]byte(title), &h.Title); err != nil {
		return h, fmt.Errorf("title hits: %w", err)
	}
	if err = json.Unmarshal([]byte(body), &h.Body); err != nil {
		return h, fmt.Errorf("content hits: %w", err)
	}
	h.SeenAt, h.CreatedAt = parseTimestamptz(seen).Time, parseTimestamptz(created).Time
	return h, nil
}
