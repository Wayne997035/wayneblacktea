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
			// in: 0.25 * 1 = 0.25 USD, out: 1.25 * 1 = 1.25 USD → total 1.5 USD = 1_500_000 micro
			wantCost: 1_500_000,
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
			// in: 15 * 0.001 = 0.015 = 15_000 micro; out: 75 * 0.0005 = 0.0375 = 37_500 micro → 52_500
			wantCost: 52_500,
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
	required := []string{"claude-haiku-4-5", "claude-sonnet-4-6", "claude-opus-4-8"}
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
		{"known haiku", "claude-haiku-4-5", 1_500_000, true},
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
