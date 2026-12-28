package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/knowledge"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
)

// seedMemories stores a memory, a way of working, a skill and a note about
// deploying, and one of each about cooking.
func seedMemories(t *testing.T, stores storage.ServerStores) {
	t.Helper()
	ctx := context.Background()
	for _, m := range []struct{ name, text string }{
		{"部署 deploy", "run the migrations before the deploy, 部署前先跑遷移"},
		{"食譜 recipe", "beat the eggs first, 先打蛋"},
	} {
		if _, err := stores.Atom().AddAtom(ctx, atom.AddAtomParams{
			WorkspaceID: stores.WorkspaceID(), // the only store here that does not add its own
			ParentTable: "decisions", ParentID: uuid.New(), Content: "ATOM " + m.text, Keywords: strings.Fields(m.name),
		}); err != nil {
			t.Fatalf("AddAtom: %v", err)
		}
		if _, err := stores.Procedural().Add(ctx, procedural.AddParams{
			Title: "PROCEDURE " + m.name, WhenToUse: "-", ApproachMD: m.text,
		}); err != nil {
			t.Fatalf("procedural Add: %v", err)
		}
		if _, err := stores.Skill().Add(ctx, skill.AddParams{Name: "SKILL " + m.name, Description: m.text}); err != nil {
			t.Fatalf("skill Add: %v", err)
		}
		if _, err := stores.Knowledge().AddItem(ctx, knowledge.AddItemParams{
			Type: "til", Title: "KNOWLEDGE " + m.name, Content: m.text,
		}); err != nil {
			t.Fatalf("knowledge AddItem: %v", err)
		}
	}
}

// A question written as a sentence brings the memory it is about to the model
// in a chat, and the memory, the way of working and the skill in a re-answer.
// [F1224-733] [F1224-734] [F1224-735] [F1224-736] [F1224-738]
func TestWiring_SentenceFindsMemories(t *testing.T) {
	const reply = `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5",` +
		`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":10}}`
	for name, open := range reanswerBackends() {
		t.Run(name, func(t *testing.T) {
			stores := open(t)
			seedMemories(t, stores)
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
			for _, question := range []string{"我上次是怎麼處理部署的?", "How did we handle the last deploy?"} {
				before := len(stub.requests())
				first := frameResultOf(t, conn, "user.text", map[string]any{"text": question})
				again := frameResultOf(t, conn, "answer.retry", map[string]any{"turn_id": first["turn_id"]})
				if again["status"] != string(wbtruntime.StatusCompleted) {
					t.Fatalf("results = %v, %v", first, again)
				}
				requests := stub.requests()[before:]
				if len(requests) != 2 {
					t.Fatalf("requests = %d, want 2", len(requests))
				}
				for i, want := range [][]string{
					{"KNOWLEDGE 部署", "ATOM run"}, {"KNOWLEDGE 部署", "ATOM run", "PROCEDURE 部署", "SKILL 部署"},
				} {
					raw, err := json.Marshal(requests[i]["messages"])
					if err != nil {
						t.Fatal(err)
					}
					sent := string(raw)
					for _, w := range want {
						if !strings.Contains(sent, w) {
							t.Errorf("%s: request %d lacks %q: %s", question, i+1, w, sent)
						}
					}
					if strings.Contains(sent, "eggs") {
						t.Errorf("%s: request %d has the recipe: %s", question, i+1, sent)
					}
				}
			}
		})
	}
}
