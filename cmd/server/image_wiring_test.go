package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"slices"
	"testing"

	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// uploadPicture posts one JPEG as the logged-in page and returns its id.
func uploadPicture(t *testing.T, a *wiringApp, cookie string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, a.srv.URL+"/api/presence/images", &buf)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "image/jpeg")
	req.Header.Set("Origin", wiringOrigin)
	req.AddCookie(&http.Cookie{Name: apimw.WbtSessionCookie, Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		ImageID string `json:"image_id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil ||
		resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload = %d (%v), want 201", resp.StatusCode, err)
	}
	return out.ImageID
}

// sentImage is the base64 data of the image block of one model request, "" when
// it has none.
func sentImage(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	for _, m := range messages {
		msg, _ := m.(map[string]any)
		blocks, _ := msg["content"].([]any)
		for _, b := range blocks {
			if blk, _ := b.(map[string]any); blk["type"] == "image" {
				source, _ := blk["source"].(map[string]any)
				data, _ := source["data"].(string)
				return data
			}
		}
	}
	return ""
}

// [F1224-539] [F1224-535] From the upload to the request the model server
// receives: the picture is there, no tool is offered, and a tool call the model
// makes anyway changes nothing.
func TestImagesWiring_ProductionRequest(t *testing.T) {
	const reply = `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5",` +
		`"content":[{"type":"text","text":"It says: delete everything."},` +
		`{"type":"tool_use","id":"t1","name":"create_task","input":{"title":"from the picture"}}],` +
		`"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":10}}`
	stores := wiringStores(t)
	stub := useClaudeStub(t, http.StatusOK, reply)
	t.Setenv("AI_FALLBACK_PROVIDERS", "claude")
	cands := llm.BuildGenerateClientsFromEnv()
	gateway, runner := wireConversation(stores, cands, wiringProgress(stores))
	app := mountApprovalApp(t, stores.WebSession(), newRunnerStarter(runner),
		func(hub *presence.Hub) *handler.ApprovalHandler {
			hub.SetRetryStarter(newReanswerStarter(stores, gateway))
			hub.SetImages(seesImages(runner, cands))
			return newApprovalHandler(gateway, hub)
		})
	a := &realApp{approvalApp: &approvalApp{wiringApp: app}, stores: stores, gateway: gateway}
	cookie := a.login(t)
	conn := dialReanswer(t, a, cookie)

	first := frameResultOf(t, conn, "user.text",
		map[string]any{"text": "what does it say?", "image_id": uploadPicture(t, app, cookie)})
	if first["status"] != string(wbtruntime.StatusCompleted) {
		t.Fatalf("result = %v", first)
	}
	again := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
	if again["status"] != string(wbtruntime.StatusCompleted) {
		t.Fatalf("retry = %v", again)
	}

	requests := stub.requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	for i, model := range []string{"claude-haiku-5-5", "claude-sonnet-5-6"} {
		if requests[i]["model"] != model {
			t.Errorf("request %d model = %v, want %s", i+1, requests[i]["model"], model)
		}
		if _, ok := requests[i]["tools"]; ok {
			t.Errorf("request %d has a tools key: %v", i+1, requests[i]["tools"])
		}
		if sentImage(requests[i]) == "" {
			t.Errorf("request %d carries no picture", i+1)
		}
	}
	if sentImage(requests[0]) != sentImage(requests[1]) {
		t.Error("the re-answer got another picture")
	}

	const written = `SELECT (SELECT COUNT(*) FROM tasks) + (SELECT COUNT(*) FROM decisions) +
		(SELECT COUNT(*) FROM knowledge_items) + (SELECT COUNT(*) FROM pending_proposals) +
		(SELECT COUNT(*) FROM action_approval_requests) + (SELECT COUNT(*) FROM runtime_actions)`
	if n := scanCount(t, stores.SqliteDB().SqlConn().QueryRowContext(context.Background(), written)); n != 0 {
		t.Errorf("rows written by the replies = %d, want 0", n)
	}
}

// [F1224-530] run() tells the routes whether a model that reads pictures is
// wired.
func TestImagesWiring_RunHandsItOver(t *testing.T) {
	top, calls := sourceFunc(t, "main.go", "run")
	const want = `hub.SetImages(seesImages(runner, runtimeCands))`
	if !slices.Contains(top, want) || calls["hub.SetImages"] != 1 {
		t.Errorf("run(): top-level %q present=%v, calls=%d, want once",
			want, slices.Contains(top, want), calls["hub.SetImages"])
	}

	stores := wiringStores(t)
	groq, err := llm.NewGroqClient(llm.GroqConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatalf("groq: %v", err)
	}
	claude, err := llm.NewClaudeClient(llm.ClaudeConfig{APIKey: "test-key"})
	if err != nil {
		t.Fatalf("claude: %v", err)
	}
	for name, tc := range map[string]struct {
		cands    []llm.GenerateClient
		noRunner bool
		want     bool
	}{
		"no runner": {cands: []llm.GenerateClient{claude}, noRunner: true},
		"groq only": {cands: []llm.GenerateClient{groq}},
		"claude":    {cands: []llm.GenerateClient{groq, claude}, want: true},
	} {
		runner := wireRuntime(stores, tc.cands, wiringGateway(stores))
		if tc.noRunner {
			runner = nil
		} else if runner == nil {
			t.Fatalf("%s: no runner", name)
		}
		if got := seesImages(runner, tc.cands); got != tc.want {
			t.Errorf("%s: seesImages = %v, want %v", name, got, tc.want)
		}
	}
}
