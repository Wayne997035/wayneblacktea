package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

func chainOf(sustained ...bool) func() []llm.ProviderHealth {
	return func() []llm.ProviderHealth {
		var out []llm.ProviderHealth
		for _, s := range sustained {
			out = append(out, llm.ProviderHealth{Sustained: s})
		}
		return out
	}
}

// [F1224-277]
func TestTodaySetup_Conditions(t *testing.T) {
	cases := []struct {
		name    string
		cands   int
		chain   []bool
		discord string
		want    []string
	}{
		{"healthy", 1, []bool{false}, handler.DiscordStatusOK, nil},
		{"no_candidate", 0, []bool{false}, handler.DiscordStatusOK, []string{"conversation_unconfigured"}},
		{"empty_chain_is_not_down", 1, nil, handler.DiscordStatusOK, nil},
		{"all_sustained", 1, []bool{true, true}, handler.DiscordStatusOK, []string{"llm_down"}},
		{"some_sustained", 1, []bool{true, false}, handler.DiscordStatusOK, nil},
		{"discord_degraded", 1, []bool{false}, handler.DiscordStatusDegraded, []string{"discord_degraded"}},
		{"discord_unconfigured", 1, []bool{false}, handler.DiscordStatusUnconfigured, nil},
		{"discord_starting", 1, []bool{false}, handler.DiscordStatusStarting, nil},
		{
			"all_three", 0,
			[]bool{true},
			handler.DiscordStatusDegraded,
			[]string{"conversation_unconfigured", "llm_down", "discord_degraded"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setup := todaySetup(tc.cands, chainOf(tc.chain...), func() handler.DiscordHealthState {
				return handler.DiscordHealthState{Status: tc.discord}
			})
			var got []string
			for _, it := range setup(context.Background()) {
				got = append(got, it.ID)
				if strings.TrimSpace(it.Title) == "" {
					t.Errorf("%s has no title", it.ID)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("ids = %q, want %q", got, tc.want)
			}
		})
	}
}

// progressCand asks for get_progress on its first call.
type progressCand struct{ toolCand }

func (c *progressCand) Generate(_ context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	c.prompts = append(c.prompts, req.User)
	res := llm.GenerateResult{Provider: c.Name(), Model: c.Model(), StopReason: "stop", Text: "answered"}
	if len(c.prompts) == 1 {
		res.Text, res.ToolCalls = "", []llm.ToolCallResult{
			{ID: "t1", Name: "get_progress", Input: json.RawMessage(`{}`)},
		}
	}
	return res, nil
}

// The assembled runner reads the same Service the setup source is injected
// into afterwards, as run() does.
// [F1224-277]
func TestWireRuntime_GetProgressRegistered(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	svc := today.New(stores.GTD(), stores.Proposal())
	cand := &progressCand{}
	runner := wireRuntime(stores, []llm.GenerateClient{cand}, wireCapabilities(stores, svc))
	const title = "SENTINEL-SETUP-TITLE-41c"
	svc.SetSetupSource(func(context.Context) []today.SetupItem {
		return []today.SetupItem{{ID: "llm_down", Title: title}}
	})
	run, err := runner.Run(context.Background(), wiringRunParams())
	if err != nil || run.FinalOutput != "answered" {
		t.Fatalf("output=%q err=%v", run.FinalOutput, err)
	}
	if len(cand.prompts) != 2 || !strings.Contains(cand.prompts[1], "- [get_progress executed] ") ||
		!strings.Contains(cand.prompts[1], title) {
		t.Errorf("prompts = %q, want the setup item in the tool result", cand.prompts)
	}
}

// GET /api/today is served and needs a credential. The /api group answers 401
// also for unknown paths, so the 200 is what proves the route exists.
// [F1224-276]
func TestRegisterTodayRoutes_RequiresKey(t *testing.T) {
	const key = "wiring-test-key-0123456789"
	stores := newRuntimeWiringStores(t)
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key, nil, "", nil))
	registerTodayRoutes(e, api, handler.NewTodayHandler(today.New(stores.GTD(), stores.Proposal())))

	get := func(apiKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/today", nil)
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no credential: status = %d, want 401", rec.Code)
	}
	rec := get(key)
	if rec.Code != http.StatusOK {
		t.Fatalf("with key: status = %d, want 200", rec.Code)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, field := range []string{"doing", "waiting", "done_today"} {
		if _, ok := body[field]; !ok {
			t.Errorf("response has no %q: %s", field, rec.Body)
		}
	}
}
