package llm

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const toolSchemaFixture = `{"type":"object","properties":{"limit":{"type":"integer"}},"required":["limit"]}`

// toolTestRequest is a request that carries one tool, so the response side
// reads tool_calls.
func toolTestRequest() GenerateRequest {
	return GenerateRequest{User: "u", Tools: []ToolDef{{Name: "list_recent_decisions"}}}
}

// chatBody builds a one-choice response. message and finish are raw JSON
// fragments so each case controls null / missing / wrong-typed fields.
func chatBody(message, finish string) string {
	return `{"choices":[{"message":` + message + `,"finish_reason":"` + finish + `"}]}`
}

// toolCallJSON is one wire tool_calls[] element; arguments is encoded as the
// JSON string the OpenAI format uses.
func toolCallJSON(t *testing.T, id, name, arguments string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id": id, "type": "function",
		"function": map[string]any{"name": name, "arguments": arguments},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func generateAgainst(t *testing.T, respBody string, req GenerateRequest) (GenerateResult, error) {
	t.Helper()
	srv := newGenRecorder(t, 200, respBody, nil)
	return newTestGroqClient(t, srv.URL, "g-model").Generate(context.Background(), req)
}

func decodeJSONValue(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return v
}

func wantRetryableReason(t *testing.T, res GenerateResult, err error, reason string) {
	t.Helper()
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err = %v, want *Retryable", err)
	}
	if retry.Reason != reason {
		t.Errorf("Reason = %q, want %q", retry.Reason, reason)
	}
	if res.ErrorClass != retry.Reason {
		t.Errorf("ErrorClass = %q, want %q", res.ErrorClass, retry.Reason)
	}
}

// [F1224-30] The wire shape is what Groq parses; without tools none of the
// three keys may appear, so existing requests stay unchanged.
func TestGroqGenerate_ToolRequestShape(t *testing.T) {
	srv := newGenRecorder(t, 200, chatOKBody, nil)
	c := newTestGroqClient(t, srv.URL, "g-model")

	req := GenerateRequest{User: "u", Tools: []ToolDef{
		{Name: "first", Description: "first tool", InputSchema: json.RawMessage(toolSchemaFixture)},
		{Name: "second"},
	}}
	if _, err := c.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate with tools: %v", err)
	}
	if _, err := c.Generate(context.Background(), GenerateRequest{User: "u"}); err != nil {
		t.Fatalf("Generate without tools: %v", err)
	}
	bodies, _ := srv.snapshot()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}

	want := []any{
		map[string]any{"type": "function", "function": map[string]any{
			"name": "first", "description": "first tool",
			"parameters": decodeJSONValue(t, toolSchemaFixture),
		}},
		map[string]any{"type": "function", "function": map[string]any{
			"name":       "second",
			"parameters": decodeJSONValue(t, `{"type":"object","properties":{}}`),
		}},
	}
	if got := bodies[0]["tools"]; !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %#v, want %#v", got, want)
	}
	if got := bodies[0]["tool_choice"]; got != "auto" {
		t.Errorf("tool_choice = %#v, want \"auto\"", got)
	}
	if got := bodies[0]["parallel_tool_calls"]; got != false {
		t.Errorf("parallel_tool_calls = %#v, want false", got)
	}
	for _, key := range []string{"tools", "tool_choice", "parallel_tool_calls"} {
		if v, ok := bodies[1][key]; ok {
			t.Errorf("request without tools carries %s = %#v", key, v)
		}
	}
}

// [F1224-31] Every tool call is handed to the caller in order, and a null
// content next to tool calls is a normal answer, not empty_content.
func TestGroqGenerate_ToolCallResponseParsed(t *testing.T) {
	one := toolCallJSON(t, "c1", "alpha", `{"a":1}`)
	two := toolCallJSON(t, "c2", "beta", `{"b":2}`)
	call1 := ToolCallResult{ID: "c1", Name: "alpha", Input: json.RawMessage(`{"a":1}`)}
	call2 := ToolCallResult{ID: "c2", Name: "beta", Input: json.RawMessage(`{"b":2}`)}

	cases := []struct {
		name      string
		message   string
		finish    string
		wantText  string
		wantCalls []ToolCallResult
	}{
		{
			name: "two_calls_null_content", message: `{"content":null,"tool_calls":[` + one + `,` + two + `]}`,
			finish: "tool_calls", wantCalls: []ToolCallResult{call1, call2},
		},
		{
			name: "content_and_call", message: `{"content":" let me check ","tool_calls":[` + one + `]}`,
			finish: "tool_calls", wantText: "let me check", wantCalls: []ToolCallResult{call1},
		},
		{
			name: "call_with_finish_stop", message: `{"content":null,"tool_calls":[` + one + `]}`,
			finish: "stop", wantCalls: []ToolCallResult{call1},
		},
		{name: "text_only_with_tools_offered", message: `{"content":"hi"}`, finish: "stop", wantText: "hi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := generateAgainst(t, chatBody(tc.message, tc.finish), toolTestRequest())
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if !reflect.DeepEqual(res.ToolCalls, tc.wantCalls) {
				t.Errorf("ToolCalls = %+v, want %+v", res.ToolCalls, tc.wantCalls)
			}
			if res.Text != tc.wantText {
				t.Errorf("Text = %q, want %q", res.Text, tc.wantText)
			}
			if res.StopReason != tc.finish {
				t.Errorf("StopReason = %q, want %q", res.StopReason, tc.finish)
			}
			if res.ErrorClass != "" {
				t.Errorf("ErrorClass = %q, want empty", res.ErrorClass)
			}
		})
	}
}

// [F1224-32] Arguments are passed through verbatim (even when broken, so the
// upper layer can tell the model); only a blank string becomes {}.
func TestGroqGenerate_ToolCallArguments(t *testing.T) {
	cases := []struct {
		name      string
		arguments string
		want      string
	}{
		{name: "empty", arguments: "", want: "{}"},
		{name: "blank", arguments: "   ", want: "{}"},
		{name: "truncated", arguments: `{"limit":`, want: `{"limit":`},
		{name: "spaced", arguments: ` {"limit": 5} `, want: ` {"limit": 5} `},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := `{"content":null,"tool_calls":[` + toolCallJSON(t, "c1", "alpha", tc.arguments) + `]}`
			res, err := generateAgainst(t, chatBody(msg, "tool_calls"), toolTestRequest())
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if len(res.ToolCalls) != 1 {
				t.Fatalf("ToolCalls = %+v, want 1", res.ToolCalls)
			}
			if got := string(res.ToolCalls[0].Input); got != tc.want {
				t.Errorf("Input = %q, want %q", got, tc.want)
			}
		})
	}
}

// [F1224-33] A response that claims (or should carry) an answer but has
// neither a usable tool call nor text must let the router try elsewhere.
func TestGroqGenerate_ToolCallsFinishWithoutCalls_Retryable(t *testing.T) {
	cases := []struct {
		name    string
		message string
		finish  string
		reason  string
	}{
		{name: "key_missing", message: `{"content":"let me check"}`, finish: "tool_calls", reason: reasonEmptyContent},
		{
			name: "empty_array", message: `{"content":"let me check","tool_calls":[]}`,
			finish: "tool_calls", reason: reasonEmptyContent,
		},
		{name: "null_content_stop", message: `{"content":null}`, finish: "stop", reason: reasonEmptyContent},
		{
			name: "tool_calls_not_array", message: `{"content":"hi","tool_calls":"x"}`,
			finish: "stop", reason: reasonInvalidJSON,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := generateAgainst(t, chatBody(tc.message, tc.finish), toolTestRequest())
			wantRetryableReason(t, res, err, tc.reason)
			if len(res.ToolCalls) != 0 || res.Text != "" {
				t.Errorf("failure carries output: %+v", res)
			}
		})
	}
}

// [F1224-34] A bad schema is the caller's fault: nothing is sent and no
// other provider is tried.
func TestGroqGenerate_InvalidToolSchema_NoRequestSent(t *testing.T) {
	for _, schema := range []string{`{"type":"string"}`, `[1]`, `{bad`} {
		t.Run(schema, func(t *testing.T) {
			srv := newGenRecorder(t, 200, chatOKBody, nil)
			c := newTestGroqClient(t, srv.URL, "g-model")
			res, err := c.Generate(context.Background(), GenerateRequest{
				User:  "u",
				Tools: []ToolDef{{Name: "bad_schema_tool", InputSchema: json.RawMessage(schema)}},
			})
			if err == nil {
				t.Fatal("err = nil, want an error")
			}
			var retry *Retryable
			if errors.As(err, &retry) {
				t.Errorf("err is *Retryable, want a plain caller error: %v", err)
			}
			if !strings.Contains(err.Error(), "bad_schema_tool") {
				t.Errorf("err = %v, want it to name the tool", err)
			}
			if res.ErrorClass != reasonInvalidRequest {
				t.Errorf("ErrorClass = %q, want %q", res.ErrorClass, reasonInvalidRequest)
			}
			if bodies, _ := srv.snapshot(); len(bodies) != 0 {
				t.Errorf("server saw %d requests, want 0", len(bodies))
			}
		})
	}
}

// [F1224-35] Without offered tools, whatever the response says about tool
// calls must not change the text-only verdicts.
func TestGroqGenerate_ToolCallsWithoutTools_StillEmptyContent(t *testing.T) {
	req := GenerateRequest{User: "u"}

	t.Run("null_content_with_call", func(t *testing.T) {
		msg := `{"content":null,"tool_calls":[` + toolCallJSON(t, "c1", "alpha", `{}`) + `]}`
		res, err := generateAgainst(t, chatBody(msg, "tool_calls"), req)
		wantRetryableReason(t, res, err, reasonEmptyContent)
		if len(res.ToolCalls) != 0 {
			t.Errorf("ToolCalls = %+v, want none", res.ToolCalls)
		}
	})

	for name, body := range map[string]string{
		"finish_tool_calls_with_text": chatBody(`{"content":"hi"}`, "tool_calls"),
		"malformed_tool_calls":        chatBody(`{"content":"hi","tool_calls":"x"}`, "stop"),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := generateAgainst(t, body, req)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if res.Text != "hi" || len(res.ToolCalls) != 0 {
				t.Errorf("result = %+v, want text hi and no tool calls", res)
			}
		})
	}
}
