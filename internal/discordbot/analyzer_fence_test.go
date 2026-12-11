package discordbot

import (
	"context"
	"testing"
)

// [F1211-18] fenced JSON followed by prose that itself contains braces.
func TestAnalyzer_FenceThenProseWithBraces(t *testing.T) {
	out := "```json\n" + `{"summary":"fenced summary","learning_value":3,"worth_saving":true}` +
		"\n```\n\nnote {x}"
	a := NewAnalyzer(&fakeLLM{name: "fake", out: out})
	res, err := a.Analyze(context.Background(), "page")
	if err != nil {
		t.Fatalf("Analyze error: %v", err)
	}
	if res.Summary != "fenced summary" {
		t.Errorf("Summary = %q, want %q", res.Summary, "fenced summary")
	}
}

// [F1211-18] unfenced preamble + JSON + postscript is still trimmed by braces.
func TestAnalyzer_FenceNoneKeepsTrimming(t *testing.T) {
	out := "前言 " + `{"summary":"plain summary","learning_value":1}` + " 後語"
	a := NewAnalyzer(&fakeLLM{name: "fake", out: out})
	res, err := a.Analyze(context.Background(), "page")
	if err != nil {
		t.Fatalf("Analyze error: %v", err)
	}
	if res.Summary != "plain summary" {
		t.Errorf("Summary = %q, want %q", res.Summary, "plain summary")
	}
}
