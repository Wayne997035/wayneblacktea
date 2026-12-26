package textmatch

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// hitsQ reads every row in scope: a term has no index in either backend. The
// lateral with OFFSET 0 keeps a long content from being decompressed once per
// term. [F1224-713] [F1224-732]
const hitsQ = `SELECT id, title_hits, body_hits, body_len, importance, base_lambda, recall_count,
	seen_at, created_at, items, avg_len
FROM (
	SELECT t.id, t.created_at, %s,
		char_length(b.body) AS body_len,
		ARRAY(SELECT (p.n - 1)::int4 FROM unnest($1::text[]) WITH ORDINALITY AS p(term, n)
			WHERE strpos(b.title, p.term) > 0) AS title_hits,
		ARRAY(SELECT (p.n - 1)::int4 FROM unnest($1::text[]) WITH ORDINALITY AS p(term, n)
			WHERE strpos(b.body, p.term) > 0) AS body_hits,
		COUNT(*) OVER () AS items,
		(AVG(char_length(b.body)) OVER ())::float8 AS avg_len
	FROM %s t
	CROSS JOIN LATERAL (SELECT %s AS title, %s AS body OFFSET 0) b
	WHERE ($3::uuid IS NULL OR t.workspace_id = $3) AND %s
) s
WHERE cardinality(title_hits) + cardinality(body_hits) > 0`

// FindPostgres returns the ids of the rows of src that share the most with
// terms, best first. workspace is nil or an invalid pgtype.UUID for all of
// them; extra are the parameters of src.Where, from $4. [F1224-732]
func FindPostgres(
	ctx context.Context, pool *pgxpool.Pool, src Source, terms []string, workspace any, limit int, extra ...any,
) ([]uuid.UUID, error) {
	q := fmt.Sprintf(hitsQ, src.Strength, src.Table, src.Title, src.Body, src.Where)
	rows, err := pool.Query(ctx, q, append([]any{terms, ScanRunes, workspace}, extra...)...)
	if err != nil {
		return nil, fmt.Errorf("term search in %s: %w", src.Table, err)
	}
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Hit, error) {
		var h Hit
		if err := row.Scan(&h.ID, &h.Title, &h.Body, &h.BodyRunes, &h.Importance, &h.BaseLambda, &h.RecallCount,
			&h.SeenAt, &h.CreatedAt, &h.Items, &h.AvgRunes); err != nil {
			return h, fmt.Errorf("scan: %w", err)
		}
		return h, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading term hits in %s: %w", src.Table, err)
	}
	return Rank(hits, time.Now().UTC(), limit), nil
}
