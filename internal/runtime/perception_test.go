package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/perception"
)

// generateImage runs one call over a fake provider that reads pictures and
// returns the response, the request it got and the ledger rows.
func generateImage(t *testing.T, maxTokens int, img *llm.Image, output string) (
	GenerateResponse, llm.GenerateRequest, int, error,
) {
	t.Helper()
	claude := &fakeGen{name: "claude", log: &callLog{}, res: okResult(output, "m")}
	router, err := llm.NewRouter(llm.RouterConfig{
		Candidates: []llm.GenerateClient{imageGen{claude}}, Healthy: func(string) bool { return true },
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	rec := &fakeRecorder{}
	caller := NewRouterModelCaller(router, RouterCallerOptions{MaxTokens: maxTokens, CostRecorder: rec})
	req := simpleReq("what is it?")
	req.Image = img
	res, err := caller.Generate(context.Background(), req)
	return res, claude.lastReq(), len(rec.rows), err
}

// [F1224-582] A call with a picture asks for the fields and reads them out of
// the reply; a call without one is as before.
func TestRouterCaller_ImageReplyIsParsed(t *testing.T) {
	const reply = `{"answer":"it is oats","text":["500 g"],"entities":[],"uncertainty":[]}`
	t.Run("with a picture", func(t *testing.T) {
		res, sent, _, err := generateImage(t, 0, testImage(), reply)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if string(sent.JSONSchema) != string(perception.Schema()) || sent.MaxTokens != 2048 {
			t.Errorf("schema = %s, max tokens = %d", sent.JSONSchema, sent.MaxTokens)
		}
		if !strings.Contains(sent.System, chatSystemImageSentence+chatSystemPerceptionSentence) {
			t.Errorf("system = %q", sent.System)
		}
		if res.Output != "it is oats" || res.Perception == nil || len(res.Perception.Text) != 1 {
			t.Errorf("output = %q, perception = %+v", res.Output, res.Perception)
		}
	})
	t.Run("larger cap is kept", func(t *testing.T) {
		if _, sent, _, _ := generateImage(t, 8192, testImage(), reply); sent.MaxTokens != 8192 {
			t.Errorf("max tokens = %d, want 8192", sent.MaxTokens)
		}
	})
	t.Run("unreadable reply", func(t *testing.T) {
		res, _, rows, err := generateImage(t, 0, testImage(), `{"answer":"half`)
		if err == nil || res.Output != "" || res.Perception != nil || res.Provider != "claude" {
			t.Errorf("res = %+v, err = %v, want a failed call", res, err)
		}
		if rows != 1 {
			t.Errorf("ledger rows = %d, want 1", rows)
		}
	})
	t.Run("without a picture", func(t *testing.T) { leavesTextReply(t, reply) })
}

// leavesTextReply is the control: a call without a picture is as before.
func leavesTextReply(t *testing.T, reply string) {
	t.Helper()
	res, sent, _, err := generateImage(t, 0, nil, reply)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if sent.JSONSchema != nil || sent.MaxTokens != 1024 || strings.Contains(sent.System, "agreed JSON") {
		t.Errorf("sent = schema %s, max %d", sent.JSONSchema, sent.MaxTokens)
	}
	if res.Output != reply || res.Perception != nil {
		t.Errorf("output = %q, perception = %+v, want the reply as it is", res.Output, res.Perception)
	}
}
