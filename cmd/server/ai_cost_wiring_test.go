package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/aicost"
)

const insertCostRow = `INSERT INTO ai_cost_ledger
(id, workspace_id, caller, model, input_tokens, output_tokens, cost_usd_micro, created_at)
VALUES (?, ?, 'wiring', ?, 1000, 200, ?, ?)`

// [F1224-765] In SQLite mode the cost card reads the ledger the conversation
// and the operators write, for its own workspace and the last 30 days, and the
// rows are deleted after that.
func TestAICostWiring_SQLite(t *testing.T) {
	own := uuid.NewString()
	t.Setenv("WORKSPACE_ID", own)
	stores := wiringStores(t)
	seed := func(id, workspace, model string, micro, days int) {
		t.Helper()
		at := time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02T15:04:05.000Z")
		if err := stores.SqliteDB().ExecContext(
			context.Background(), insertCostRow, id, workspace, model, micro, at,
		); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	seed("a", own, "small", 100, 0)
	seed("b", own, "small", 100, 29)
	seed("c", own, "large", 5000, 1)
	seed("old", own, "small", 100, 31)
	seed("other", uuid.NewString(), "small", 100, 0)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/dashboard/ai-cost", nil)
	c := echo.New().NewContext(req, rec)
	h := wireHandlers(stores, aiWiring{}, "test-key", nil, nil, nil, nil).dashboard
	if err := h.GetAICost(c); err != nil {
		t.Fatalf("GetAICost: %v", err)
	}
	var got struct {
		ByModel []aicost.CostRow `json:"by_model"`
		Total   float64          `json:"total_cost_usd"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	want := []aicost.CostRow{
		{Model: "large", TotalCostUSD: 0.005, InputTokens: 1000, OutputTokens: 200},
		{Model: "small", TotalCostUSD: 0.0002, InputTokens: 2000, OutputTokens: 400},
	}
	if !slices.Equal(got.ByModel, want) || got.Total != 0.0052 {
		t.Errorf("card = %+v, total %v; want %+v, 0.0052", got.ByModel, got.Total, want)
	}

	left := func() []string { return leftIDs(t, stores, `SELECT id FROM ai_cost_ledger ORDER BY id`) }
	runPrunerJob(t, stores, "daily-ai_cost_ledger_sqlite-prune", func() bool { return !slices.Contains(left(), "old") })
	if ids := left(); !slices.Equal(ids, []string{"a", "b", "c", "other"}) {
		t.Errorf("rows left = %v", ids)
	}
}
