package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/textmatch"
)

// hitsQ mirrors the query of the same name in internal/textmatch. The hits are
// a JSON list of term indexes, and the terms go in as one JSON argument.
// [F1224-714] [F1224-732]
const hitsQ = `WITH p AS MATERIALIZED (SELECT key AS n, value AS term FROM json_each(?1))
SELECT id, title_hits, body_hits, body_len, importance, base_lambda, recall_count, seen_at, created_at, items, avg_len
FROM (
	SELECT k.id, k.importance, k.base_lambda, k.recall_count, k.seen_at, k.created_at,
		length(k.body) AS body_len,
		(SELECT json_group_array(p.n) FROM p WHERE instr(k.title, p.term) > 0) AS title_hits,
		(SELECT json_group_array(p.n) FROM p WHERE instr(k.body, p.term) > 0) AS body_hits,
		COUNT(*) OVER () AS items,
		AVG(length(k.body)) OVER () AS avg_len
	FROM (
		SELECT t.id, t.created_at, %s, %s AS title, %s AS body
		FROM %s t
		WHERE (?3 IS NULL OR t.workspace_id = ?3) AND %s
	) k
)
WHERE title_hits <> '[]' OR body_hits <> '[]'`

// findByTerms is textmatch.FindPostgres for this backend. It returns the ids as
// a JSON list too, for the query that reads the rows. [F1224-732]
func (d *DB) findByTerms(
	ctx context.Context, src textmatch.Source, terms []string, workspace any, limit int, extra ...any,
) (ids []uuid.UUID, idList string, err error) {
	hits, err := d.termHits(ctx, src, terms, workspace, extra)
	if err != nil {
		return nil, "", err
	}
	ids = textmatch.Rank(hits, time.Now().UTC(), limit)
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, "", errWrap("term search ids", err)
	}
	return ids, string(raw), nil
}

// termHits reads all hits before it returns: the one connection must be free
// for the next query.
func (d *DB) termHits(
	ctx context.Context, src textmatch.Source, terms []string, workspace any, extra []any,
) ([]textmatch.Hit, error) {
	arg, err := json.Marshal(terms)
	if err != nil {
		return nil, errWrap("term search terms", err)
	}
	//nolint:gosec // G201: a Source is written in this module; terms and scope are parameters
	q := fmt.Sprintf(hitsQ, src.Strength, src.Title, src.Body, src.Table, src.Where)
	rows, err := d.conn.QueryContext(ctx, q, append([]any{string(arg), textmatch.ScanRunes, workspace}, extra...)...)
	if err != nil {
		return nil, errWrap("term search in "+src.Table, err)
	}
	defer func() { _ = rows.Close() }()
	var hits []textmatch.Hit
	for rows.Next() {
		h, err := scanTermHit(rows)
		if err != nil {
			return nil, errWrap("term search in "+src.Table, err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("term search in "+src.Table, err)
	}
	return hits, nil
}

func scanTermHit(rows *sql.Rows) (h textmatch.Hit, err error) {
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
