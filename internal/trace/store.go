package trace

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// spanColumns is how many parameters one row of the INSERT takes.
const spanColumns = 10

// Store is the Postgres store of trace_spans.
type Store struct {
	dbtx db.DBTX
	q    *db.Queries
}

// NewStore returns a Store backed by the given DBTX.
func NewStore(dbtx db.DBTX) *Store {
	return &Store{dbtx: dbtx, q: db.New(dbtx)}
}

// InsertSpans writes all spans in one multi-row INSERT, so it is one round trip
// and all or nothing. Times are stored in UTC milliseconds. A nil ID gets a new
// one. [F1223-41]
func (s *Store) InsertSpans(ctx context.Context, spans []Span) error {
	spans = Prepare(spans) // [F1223-46] the only way in: redact before anything else
	if len(spans) == 0 {
		return nil
	}
	var q strings.Builder
	q.WriteString(`INSERT INTO trace_spans (id, run_id, span_type, sequence, started_at, finished_at, ` +
		`input_digest, output_digest, summary, metadata_json) VALUES `)
	args := make([]any, 0, len(spans)*spanColumns)
	for i, sp := range spans {
		meta, err := json.Marshal(sp.Metadata)
		if err != nil {
			return fmt.Errorf("trace store: marshal metadata: %w", err)
		}
		id := sp.ID
		if id == uuid.Nil {
			id = uuid.New()
		}
		if i > 0 {
			q.WriteByte(',')
		}
		q.WriteByte('(')
		for c := range spanColumns {
			if c > 0 {
				q.WriteByte(',')
			}
			q.WriteByte('$')
			q.WriteString(strconv.Itoa(i*spanColumns + c + 1))
		}
		q.WriteByte(')')
		args = append(args, id, sp.RunID, string(sp.Type), sp.Sequence,
			pgTime(sp.StartedAt), pgTime(sp.FinishedAt),
			sp.InputDigest, sp.OutputDigest, sp.Summary, meta)
	}
	if _, err := s.dbtx.Exec(ctx, q.String(), args...); err != nil {
		return fmt.Errorf("trace store: insert spans: %w", err)
	}
	return nil
}

// ListByRunID returns the spans of a run ordered by Sequence. [F1223-41]
func (s *Store) ListByRunID(ctx context.Context, runID uuid.UUID) ([]Span, error) {
	rows, err := s.q.ListTraceSpansByRun(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("trace store: list spans: %w", err)
	}
	out := make([]Span, 0, len(rows))
	for _, r := range rows {
		sp := Span{
			ID:           r.ID,
			RunID:        r.RunID,
			Type:         SpanType(r.SpanType),
			Sequence:     int(r.Sequence),
			StartedAt:    r.StartedAt.Time.UTC(),
			FinishedAt:   r.FinishedAt.Time.UTC(),
			InputDigest:  r.InputDigest,
			OutputDigest: r.OutputDigest,
			Summary:      r.Summary,
		}
		if err := json.Unmarshal(r.MetadataJson, &sp.Metadata); err != nil {
			return nil, fmt.Errorf("trace store: unmarshal metadata of span %s: %w", r.ID, err)
		}
		out = append(out, sp)
	}
	return out, nil
}

// pgTime truncates to milliseconds in UTC, the precision SQLite keeps.
func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC().Truncate(time.Millisecond), Valid: true}
}
