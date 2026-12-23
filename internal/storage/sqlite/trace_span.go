package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/trace"
	"github.com/google/uuid"
)

// TraceStore is the SQLite store of trace_spans. The Postgres twin is
// trace.Store.
type TraceStore struct {
	db *DB
}

// NewTraceStore returns a TraceStore backed by an open SQLite DB.
func NewTraceStore(d *DB) *TraceStore {
	return &TraceStore{db: d}
}

// InsertSpans writes all spans in one multi-row INSERT (all or nothing). Twin
// of trace.Store.InsertSpans. [F1223-41]
func (s *TraceStore) InsertSpans(ctx context.Context, spans []trace.Span) error {
	spans = trace.Prepare(spans) // [F1223-46] the only way in: redact before anything else
	if len(spans) == 0 {
		return nil
	}
	const row = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	q := `INSERT INTO trace_spans (id, run_id, span_type, sequence, started_at, finished_at, ` +
		`input_digest, output_digest, summary, metadata_json) VALUES ` +
		row + strings.Repeat(","+row, len(spans)-1)
	var args []any
	for _, sp := range spans {
		meta, err := json.Marshal(sp.Metadata)
		if err != nil {
			return errWrap("TraceStore.InsertSpans", err)
		}
		id := sp.ID
		if id == uuid.Nil {
			id = uuid.New()
		}
		args = append(args, id.String(), sp.RunID.String(), string(sp.Type), sp.Sequence,
			rtTime(sp.StartedAt), rtTime(sp.FinishedAt),
			sp.InputDigest, sp.OutputDigest, sp.Summary, string(meta))
	}
	return errWrap("TraceStore.InsertSpans", s.db.ExecContext(ctx, q, args...))
}

// ListByRunID returns the spans of a run ordered by Sequence. [F1223-41]
func (s *TraceStore) ListByRunID(ctx context.Context, runID uuid.UUID) ([]trace.Span, error) {
	const q = `SELECT id, run_id, span_type, sequence, started_at, finished_at,
    input_digest, output_digest, summary, metadata_json
FROM trace_spans WHERE run_id = ? ORDER BY sequence ASC, started_at ASC`
	rows, err := s.db.SqlConn().QueryContext(ctx, q, runID.String())
	if err != nil {
		return nil, errWrap("TraceStore.ListByRunID", err)
	}
	defer func() { _ = rows.Close() }()

	out := []trace.Span{}
	for rows.Next() {
		var (
			sp                                    trace.Span
			id, run, typ, started, finished, meta string
		)
		if err := rows.Scan(&id, &run, &typ, &sp.Sequence, &started, &finished,
			&sp.InputDigest, &sp.OutputDigest, &sp.Summary, &meta); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", err)
		}
		sp.Type = trace.SpanType(typ)
		if sp.ID, err = uuid.Parse(id); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", err)
		}
		if sp.RunID, err = uuid.Parse(run); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", err)
		}
		if sp.StartedAt, err = rtParseTime(started); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", err)
		}
		if sp.FinishedAt, err = rtParseTime(finished); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", err)
		}
		if err := json.Unmarshal([]byte(meta), &sp.Metadata); err != nil {
			return nil, errWrap("TraceStore.ListByRunID", fmt.Errorf("unmarshal metadata: %w", err))
		}
		out = append(out, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, errWrap("TraceStore.ListByRunID", err)
	}
	return out, nil
}
