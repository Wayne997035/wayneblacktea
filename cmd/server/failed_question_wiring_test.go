package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// failingFor is proposeCand that fails every call for one message, the way a
// provider does, with text of its own in the error. Every call: the router asks
// again after the first failure.
type failingFor struct {
	proposeCand
	message string
}

func (c *failingFor) Generate(ctx context.Context, req llm.GenerateRequest) (llm.GenerateResult, error) {
	res, err := c.proposeCand.Generate(ctx, req)
	if strings.HasSuffix(req.User, "Current message: "+c.message) {
		return llm.GenerateResult{}, errors.New("upstream-says org-1234 is over quota")
	}
	return res, err
}

// A reply fails and the user types "try again": the model is told which question
// that is, and nothing the provider said. Wired as run() does. [F1224-725]
func TestWiring_TryAgainNamesTheFailedQuestion(t *testing.T) {
	const question, again = "怎麼備份資料庫?", "再試一次"
	cand := &failingFor{message: question}
	a := reanswerApp(t, wiringStores(t), []llm.GenerateClient{cand})
	conn := dialReanswer(t, a, a.login(t))

	if got := frameResultOf(t, conn, "user.text", map[string]any{"text": question}); got["status"] != string(wbtruntime.StatusFailed) {
		t.Fatalf("first = %v, want failed", got)
	}
	if got := frameResultOf(t, conn, "user.text", map[string]any{"text": again}); got["status"] != string(wbtruntime.StatusCompleted) {
		t.Fatalf("second = %v, want completed", got)
	}

	prompts := cand.seen()
	prompt := prompts[len(prompts)-1]
	want := "Conversation so far:\n[user] (This message got no answer: the reply failed with code model_error. " +
		"If the user asks to try again, this is the message to answer.) " + question
	if !strings.HasPrefix(prompt, want) || !strings.HasSuffix(prompt, "Current message: "+again) {
		t.Fatalf("prompt = %q", prompt)
	}
	if strings.Contains(prompt, "upstream-says") {
		t.Fatalf("provider text reached the model: %q", prompt)
	}
}
