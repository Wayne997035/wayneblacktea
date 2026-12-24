package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

func TestNewRunnerStarter_NilRunnerReturnsNilInterface(t *testing.T) { // [F1209-32]
	starter := newRunnerStarter(nil)
	if starter != nil {
		t.Fatalf("newRunnerStarter(nil) = %#v, want an untyped nil interface", starter)
	}
	if got := newRunnerStarter(wbtruntime.NewRunner(nil, wbtruntime.LoopOptions{}, nil)); got == nil {
		t.Fatal("newRunnerStarter(non-nil runner) returned nil")
	}
}

type captureRunner struct {
	got wbtruntime.RunParams
	ret wbtruntime.Run
	err error
}

func (c *captureRunner) Run(_ context.Context, p wbtruntime.RunParams) (wbtruntime.Run, error) {
	c.got = p
	return c.ret, c.err
}

func TestRunnerStarter_PassesParamsAndHistory(t *testing.T) { // [F1209-32]
	sid := uuid.New()
	hist := []wbtruntime.ChatMessage{{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"}}
	wantRun := wbtruntime.Run{ID: uuid.New(), Status: wbtruntime.StatusCompleted, FinalOutput: "out"}
	tests := []struct {
		name    string
		history []wbtruntime.ChatMessage
		err     error
	}{
		{"with history", hist, nil},
		{"empty history", nil, nil},
		{"runner error is returned as is", hist, errors.New("runner failed")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cr := &captureRunner{ret: wantRun, err: tc.err}
			run, err := runnerStarter{run: cr}.Run(context.Background(), sid, "hello", tc.history)
			if !errors.Is(err, tc.err) || run.ID != wantRun.ID {
				t.Fatalf("run=%+v err=%v, want passthrough", run, err)
			}
			p := cr.got
			if p.Trigger != (wbtruntime.Trigger{Type: "user_intent"}) {
				t.Errorf("Trigger = %+v", p.Trigger)
			}
			if p.Principal != (wbtruntime.Principal{Kind: "user", ID: "web"}) {
				t.Errorf("Principal = %+v", p.Principal)
			}
			if p.Budget.MaxTurns != 4 || p.Budget.MaxDuration != 60*time.Second || p.Budget.MaxCostMicroUSD != 0 {
				t.Errorf("Budget = %+v", p.Budget)
			}
			if p.PresenceSessionID == nil || *p.PresenceSessionID != sid {
				t.Errorf("PresenceSessionID = %v, want %v", p.PresenceSessionID, sid)
			}
			if p.Objective != "hello" {
				t.Errorf("Objective = %q", p.Objective)
			}
			if !reflect.DeepEqual(p.History, tc.history) {
				t.Errorf("History = %+v, want %+v", p.History, tc.history)
			}
		})
	}
}

type fakeStarter struct{}

func (fakeStarter) Run(context.Context, uuid.UUID, string, []wbtruntime.ChatMessage) (wbtruntime.Run, error) {
	return wbtruntime.Run{Status: wbtruntime.StatusCompleted}, nil
}

func TestRegisterPresence_RoutesInheritGroupMiddleware(t *testing.T) { // [F1209-32]
	const key = "wiring-key"
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key, nil, "", nil))
	registerPresence(api, fakeStarter{}, "http://a")

	do := func(method, path string, withKey bool) int {
		req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
		if withKey {
			req.Header.Set("X-API-Key", key)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}

	tests := []struct {
		name    string
		method  string
		path    string
		withKey bool
		want    int
	}{
		{"POST without credentials", http.MethodPost, "/api/presence/sessions", false, http.StatusUnauthorized},
		{
			"control without credentials", http.MethodGet,
			"/api/presence/sessions/" + uuid.NewString() + "/control", false, http.StatusUnauthorized,
		},
		{"POST with api key", http.MethodPost, "/api/presence/sessions", true, http.StatusCreated},
		{
			"control unknown session with api key", http.MethodGet,
			"/api/presence/sessions/" + uuid.NewString() + "/control", true, http.StatusNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.method, tc.path, tc.withKey); got != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// [SE229-02] The wiring reads the session cookie's expiry, and ignores it when
// an X-API-Key authorised the request (the middleware prefers the key).
func TestSessionCredentialExpiry(t *testing.T) {
	issued := time.Unix(time.Now().Add(-time.Hour).Unix(), 0)
	cookie := &http.Cookie{Name: apimw.WbtSessionCookie, Value: strconv.FormatInt(issued.Unix(), 10) + ".sig"}

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.AddCookie(cookie)
	if got, ok := sessionCredentialExpiry(r); !ok || !got.Equal(issued.Add(24*time.Hour)) {
		t.Fatalf("cookie request: expiry = %v, %v; want %v, true", got, ok, issued.Add(24*time.Hour))
	}

	r.Header.Set("X-API-Key", "k")
	if _, ok := sessionCredentialExpiry(r); ok {
		t.Fatal("X-API-Key request must report no credential expiry")
	}

	bare := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	if _, ok := sessionCredentialExpiry(bare); ok {
		t.Fatal("request without cookie must report no credential expiry")
	}
}

// [SE229-02] End to end through the real wiring: a session cookie with about
// two seconds of validity left opens the control socket, and the socket is
// closed with 1008 once the cookie expires. Dropping CredentialExpiry from
// registerPresence leaves the socket open for MaxConnAge (24h) and turns
// this red.
func TestRegisterPresence_SocketClosesWithSessionCookie(t *testing.T) {
	const key = "wiring-key"
	const origin = "http://a"
	e := echo.New()
	api := e.Group("/api", apimw.APIKeyMiddleware(key, nil, "", nil))
	registerPresence(api, fakeStarter{}, origin)
	srv := httptest.NewServer(e)
	defer srv.Close()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/presence/sessions", nil)
	req.Header.Set("X-API-Key", key)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var created struct{ ID string }
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create session: %d %s", rec.Code, rec.Body.String())
	}

	ts := strconv.FormatInt(time.Now().Add(-24*time.Hour+2*time.Second).Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(ts))
	h := http.Header{}
	h.Set("Origin", origin)
	h.Set("Cookie", apimw.WbtSessionCookie+"="+ts+"."+hex.EncodeToString(mac.Sum(nil)))
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/presence/sessions/" + created.ID + "/control"
	conn, resp, err := websocket.DefaultDialer.Dial(url, h)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial with a valid cookie: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.ClosePolicyViolation {
			t.Fatalf("socket outlived the session cookie (want close 1008 within 5s): %v", err)
		}
		return
	}
}
