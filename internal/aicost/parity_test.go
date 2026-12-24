package aicost_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/aicost"
	wbtsqlite "github.com/Wayne997035/wayneblacktea/v2/internal/storage/sqlite"
)

type ledgerRow struct {
	workspace, caller, model          string
	in, out, cacheRead, cacheWrite, c int64
}

const ledgerColumns = `caller, model, input_tokens, output_tokens, cache_read_tokens,
cache_write_tokens, cost_usd_micro`

func (r *ledgerRow) dest() []any {
	return []any{&r.workspace, &r.caller, &r.model, &r.in, &r.out, &r.cacheRead, &r.cacheWrite, &r.c}
}

// [F1224-235] One RecordParams reads back the same from Postgres and SQLite.
func TestRuntimeCostLedger_DualBackendParity(t *testing.T) {
	pool := aicost.PGTestPool(t)
	ctx := context.Background()
	d, err := wbtsqlite.Open(ctx, ":memory:", "")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	recorder := wbtsqlite.NewAICostRecorder(d)

	ws := uuid.New()
	cases := []struct {
		name  string
		ws    *uuid.UUID
		model string
		cost  int64 // 1000 input at 1 USD/M plus 500 output at 5 USD/M
	}{
		{"known model", &ws, "claude-haiku-4-5", 3500},
		{"unknown model", &ws, "model-without-a-rate", 0},
		{"no workspace", nil, "claude-haiku-4-5", 3500},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := aicost.RecordParams{
				Caller: "parity." + uuid.NewString(), Model: c.model, InputTokens: 1000, OutputTokens: 500,
				CacheReadTokens: 7, CacheWriteTokens: 3,
			}
			if err := aicost.WriteNow(ctx, pool, c.ws, p); err != nil {
				t.Fatalf("postgres write: %v", err)
			}
			recorder.Record(ctx, c.ws, p)
			recorder.Wait()

			want := ledgerRow{caller: p.Caller, model: c.model, in: 1000, out: 500, cacheRead: 7, cacheWrite: 3, c: c.cost}
			if c.ws != nil {
				want.workspace = c.ws.String()
			}
			var pg, lite ledgerRow
			if err := pool.QueryRow(ctx, `SELECT COALESCE(workspace_id::text, ''), `+ledgerColumns+
				` FROM ai_cost_ledger WHERE caller = $1`, p.Caller).Scan(pg.dest()...); err != nil {
				t.Fatalf("postgres read: %v", err)
			}
			if err := d.SqlConn().QueryRowContext(ctx, `SELECT COALESCE(workspace_id, ''), `+ledgerColumns+
				` FROM ai_cost_ledger WHERE caller = ?`, p.Caller).Scan(lite.dest()...); err != nil {
				t.Fatalf("sqlite read: %v", err)
			}
			if pg != want || lite != want {
				t.Errorf("postgres = %+v, sqlite = %+v, want %+v", pg, lite, want)
			}
		})
	}
}
