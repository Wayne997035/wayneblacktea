package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
)

// imageGen is a fake provider that reads pictures.
type imageGen struct{ *fakeGen }

func (imageGen) Capabilities() llm.Capabilities {
	return llm.Capabilities{Text: true, ImageInput: true}
}

func testImage() *llm.Image { return &llm.Image{MediaType: "image/jpeg", Data: []byte("pixels")} }

// [F1224-538] A question with a picture reaches only a provider that reads
// pictures: its failure is the failure, never an answer from the text alone.
func TestRouterCaller_ImageOnlyToCapableProvider(t *testing.T) {
	candidates := func() (claude, groq *fakeGen) {
		log := &callLog{}
		claude = &fakeGen{name: "claude", log: log, err: retryable("claude", "http_5xx")}
		groq = &fakeGen{name: "groq", log: log, res: okResult("text only", "m")}
		return claude, groq
	}
	withImage := simpleReq("how much?")
	withImage.Image = testImage()

	t.Run("claude fails, groq is not asked", func(t *testing.T) {
		claude, groq := candidates()
		_, err := newCallerOver(t, imageGen{claude}, groq).Generate(context.Background(), withImage)
		if err == nil || claude.calls() != 1 || groq.calls() != 0 {
			t.Fatalf("err=%v claude=%d groq=%d, want an error, 1, 0", err, claude.calls(), groq.calls())
		}
		req := claude.lastReq()
		if req.Image == nil || string(req.Image.Data) != "pixels" {
			t.Errorf("provider image = %+v, want the run's picture", req.Image)
		}
		if !strings.Contains(req.System, chatSystemImageSentence) {
			t.Errorf("system prompt lacks the image sentence: %q", req.System)
		}
	})
	t.Run("without a picture groq takes over", func(t *testing.T) {
		claude, groq := candidates()
		res, err := newCallerOver(t, imageGen{claude}, groq).Generate(context.Background(), simpleReq("how much?"))
		if err != nil || res.Output != "text only" || groq.calls() != 1 {
			t.Fatalf("output=%q err=%v groq=%d, want groq's answer", res.Output, err, groq.calls())
		}
		if strings.Contains(claude.lastReq().System, "image") || claude.lastReq().Image != nil {
			t.Errorf("a text call mentions a picture: %q", claude.lastReq().System)
		}
	})
	t.Run("only groq", func(t *testing.T) {
		_, groq := candidates()
		if _, err := newCallerOver(t, groq).Generate(context.Background(), withImage); err == nil || groq.calls() != 0 {
			t.Fatalf("err=%v groq=%d, want an error and no call", err, groq.calls())
		}
	})
}

// [F1224-539] A run with a picture offers no tool on any turn and invokes none,
// whatever the model answers.
func TestRunLoop_ImageRunOffersNoTools(t *testing.T) {
	run := func(img *llm.Image) (*stepCaller, *fixedInvoker) {
		caller, inv := oneCall(), &fixedInvoker{}
		_, err := RunLoop(context.Background(), caller, RunParams{
			Principal: Principal{Kind: policy.KindHuman, ID: "u1"},
			Budget:    Budget{MaxTurns: 4, MaxDuration: 10 * time.Second},
			Objective: "obj", Image: img,
		}, LoopOptions{ContextAssembler: newFakeAssembler(t), Capabilities: inv})
		if err != nil {
			t.Fatalf("RunLoop: %v", err)
		}
		return caller, inv
	}

	caller, inv := run(testImage())
	if len(caller.reqs) < 2 {
		t.Fatalf("turns = %d, want the tool intent followed by another turn", len(caller.reqs))
	}
	for i, req := range caller.reqs {
		if len(req.Tools) != 0 {
			t.Errorf("turn %d offers %d tools, want none", i+1, len(req.Tools))
		}
		if req.Image == nil {
			t.Errorf("turn %d lost the picture", i+1)
		}
	}
	if inv.inv.Name != "" {
		t.Errorf("Invoke ran %q, want no call", inv.inv.Name)
	}

	caller, inv = run(nil)
	if len(caller.reqs[0].Tools) == 0 || inv.inv.Name != "probe" {
		t.Errorf("control: tools=%d invoked=%q, want tools and a call", len(caller.reqs[0].Tools), inv.inv.Name)
	}
}
