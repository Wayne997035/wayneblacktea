package handler_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/ai"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
)

type countingClassifier struct{ calls atomic.Int64 }

func (c *countingClassifier) Classify(_ context.Context, _, _, _ string) ai.ClassifyResult {
	c.calls.Add(1)
	return ai.ClassifyResult{}
}

func waitClassifySemIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for handler.ClassifySemInUseForTest() > 0 {
		if time.Now().After(deadline) {
			t.Errorf("classify slots still held: %d", handler.ClassifySemInUseForTest())
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// [F1224-220] /api/activity starts at most 50 classifications per UTC day.
// No t.Parallel: the count and the semaphore are package-level.
func TestMaybeClassifyAsync_DailyCap(t *testing.T) {
	const dailyCap, overCalls = 50, 21

	t.Run("classifier is called at most 50 times", func(t *testing.T) {
		waitClassifySemIdle(t)
		handler.ResetClassifyDailyForTest()
		t.Cleanup(handler.ResetClassifyDailyForTest)

		clf := &countingClassifier{}
		gtdStore := &fakeAutologGTDStore{}
		h := handler.NewAutologHandlerWithClassifierForTest(
			gtdStore, &fakeAutologSessionStore{}, &fakeAutologDecisionStore{}, nil, clf)

		// Calls refused because every slot is taken must not use up the day.
		release := handler.FillClassifySemForTest()
		for range 10 {
			h.MaybeClassifyAsyncForTest("actor", "act", "notes")
		}
		release()

		for range dailyCap {
			h.MaybeClassifyAsyncForTest("actor", "act", "notes")
			waitClassifySemIdle(t)
		}
		if got := clf.calls.Load(); got != dailyCap {
			t.Fatalf("classifier calls under the cap = %d, want %d", got, dailyCap)
		}

		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		for range overCalls {
			h.MaybeClassifyAsyncForTest("actor-SECRETNAME", "act", "notes-SECRETNOTE")
		}
		out := logs.String()
		if strings.Contains(out, "goroutine cap reached") {
			t.Errorf("a refused call kept its slot:\n%s", out)
		}
		if got := strings.Count(out, "daily limit reached"); got != overCalls {
			t.Errorf("daily limit log lines = %d, want %d:\n%s", got, overCalls, out)
		}
		if strings.Contains(out, "SECRET") {
			t.Errorf("log carries request content:\n%s", out)
		}

		e := newEcho()
		e.POST("/api/activity", h.LogActivity)
		rec := performRequest(e, http.MethodPost, "/api/activity", `{"actor":"bash-hook","action":"deploy:bash"}`)
		if rec.Code != http.StatusOK {
			t.Errorf("activity over the cap: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}

		waitClassifySemIdle(t)
		if got := clf.calls.Load(); got != dailyCap {
			t.Errorf("classifier calls after the cap = %d, want %d", got, dailyCap)
		}
	})

	day := time.Date(2026, 3, 1, 23, 59, 0, 0, time.UTC)
	taipei := time.FixedZone("UTC+8", 8*60*60)
	for _, tc := range []struct {
		name string
		next time.Time
		want bool
	}{
		{name: "same UTC day stays refused", next: day.Add(30 * time.Second), want: false},
		{name: "next UTC day is admitted again", next: day.Add(time.Minute), want: true},
		{name: "local date change within one UTC day stays refused", next: day.In(taipei), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler.ResetClassifyDailyForTest()
			t.Cleanup(handler.ResetClassifyDailyForTest)
			for i := range dailyCap {
				if !handler.TryAcquireDailyClassifyForTest(day) {
					t.Fatalf("call %d refused under the cap", i+1)
				}
			}
			if handler.TryAcquireDailyClassifyForTest(day) {
				t.Fatal("call over the cap admitted")
			}
			if got := handler.TryAcquireDailyClassifyForTest(tc.next); got != tc.want {
				t.Errorf("admitted = %v, want %v", got, tc.want)
			}
		})
	}
}
