package llm

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

const (
	respReadSentinel = "SENTINEL-TEXT-9f3"
	respReadHaiku55  = "claude-haiku-5-5"
	respReadHaiku45  = "claude-haiku-4-5"
	respReadThinking = `{"type":"thinking","thinking":"","signature":"sig"}`
	respReadWarnMsg  = "llm: response hit max_tokens"
)

// respReadMsg builds a Message by unmarshalling JSON, exactly as the SDK does
// for a real response (hand-filled structs would skip the union parsing).
func respReadMsg(t *testing.T, contentJSON, stopReason string) *anthropic.Message {
	t.Helper()
	body := `{"id":"msg_t","type":"message","role":"assistant","model":"m","content":` + contentJSON +
		`,"stop_reason":"` + stopReason + `","stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":384}}`
	var msg anthropic.Message
	if err := json.Unmarshal([]byte(body), &msg); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	return &msg
}

// respReadCaptureLog swaps slog.Default for a text handler writing to a buffer
// and restores it on cleanup. Callers must NOT use t.Parallel().
func respReadCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// [F1211-01]
func TestResponseText_ThinkingFirst(t *testing.T) {
	msg := respReadMsg(t, `[`+respReadThinking+`,{"type":"text","text":"A"}]`, "end_turn")
	if got := ResponseText(msg); got != "A" {
		t.Errorf("ResponseText = %q, want %q", got, "A")
	}
}

// [F1211-01]
func TestResponseText_OnlyThinking(t *testing.T) {
	msg := respReadMsg(t, `[`+respReadThinking+`]`, "max_tokens")
	if got := ResponseText(msg); got != "" {
		t.Errorf("ResponseText = %q, want empty", got)
	}
}

// [F1211-01]
func TestResponseText_MultiText(t *testing.T) {
	msg := respReadMsg(t, `[`+respReadThinking+`,{"type":"text","text":"A"},{"type":"text","text":"B"}]`, "end_turn")
	if got := ResponseText(msg); got != "AB" {
		t.Errorf("ResponseText = %q, want %q", got, "AB")
	}
}

// [F1211-01]
func TestResponseText_IgnoresToolUse(t *testing.T) {
	msg := respReadMsg(t, `[{"type":"text","text":"AB"},{"type":"tool_use","id":"tu_1","name":"n","input":{"x":"IGNORED"}}]`, "tool_use")
	if got := ResponseText(msg); got != "AB" {
		t.Errorf("ResponseText = %q, want %q", got, "AB")
	}
}

// [F1211-01]
func TestResponseText_NilMsg(t *testing.T) {
	if got := ResponseText(nil); got != "" {
		t.Errorf("ResponseText(nil) = %q, want empty", got)
	}
	empty := respReadMsg(t, `[]`, "end_turn")
	if got := ResponseText(empty); got != "" {
		t.Errorf("ResponseText(empty content) = %q, want empty", got)
	}
}

func respReadParams() anthropic.MessageNewParams {
	return anthropic.MessageNewParams{Model: "x", MaxTokens: 8}
}

func respReadBody(t *testing.T, p anthropic.MessageNewParams) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return string(b)
}

// [F1211-07]
func TestApplyThinkingOff_Haiku55SendsDisabled(t *testing.T) {
	p := respReadParams()
	ApplyThinkingOff(&p, respReadHaiku55)
	body := respReadBody(t, p)
	if !strings.Contains(body, `"thinking":{"type":"disabled"}`) {
		t.Errorf("body lacks thinking disabled: %s", body)
	}
}

// [F1211-07]
func TestApplyThinkingOff_OtherModelsUnset(t *testing.T) {
	models := []string{
		respReadHaiku45, "claude-sonnet-4-6", "claude-opus-4-8", "claude-opus-5-5",
		"", "foo", "Claude-Haiku-5-5", "claude-haiku-5-5 ",
	}
	for _, model := range models {
		t.Run("model="+model, func(t *testing.T) {
			p := respReadParams()
			ApplyThinkingOff(&p, model)
			if body := respReadBody(t, p); strings.Contains(body, `"thinking"`) {
				t.Errorf("model %q: body has thinking key: %s", model, body)
			}
		})
	}
}

// [F1211-09] The sentinel sits in both the thinking field and the text block;
// neither may reach the log.
func TestNoteTruncation_MaxTokensWarns(t *testing.T) {
	buf := respReadCaptureLog(t)
	msg := respReadMsg(t,
		`[{"type":"thinking","thinking":"`+respReadSentinel+`","signature":"sig"},{"type":"text","text":"`+respReadSentinel+`"}]`,
		"max_tokens")
	NoteTruncation("classify", respReadHaiku55, msg, 384)

	out := buf.String()
	if n := strings.Count(out, respReadWarnMsg); n != 1 {
		t.Fatalf("WARN count = %d, want 1; log=%q", n, out)
	}
	if !strings.Contains(out, "level=WARN") {
		t.Errorf("record is not WARN: %q", out)
	}
	for _, want := range []string{
		"caller=classify", "model=" + respReadHaiku55, "max_tokens=384", "output_tokens=384",
		"text_len=" + strconv.Itoa(len(respReadSentinel)), "text_blocks=1", "thinking_blocks=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %q", want, out)
		}
	}
	if strings.Contains(out, respReadSentinel) {
		t.Errorf("log leaks response text: %q", out)
	}
}

// [F1211-09]
func TestNoteTruncation_EndTurnSilent(t *testing.T) {
	buf := respReadCaptureLog(t)
	msg := respReadMsg(t, `[{"type":"text","text":"x"}]`, "end_turn")
	NoteTruncation("classify", respReadHaiku55, msg, 384)
	NoteTruncation("classify", respReadHaiku55, nil, 384)
	if buf.Len() != 0 {
		t.Errorf("expected no log, got %q", buf.String())
	}
}
