package ai_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/google/uuid"
)

const (
	se01Body     = `{"type":"error","error":{"type":"invalid_request_error","message":"SECRETBODY"}}`
	se01Password = "s3cret"
)

// se01FailServer answers every request with HTTP 400 + a JSON error body and a
// request-id header, and points the SDK at it through a base URL that carries
// userinfo. The SDK's raw error string then embeds both the userinfo password
// and the response body (a plain-text body would NOT reach err.Error()).
func se01FailServer(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req_x")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(se01Body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_BASE_URL", strings.Replace(srv.URL, "http://", "http://user:"+se01Password+"@", 1))
}

// se01CaptureLog swaps the default slog handler for one writing to a buffer.
func se01CaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// se01AssertClean fails when text leaks the raw SDK error or lost the status.
func se01AssertClean(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "SECRETBODY") {
		t.Errorf("%s leaks response body SECRETBODY: %q", what, text)
	}
	if strings.Contains(text, se01Password) {
		t.Errorf("%s leaks base-URL userinfo %s: %q", what, se01Password, text)
	}
	if !strings.Contains(text, "status=400") {
		t.Errorf("%s lacks status=400 (error swallowed?): %q", what, text)
	}
	if !strings.Contains(text, "request_id=req_x") {
		t.Errorf("%s lacks request_id=req_x: %q", what, text)
	}
}

// [F1127-71]
func TestSE01_ActivityClassifier_Classify_NoRawSDKError(t *testing.T) {
	se01FailServer(t)
	logs := se01CaptureLog(t)
	_ = ai.NewActivityClassifier("k").Classify(context.Background(), "a", "b", "c")
	se01AssertClean(t, "classifier log", logs.String())
}

// [F1127-72]
func TestSE01_Reviewer_Review_NoRawSDKError(t *testing.T) {
	se01FailServer(t)
	logs := se01CaptureLog(t)
	in := []ai.ReviewInput{{ID: uuid.New(), Title: "t", Content: "c"}}
	_ = ai.NewConceptReviewer("k").ReviewConcepts(context.Background(), in)
	se01AssertClean(t, "reviewer log", logs.String())
}

// [F1127-73]
func TestSE01_Summarizer_Summarize_NoRawSDKError(t *testing.T) {
	se01FailServer(t)
	logs := se01CaptureLog(t)
	_ = ai.New("k").Summarize(context.Background(), []ai.Message{{Role: "user", Content: "hi"}})
	se01AssertClean(t, "summarize log", logs.String())
}

// [F1127-74]
func TestSE01_Summarizer_SummarizeSession_LogNoRawSDKError(t *testing.T) {
	se01FailServer(t)
	logs := se01CaptureLog(t)
	_, _ = ai.New("k").SummarizeSession(context.Background(), []ai.Message{{Role: "user", Content: "hi"}})
	se01AssertClean(t, "session summary log", logs.String())
}

// [F1127-75]
func TestSE01_Summarizer_SummarizeSession_ErrNoRawSDKError(t *testing.T) {
	se01FailServer(t)
	_ = se01CaptureLog(t)
	_, err := ai.New("k").SummarizeSession(context.Background(), []ai.Message{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("err = <nil>, want API error")
	}
	se01AssertClean(t, "session summary err", err.Error())
}

// [F1127-76]
func TestSE01_Atomizer_Atomize_NoRawSDKError(t *testing.T) {
	t.Setenv("CLAUDE_API_KEY", "k")
	se01FailServer(t)
	a := ai.NewAtomizer()
	if a == nil {
		t.Fatal("NewAtomizer = nil with CLAUDE_API_KEY set")
	}
	_, err := a.Atomize(context.Background(), "x")
	if err == nil {
		t.Fatal("err = <nil>, want API error")
	}
	se01AssertClean(t, "atomize err", err.Error())
}

// [F1127-77]
func TestSE01_Atomizer_Consolidate_NoRawSDKError(t *testing.T) {
	t.Setenv("CLAUDE_API_KEY", "k")
	se01FailServer(t)
	a := ai.NewAtomizer()
	if a == nil {
		t.Fatal("NewAtomizer = nil with CLAUDE_API_KEY set")
	}
	_, err := a.Consolidate(context.Background(), "x")
	if err == nil {
		t.Fatal("err = <nil>, want API error")
	}
	se01AssertClean(t, "consolidate err", err.Error())
}

// [F1127-78]
func TestSE01_Reflector_Propose_NoRawSDKError(t *testing.T) {
	se01FailServer(t)
	_, err := ai.NewReflector("k").Propose(context.Background(), "p")
	if err == nil {
		t.Fatal("err = <nil>, want API error")
	}
	se01AssertClean(t, "propose err", err.Error())
}

// [F1224-657] Sanitising a provider error keeps the cancellation identity.
func TestSE01_ErrorsKeepCancelIdentity(t *testing.T) {
	t.Setenv("CLAUDE_API_KEY", "k")
	se01FailServer(t)
	a := ai.NewAtomizer()
	if a == nil {
		t.Fatal("NewAtomizer = nil with CLAUDE_API_KEY set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		call func() error
	}{
		{"Atomize", func() error { _, err := a.Atomize(ctx, "x"); return err }},
		{"Consolidate", func() error { _, err := a.Consolidate(ctx, "x"); return err }},
		{"Propose", func() error { _, err := ai.NewReflector("k").Propose(ctx, "p"); return err }},
		{"SummarizeSession", func() error {
			_, err := ai.New("k").SummarizeSession(ctx, []ai.Message{{Role: "user", Content: "hi"}})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want errors.Is context.Canceled", err)
			}
		})
	}
}
