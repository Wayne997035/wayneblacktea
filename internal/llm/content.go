package llm

import (
	"log/slog"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
)

// Content block types in an Anthropic Messages response. Callers must select
// blocks by type, never by position: a model that thinks first puts a thinking
// block at index 0. [F1211-01]
const (
	blockTypeText             = "text"
	blockTypeThinking         = "thinking"
	blockTypeRedactedThinking = "redacted_thinking"
)

// thinkingOffModels is the exact allow-list of models that get
// `thinking: {type: "disabled"}`. It holds only claude-haiku-5-5 because that
// is the one model in the project's allowed set that thinks by default AND
// accepts "disabled" (at effort high or below). Haiku 4.5, Sonnet 4.6 and
// Opus 4.8 already default to thinking off, so sending the field buys nothing;
// Opus 5.5 / Fable / Mythos reject "disabled" with a 400, so an unknown model
// string must never receive it.
// https://platform.claude.com/docs/en/build-with-claude/thinking
// [F1211-07]
var thinkingOffModels = map[string]struct{}{
	"claude-haiku-5-5": {},
}

// ResponseText concatenates, in order, the text of every "text" content block.
// thinking, redacted_thinking, tool_use and any other block type are ignored.
// It returns "" for a nil message or one with no text block. [F1211-01]
func ResponseText(msg *anthropic.Message) string {
	if msg == nil {
		return ""
	}
	var sb strings.Builder
	for _, block := range msg.Content {
		if block.Type == blockTypeText {
			sb.WriteString(block.Text)
		}
	}
	return sb.String()
}

// ApplyThinkingOff disables extended thinking on p when model is on the
// allow-list; for any other model string p is left untouched. [F1211-07]
func ApplyThinkingOff(p *anthropic.MessageNewParams, model string) {
	if _, ok := thinkingOffModels[model]; !ok {
		return
	}
	p.Thinking = anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}}
}

// NoteTruncation writes one WARN when the response stopped because it ran out
// of max_tokens, and is silent otherwise. Thinking tokens count against
// max_tokens, so a hit can mean "no answer text at all".
//
// SECURITY: model output is untrusted and may echo the prompt. Only numbers
// and fixed strings are logged, never any block's Text, Thinking or Signature
// or a fragment of them. [F1211-09]
func NoteTruncation(caller, model string, msg *anthropic.Message, maxTokens int64) {
	if msg == nil || msg.StopReason != anthropic.StopReasonMaxTokens {
		return
	}
	var textBlocks, thinkingBlocks int
	for _, block := range msg.Content {
		switch block.Type {
		case blockTypeText:
			textBlocks++
		case blockTypeThinking, blockTypeRedactedThinking:
			thinkingBlocks++
		}
	}
	slog.Warn("llm: response hit max_tokens",
		"caller", caller,
		"model", model,
		"max_tokens", maxTokens,
		"output_tokens", msg.Usage.OutputTokens,
		"text_len", len(ResponseText(msg)),
		"text_blocks", textBlocks,
		"thinking_blocks", thinkingBlocks,
	)
}
