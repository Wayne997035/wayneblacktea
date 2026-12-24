package discordbot

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/gorilla/websocket"
)

// lockGateway is a local stand-in for Discord's gateway: GET /gateway returns
// the websocket URL, and the websocket side sends Hello, reads identify and
// then runs afterIdentify. Nothing in these tests reaches Discord.
type lockGateway struct {
	srv        *httptest.Server
	identified chan struct{}
	closeFrame chan int

	mu    sync.Mutex
	conns []*websocket.Conn
}

// newLockGateway points discordgo.EndpointGateway at a local server. Callers
// must not run in parallel: the endpoint is a package variable.
func newLockGateway(t *testing.T, afterIdentify func(*websocket.Conn) error) *lockGateway {
	t.Helper()
	g := &lockGateway{identified: make(chan struct{}, 1), closeFrame: make(chan int, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/gateway", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"url":"ws` + strings.TrimPrefix(g.srv.URL, "http") + `/ws"}`))
	})
	mux.HandleFunc("/ws/", func(w http.ResponseWriter, r *http.Request) {
		g.serveWS(t, w, r, afterIdentify)
	})
	g.srv = httptest.NewServer(mux)

	prev := discordgo.EndpointGateway
	discordgo.EndpointGateway = g.srv.URL + "/gateway"
	t.Cleanup(func() {
		g.hangUp()
		g.srv.Close()
		discordgo.EndpointGateway = prev
	})
	return g
}

func (g *lockGateway) serveWS(t *testing.T, w http.ResponseWriter, r *http.Request, afterIdentify func(*websocket.Conn) error) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		t.Errorf("upgrade: %v", err)
		return
	}
	g.mu.Lock()
	g.conns = append(g.conns, conn)
	g.mu.Unlock()

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"op":10,"d":{"heartbeat_interval":45000}}`)); err != nil {
		return
	}
	if _, _, err := conn.ReadMessage(); err != nil { // identify
		return
	}
	g.identified <- struct{}{}
	if afterIdentify != nil {
		if err := afterIdentify(conn); err != nil {
			return
		}
	}
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if ce, ok := err.(*websocket.CloseError); ok {
				select {
				case g.closeFrame <- ce.Code:
				default:
				}
			}
			return
		}
	}
}

// hangUp drops every websocket so a blocked Open() returns.
func (g *lockGateway) hangUp() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		_ = c.Close()
	}
}

// newLockBot builds a real Bot that allows the user "self" and never
// reconnects, so a finished test leaves nothing dialling the gateway.
func newLockBot(t *testing.T) *Bot {
	t.Helper()
	b, err := New("test-token", "http://127.0.0.1:0", "key", "", "self", nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b.session.ShouldReconnectOnError = false
	return b
}

// TestBotStop_ReturnsWhileOpenHoldsSessionLock: Open() holds the session lock
// while it waits for READY; Stop() must still return, after its own timeout.
func TestBotStop_ReturnsWhileOpenHoldsSessionLock(t *testing.T) {
	// [F1224-195]
	g := newLockGateway(t, nil)
	b := newLockBot(t)

	started := make(chan struct{})
	go func() {
		defer close(started)
		_ = b.Start()
	}()
	// Runs before the gateway cleanup: release Open and wait for Start.
	t.Cleanup(func() {
		g.hangUp()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Error("Start did not return after the gateway hung up")
		}
	})

	select {
	case <-g.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway never received identify")
	}

	begin := time.Now()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		b.Stop()
	}()
	select {
	case <-stopped:
	case <-time.After(8 * time.Second):
		t.Fatal("Stop did not return within 8s while Open holds the session lock")
	}
	if elapsed := time.Since(begin); elapsed < 4*time.Second || elapsed > 7*time.Second {
		t.Errorf("Stop took %s, want between 4s and 7s", elapsed)
	}
}

// countingTransport counts requests and never touches the network.
type countingTransport struct{ n atomic.Int64 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, http.ErrHandlerTimeout
}

// TestOnMessage_SelfIDRead runs READY state writes against onMessage's read of
// the bot's own ID. Meaningful under -race only.
func TestOnMessage_SelfIDRead(t *testing.T) {
	// [F1224-196]
	b := newLockBot(t)
	s := b.session
	sent := &countingTransport{}
	s.Client = &http.Client{Transport: sent}
	b.httpClient = &http.Client{Transport: sent}

	ready := func() {
		if err := s.State.OnInterface(s, &discordgo.Ready{User: &discordgo.User{ID: "self"}}); err != nil {
			t.Errorf("OnInterface: %v", err)
		}
	}
	ready()

	msg := &discordgo.MessageCreate{Message: &discordgo.Message{
		Author: &discordgo.User{ID: "self"}, Content: "!recent", ChannelID: "c",
	}}
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			ready()
		}()
		go func() {
			defer wg.Done()
			b.onMessage(s, msg)
		}()
	}
	wg.Wait()

	if got := sent.n.Load(); got != 0 {
		t.Errorf("own message produced %d outgoing requests, want 0", got)
	}
}

// TestBotStop_TwiceDoesNotPanic stops a bot that never opened a connection.
func TestBotStop_TwiceDoesNotPanic(t *testing.T) {
	// [F1224-195]
	b := newLockBot(t)
	b.Stop()
	b.Stop()
}

// TestBotStop_WaitsForCloseWhenConnected: on a healthy connection Stop returns
// only after session.Close() (which sleeps 1s after its close frame) is done,
// and without sitting out its own timeout.
func TestBotStop_WaitsForCloseWhenConnected(t *testing.T) {
	// [F1224-195]
	g := newLockGateway(t, func(c *websocket.Conn) error {
		return c.WriteMessage(websocket.TextMessage,
			[]byte(`{"op":0,"t":"READY","s":1,"d":{"v":9,"session_id":"s","user":{"id":"self"}}}`))
	})
	b := newLockBot(t)
	// Open, not Start: Start would register slash commands over REST.
	if err := b.session.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}

	begin := time.Now()
	b.Stop()
	elapsed := time.Since(begin)

	if elapsed < 900*time.Millisecond {
		t.Errorf("Stop returned after %s, before Close finished", elapsed)
	}
	if elapsed >= 4*time.Second {
		t.Errorf("Stop took %s, want under 4s on a healthy connection", elapsed)
	}
	select {
	case code := <-g.closeFrame:
		if code != websocket.CloseNormalClosure {
			t.Errorf("close code %d, want %d", code, websocket.CloseNormalClosure)
		}
	case <-time.After(3 * time.Second):
		t.Error("gateway never received a close frame")
	}
}

// onlyHost forwards requests for one host and refuses every other one, so a
// regression cannot reach the real Discord API.
type onlyHost string

func (h onlyHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != string(h) {
		return nil, http.ErrHandlerTimeout
	}
	return http.DefaultTransport.RoundTrip(r)
}

// TestStart_NoReadyReturnsStateUnavailable: Open() succeeds on a frame that is
// not READY, so the bot's own ID is unknown and Start reports it.
func TestStart_NoReadyReturnsStateUnavailable(t *testing.T) {
	// [F1224-196]
	g := newLockGateway(t, func(c *websocket.Conn) error {
		// op 1 (heartbeat request). Never op 11: handling it inside Open
		// takes the lock Open already holds.
		return c.WriteMessage(websocket.TextMessage, []byte(`{"op":1}`))
	})
	b := newLockBot(t)
	b.session.Client = &http.Client{Transport: onlyHost(strings.TrimPrefix(g.srv.URL, "http://"))}
	t.Cleanup(b.Stop)

	if err := b.Start(); !errors.Is(err, ErrSessionStateUnavailable) {
		t.Fatalf("Start = %v, want ErrSessionStateUnavailable", err)
	}
}

// TestSelfUserID_NotReady: no State or no User means no ID, and onMessage
// returns instead of panicking.
func TestSelfUserID_NotReady(t *testing.T) {
	// [F1224-196]
	ready := discordgo.NewState()
	ready.User = &discordgo.User{ID: "self"}
	cases := []struct {
		name   string
		state  *discordgo.State
		wantID string
		wantOK bool
	}{
		{name: "nil State"},
		{name: "nil User", state: discordgo.NewState()},
		{name: "ready", state: ready, wantID: "self", wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &discordgo.Session{State: tc.state}
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panic: %v", r)
				}
			}()
			if id, ok := selfUserID(s); id != tc.wantID || ok != tc.wantOK {
				t.Errorf("selfUserID = %q, %v; want %q, %v", id, ok, tc.wantID, tc.wantOK)
			}
			if !tc.wantOK {
				newLockBot(t).onMessage(s, &discordgo.MessageCreate{Message: &discordgo.Message{
					Author: &discordgo.User{ID: "self"}, Content: "hello",
				}})
			}
		})
	}
}
