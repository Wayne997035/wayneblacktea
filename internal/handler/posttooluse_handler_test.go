package handler_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/gtd"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/google/uuid"
)

// fakePostToolUseGTDStore records LogActivity calls and can be configured to fail.
// It also satisfies the Tasks / CreateTask parts of autologGTDStore (unused by PostToolUseHandler).
type fakePostToolUseGTDStore struct {
	mu     sync.Mutex
	logged []ptuLogCall
	logErr error
}

type ptuLogCall struct {
	Actor  string
	Action string
	Notes  string
}

func (f *fakePostToolUseGTDStore) LogActivity(_ context.Context, actor, action string, _ *uuid.UUID, notes string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logged = append(f.logged, ptuLogCall{Actor: actor, Action: action, Notes: notes})
	return f.logErr
}

func (f *fakePostToolUseGTDStore) Tasks(_ context.Context, _ *uuid.UUID) ([]db.Task, error) {
	return nil, nil
}

func (f *fakePostToolUseGTDStore) CreateTask(_ context.Context, _ gtd.CreateTaskParams) (*db.Task, error) {
	return nil, nil
}

// ---- test helpers ----

func waitForLogged(store *fakePostToolUseGTDStore, n int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		count := len(store.logged)
		store.mu.Unlock()
		if count >= n {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// ---- test cases ----

func TestPostToolUseHandler_Success(t *testing.T) {
	store := &fakePostToolUseGTDStore{}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse",
		`{"tool_name":"Bash","notes":"sha256:abc123"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202 (body: %s)", rec.Code, rec.Body.String())
	}

	if !waitForLogged(store, 1, 500*time.Millisecond) {
		t.Fatal("expected activity to be logged, got 0 within 500ms")
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	got := store.logged[0]
	if got.Actor != "claude-code" {
		t.Errorf("actor = %q, want claude-code", got.Actor)
	}
	if got.Action != "Bash" {
		t.Errorf("action = %q, want Bash", got.Action)
	}
	if got.Notes != "sha256:abc123" {
		t.Errorf("notes = %q, want sha256:abc123", got.Notes)
	}
}

func TestPostToolUseHandler_MissingToolName_400(t *testing.T) {
	store := &fakePostToolUseGTDStore{}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse",
		`{"actor":"claude-code","notes":"sha256:abc"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestPostToolUseHandler_InvalidJSON_400(t *testing.T) {
	store := &fakePostToolUseGTDStore{}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse", `{bad json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestPostToolUseHandler_StoreError_Returns202(t *testing.T) {
	// When LogActivity returns an error the HTTP response MUST still be 202
	// (fire-and-forget; the error is logged as a slog.Warn, not surfaced).
	store := &fakePostToolUseGTDStore{logErr: errors.New("db write fail")}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse",
		`{"tool_name":"Edit","notes":"sha256:deadbeef"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202 (body: %s)", rec.Code, rec.Body.String())
	}
}

func TestPostToolUseHandler_NotesLengthCapped(t *testing.T) {
	// Notes longer than maxNotesLen (2000) must be silently truncated before enqueue.
	// We use notes of exactly 3000 chars — long enough to exceed 2000 but short enough
	// to fit inside the 4 KB body limit after JSON encoding.
	store := &fakePostToolUseGTDStore{}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	longNotes := strings.Repeat("a", 3000)
	bodyMap := map[string]string{"tool_name": "Read", "notes": longNotes}
	bodyBytes, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse", string(bodyBytes))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202 (body: %s)", rec.Code, rec.Body.String())
	}

	if !waitForLogged(store, 1, 500*time.Millisecond) {
		t.Fatal("expected activity to be logged")
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.logged[0].Notes) > 2000 {
		t.Errorf("notes length %d exceeds maxNotesLen 2000", len(store.logged[0].Notes))
	}
}

func TestPostToolUseHandler_ChannelFull_DropsGracefully(t *testing.T) {
	// Enqueue more events than channel capacity (1000).
	// The handler MUST return 202 for every request and MUST NOT block or panic.
	store := &fakePostToolUseGTDStore{}
	h := handler.NewPostToolUseHandler(store)
	defer h.Stop()

	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	for i := 0; i < 1100; i++ {
		rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse",
			`{"tool_name":"Bash","notes":"sha256:flood"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d: got %d, want 202", i, rec.Code)
		}
	}
}

// TestPostToolUseHandler_SanitizesActorActionNotes verifies that control
// characters are stripped from actor, tool_name, and notes before the event
// is enqueued. The assertions use Go string escapes — never literal NUL bytes.
func TestPostToolUseHandler_SanitizesActorActionNotes(t *testing.T) {
	cases := []struct {
		name       string
		actor      string
		toolName   string
		notes      string
		wantActor  string
		wantAction string
		wantNotes  string
	}{
		{
			name:       "NUL byte stripped from actor",
			actor:      "claude\x00-code",
			toolName:   "Read",
			notes:      "normal",
			wantActor:  "claude-code",
			wantAction: "Read",
			wantNotes:  "normal",
		},
		{
			name:       "ANSI escape stripped from action",
			actor:      "claude-code",
			toolName:   "\x1b[31mBash\x1b[0m",
			notes:      "sha256:abc",
			wantActor:  "claude-code",
			wantAction: "Bash",
			wantNotes:  "sha256:abc",
		},
		{
			name:       "CR+LF injection stripped from notes",
			actor:      "claude-code",
			toolName:   "Edit",
			notes:      "line1\r\nline2",
			wantActor:  "claude-code",
			wantAction: "Edit",
			wantNotes:  "line1line2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakePostToolUseGTDStore{}
			h := handler.NewPostToolUseHandler(store)
			defer h.Stop()

			e := newEcho()
			e.POST("/api/activity/posttooluse", h.PostToolUse)

			body, err := json.Marshal(map[string]string{
				"actor":     tc.actor,
				"tool_name": tc.toolName,
				"notes":     tc.notes,
			})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}

			rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse", string(body))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("got %d, want 202 (body: %s)", rec.Code, rec.Body.String())
			}

			if !waitForLogged(store, 1, 500*time.Millisecond) {
				t.Fatal("expected activity to be logged within 500ms")
			}

			store.mu.Lock()
			got := store.logged[0]
			store.mu.Unlock()

			if got.Actor != tc.wantActor {
				t.Errorf("actor = %q, want %q", got.Actor, tc.wantActor)
			}
			if got.Action != tc.wantAction {
				t.Errorf("action = %q, want %q", got.Action, tc.wantAction)
			}
			if got.Notes != tc.wantNotes {
				t.Errorf("notes = %q, want %q", got.Notes, tc.wantNotes)
			}
		})
	}
}

// fenceABlockingStore parks every LogActivity call until release is closed, so
// a test can fill the queue deterministically.
type fenceABlockingStore struct {
	fakePostToolUseGTDStore
	release chan struct{}
}

func (b *fenceABlockingStore) LogActivity(ctx context.Context, actor, action string, id *uuid.UUID, notes string) error {
	<-b.release
	return b.fakePostToolUseGTDStore.LogActivity(ctx, actor, action, id, notes)
}

const (
	fenceASecretActor  = "bob-SECRETNAME"  // 14 bytes
	fenceASecretAction = "do-SECRETACTION" // 15 bytes
	fenceAPostBody     = `{"actor":"bob-SECRETNAME","tool_name":"do-SECRETACTION","notes":"n"}`
)

// [F1213-67] 67-a: the queue-full drop log carries lengths, not the text.
func TestPostToolUse_ChannelFullLogHasLengthsOnly(t *testing.T) {
	logs := fenceACaptureSlog(t)
	store := &fenceABlockingStore{release: make(chan struct{})}
	h := handler.NewPostToolUseHandler(store)
	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	// 1 event parks in the worker, 1000 fill the queue, the rest are dropped.
	for i := 0; i < 1005; i++ {
		rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse", fenceAPostBody)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d: got %d, want 202", i, rec.Code)
		}
	}
	close(store.release)
	h.Stop()

	out := logs.String()
	if !strings.Contains(out, "channel full") {
		t.Fatalf("no channel-full log was written, got: %s", out)
	}
	for _, want := range []string{"actor_len=14", "action_len=15"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q, got: %s", want, out)
		}
	}
	for _, bad := range []string{fenceASecretActor, "SECRETACTION"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q, got: %s", bad, out)
		}
	}
}

// [F1213-67] 67-b: the write-failure log carries lengths and still has err.
func TestPostToolUse_WriteFailureLogHasLengthsOnly(t *testing.T) {
	logs := fenceACaptureSlog(t)
	store := &fakePostToolUseGTDStore{logErr: errors.New("db write fail")}
	h := handler.NewPostToolUseHandler(store)
	e := newEcho()
	e.POST("/api/activity/posttooluse", h.PostToolUse)

	rec := performRequest(e, http.MethodPost, "/api/activity/posttooluse", fenceAPostBody)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202", rec.Code)
	}
	if !waitForLogged(store, 1, 2*time.Second) {
		t.Fatal("event never reached the store")
	}
	h.Stop()

	out := logs.String()
	for _, want := range []string{"failed to log activity", "actor_len=14", "action_len=15", "db write fail"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q, got: %s", want, out)
		}
	}
	for _, bad := range []string{fenceASecretActor, "SECRETACTION"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q, got: %s", bad, out)
		}
	}
}
