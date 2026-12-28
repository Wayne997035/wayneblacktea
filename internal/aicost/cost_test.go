package aicost

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestCostMicroUSD verifies the cost computation helper.
func TestCostMicroUSD(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		model        string
		inputTokens  int64
		outputTokens int64
		wantCost     int64
		wantZero     bool // unknown model → 0
	}{
		{
			name:         "haiku 1M in + 1M out",
			model:        "claude-haiku-4-5",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			// official price 1/5 USD per MTok [F1210-01]: in 1 USD + out 5 USD = 6 USD = 6_000_000 micro
			wantCost: 6_000_000,
		},
		{
			name:         "sonnet 100k in + 10k out",
			model:        "claude-sonnet-4-6",
			inputTokens:  100_000,
			outputTokens: 10_000,
			// in: 3 * 0.1 = 0.3 USD = 300_000 micro; out: 15 * 0.01 = 0.15 = 150_000 micro → 450_000
			wantCost: 450_000,
		},
		{
			name:         "opus zero tokens",
			model:        "claude-opus-4-8",
			inputTokens:  0,
			outputTokens: 0,
			wantCost:     0,
		},
		{
			name:         "unknown model returns 0",
			model:        "claude-unknown-99",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			wantZero:     true,
			wantCost:     0,
		},
		{
			name:         "opus small tokens",
			model:        "claude-opus-4-8",
			inputTokens:  1000,
			outputTokens: 500,
			// official price 5/25 USD per MTok [F1210-01]: in 5 * 0.001 = 0.005 = 5_000 micro; out 25 * 0.0005 = 0.0125 = 12_500 micro → 17_500
			wantCost: 17_500,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := costMicroUSD(tc.model, tc.inputTokens, tc.outputTokens)
			if got != tc.wantCost {
				t.Errorf("costMicroUSD(%q, %d, %d) = %d; want %d",
					tc.model, tc.inputTokens, tc.outputTokens, got, tc.wantCost)
			}
		})
	}
}

// TestCostMicroUSD_Haiku55 pins the haiku-5-5 official price for prompts up to
// 100,000 tokens: 0.10 / 0.50 USD per MTok. [F1210-01]
func TestCostMicroUSD_Haiku55(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		in, out   int64
		wantMicro int64
	}{
		// 0.10 USD + 0.50 USD = 0.60 USD = 600_000 micro
		{"1M in + 1M out", 1_000_000, 1_000_000, 600_000},
		// 0.10 * 0.001 = 100 micro; 0.50 * 0.0005 = 250 micro
		{"1000 in + 500 out", 1000, 500, 350},
		{"zero tokens", 0, 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			micro, known := CostMicroUSD("claude-haiku-5-5", tc.in, tc.out)
			if !known {
				t.Fatalf("claude-haiku-5-5 must have a known rate")
			}
			if micro != tc.wantMicro {
				t.Errorf("CostMicroUSD(haiku-5-5, %d, %d) = %d; want %d", tc.in, tc.out, micro, tc.wantMicro)
			}
		})
	}
}

// TestNopRecorder verifies that the NopRecorder does not panic and is a valid
// Recorder (compile-time interface check below).
func TestNopRecorder(t *testing.T) {
	t.Parallel()
	var r Recorder = NopRecorder{}
	wsID := uuid.New()

	// Should not panic under any combination of inputs.
	r.Record(context.Background(), nil, RecordParams{})
	r.Record(context.Background(), &wsID, RecordParams{
		Caller:           "test.caller",
		Model:            "claude-haiku-4-5",
		InputTokens:      1000,
		OutputTokens:     200,
		CacheReadTokens:  50,
		CacheWriteTokens: 10,
	})
}

// TestRateTableContainsRequiredModels verifies the three models required by the
// spec are present in the rate table.
func TestRateTableContainsRequiredModels(t *testing.T) {
	t.Parallel()
	required := []string{"claude-haiku-4-5", "claude-haiku-5-5", "claude-sonnet-4-6", "claude-opus-4-8"}
	for _, m := range required {
		if _, ok := RateUSDPerMillion[m]; !ok {
			t.Errorf("RateUSDPerMillion: missing required model %q", m)
		}
	}
}

// [F1209-15] exported cost entry points.

func TestCostMicroUSD_KnownUnknownAndFree(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		wantMicro int64
		wantKnown bool
	}{
		{"known haiku", "claude-haiku-4-5", 6_000_000, true},
		{"free suffix is known zero", "meta-llama/llama-3.3-70b-instruct:free", 0, true},
		{"openrouter/free is known zero", "openrouter/free", 0, true},
		{"unknown model", "totally-unknown-model", 0, false},
		{"empty model", "", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			micro, known := CostMicroUSD(tc.model, 1_000_000, 1_000_000)
			if micro != tc.wantMicro || known != tc.wantKnown {
				t.Fatalf("CostMicroUSD(%q) = (%d,%v), want (%d,%v)", tc.model, micro, known, tc.wantMicro, tc.wantKnown)
			}
		})
	}
}

func TestRateKnown_FreeSuffix(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"x/y:free", true},
		{"openrouter/free", true},
		{"x/y:free-not", false},
		{"x/y", false},
		{"free", false},
	}
	for _, tc := range tests {
		if got := RateKnown(tc.model); got != tc.want {
			t.Errorf("RateKnown(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestRateKnown_MatchesCostTable(t *testing.T) {
	if len(RateUSDPerMillion) == 0 {
		t.Fatal("rate table is empty; test would pass vacuously")
	}
	for m := range RateUSDPerMillion {
		for _, sample := range []string{m, m + ":free", m + "-unknown-variant"} {
			_, known := CostMicroUSD(sample, 1, 1)
			if RateKnown(sample) != known {
				t.Errorf("RateKnown(%q) = %v disagrees with CostMicroUSD known=%v", sample, RateKnown(sample), known)
			}
		}
		if !RateKnown(m) {
			t.Errorf("RateKnown(%q) = false, table key must be known", m)
		}
		exported, _ := CostMicroUSD(m, 123_456, 78_910)
		if internal := costMicroUSD(m, 123_456, 78_910); exported != internal {
			t.Errorf("model %q: exported %d != internal %d", m, exported, internal)
		}
	}
}

func TestCostMicroUSD_UnknownModel_NoWarn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	if _, known := CostMicroUSD("totally-unknown-model", 10, 10); known {
		t.Fatal("unknown model reported known")
	}
	if strings.Contains(buf.String(), "WARN") {
		t.Fatalf("CostMicroUSD must not warn, got %q", buf.String())
	}
	// Positive control: the internal wrapper does warn, so the capture works.
	costMicroUSD("totally-unknown-model", 10, 10)
	if !strings.Contains(buf.String(), "WARN") {
		t.Fatal("control failed: costMicroUSD did not WARN, capture is not working")
	}
}

// [F1224-113] the Groq default model has a price, so its spend is recorded.
// The one-sided rows catch input and output rates written the wrong way round.
func TestCostMicroUSD_GroqGptOss120b(t *testing.T) {
	for _, tc := range []struct {
		in, out, want int64
	}{
		{1_000_000, 1_000_000, 1_040_000},
		{1_000_000, 0, 330_000},
		{0, 1_000_000, 710_000},
	} {
		got, known := CostMicroUSD("openai/gpt-oss-120b", tc.in, tc.out)
		if got != tc.want || !known {
			t.Errorf("CostMicroUSD(gpt-oss-120b, %d, %d) = %d, %v; want %d, true", tc.in, tc.out, got, known, tc.want)
		}
	}
}

// [F1224-113] adding a priced model leaves the OpenRouter free tier at zero.
func TestCostMicroUSD_OpenRouterFreeStaysZero(t *testing.T) {
	for _, model := range []string{"openrouter/free", "x/y:free"} {
		if got, known := CostMicroUSD(model, 1000, 1000); got != 0 || !known {
			t.Errorf("CostMicroUSD(%q) = %d, %v; want 0, true", model, got, known)
		}
	}
}

// [F1224-113] the price is an exact model id, not a family prefix.
func TestCostMicroUSD_UnlistedGroqModelUnknown(t *testing.T) {
	if got, known := CostMicroUSD("openai/gpt-oss-20b", 1000, 1000); got != 0 || known {
		t.Errorf("CostMicroUSD(gpt-oss-20b) = %d, %v; want 0, false", got, known)
	}
}

// [F1224-356] The stronger model is priced: 2 / 10 USD per MTok.
func TestCostMicroUSD_Sonnet56(t *testing.T) {
	micro, known := CostMicroUSD("claude-sonnet-5-6", 3000, 1500)
	if !known || micro != 21000 {
		t.Errorf("CostMicroUSD = %d known=%v, want 21000 known", micro, known)
	}
}
