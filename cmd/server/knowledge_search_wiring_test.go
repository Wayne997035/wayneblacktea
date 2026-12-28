package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v3/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
)

// [F1224-716] A question written as a Chinese sentence brings the note it is
// about to the model, in a chat and in a re-answer, and no other note.
func TestWiring_ChineseQuestionFindsKnowledge(t *testing.T) {
	const reply = `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":10}}`
	for name, open := range reanswerBackends() {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			for title, content := range map[string]string{
				"部署流程踩坑": "上雲端之前要先跑資料庫遷移。", "週末食譜": "番茄炒蛋要先炒蛋再炒番茄。",
			} {
				if _, err := stores.Knowledge().AddItem(context.Background(),
					knowledge.AddItemParams{Type: "til", Title: title, Content: content}); err != nil {
					t.Fatalf("AddItem: %v", err)
				}
			}
			stub := useClaudeStub(t, http.StatusOK, reply)
			t.Setenv("AI_FALLBACK_PROVIDERS", "claude")
			gateway, runner := wireConversation(stores, llm.BuildGenerateClientsFromEnv(), wiringProgress(stores))
			app := mountApprovalApp(t, stores.WebSession(), newRunnerStarter(runner),
				func(hub *presence.Hub) *handler.ApprovalHandler {
					hub.SetRetryStarter(newReanswerStarter(stores, gateway))
					return newApprovalHandler(gateway, hub)
				})
			a := &realApp{approvalApp: &approvalApp{wiringApp: app}, stores: stores, gateway: gateway}
			conn := dialReanswer(t, a, a.login(t))
			first := frameResultOf(t, conn, "user.text", map[string]any{"text": "我之前存過哪些關於部署流程的筆記?"})
			again := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
			if again["status"] != string(wbtruntime.StatusCompleted) {
				t.Fatalf("results = %v, %v", first, again)
			}
			requests := stub.requests()
			if len(requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(requests))
			}
			for i, body := range requests {
				raw, err := json.Marshal(body["messages"])
				if err != nil {
					t.Fatal(err)
				}
				if sent := string(raw); !strings.Contains(sent, "上雲端之前要先跑資料庫遷移") || strings.Contains(sent, "番茄炒蛋") {
					t.Errorf("request %d = %s, want the note about deploying and no other", i+1, sent)
				}
			}
		})
	}
}
