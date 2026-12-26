package presence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"

	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
)

const (
	testAPIKey = "test-api-key"
	testOrigin = "http://app.example"
)

// starterFunc adapts a function to RunStarter.
type starterFunc func(ctx context.Context, id uuid.UUID, text string, hist []runtime.ChatMessage) (runtime.Run, error)

func (f starterFunc) Run(ctx context.Context, id uuid.UUID, text string, hist []runtime.ChatMessage) (runtime.Run, error) {
	return f(ctx, id, text, hist)
}

func completedRun(out string, turns int) runtime.Run {
	r := runtime.Run{ID: uuid.New(), Status: runtime.StatusCompleted, FinalOutput: out, FinishReason: "stop"}
	for i := 0; i < turns; i++ {
		r.Turns = append(r.Turns, runtime.Turn{Sequence: i + 1, FinishReason: "stop"})
	}
	return r
}

type testEnv struct {
	t   *testing.T
	srv *httptest.Server
	hub *Hub
}

// fakeCredential scripts Verify by call number (the handshake is call 1; a nil
// script is always valid) and counts both methods.
type fakeCredential struct {
	verify func(n int) (bool, error)

	mu       sync.Mutex
	verifies int
	touches  int
}

func (f *fakeCredential) source(*http.Request) (Credential, error) { return f, nil }

func (f *fakeCredential) Verify(context.Context) (bool, error) {
	f.mu.Lock()
	f.verifies++
	n := f.verifies
	f.mu.Unlock()
	if f.verify == nil {
		return true, nil
	}
	return f.verify(n)
}

func (f *fakeCredential) Touch(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touches++
	return nil
}

func (f *fakeCredential) verified() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifies
}

func (f *fakeCredential) touched() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.touches
}

const testCookie = "test-session-cookie"

// cookieSessions knows exactly one cookie: testCookie under testAPIKey.
type cookieSessions struct{ websession.Store }

func (cookieSessions) Lookup(_ context.Context, hash, fp string, now time.Time) (websession.Session, bool, error) {
	ok := hash == websession.HashToken(testCookie) && fp == websession.Fingerprint(testAPIKey)
	return websession.Session{ID: uuid.New(), LastSeenAt: now, ExpiresAt: now.Add(websession.TTL)}, ok, nil
}

// newEnv builds a real Echo app with Recover + APIKeyMiddleware on the group.
// A nil cfg.Credential gets one that is always valid.
func newEnv(t *testing.T, cfg Config) *testEnv {
	t.Helper()
	if cfg.AllowedOrigins == "" {
		cfg.AllowedOrigins = testOrigin
	}
	if cfg.Credential == nil {
		cfg.Credential = (&fakeCredential{}).source
	}
	e := echo.New()
	e.Use(echomw.Recover())
	api := e.Group("/api", apimw.APIKeyMiddleware(testAPIKey, cookieSessions{}, cfg.AllowedOrigins, nil))
	hub := RegisterRoutes(api, cfg)
	// Tests send far more than the production budget; the ones about the budget
	// put a real one back with useMessageLimit. [F1224-660]
	hub.routes.limit = &messageLimit{limiter: rate.NewLimiter(rate.Inf, 0), now: time.Now}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return &testEnv{t: t, srv: srv, hub: hub}
}

// apiKeyHeader authenticates with X-API-Key; cookieHeader with the session cookie.
func apiKeyHeader() http.Header {
	h := http.Header{}
	h.Set("X-API-Key", testAPIKey)
	return h
}

func cookieHeader() http.Header {
	h := http.Header{}
	h.Set("Cookie", "wbt_session="+testCookie)
	return h
}

func (e *testEnv) createSession(h http.Header) (int, string) {
	e.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+"/api/presence/sessions", nil)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("create session: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.ID
}

func (e *testEnv) mustCreate() string {
	e.t.Helper()
	code, id := e.createSession(apiKeyHeader())
	if code != http.StatusCreated || id == "" {
		e.t.Fatalf("create session: status %d id %q", code, id)
	}
	return id
}

// dial returns the conn (nil on handshake failure) and the HTTP status.
func (e *testEnv) dial(id string, h http.Header) (*websocket.Conn, int) {
	e.t.Helper()
	url := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/presence/sessions/" + id + "/control"
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := d.Dial(url, h)
	status := 0
	if resp != nil {
		status = resp.StatusCode
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, status
	}
	e.t.Cleanup(func() { _ = conn.Close() })
	return conn, status
}

// mustConnect creates a session and dials it with API key + allowed Origin,
// consuming the initial READY frame.
func (e *testEnv) mustConnect() (*websocket.Conn, string) {
	e.t.Helper()
	id := e.mustCreate()
	h := apiKeyHeader()
	h.Set("Origin", testOrigin)
	conn, status := e.dial(id, h)
	if conn == nil {
		e.t.Fatalf("dial: status %d", status)
	}
	f := readFrame(e.t, conn)
	if f.Type != "presence.state" || f.state() != StateReady {
		e.t.Fatalf("first frame = %s %v, want presence.state READY", f.Type, f.Payload)
	}
	return conn, id
}

type rframe struct {
	Type    string         `json:"type"`
	Seq     int64          `json:"seq"`
	Payload map[string]any `json:"payload"`
	raw     string
}

func (f rframe) state() string { s, _ := f.Payload["state"].(string); return s }
func (f rframe) str(k string) string {
	s, _ := f.Payload[k].(string)
	return s
}

func readFrameTimeout(t *testing.T, conn *websocket.Conn, d time.Duration) (rframe, error) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		return rframe{}, err
	}
	var f rframe
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("decode frame %q: %v", data, err)
	}
	f.raw = string(data)
	return f, nil
}

func readFrame(t *testing.T, conn *websocket.Conn) rframe {
	t.Helper()
	f, err := readFrameTimeout(t, conn, 5*time.Second)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	return f
}

func sendText(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "user.text", "seq": 99, "payload": map[string]string{"text": text}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// readRun reads frames until the READY that follows a runtime.result and
// returns every frame of that run (REASONING .. READY).
func readRun(t *testing.T, conn *websocket.Conn) []rframe {
	t.Helper()
	var out []rframe
	sawResult := false
	for i := 0; i < 50; i++ {
		f := readFrame(t, conn)
		out = append(out, f)
		if f.Type == frameResult {
			sawResult = true
		}
		if sawResult && f.Type == "presence.state" && f.state() == StateReady {
			return out
		}
	}
	t.Fatalf("no READY after result; frames: %+v", out)
	return nil
}

func expectNoFrame(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if f, err := readFrameTimeout(t, conn, 250*time.Millisecond); err == nil {
		t.Fatalf("unexpected extra frame: %s", f.raw)
	}
}

// TestPresenceIntegration_SendTextMessage_SeesRuntimeResult covers
// F1209-31: state, exactly one step, exactly one result, then READY.
func TestPresenceIntegration_SendTextMessage_SeesRuntimeResult(t *testing.T) { // [F1209-31]
	env := newEnv(t, Config{Starter: starterFunc(func(
		_ context.Context, _ uuid.UUID, text string, _ []runtime.ChatMessage,
	) (runtime.Run, error) {
		if text != "hi" {
			t.Errorf("starter text = %q", text)
		}
		return completedRun("ok", 1), nil
	})})
	conn, _ := env.mustConnect()
	sendText(t, conn, "hi")

	frames := readRun(t, conn)
	wantTypes := []string{"presence.state", "runtime.step", frameResult, "presence.state"}
	if len(frames) != len(wantTypes) {
		t.Fatalf("got %d frames, want %d: %+v", len(frames), len(wantTypes), frames)
	}
	for i, w := range wantTypes {
		if frames[i].Type != w {
			t.Fatalf("frame %d type = %s, want %s", i, frames[i].Type, w)
		}
	}
	if frames[0].state() != StateReasoning || frames[3].state() != StateReady {
		t.Fatalf("states = %s ... %s", frames[0].state(), frames[3].state())
	}
	res := frames[2]
	if res.str("status") != string(runtime.StatusCompleted) || res.str("text") != "ok" || res.str("error_code") != "" {
		t.Fatalf("result payload = %v", res.Payload)
	}
	if frames[1].Payload["turn"] != float64(1) {
		t.Fatalf("step payload = %v", frames[1].Payload)
	}
	expectNoFrame(t, conn)
}

func TestPresenceChannel_RejectsUnauthenticated(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{})
	id := env.mustCreate()
	conn, status := env.dial(id, http.Header{"Origin": {testOrigin}})
	if conn != nil || status != http.StatusUnauthorized {
		t.Fatalf("conn=%v status=%d, want nil/401", conn, status)
	}
	if code, _ := env.createSession(http.Header{}); code != http.StatusUnauthorized {
		t.Fatalf("POST without credentials = %d, want 401", code)
	}
}

func TestPresenceChannel_RejectsForeignOrigin(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{})
	for _, auth := range []struct {
		name string
		h    http.Header
	}{{"cookie", cookieHeader()}, {"apikey", apiKeyHeader()}} {
		t.Run(auth.name, func(t *testing.T) {
			id := env.mustCreate()
			h := auth.h.Clone()
			h.Set("Origin", "https://evil.example")
			conn, status := env.dial(id, h)
			if conn != nil || status != http.StatusForbidden {
				t.Fatalf("conn=%v status=%d, want nil/403", conn, status)
			}
		})
	}
}

func TestPresenceChannel_CookieAuthWithoutOriginRejected(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{})
	id := env.mustCreate()
	conn, status := env.dial(id, cookieHeader())
	if conn != nil || status != http.StatusForbidden {
		t.Fatalf("conn=%v status=%d, want nil/403", conn, status)
	}
}

func TestPresenceChannel_APIKeyWithoutOriginAllowed(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{})
	id := env.mustCreate()
	conn, status := env.dial(id, apiKeyHeader())
	if conn == nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("conn=%v status=%d, want upgrade/101", conn, status)
	}
}

func TestPresenceChannel_OriginAllowListExactMatch(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{AllowedOrigins: "http://a, http://b"})
	tests := []struct {
		origin string
		want   int
	}{
		{"http://a", http.StatusSwitchingProtocols},
		{"http://b", http.StatusSwitchingProtocols},
		{"http://a.evil", http.StatusForbidden},
		{"http://", http.StatusForbidden},
		{"http://b/", http.StatusForbidden},
		{"HTTP://A", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.origin, func(t *testing.T) {
			id := env.mustCreate()
			h := cookieHeader()
			h.Set("Origin", tc.origin)
			_, status := env.dial(id, h)
			if status != tc.want {
				t.Fatalf("origin %q: status %d, want %d", tc.origin, status, tc.want)
			}
		})
	}
}

func TestPresenceChannel_SessionIDValidation(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{})
	h := apiKeyHeader()
	h.Set("Origin", testOrigin)

	if _, status := env.dial("not-a-uuid", h); status != http.StatusBadRequest {
		t.Fatalf("invalid id: %d, want 400", status)
	}
	if _, status := env.dial(uuid.NewString(), h); status != http.StatusNotFound {
		t.Fatalf("unknown id: %d, want 404", status)
	}
	id := env.mustCreate()
	first, status := env.dial(id, h)
	if first == nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("first connect: %d", status)
	}
	if second, status := env.dial(id, h); second != nil || status != http.StatusConflict {
		t.Fatalf("second connect: conn=%v status=%d, want nil/409", second, status)
	}
}

func TestPresenceChannel_SeqMonotonic(t *testing.T) { // [F1209-29]
	env := newEnv(t, Config{Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
		return completedRun("ok", 1), nil
	})})
	conn, _ := env.mustConnect() // consumed READY seq 1
	last := int64(1)
	count := 1
	for i := 0; i < 5; i++ {
		sendText(t, conn, "hi")
		for _, f := range readRun(t, conn) {
			if f.Seq != last+1 {
				t.Fatalf("seq %d after %d (type %s)", f.Seq, last, f.Type)
			}
			last = f.Seq
			count++
		}
	}
	if count != 21 {
		t.Fatalf("frames = %d, want 21", count)
	}
}

func TestPresenceChannel_SecondTextWhileBusyRejected(t *testing.T) { // [F1209-29]
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var calls int
	var mu sync.Mutex
	env := newEnv(t, Config{Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return completedRun("first", 0), nil
	})})
	conn, _ := env.mustConnect()
	sendText(t, conn, "one")
	if f := readFrame(t, conn); f.state() != StateReasoning {
		t.Fatalf("want REASONING, got %s", f.raw)
	}
	<-started
	sendText(t, conn, "two")
	busy := readFrame(t, conn)
	if busy.Type != frameResult || busy.str("status") != "rejected" || busy.str("error_code") != "busy" {
		t.Fatalf("second text got %s", busy.raw)
	}
	close(release)
	res := readFrame(t, conn)
	if res.Type != frameResult || res.str("status") != "completed" || res.str("text") != "first" {
		t.Fatalf("first run result = %s", res.raw)
	}
	if f := readFrame(t, conn); f.state() != StateReady {
		t.Fatalf("want READY, got %s", f.raw)
	}
	expectNoFrame(t, conn)
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("starter called %d times, want 1", calls)
	}
}

func TestPresenceChannel_InputLimits(t *testing.T) { // [F1209-30]
	var mu sync.Mutex
	var calls int
	env := newEnv(t, Config{Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return completedRun("ok", 0), nil
	})})

	rejected := []struct{ name, text string }{
		{"whitespace only", " \t\n "},
		{"empty", ""},
		{"4001 runes", strings.Repeat("é", maxTextRunes+1)},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			conn, _ := env.mustConnect()
			sendText(t, conn, tc.text)
			f := readFrame(t, conn)
			if f.Type != frameResult || f.str("status") != "rejected" || f.str("error_code") != "invalid_text" {
				t.Fatalf("got %s", f.raw)
			}
			// State unchanged: the next frame of a valid text must be REASONING,
			// with no stray REASONING/READY frame from the rejected one before it.
			// (A read timeout is sticky in gorilla, so no expectNoFrame here.)
			sendText(t, conn, "fine")
			if r := readRun(t, conn); r[0].state() != StateReasoning {
				t.Fatalf("run after rejection: %+v", r)
			}
		})
	}

	t.Run("exactly 4000 runes accepted", func(t *testing.T) {
		conn, _ := env.mustConnect()
		sendText(t, conn, strings.Repeat("é", maxTextRunes))
		r := readRun(t, conn)
		if r[len(r)-2].str("status") != "completed" {
			t.Fatalf("frames: %+v", r)
		}
	})

	t.Run("oversize frame closes 1009", func(t *testing.T) {
		before := func() int { mu.Lock(); defer mu.Unlock(); return calls }()
		conn, _ := env.mustConnect()
		big := `{"type":"user.text","payload":{"text":"` + strings.Repeat("a", 20000) + `"}}`
		if err := conn.WriteMessage(websocket.TextMessage, []byte(big)); err != nil {
			t.Fatalf("write: %v", err)
		}
		_, err := readFrameTimeout(t, conn, 5*time.Second)
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.CloseMessageTooBig {
			t.Fatalf("err = %v, want close 1009", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if calls != before {
			t.Fatalf("oversize frame started a run")
		}
	})
}

func TestPresenceChannel_UnknownTypeClosed(t *testing.T) { // [F1209-30]
	var mu sync.Mutex
	var calls int
	env := newEnv(t, Config{Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return completedRun("ok", 0), nil
	})})
	cases := []struct{ name, msg string }{
		{"unknown type", `{"type":"nope","payload":{"text":"x"}}`},
		{"malformed json", `{not json`},
		{"missing type", `{"payload":{"text":"x"}}`},
		{"bad payload", `{"type":"user.text","payload":"str"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, _ := env.mustConnect()
			if err := conn.WriteMessage(websocket.TextMessage, []byte(tc.msg)); err != nil {
				t.Fatalf("write: %v", err)
			}
			_, err := readFrameTimeout(t, conn, 5*time.Second)
			var ce *websocket.CloseError
			if !errors.As(err, &ce) || ce.Code != websocket.ClosePolicyViolation {
				t.Fatalf("err = %v, want close 1008", err)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Fatalf("starter called %d times for invalid frames", calls)
	}
}

func TestPresenceChannel_RunFailureSanitized(t *testing.T) { // [F1209-31]
	tests := []struct {
		name     string
		run      runtime.Run
		err      error
		wantCode string
		wantStat string
	}{
		{
			"model error code",
			runtime.Run{ID: uuid.New(), Status: runtime.StatusFailed, ErrorCode: "model_error"},
			errors.New("provider said sk-SECRET"), "model_error", "failed",
		},
		{"empty run with error", runtime.Run{}, errors.New("boom sk-SECRET"), "runtime_error", "failed"},
		{"failed without code", runtime.Run{Status: runtime.StatusFailed}, nil, "runtime_error", "failed"},
		{
			"free text as code is dropped",
			runtime.Run{Status: runtime.StatusFailed, ErrorCode: "Bad key sk-SECRET!"},
			nil, "runtime_error", "failed",
		},
		{
			"cancelled",
			runtime.Run{Status: runtime.StatusCancelled, ErrorCode: "cancelled", FinalOutput: "partial"},
			nil, "cancelled", "cancelled",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t, Config{Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
				return tc.run, tc.err
			})})
			conn, _ := env.mustConnect()
			sendText(t, conn, "hi")
			frames := readRun(t, conn)
			for _, f := range frames {
				if strings.Contains(f.raw, "sk-SECRET") {
					t.Fatalf("frame leaks secret: %s", f.raw)
				}
			}
			res := frames[len(frames)-2]
			if res.Type != frameResult || res.str("status") != tc.wantStat || res.str("error_code") != tc.wantCode || res.str("text") != "" {
				t.Fatalf("result = %s", res.raw)
			}
			if last := frames[len(frames)-1]; last.state() != StateReady {
				t.Fatalf("final state = %s, want READY", last.raw)
			}
		})
	}
}

func TestPresenceChannel_NilStarter_ReportsUnavailable(t *testing.T) { // [F1209-31]
	env := newEnv(t, Config{Starter: nil})
	conn, _ := env.mustConnect()
	sendText(t, conn, "hi")
	frames := readRun(t, conn)
	res := frames[len(frames)-2]
	if res.Type != frameResult || res.str("status") != "failed" || res.str("error_code") != "runtime_unavailable" {
		t.Fatalf("result = %s", res.raw)
	}
	if frames[len(frames)-1].state() != StateReady {
		t.Fatalf("final = %s", frames[len(frames)-1].raw)
	}
}

func TestPresenceChannel_SessionCapReturns429(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{MaxSessions: 2})
	for i := 0; i < 2; i++ {
		if code, _ := env.createSession(apiKeyHeader()); code != http.StatusCreated {
			t.Fatalf("create %d: %d", i, code)
		}
	}
	if code, id := env.createSession(apiKeyHeader()); code != http.StatusTooManyRequests || id != "" {
		t.Fatalf("third create: %d %q, want 429", code, id)
	}
}

func TestPresenceChannel_UnconnectedSessionReaped(t *testing.T) { // [F1209-30]
	env := newEnv(t, Config{ReapAfter: 200 * time.Millisecond, MaxSessions: 2})
	idle := env.mustCreate()
	conn, _ := env.mustConnect() // second slot; cap is now full

	// Poll the cap (not the idle id: dialing it would connect it). A 201 means
	// the idle session's slot was reaped.
	deadline := time.Now().Add(3 * time.Second)
	for {
		code, _ := env.createSession(apiKeyHeader())
		if code == http.StatusCreated {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("unconnected session never reaped (last create status %d)", code)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, status := env.dial(idle, apiKeyHeader()); status != http.StatusNotFound {
		t.Fatalf("reaped session dial = %d, want 404", status)
	}
	// the connected session survived the reaper and still answers.
	sendText(t, conn, "still here")
	frames := readRun(t, conn)
	if frames[len(frames)-2].Type != frameResult {
		t.Fatalf("connected session broken after reap: %+v", frames)
	}
}

// readClose reads until the peer closes and returns the close frame.
func readClose(t *testing.T, conn *websocket.Conn, within time.Duration) *websocket.CloseError {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	for {
		_, data, err := conn.ReadMessage()
		if err == nil {
			t.Logf("frame before close: %s", data)
			continue
		}
		var ce *websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatalf("socket not closed within %v: %v", within, err)
		}
		return ce
	}
}

func countingStarter(n *atomic.Int32) starterFunc {
	return func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
		n.Add(1)
		return completedRun("x", 0), nil
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// [SE229-02] [F1224-258] The socket must not outlive the credential that opened
// it: with MaxConnAge at an hour, a credential that expires in 300ms still
// closes the socket with 1008, and one that has already expired is refused at
// the handshake.
func TestPresenceChannel_ClosesWhenCredentialExpires(t *testing.T) {
	expires := time.Now().Add(300 * time.Millisecond)
	cred := &fakeCredential{verify: func(int) (bool, error) { return time.Now().Before(expires), nil }}
	env := newEnv(t, Config{PingInterval: 50 * time.Millisecond, MaxConnAge: time.Hour, Credential: cred.source})
	conn, _ := env.mustConnect()
	if ce := readClose(t, conn, 2*time.Second); ce.Code != websocket.ClosePolicyViolation {
		t.Fatalf("close = %d %q, want 1008", ce.Code, ce.Text)
	}

	h := apiKeyHeader()
	h.Set("Origin", testOrigin)
	if conn, status := env.dial(env.mustCreate(), h); conn != nil || status != http.StatusUnauthorized {
		t.Fatalf("expired credential: conn=%v status=%d, want refused with 401", conn != nil, status)
	}
}

// [F1224-258] A session revoked while the socket is open is closed by the next
// ping, with no message from the client.
func TestControlChannel_RevokedSessionClosesOnPing(t *testing.T) {
	var revoked atomic.Bool
	cred := &fakeCredential{verify: func(int) (bool, error) { return !revoked.Load(), nil }}
	env := newEnv(t, Config{PingInterval: 50 * time.Millisecond, Credential: cred.source})
	conn, _ := env.mustConnect()
	revoked.Store(true)
	ce := readClose(t, conn, 2*time.Second)
	if ce.Code != websocket.ClosePolicyViolation || ce.Text != "session revoked" {
		t.Fatalf("close = %d %q, want 1008 session revoked", ce.Code, ce.Text)
	}
}

// [F1224-259] A revoked session cannot start another run, and a connection that
// only answers pings never counts as use.
func TestControlChannel_VerifyBeforeTextAndIdleDoesNotTouch(t *testing.T) {
	t.Run("revoked: no run starts", func(t *testing.T) {
		var revoked atomic.Bool
		var runs atomic.Int32
		cred := &fakeCredential{verify: func(int) (bool, error) { return !revoked.Load(), nil }}
		env := newEnv(t, Config{Starter: countingStarter(&runs), PingInterval: time.Hour, Credential: cred.source})
		conn, _ := env.mustConnect()
		revoked.Store(true)
		sendText(t, conn, "hello")
		ce := readClose(t, conn, 2*time.Second)
		if ce.Code != websocket.ClosePolicyViolation || ce.Text != "session revoked" || runs.Load() != 0 {
			t.Fatalf("close = %d %q, runs = %d", ce.Code, ce.Text, runs.Load())
		}
		if n := cred.touched(); n != 0 {
			t.Fatalf("touches = %d, want 0", n)
		}
	})
	t.Run("idle: pings verify but never touch", func(t *testing.T) {
		cred := &fakeCredential{}
		env := newEnv(t, Config{PingInterval: 20 * time.Millisecond, Credential: cred.source})
		env.mustConnect()
		waitFor(t, "3 ping periods", func() bool { return cred.verified() >= 4 })
		if n := cred.touched(); n != 0 {
			t.Fatalf("touches = %d, want 0", n)
		}
	})
}

// [F1224-265] When the session cannot be checked nothing is let through.
func TestControlChannel_StoreErrorsFailClosed(t *testing.T) {
	down := errors.New("database down")

	t.Run("a: verify fails before a message", func(t *testing.T) {
		var runs atomic.Int32
		cred := &fakeCredential{verify: func(n int) (bool, error) {
			if n > 1 {
				return false, down
			}
			return true, nil
		}}
		env := newEnv(t, Config{Starter: countingStarter(&runs), PingInterval: time.Hour, Credential: cred.source})
		conn, _ := env.mustConnect()
		sendText(t, conn, "hello")
		ce := readClose(t, conn, 2*time.Second)
		if ce.Code != websocket.CloseInternalServerErr || ce.Text != "session check failed" || runs.Load() != 0 {
			t.Fatalf("close = %d %q, runs = %d", ce.Code, ce.Text, runs.Load())
		}
	})

	// The first call is the handshake; later ones are keepalive checks.
	for name, failing := range map[string][]int{
		"b: one failed ping check keeps the socket":      {2},
		"b: failures that are not consecutive are reset": {2, 4, 6},
	} {
		t.Run(name, func(t *testing.T) {
			var runs atomic.Int32
			cred := &fakeCredential{verify: func(n int) (bool, error) {
				if slices.Contains(failing, n) {
					return false, down
				}
				return true, nil
			}}
			env := newEnv(t, Config{Starter: countingStarter(&runs), PingInterval: 20 * time.Millisecond, Credential: cred.source})
			conn, _ := env.mustConnect()
			waitFor(t, "8 checks", func() bool { return cred.verified() >= 8 })
			sendText(t, conn, "still here")
			readRun(t, conn)
			if runs.Load() != 1 {
				t.Fatalf("runs = %d, want 1", runs.Load())
			}
		})
	}

	t.Run("b: two consecutive failed ping checks close 1011", func(t *testing.T) {
		cred := &fakeCredential{verify: func(n int) (bool, error) {
			if n > 1 {
				return false, down
			}
			return true, nil
		}}
		env := newEnv(t, Config{PingInterval: 20 * time.Millisecond, Credential: cred.source})
		conn, _ := env.mustConnect()
		ce := readClose(t, conn, 2*time.Second)
		if ce.Code != websocket.CloseInternalServerErr || ce.Text != "session check failed" {
			t.Fatalf("close = %d %q", ce.Code, ce.Text)
		}
		if n := cred.verified(); n != 3 {
			t.Fatalf("checks = %d, want the handshake and exactly 2 pings", n)
		}
	})

	t.Run("c: handshake answers 503 or 401", handshakeAnswersStoreErrors)
	t.Run("d,e: only an admitted message counts as use", onlyAdmittedMessagesTouch)
}

func handshakeAnswersStoreErrors(t *testing.T) {
	down := errors.New("database down")
	for name, tc := range map[string]struct {
		source func(*http.Request) (Credential, error)
		want   int
	}{
		"source error": {func(*http.Request) (Credential, error) { return nil, down }, http.StatusServiceUnavailable},
		"verify error": {
			(&fakeCredential{verify: func(int) (bool, error) { return false, down }}).source,
			http.StatusServiceUnavailable,
		},
		"no live row": {
			(&fakeCredential{verify: func(int) (bool, error) { return false, nil }}).source,
			http.StatusUnauthorized,
		},
	} {
		env := newEnv(t, Config{Credential: tc.source})
		h := apiKeyHeader()
		h.Set("Origin", testOrigin)
		id := env.mustCreate()
		if conn, status := env.dial(id, h); conn != nil || status != tc.want {
			t.Errorf("%s: conn=%v status=%d, want %d", name, conn != nil, status, tc.want)
		}
	}
}

func onlyAdmittedMessagesTouch(t *testing.T) {
	release := make(chan struct{})
	cred := &fakeCredential{}
	env := newEnv(t, Config{
		Starter: starterFunc(func(context.Context, uuid.UUID, string, []runtime.ChatMessage) (runtime.Run, error) {
			<-release
			return completedRun("x", 0), nil
		}),
		PingInterval: time.Hour,
		Credential:   cred.source,
	})
	conn, _ := env.mustConnect()
	refused := func(text, code string) {
		t.Helper()
		sendText(t, conn, text)
		if f := readFrame(t, conn); f.Type != frameResult || f.str("error_code") != code {
			t.Fatalf("frame = %s %v, want %s", f.Type, f.Payload, code)
		}
	}
	refused("   ", errCodeInvalidText)
	refused(strings.Repeat("a", maxTextRunes+1), errCodeInvalidText)
	if n := cred.touched(); n != 0 {
		t.Fatalf("touches after refused messages = %d", n)
	}
	sendText(t, conn, "first")
	if f := readFrame(t, conn); f.state() != StateReasoning {
		t.Fatalf("frame = %s %v", f.Type, f.Payload)
	}
	refused("second", errCodeBusy)
	// The read loop is sequential: the busy reply follows first's Touch.
	if n := cred.touched(); n != 1 {
		t.Fatalf("touches = %d, want 1", n)
	}
	close(release)
	readRun(t, conn)
	refused("", errCodeInvalidText)
	if n := cred.touched(); n != 1 {
		t.Fatalf("touches = %d, want 1", n)
	}
}

// [F1224-352] answer.retry and answer.select pass the same credential check as
// user.text, and a refused retry does not count as use.
func TestPresenceChannel_RetryAndSelectRequireVerify(t *testing.T) {
	for _, typ := range []string{frameAnswerRetry, frameAnswerSelect} {
		t.Run(typ+" after revocation", func(t *testing.T) {
			var revoked atomic.Bool
			var strong atomic.Int32
			cred := &fakeCredential{verify: func(int) (bool, error) { return !revoked.Load(), nil }}
			env := newEnv(t, Config{
				Starter: &recorder{fn: echoAnswers}, Retry: countingStarter(&strong),
				PingInterval: time.Hour, Credential: cred.source,
			})
			conn, sid := env.mustConnect()
			turnID := ask(t, conn, "q1").str("turn_id")
			retryTurn(t, conn, turnID)
			s, ok := env.hub.reg.get(uuid.MustParse(sid))
			if !ok {
				t.Fatal("session gone")
			}
			selected := func() int {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.history[0].selected
			}
			other := ask(t, conn, "q2").str("turn_id")
			calls := strong.Load()

			revoked.Store(true)
			if typ == frameAnswerRetry {
				sendRetry(t, conn, other)
			} else {
				sendSelect(t, conn, turnID, 1)
			}
			ce := readClose(t, conn, 2*time.Second)
			if ce.Code != websocket.ClosePolicyViolation || ce.Text != reasonRevoked {
				t.Fatalf("close = %d %q", ce.Code, ce.Text)
			}
			if strong.Load() != calls || selected() != 2 {
				t.Fatalf("strong calls %d -> %d, selected = %d: acted after revocation",
					calls, strong.Load(), selected())
			}
		})
	}
	t.Run("a refused retry does not touch", func(t *testing.T) {
		var strong atomic.Int32
		cred := &fakeCredential{}
		env := newEnv(t, Config{Retry: countingStarter(&strong), PingInterval: time.Hour, Credential: cred.source})
		conn, _ := env.mustConnect()
		refused(t, conn, uuid.NewString(), errCodeReanswerUnavailable)
		sendText(t, conn, "")
		readFrame(t, conn) // by now the retry has been dispatched in full
		if n := cred.touched(); n != 0 || strong.Load() != 0 {
			t.Fatalf("touches = %d, strong = %d, want 0", n, strong.Load())
		}
	})
}

// fakeClock is the clock of a message budget under test.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// useMessageLimit puts the production budget, on a clock that only the test
// moves, in place of the unlimited one of newEnv. Call it before connecting.
func useMessageLimit(env *testEnv) *fakeClock {
	clock := &fakeClock{t: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	env.hub.routes.limit = newMessageLimit(clock.now)
	return clock
}

// wantLimited sends text and reads the single frame that refuses it for being
// over the budget.
func wantLimited(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	sendText(t, conn, text)
	f := readFrame(t, conn)
	if f.Type != frameResult {
		t.Fatalf("frame = %s, want the rejection", f.raw)
	}
	wantResult(t, f, map[string]any{
		"status": statusRejected, "error_code": "rate_limited", "text": "", "turn_id": "", "retry": false,
	})
}

// wantAnswered sends text and requires a completed run.
func wantAnswered(t *testing.T, conn *websocket.Conn, text string) rframe {
	t.Helper()
	f := ask(t, conn, text)
	if f.str("status") != string(runtime.StatusCompleted) {
		t.Fatalf("%q = %s, want completed", text, f.raw)
	}
	return f
}

// [F1224-660] All sessions share one budget of 12 messages a minute, 6 at
// once, re-answers included; a refused message reaches no model and no history.
func TestPresenceChannel_RateLimitedMessageRejected(t *testing.T) {
	setup := func(t *testing.T) (normal, strong *recorder, env *testEnv, clock *fakeClock) {
		t.Helper()
		normal, strong = &recorder{fn: echoAnswers}, &recorder{fn: echoAnswers}
		env = newEnv(t, Config{Starter: normal, Retry: strong})
		return normal, strong, env, useMessageLimit(env)
	}

	t.Run("shared by sessions, refills one every 5s", func(t *testing.T) {
		normal, strong, env, clock := setup(t)
		one, _ := env.mustConnect()
		two, _ := env.mustConnect()
		var turnOfTwo string
		for i := range 3 {
			wantAnswered(t, one, fmt.Sprintf("one-%d", i))
			turnOfTwo = wantAnswered(t, two, fmt.Sprintf("two-%d", i)).str("turn_id")
		}
		wantLimited(t, one, "over the budget")
		// The next frame is the answer to this one: no state frame came with the refusal.
		sendText(t, one, " ")
		wantResult(t, readFrame(t, one), map[string]any{"error_code": errCodeInvalidText})
		sendRetry(t, two, turnOfTwo)
		wantResult(t, readFrame(t, two), map[string]any{
			"status": statusRejected, "error_code": "rate_limited", "turn_id": turnOfTwo, "retry": true,
		})
		if n, s := normal.calls(), strong.calls(); n != 6 || s != 0 {
			t.Fatalf("calls = %d and %d, want 6 and 0", n, s)
		}

		clock.advance(4999 * time.Millisecond)
		wantLimited(t, one, "over the budget")
		clock.advance(time.Millisecond)
		wantAnswered(t, one, "over the budget")
		for _, m := range normal.history(7) {
			if m.Content == "over the budget" {
				t.Fatalf("history holds the refused message: %+v", normal.history(7))
			}
		}
		wantLimited(t, one, "again")
	})

	t.Run("saves up no more than 6", func(t *testing.T) {
		normal, _, env, clock := setup(t)
		conn, _ := env.mustConnect()
		clock.advance(time.Hour)
		send := func() {
			sendText(t, conn, "q")
			f := readFrame(t, conn)
			if f.Type == frameResult {
				wantResult(t, f, map[string]any{"error_code": "rate_limited"})
				return
			}
			readRun(t, conn)
		}
		for range 10 {
			send()
		}
		for range 60 {
			clock.advance(time.Second)
			send()
		}
		if n := normal.calls(); n != 18 {
			t.Fatalf("answered = %d, want 18", n)
		}
	})

	t.Run("a re-answer counts", func(t *testing.T) {
		_, _, env, _ := setup(t)
		conn, _ := env.mustConnect()
		var turn string
		for range 5 {
			turn = wantAnswered(t, conn, "q").str("turn_id")
		}
		wantResult(t, retryTurn(t, conn, turn), map[string]any{"status": string(runtime.StatusCompleted)})
		wantLimited(t, conn, "q")
	})

	t.Run("what is refused earlier costs nothing", refusedEarlierCostsNothing)
}

func refusedEarlierCostsNothing(t *testing.T) {
	release := make(chan struct{})
	normal := &recorder{fn: func(n int, hist []runtime.ChatMessage) (runtime.Run, error) {
		if n == 1 {
			<-release
		}
		return echoAnswers(n, hist)
	}}
	env := newEnv(t, Config{Starter: normal, Retry: &recorder{fn: echoAnswers}})
	useMessageLimit(env)
	conn, _ := env.mustConnect()
	for range 10 {
		sendText(t, conn, "  ")
		wantResult(t, readFrame(t, conn), map[string]any{"error_code": errCodeInvalidText})
		refused(t, conn, uuid.NewString(), errCodeReanswerUnavailable)
	}
	sendText(t, conn, "slow")
	if f := readFrame(t, conn); f.state() != StateReasoning {
		t.Fatalf("frame = %s", f.raw)
	}
	for range 10 {
		sendText(t, conn, "meanwhile")
		wantResult(t, readFrame(t, conn), map[string]any{"error_code": errCodeBusy})
	}
	close(release)
	readRun(t, conn)
	for range 5 {
		wantAnswered(t, conn, "q")
	}
	wantLimited(t, conn, "q")
}

// [F1224-660] A message over the budget is not use of the credential.
func TestPresenceChannel_RateLimitedIsNotUse(t *testing.T) {
	cred := &fakeCredential{}
	env := newEnv(t, Config{Starter: &recorder{fn: echoAnswers}, PingInterval: time.Hour, Credential: cred.source})
	useMessageLimit(env)
	conn, _ := env.mustConnect()
	for range 6 {
		wantAnswered(t, conn, "q")
	}
	wantLimited(t, conn, "q")
	wantLimited(t, conn, "q")
	sendText(t, conn, "")
	readFrame(t, conn) // by now the two before it were dispatched in full
	if n := cred.touched(); n != 6 {
		t.Fatalf("touches = %d, want 6", n)
	}
}

// blockedHandshake is a credential whose first check waits until release is
// called and then answers valid.
func blockedHandshake(t *testing.T, valid bool) (cred *fakeCredential, entered <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(out) })
	cred = &fakeCredential{verify: func(n int) (bool, error) {
		if n > 1 {
			return true, nil
		}
		close(in)
		<-out
		return valid, nil
	}}
	return cred, in, release
}

// dialInBackground starts a handshake that is going to block.
func dialInBackground(env *testEnv, id string) <-chan *websocket.Conn {
	url := "ws" + strings.TrimPrefix(env.srv.URL, "http") + "/api/presence/sessions/" + id + "/control"
	h := apiKeyHeader()
	h.Set("Origin", testOrigin)
	done := make(chan *websocket.Conn, 1)
	go func() {
		conn, resp, err := websocket.DefaultDialer.Dial(url, h)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			conn = nil
		}
		done <- conn
	}()
	return done
}

// [F1224-664] A session that is in its handshake when its reaper fires is
// looked at again later: it keeps its slot until the handshake ends, and gives
// it back if the handshake fails.
func TestPresenceChannel_HandshakeAcrossReapIsReapedLater(t *testing.T) {
	const reapAfter = 200 * time.Millisecond
	setup := func(t *testing.T, valid bool) (*testEnv, <-chan *websocket.Conn, func()) {
		t.Helper()
		cred, entered, release := blockedHandshake(t, valid)
		env := newEnv(t, Config{
			ReapAfter: reapAfter, MaxSessions: 1, PingInterval: time.Hour, Credential: cred.source,
			Starter: &recorder{fn: echoAnswers},
		})
		// Without it a failed assertion would leave srv.Close waiting forever.
		t.Cleanup(release)
		done := dialInBackground(env, env.mustCreate())
		<-entered
		time.Sleep(2 * reapAfter) // past the first reaper
		if code, _ := env.createSession(apiKeyHeader()); code != http.StatusTooManyRequests {
			t.Fatalf("create during the handshake = %d, want 429", code)
		}
		return env, done, release
	}

	t.Run("refused: the slot comes back", func(t *testing.T) {
		env, done, release := setup(t, false)
		release()
		if conn := <-done; conn != nil {
			t.Fatal("the handshake was accepted")
		}
		waitFor(t, "the slot", func() bool {
			code, _ := env.createSession(apiKeyHeader())
			return code == http.StatusCreated
		})
	})

	t.Run("accepted: the session stays", func(t *testing.T) {
		_, done, release := setup(t, true)
		release()
		conn := <-done
		if conn == nil {
			t.Fatal("the handshake was refused")
		}
		t.Cleanup(func() { _ = conn.Close() })
		readFrame(t, conn) // READY
		time.Sleep(3 * reapAfter)
		wantAnswered(t, conn, "still here")
	})
}

// [F1224-665] A refused handshake gives the session back: the same id connects
// afterwards.
func TestPresenceChannel_RefusedHandshakeFreesSession(t *testing.T) {
	for name, tc := range map[string]struct {
		valid  bool
		err    error
		origin string
		want   int
	}{
		"invalid credential": {false, nil, testOrigin, http.StatusUnauthorized},
		"check failed":       {false, errors.New("database down"), testOrigin, http.StatusServiceUnavailable},
		"foreign origin":     {true, nil, "http://evil.example", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			cred := &fakeCredential{verify: func(n int) (bool, error) {
				if n == 1 {
					return tc.valid, tc.err
				}
				return true, nil
			}}
			env := newEnv(t, Config{PingInterval: time.Hour, Credential: cred.source})
			id := env.mustCreate()
			h := apiKeyHeader()
			h.Set("Origin", tc.origin)
			if conn, status := env.dial(id, h); conn != nil || status != tc.want {
				t.Fatalf("first dial: conn=%v status=%d, want %d", conn != nil, status, tc.want)
			}
			h.Set("Origin", testOrigin)
			conn, status := env.dial(id, h)
			if conn == nil {
				t.Fatalf("second dial = %d, want connected", status)
			}
			readFrame(t, conn)
		})
	}
}

// [F1224-666] A socket is closed once it is MaxConnAge old, and its slot comes
// back.
func TestPresenceChannel_MaxConnAgeCloses(t *testing.T) {
	const age = 200 * time.Millisecond
	env := newEnv(t, Config{MaxConnAge: age, PingInterval: time.Hour, MaxSessions: 1})
	start := time.Now()
	conn, _ := env.mustConnect()
	ce := readClose(t, conn, 3*time.Second)
	if ce.Code != websocket.ClosePolicyViolation || ce.Text != "session expired" {
		t.Fatalf("close = %d %q, want 1008 session expired", ce.Code, ce.Text)
	}
	if d := time.Since(start); d < age {
		t.Fatalf("closed after %v, want not before %v", d, age)
	}
	waitFor(t, "the slot", func() bool {
		code, _ := env.createSession(apiKeyHeader())
		return code == http.StatusCreated
	})
}
