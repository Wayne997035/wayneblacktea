package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/google/uuid"
)

// Tests for GTD:057dfcba "Claude response reading": every Anthropic call site
// in this package must read the answer by block type (never Content[0]),
// accept a Markdown-fenced JSON answer, turn thinking off only for the model
// allow-list, and leave one truncation WARN without echoing model text.

const (
	respReadSentinel   = "SENTINEL-TEXT-9f3"
	respReadTicks      = "```"
	respReadHaiku55    = "claude-haiku-5-5"
	respReadHaiku45    = "claude-haiku-4-5"
	respReadTruncWarn  = "llm: response hit max_tokens"
	respReadKeyThink   = "thinking"
	respReadClassJSON  = `{"is_decision":false,"title":"","rationale":"","is_task":true,"task_title":"Ship it","confidence":0.9}`
	respReadSummaryObj = `{"summary":"did things","decisions":["d1"],"tasks":["t1"]}`
	respReadAtomObj    = `{"atoms":[{"content":"fact one","keywords":["k"],"tags":["t"]}],"links":[]}`
	respReadConsolObj  = `{"content":"merged fact","keywords":["k"],"tags":["t"]}`
	respReadDraftObj   = `{"title":"Use X","decision":"Adopt X","rationale":"Because Y","alternatives":["Z"]}`
	respReadReflArr    = `[{"title":"Lesson","content":"body","tags":["a"]}]`
	respReadNotJSON    = "this is definitely not json"
	respReadStopMax    = "max_tokens"
	respReadStopEnd    = "end_turn"
	respReadAtomizeNm  = "atomizer.Atomize"
	respReadConsolNm   = "atomizer.Consolidate"
	respReadSumNm      = "summarizer.Summarize"
	respReadSessNm     = "summarizer.SummarizeSession"
	respReadTypeKey    = "type"
	respReadTextKey    = "text"
)

// respReadFenced is the real-world shape: a json fence, a blank line, then
// prose that itself contains braces.
func respReadFenced(body string) string {
	return respReadTicks + "json\n" + body + "\n" + respReadTicks + "\n\n**Rationale:**\nkept {braces} in prose"
}

func respReadText(s string) map[string]any {
	return map[string]any{respReadTypeKey: respReadTextKey, respReadTextKey: s}
}

func respReadThinking(s string) map[string]any {
	return map[string]any{respReadTypeKey: respReadKeyThink, respReadKeyThink: s, "signature": "sig"}
}

func respReadMessage(t *testing.T, stop string, blocks ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"id": "msg_1", respReadTypeKey: "message", "role": "assistant", "model": "m",
		"content": blocks, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 2},
	})
	if err != nil {
		t.Fatalf("marshal fake message: %v", err)
	}
	return b
}

type respReadServer struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (s *respReadServer) all() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.bodies...)
}

func (s *respReadServer) last(t *testing.T) map[string]any {
	t.Helper()
	got := s.all()
	if len(got) == 0 {
		t.Fatal("fake server received no request")
	}
	return got[len(got)-1]
}

// respReadStart serves resp for every request and records each request body.
func respReadStart(t *testing.T, resp []byte) (*anthropic.Client, *respReadServer) {
	t.Helper()
	rec := &respReadServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rec.mu.Lock()
		rec.bodies = append(rec.bodies, body)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	}))
	t.Cleanup(srv.Close)
	c := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("k"), option.WithMaxRetries(0))
	return &c, rec
}

// respReadCaptureLog swaps the default slog handler for a buffer. Callers
// must NOT use t.Parallel().
func respReadCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// respReadChain is a fake llm.JSONClient that records the request.
type respReadChain struct {
	out string
	req llm.JSONRequest
}

func (c *respReadChain) Name() string { return "fake" }

func (c *respReadChain) CompleteJSON(_ context.Context, req llm.JSONRequest) (string, error) {
	c.req = req
	return c.out, nil
}

func respReadNote(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Logf("site returned error (ignored by this test): %v", err)
	}
}

type respReadSite struct {
	name string
	run  func(t *testing.T, c *anthropic.Client, model string)
}

// respReadSites is the one list of the 7 SDK call sites.
func respReadSites() []respReadSite {
	ctx := context.Background()
	transcript := []Message{{Role: "user", Content: "hello"}}
	return []respReadSite{
		{"classifier.Classify", func(_ *testing.T, c *anthropic.Client, m string) {
			NewActivityClassifierWithClient(c, m).Classify(ctx, "a", "b", "c")
		}},
		{"reflector.Propose", func(t *testing.T, c *anthropic.Client, m string) {
			_, err := NewReflectorWithClient(c, m).Propose(ctx, "p")
			respReadNote(t, err)
		}},
		{"reviewer.ReviewConcepts", func(_ *testing.T, c *anthropic.Client, m string) {
			newConceptReviewerWithClient(c, m).ReviewConcepts(ctx, []ReviewInput{{ID: uuid.New(), Title: "t", Content: "c"}})
		}},
		{respReadAtomizeNm, func(t *testing.T, c *anthropic.Client, m string) {
			_, err := (&Atomizer{client: c, model: m}).Atomize(ctx, "text")
			respReadNote(t, err)
		}},
		{respReadConsolNm, func(t *testing.T, c *anthropic.Client, m string) {
			_, err := (&Atomizer{client: c, model: m}).Consolidate(ctx, "text")
			respReadNote(t, err)
		}},
		{respReadSumNm, func(_ *testing.T, c *anthropic.Client, m string) {
			NewWithClient(c, m).Summarize(ctx, transcript)
		}},
		{respReadSessNm, func(t *testing.T, c *anthropic.Client, m string) {
			_, err := NewWithClient(c, m).SummarizeSession(ctx, transcript)
			respReadNote(t, err)
		}},
	}
}

// [F1211-08]
func TestClaudeRequest_NoSamplingParams(t *testing.T) {
	sites := respReadSites()
	if len(sites) != 7 {
		t.Fatalf("len(sites) = %d, want 7", len(sites))
	}
	for _, site := range sites {
		t.Run(site.name, func(t *testing.T) {
			client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText("{}")))
			site.run(t, client, respReadHaiku45)
			body := rec.last(t)
			for _, key := range []string{"temperature", "top_p", "top_k"} {
				if _, ok := body[key]; ok {
					t.Errorf("request body has %q, want absent", key)
				}
			}
		})
	}
}

// [F1211-07] [F1211-09] thinking is disabled only for haiku-5-5.
func TestResponseReading_AllSites_ThinkingOffOnlyForHaiku55(t *testing.T) {
	sites := respReadSites()
	if len(sites) != 7 {
		t.Fatalf("len(sites) = %d, want 7", len(sites))
	}
	for _, site := range sites {
		t.Run(site.name, func(t *testing.T) {
			client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText("{}")))
			site.run(t, client, respReadHaiku55)
			got, ok := rec.last(t)[respReadKeyThink].(map[string]any)
			if !ok || got[respReadTypeKey] != "disabled" {
				t.Errorf("haiku-5-5 thinking = %v, want {type: disabled}", rec.last(t)[respReadKeyThink])
			}
			site.run(t, client, respReadHaiku45)
			if v, present := rec.last(t)[respReadKeyThink]; present {
				t.Errorf("haiku-4-5 request has thinking = %v, want key absent", v)
			}
		})
	}
}

// [F1211-09] one WARN per truncated reply, numbers only, never block text.
func TestResponseReading_AllSites_TruncationWarnsWithoutBody(t *testing.T) {
	samples := map[string][]map[string]any{
		"thinking_and_text": {respReadThinking(respReadSentinel), respReadText(respReadSentinel + " {")},
		"only_thinking":     {respReadThinking(respReadSentinel)},
	}
	sites := respReadSites()
	if len(sites) != 7 {
		t.Fatalf("len(sites) = %d, want 7", len(sites))
	}
	for sampleName, blocks := range samples {
		for _, site := range sites {
			t.Run(site.name+"/"+sampleName, func(t *testing.T) {
				client, _ := respReadStart(t, respReadMessage(t, respReadStopMax, blocks...))
				logs := respReadCaptureLog(t)
				site.run(t, client, respReadHaiku55)
				out := logs.String()
				if n := strings.Count(out, respReadTruncWarn); n != 1 {
					t.Errorf("%q appeared %d times, want exactly 1; log:\n%s", respReadTruncWarn, n, out)
				}
				if !strings.Contains(out, "caller="+site.name+" ") {
					t.Errorf("log lacks caller=%s; log:\n%s", site.name, out)
				}
				if strings.Contains(out, respReadSentinel) {
					t.Errorf("log leaks model text %q:\n%s", respReadSentinel, out)
				}
			})
		}
	}
}

// [F1211-07] Summarize / SummarizeSession key off the model of THIS call
// (workspace preference), not s.model.
func TestResponseReading_Summarizer_UsesCallModel(t *testing.T) {
	client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText("{}")))
	s := &Summarizer{client: client, model: respReadHaiku55, pref: fakePref{model: respReadHaiku45}}
	transcript := []Message{{Role: "user", Content: "hello"}}
	s.Summarize(context.Background(), transcript)
	_, err := s.SummarizeSession(context.Background(), transcript)
	respReadNote(t, err)
	bodies := rec.all()
	if len(bodies) != 2 {
		t.Fatalf("got %d requests, want 2", len(bodies))
	}
	for i, body := range bodies {
		if body["model"] != respReadHaiku45 {
			t.Errorf("request %d model = %v, want %s", i, body["model"], respReadHaiku45)
		}
		if v, present := body[respReadKeyThink]; present {
			t.Errorf("request %d has thinking = %v, want absent for haiku-4-5", i, v)
		}
	}
}

// [F1211-11]
func TestResponseReading_Classifier_SDKThinkingThenFence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd,
		respReadThinking("hmm"), respReadText(respReadFenced(respReadClassJSON))))
	got := NewActivityClassifierWithClient(client, respReadHaiku55).Classify(context.Background(), "a", "b", "c")
	if !got.IsTask || got.TaskTitle != "Ship it" || got.Confidence != 0.9 {
		t.Errorf("Classify = %+v, want IsTask Ship it 0.9", got)
	}
}

// [F1211-11]
func TestResponseReading_Classifier_ChainFence(t *testing.T) {
	chain := &respReadChain{out: respReadFenced(respReadClassJSON)}
	got := NewActivityClassifierFromLLM(chain).Classify(context.Background(), "a", "b", "c")
	if !got.IsTask || got.TaskTitle != "Ship it" || got.Confidence != 0.9 {
		t.Errorf("Classify = %+v, want IsTask Ship it 0.9", got)
	}
}

// [F1211-11] text that is not JSON still yields the zero result.
func TestResponseReading_Classifier_NotJSON(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadNotJSON)))
	sdkGot := NewActivityClassifierWithClient(client, respReadHaiku45).Classify(context.Background(), "a", "b", "c")
	if sdkGot != (ClassifyResult{}) {
		t.Errorf("SDK Classify = %+v, want zero", sdkGot)
	}
	chain := &respReadChain{out: respReadNotJSON}
	if got := NewActivityClassifierFromLLM(chain).Classify(context.Background(), "a", "b", "c"); got != (ClassifyResult{}) {
		t.Errorf("chain Classify = %+v, want zero", got)
	}
}

// [F1211-22] both paths send a 1024 ceiling (literal, not the constant).
func TestResponseReading_Classifier_TokenBudget(t *testing.T) {
	client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadClassJSON)))
	NewActivityClassifierWithClient(client, respReadHaiku45).Classify(context.Background(), "a", "b", "c")
	if got := rec.last(t)["max_tokens"]; got != float64(1024) {
		t.Errorf("SDK max_tokens = %v, want 1024", got)
	}
	chain := &respReadChain{out: respReadClassJSON}
	NewActivityClassifierFromLLM(chain).Classify(context.Background(), "a", "b", "c")
	if chain.req.MaxTokens != 1024 {
		t.Errorf("chain MaxTokens = %d, want 1024", chain.req.MaxTokens)
	}
}

// [F1211-12]
func TestResponseReading_Reflection_Fence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadFenced(respReadReflArr))))
	got, err := NewReflectorWithClient(client, respReadHaiku45).Propose(context.Background(), "p")
	if err != nil {
		t.Fatalf("Propose error: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Lesson" {
		t.Errorf("Propose = %+v, want one proposal titled Lesson", got)
	}
}

// [F1211-12] an object where an array is expected is still dropped.
func TestResponseReading_Reflection_WrongShape(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadFenced(`{"title":"x"}`))))
	got, err := NewReflectorWithClient(client, respReadHaiku45).Propose(context.Background(), "p")
	if err != nil || got != nil {
		t.Errorf("Propose = %+v, %v; want nil, nil", got, err)
	}
}

const respReadReviewID = "3f2b8a52-6f0e-4d1c-9a55-1d2f3a4b5c6d"

func respReadReviewArr() string {
	return `[{"id":"` + respReadReviewID + `","status":"mastered"},{"id":"not-a-uuid","status":"mastered"},{"id":"` +
		respReadReviewID + `","status":"bogus"}]`
}

// [F1211-12] fenced array parses and the validation gate still drops bad rows.
func TestResponseReading_Reviewer_SDKFence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadFenced(respReadReviewArr()))))
	in := []ReviewInput{{ID: uuid.MustParse(respReadReviewID), Title: "t", Content: "c"}}
	got := newConceptReviewerWithClient(client, respReadHaiku45).ReviewConcepts(context.Background(), in)
	if len(got) != 1 || got[0].NewStatus != "mastered" || got[0].ID.String() != respReadReviewID {
		t.Errorf("ReviewConcepts = %+v, want exactly the one valid mastered row", got)
	}
}

// [F1211-12]
func TestResponseReading_Reviewer_ChainFence(t *testing.T) {
	chain := &respReadChain{out: respReadFenced(respReadReviewArr())}
	in := []ReviewInput{{ID: uuid.MustParse(respReadReviewID), Title: "t", Content: "c"}}
	got := NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in)
	if len(got) != 1 || got[0].NewStatus != "mastered" {
		t.Errorf("ReviewConcepts = %+v, want exactly the one valid mastered row", got)
	}
}

// [F1211-23] [F1213-06] a fenced reply now reaches the row checks, so a dropped
// row must not carry model text into the log (concept content can be echoed
// there). Three rows: unknown status, short bad id, and a 45-char bad id (the
// length at which google/uuid quotes the first 9 chars of its input in its
// error, so an err arg on the uuid branch would show "SENTINEL-").
func TestResponseReading_Reviewer_RejectedRowsLogNoModelText(t *testing.T) {
	const sentinel = "SENTINEL-CONCEPT-TEXT"
	buf := respReadCaptureLog(t)
	raw := respReadFenced(`[{"id":"` + sentinel + `","status":"` + sentinel + `"},` +
		`{"id":"` + sentinel + `","status":"mastered"},` +
		`{"id":"` + sentinel + strings.Repeat("x", 24) + `","status":"mastered"}]`)
	if got := parseReviewerOutput(raw); len(got) != 0 {
		t.Errorf("parseReviewerOutput = %+v, want no row", got)
	}
	out := buf.String()
	for _, want := range []string{
		"ignoring unknown status", "status_len=21",
		"ignoring invalid UUID", "id_len=21", "id_len=45",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, "SENTINEL") {
		t.Errorf("log carries model text: %s", out)
	}
}

// [F1211-12]
func TestResponseReading_Reviewer_WrongShape(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadFenced(`{"id":"x"}`))))
	in := []ReviewInput{{ID: uuid.New(), Title: "t", Content: "c"}}
	if got := newConceptReviewerWithClient(client, respReadHaiku45).ReviewConcepts(context.Background(), in); got != nil {
		t.Errorf("ReviewConcepts = %+v, want nil", got)
	}
}

// [F1211-13]
func TestResponseReading_Atomizer_AtomizeThinkingThenFence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd,
		respReadThinking("hmm"), respReadText(respReadFenced(respReadAtomObj))))
	got, err := (&Atomizer{client: client, model: respReadHaiku55}).Atomize(context.Background(), "text")
	if err != nil {
		t.Fatalf("Atomize error: %v", err)
	}
	if got == nil || len(got.Atoms) != 1 || got.Atoms[0].Content != "fact one" {
		t.Errorf("Atomize = %+v, want one atom 'fact one'", got)
	}
}

// [F1211-13]
func TestResponseReading_Atomizer_ConsolidateThinkingThenFence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd,
		respReadThinking("hmm"), respReadText(respReadFenced(respReadConsolObj))))
	got, err := (&Atomizer{client: client, model: respReadHaiku55}).Consolidate(context.Background(), "text")
	if err != nil {
		t.Fatalf("Consolidate error: %v", err)
	}
	if got == nil || got.Content != "merged fact" {
		t.Errorf("Consolidate = %+v, want content 'merged fact'", got)
	}
}

// [F1211-13] a reply with only a thinking block is an empty reply.
func TestResponseReading_Atomizer_OnlyThinkingIsEmpty(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadThinking("hmm")))
	a := &Atomizer{client: client, model: respReadHaiku55}
	if _, err := a.Atomize(context.Background(), "text"); !errors.Is(err, ErrEmptyAtomizeResponse) {
		t.Errorf("Atomize error = %v, want ErrEmptyAtomizeResponse", err)
	}
	if _, err := a.Consolidate(context.Background(), "text"); !errors.Is(err, ErrEmptyAtomizeResponse) {
		t.Errorf("Consolidate error = %v, want ErrEmptyAtomizeResponse", err)
	}
}

// [F1211-13] the outer error strings are unchanged.
func TestResponseReading_Atomizer_NotJSONKeepsError(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadNotJSON)))
	a := &Atomizer{client: client, model: respReadHaiku45}
	if _, err := a.Atomize(context.Background(), "text"); err == nil || !strings.Contains(err.Error(), "atomizer: parse JSON response") {
		t.Errorf("Atomize error = %v, want 'atomizer: parse JSON response'", err)
	}
	_, err := a.Consolidate(context.Background(), "text")
	if err == nil || !strings.Contains(err.Error(), "consolidator: parse JSON response") {
		t.Errorf("Consolidate error = %v, want 'consolidator: parse JSON response'", err)
	}
}

var respReadTranscript = []Message{{Role: "user", Content: "hello"}}

// [F1211-14]
func TestResponseReading_Summarize_Fence(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadFenced(respReadSummaryObj))))
	got := NewWithClient(client, respReadHaiku45).Summarize(context.Background(), respReadTranscript)
	if got.Summary != "did things" || len(got.Decisions) != 1 || len(got.Tasks) != 1 {
		t.Errorf("Summarize = %+v, want the fenced object decoded", got)
	}
}

// [F1211-14]
func TestResponseReading_Summarize_NotJSON(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadNotJSON)))
	got := NewWithClient(client, respReadHaiku45).Summarize(context.Background(), respReadTranscript)
	if got.Summary != "" || got.Decisions != nil || got.Tasks != nil {
		t.Errorf("Summarize = %+v, want zero", got)
	}
}

// [F1211-15] thinking first: the text block is still found.
func TestResponseReading_SummarizeSession_ThinkingFirst(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd,
		respReadThinking("hmm"), respReadText("plain summary")))
	got, err := NewWithClient(client, respReadHaiku55).SummarizeSession(context.Background(), respReadTranscript)
	if err != nil || got != "plain summary" {
		t.Errorf("SummarizeSession = %q, %v; want 'plain summary', nil", got, err)
	}
}

// [F1211-15] plain text is NEVER defenced.
func TestResponseReading_SummarizeSession_KeepsFence(t *testing.T) {
	in := respReadTicks + "\nkeep fence\n" + respReadTicks
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(in)))
	got, err := NewWithClient(client, respReadHaiku45).SummarizeSession(context.Background(), respReadTranscript)
	if err != nil || got != in {
		t.Errorf("SummarizeSession = %q, %v; want input verbatim %q", got, err, in)
	}
}

// [F1211-15]
func TestResponseReading_SummarizeSession_StillCaps500(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(strings.Repeat("a", 600))))
	got, err := NewWithClient(client, respReadHaiku45).SummarizeSession(context.Background(), respReadTranscript)
	if err != nil || len([]rune(got)) != 500 {
		t.Errorf("SummarizeSession len = %d, %v; want 500, nil", len([]rune(got)), err)
	}
}

// [F1211-17] the parse-failure log carries a length, not the model text.
func TestResponseReading_Reflection_LogHasNoBody(t *testing.T) {
	client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadSentinel)))
	logs := respReadCaptureLog(t)
	got, err := NewReflectorWithClient(client, respReadHaiku45).Propose(context.Background(), "p")
	if err != nil || got != nil {
		t.Fatalf("Propose = %+v, %v; want nil, nil", got, err)
	}
	out := logs.String()
	if !strings.Contains(out, "raw_len=") {
		t.Errorf("log lacks raw_len=:\n%s", out)
	}
	if strings.Contains(out, respReadSentinel) {
		t.Errorf("log leaks model text %q:\n%s", respReadSentinel, out)
	}
}

// [F1211-19]
func TestResponseReading_Drafter_Fence(t *testing.T) {
	chain := &respReadChain{out: respReadFenced(respReadDraftObj)}
	got, err := NewDecisionDrafter(chain).Draft(context.Background(), DecisionDraftInput{TriggerTool: "t"})
	if err != nil || got == nil || got.Title != "Use X" || got.Decision != "Adopt X" {
		t.Errorf("Draft = %+v, %v; want title 'Use X'", got, err)
	}
}

// [F1211-19]
func TestResponseReading_Drafter_NotJSON(t *testing.T) {
	chain := &respReadChain{out: respReadNotJSON}
	got, err := NewDecisionDrafter(chain).Draft(context.Background(), DecisionDraftInput{TriggerTool: "t"})
	if err != nil || got == nil || got.Title != "" {
		t.Errorf("Draft = %+v, %v; want empty draft, nil", got, err)
	}
}

// [F1213-02] Atomize sends a 2048 ceiling (literal, not the constant); Consolidate stays at 512.
func TestResponseReading_Atomizer_TokenBudget(t *testing.T) {
	client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadAtomObj)))
	a := &Atomizer{client: client, model: respReadHaiku55}
	if _, err := a.Atomize(context.Background(), "text"); err != nil {
		t.Fatalf("Atomize error: %v", err)
	}
	if got := rec.last(t)["max_tokens"]; got != float64(2048) {
		t.Errorf("Atomize max_tokens = %v, want 2048", got)
	}
	client2, rec2 := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(respReadConsolObj)))
	if _, err := (&Atomizer{client: client2, model: respReadHaiku55}).Consolidate(context.Background(), "text"); err != nil {
		t.Fatalf("Consolidate error: %v", err)
	}
	if got := rec2.last(t)["max_tokens"]; got != float64(512) {
		t.Errorf("Consolidate max_tokens = %v, want 512", got)
	}
}

const (
	p230aDropMsg  = "concept reviewer: dropping ids not in request batch"
	p230aMastered = "mastered"
)

func p230aRows(rows ...[2]string) string {
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, `{"id":"`+r[0]+`","status":"`+r[1]+`"}`)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// [F1213-04] a model must not change the status of a concept it was not shown.
func p230aCheckDropsUnsent(t *testing.T, run func(t *testing.T, in []ReviewInput, reply string) []ReviewResult) {
	t.Helper()
	sent := uuid.New()
	unsent := uuid.New()
	in := []ReviewInput{{ID: sent, Title: "t", Content: "c"}}

	buf := respReadCaptureLog(t)
	got := run(t, in, p230aRows([2]string{sent.String(), p230aMastered}, [2]string{unsent.String(), p230aMastered}))
	if len(got) != 1 || got[0].ID != sent || got[0].NewStatus != p230aMastered {
		t.Fatalf("ReviewConcepts = %+v, want exactly [{%s mastered}]", got, sent)
	}
	log := buf.String()
	if n := strings.Count(log, p230aDropMsg); n != 1 || !strings.Contains(log, "dropped=1") {
		t.Errorf("want one drop WARN with dropped=1, got log=%q", log)
	}
	if strings.Contains(log, unsent.String()) {
		t.Errorf("log carries an unsent id: %s", log)
	}

	// negative: only the sent id, no drop WARN
	buf2 := respReadCaptureLog(t)
	got = run(t, in, p230aRows([2]string{sent.String(), p230aMastered}))
	if len(got) != 1 {
		t.Errorf("ReviewConcepts = %+v, want 1 row", got)
	}
	if strings.Contains(buf2.String(), p230aDropMsg) {
		t.Errorf("unexpected drop WARN: %s", buf2.String())
	}

	// every row dropped: empty non-nil result
	got = run(t, in, p230aRows([2]string{unsent.String(), p230aMastered}))
	if got == nil || len(got) != 0 {
		t.Errorf("all rows dropped: got %#v, want empty non-nil slice", got)
	}
}

// [F1213-04]
func TestReviewConcepts_DropsUnsentIDs_Chain(t *testing.T) {
	p230aCheckDropsUnsent(t, func(_ *testing.T, in []ReviewInput, reply string) []ReviewResult {
		return NewConceptReviewerFromLLM(&respReadChain{out: reply}).ReviewConcepts(context.Background(), in)
	})
}

// [F1213-04]
func TestReviewConcepts_DropsUnsentIDs_SDK(t *testing.T) {
	p230aCheckDropsUnsent(t, func(t *testing.T, in []ReviewInput, reply string) []ReviewResult {
		client, _ := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(reply)))
		return newConceptReviewerWithClient(client, respReadHaiku45).ReviewConcepts(context.Background(), in)
	})
}

// [F1213-04] only the first 50 concepts are sent, so a reply row for the 51st
// is a row for an unsent concept; the last sent one (50th) is kept.
func TestReviewConcepts_DropsIDsBeyondBatchCap(t *testing.T) {
	in := make([]ReviewInput, 51)
	for i := range in {
		in[i] = ReviewInput{ID: uuid.New(), Title: "t", Content: "c"}
	}
	buf := respReadCaptureLog(t)
	chain := &respReadChain{out: p230aRows([2]string{in[50].ID.String(), p230aMastered}, [2]string{in[0].ID.String(), p230aMastered})}
	got := NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in)
	if len(got) != 1 || got[0].ID != in[0].ID {
		t.Fatalf("ReviewConcepts = %+v, want only the first concept", got)
	}
	if !strings.Contains(buf.String(), "dropped=1") {
		t.Errorf("want dropped=1, log=%q", buf.String())
	}
	chain = &respReadChain{out: p230aRows([2]string{in[49].ID.String(), p230aMastered})}
	got = NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in)
	if len(got) != 1 || got[0].ID != in[49].ID {
		t.Errorf("ReviewConcepts = %+v, want the 50th (last sent) kept", got)
	}
}

// A full batch must fit in the reply: a cut off array cannot be parsed, so the
// whole week would be lost. Counted at the worst case of one token a character.
// [F1224-708]
func TestReviewConcepts_FullBatchFitsTheReply(t *testing.T) {
	in := make([]ReviewInput, reviewerMaxConceptBatch)
	rows := make([][2]string, len(in))
	for i := range in {
		in[i] = ReviewInput{ID: uuid.New(), Title: "t", Content: "c"}
		rows[i] = [2]string{in[i].ID.String(), "not_helpful"}
	}
	reply := p230aRows(rows...)

	chain := &respReadChain{out: reply}
	if got := NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in); len(got) != len(in) {
		t.Errorf("chain: %d results, want %d", len(got), len(in))
	}
	if chain.req.MaxTokens < len(reply) {
		t.Errorf("chain: max tokens = %d, a full reply is %d characters", chain.req.MaxTokens, len(reply))
	}

	client, rec := respReadStart(t, respReadMessage(t, respReadStopEnd, respReadText(reply)))
	if got := newConceptReviewerWithClient(client, respReadHaiku45).ReviewConcepts(context.Background(), in); len(got) != len(in) {
		t.Errorf("sdk: %d results, want %d", len(got), len(in))
	}
	if got, _ := rec.last(t)["max_tokens"].(float64); got < float64(len(reply)) {
		t.Errorf("sdk: max_tokens = %v, a full reply is %d characters", got, len(reply))
	}
}

// [F1213-04] ids are compared as uuid values, so an uppercase reply for a sent id is kept.
func TestReviewConcepts_UUIDCaseInsensitive(t *testing.T) {
	sent := uuid.New()
	in := []ReviewInput{{ID: sent, Title: "t", Content: "c"}}
	chain := &respReadChain{out: p230aRows([2]string{strings.ToUpper(sent.String()), p230aMastered})}
	got := NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in)
	if len(got) != 1 || got[0].ID != sent {
		t.Errorf("ReviewConcepts = %+v, want the uppercase-id row kept", got)
	}
	chain = &respReadChain{out: p230aRows([2]string{uuid.NewString(), p230aMastered})}
	got = NewConceptReviewerFromLLM(chain).ReviewConcepts(context.Background(), in)
	if len(got) != 0 {
		t.Errorf("ReviewConcepts = %+v, want the unsent row dropped", got)
	}
}
