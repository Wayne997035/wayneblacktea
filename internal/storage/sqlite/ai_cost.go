package sqlite

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
)

const (
	// aiCostWriteSlots caps the writes in flight; a full recorder drops.
	aiCostWriteSlots = 8
	// aiCostWriteTimeout bounds one background write.
	aiCostWriteTimeout = 5 * time.Second
)

// AICostRecorder writes ai_cost_ledger rows to SQLite in the background. It is
// the twin of the aicost Postgres recorder. [F1224-235]
type AICostRecorder struct {
	db  *DB
	sem chan struct{}
	wg  sync.WaitGroup
}

var _ aicost.Recorder = (*AICostRecorder)(nil)

// NewAICostRecorder returns an AICostRecorder backed by an open SQLite DB.
func NewAICostRecorder(d *DB) *AICostRecorder {
	return &AICostRecorder{db: d, sem: make(chan struct{}, aiCostWriteSlots)}
}

// Record implements aicost.Recorder: it returns at once, and the write outlives
// the caller's context. Failures are logged and swallowed. [F1224-235]
func (r *AICostRecorder) Record(ctx context.Context, workspaceID *uuid.UUID, p aicost.RecordParams) {
	select {
	case r.sem <- struct{}{}: // taken before the goroutine starts
	default:
		slog.Warn("sqlite aicost: too many writes in flight, dropping ledger row",
			"caller", p.Caller, "model", p.Model)
		return
	}
	var ws *uuid.UUID
	if workspaceID != nil {
		id := *workspaceID
		ws = &id
	}
	r.wg.Add(1)
	// The write keeps the caller's values but not its cancellation or deadline.
	go r.writeInBackground(context.WithoutCancel(ctx), ws, p)
}

// Wait blocks until every write already accepted has finished. For tests.
func (r *AICostRecorder) Wait() { r.wg.Wait() }

func (r *AICostRecorder) writeInBackground(parent context.Context, workspaceID *uuid.UUID, p aicost.RecordParams) {
	defer r.wg.Done()
	defer func() { <-r.sem }()
	defer func() {
		if rec := recover(); rec != nil {
			slog.Warn("sqlite aicost: panic in background write",
				"caller", p.Caller, "model", p.Model, "panic", fmt.Sprintf("%v", rec))
		}
	}()
	ctx, cancel := context.WithTimeout(parent, aiCostWriteTimeout)
	defer cancel()
	if err := r.write(ctx, workspaceID, p); err != nil {
		slog.Warn("sqlite aicost: failed to record ledger row",
			"caller", p.Caller, "model", p.Model, "error", err)
	}
}

func (r *AICostRecorder) write(ctx context.Context, workspaceID *uuid.UUID, p aicost.RecordParams) error {
	cost, known := aicost.CostMicroUSD(p.Model, p.InputTokens, p.OutputTokens)
	if !known {
		slog.Warn("sqlite aicost: unknown model, cost recorded as 0", "model", p.Model)
	}
	err := r.db.ExecContext(ctx, `INSERT INTO ai_cost_ledger
(id, workspace_id, caller, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
 cost_usd_micro, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.New().String(), rtUUIDPtr(workspaceID), p.Caller, p.Model, p.InputTokens, p.OutputTokens,
		p.CacheReadTokens, p.CacheWriteTokens, cost, rtTime(time.Now()))
	if err != nil {
		return errWrap("AICostRecorder.write", err)
	}
	return nil
}

// AICostStore reads and prunes the ledger AICostRecorder writes: the twin of
// aicost.PgStore. [F1224-765]
type AICostStore struct {
	db          *DB
	workspaceID *uuid.UUID
}

// NewAICostStore returns an AICostStore of one workspace; nil means all.
func NewAICostStore(d *DB, workspaceID *uuid.UUID) *AICostStore {
	return &AICostStore{db: d, workspaceID: workspaceID}
}

// AICostLast30d returns the cost and tokens of each model over the last 30
// days, the most expensive first, and their total in micro USD.
func (s *AICostStore) AICostLast30d(ctx context.Context) ([]aicost.CostRow, int64, error) {
	rows, err := s.db.SqlConn().QueryContext(ctx, `SELECT model, SUM(cost_usd_micro) AS cost, SUM(input_tokens), SUM(output_tokens)
FROM ai_cost_ledger
WHERE created_at >= ?1 AND (?2 IS NULL OR workspace_id = ?2)
GROUP BY model ORDER BY cost DESC`, rtTime(time.Now().AddDate(0, 0, -30)), rtUUIDPtr(s.workspaceID))
	if err != nil {
		return nil, 0, errWrap("AICostStore.AICostLast30d", err)
	}
	defer func() { _ = rows.Close() }()
	var out []aicost.CostRow
	var total int64
	for rows.Next() {
		var row aicost.CostRow
		var micro int64
		if err := rows.Scan(&row.Model, &micro, &row.InputTokens, &row.OutputTokens); err != nil {
			return nil, 0, errWrap("AICostStore.AICostLast30d", err)
		}
		row.TotalCostUSD = float64(micro) / 1_000_000
		out = append(out, row)
		total += micro
	}
	return out, total, errWrap("AICostStore.AICostLast30d", rows.Err())
}

// PruneOlderThan deletes the rows of every workspace written before cutoff.
func (s *AICostStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.SqlConn().ExecContext(ctx, `DELETE FROM ai_cost_ledger WHERE created_at < ?`, rtTime(cutoff))
	if err != nil {
		return 0, errWrap("AICostStore.PruneOlderThan", err)
	}
	n, err := res.RowsAffected()
	return n, errWrap("AICostStore.PruneOlderThan", err)
}
