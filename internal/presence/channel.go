package presence

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
)

// Limits of the control channel (spec sprint-talk-c "Limits"). [F1209-30]
const (
	maxFrameBytes = 16384
	maxTextRunes  = 4000

	defaultMaxSessions  = 100
	defaultReapAfter    = 60 * time.Second
	defaultPingInterval = 30 * time.Second
	defaultReadTimeout  = 60 * time.Second

	// defaultMaxConnAge mirrors sessionTokenWindow (internal/auth/authorize.go:18,
	// unexported). It is only an upper bound: the handshake is authorised once,
	// so control() also caps each socket at Config.CredentialExpiry — a cookie
	// session closes when its token expires. [SE229-02]
	defaultMaxConnAge = 24 * time.Hour
)

// Config wires the presence routes. Zero durations and MaxSessions take the
// spec defaults; tests inject shorter values. [F1209-30]
type Config struct {
	// Starter runs one user message. nil is allowed: every user.text then gets
	// runtime.result{failed, runtime_unavailable}.
	Starter RunStarter
	// AllowedOrigins is the comma-separated list used for CORS (same string
	// returned by resolveAllowedOrigins).
	AllowedOrigins string

	MaxSessions  int
	ReapAfter    time.Duration
	PingInterval time.Duration
	ReadTimeout  time.Duration
	MaxConnAge   time.Duration

	// CredentialExpiry reports when the credential that authorised the
	// handshake stops being valid; ok=false means it has no expiry of its own
	// and only MaxConnAge applies. nil = always MaxConnAge. [SE229-02]
	CredentialExpiry func(r *http.Request) (expiresAt time.Time, ok bool)
}

func (c Config) withDefaults() Config {
	if c.MaxSessions <= 0 {
		c.MaxSessions = defaultMaxSessions
	}
	if c.ReapAfter <= 0 {
		c.ReapAfter = defaultReapAfter
	}
	if c.PingInterval <= 0 {
		c.PingInterval = defaultPingInterval
	}
	if c.ReadTimeout <= 0 {
		c.ReadTimeout = defaultReadTimeout
	}
	if c.MaxConnAge <= 0 {
		c.MaxConnAge = defaultMaxConnAge
	}
	return c
}

type handler struct {
	cfg      Config
	reg      *registry
	upgrader websocket.Upgrader
}

// RegisterRoutes mounts the presence endpoints on g, so the group's middleware
// (APIKeyMiddleware) runs on the handshake. [F1209-30]
func RegisterRoutes(g *echo.Group, cfg Config) {
	cfg = cfg.withDefaults()
	allowed := parseOrigins(cfg.AllowedOrigins)
	h := &handler{
		cfg: cfg,
		reg: newRegistry(cfg.MaxSessions, cfg.ReapAfter),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin:     func(r *http.Request) bool { return originAllowed(r, allowed) },
		},
	}
	g.POST("/presence/sessions", h.create)
	g.GET("/presence/sessions/:id/control", h.control)
}

// parseOrigins splits and trims the allow-list exactly like
// internal/middleware/cors.go:27-30, dropping empty entries.
func parseOrigins(s string) []string {
	var out []string
	for _, o := range strings.Split(s, ",") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// originAllowed is the CSWSH defence. An Origin must equal one allow-list entry
// exactly. A missing Origin is accepted only for a request that carried an
// X-API-Key header: internal/auth/authorize.go:47-51 authenticates by header
// alone when one is present, so "middleware passed + header non-empty" means
// the header was valid. Cookie-only auth without Origin is refused. [F1209-30]
func originAllowed(r *http.Request, allowed []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("X-API-Key") != ""
	}
	for _, a := range allowed {
		if origin == a {
			return true
		}
	}
	return false
}

func (h *handler) create(c echo.Context) error {
	s, err := h.reg.create()
	if err != nil {
		return c.JSON(http.StatusTooManyRequests, map[string]string{"error": "too_many_sessions"})
	}
	return c.JSON(http.StatusCreated, map[string]string{"id": s.id.String()})
}

func (h *handler) control(c echo.Context) error {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid_session_id"})
	}
	s, ok := h.reg.get(id)
	if !ok {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "session_not_found"})
	}
	if err := s.reserve(); err != nil {
		if errors.Is(err, errSessionBusy) {
			return c.JSON(http.StatusConflict, map[string]string{"error": "session_already_connected"})
		}
		return c.JSON(http.StatusNotFound, map[string]string{"error": "session_not_found"})
	}
	maxAge, ok := h.connMaxAge(c.Request())
	if !ok {
		s.release()
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "credential_expired"})
	}
	conn, err := h.upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		// gorilla already wrote the HTTP error (e.g. 403 for a refused Origin).
		s.release()
		slog.Warn("presence: upgrade refused", "session", s.id, "err", err)
		return nil
	}
	h.serve(s, conn, maxAge)
	return nil
}

// connMaxAge is how long the socket may live: MaxConnAge, cut down to the
// remaining lifetime of the credential that authorised the handshake. ok=false
// when that credential has already expired. [SE229-02]
func (h *handler) connMaxAge(r *http.Request) (time.Duration, bool) {
	age := h.cfg.MaxConnAge
	if h.cfg.CredentialExpiry == nil {
		return age, true
	}
	exp, has := h.cfg.CredentialExpiry(r)
	if !has {
		return age, true
	}
	left := time.Until(exp)
	if left <= 0 {
		return 0, false
	}
	return min(age, left), true
}

type clientEnvelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type userTextPayload struct {
	Text string `json:"text"`
}

// serve owns one connection until it ends, then tears everything down: the
// session is marked DEGRADED and removed, the run context is cancelled and the
// keepalive and run goroutines are awaited. [F1209-29] [F1209-30]
func (h *handler) serve(s *Session, conn *websocket.Conn, maxAge time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() {
		s.markClosed()
		h.reg.remove(s.id)
		cancel()
		if err := conn.Close(); err != nil {
			slog.Debug("presence: close", "session", s.id, "err", err)
		}
		wg.Wait()
	}()

	conn.SetReadLimit(maxFrameBytes)
	if err := conn.SetReadDeadline(time.Now().Add(h.cfg.ReadTimeout)); err != nil {
		slog.Warn("presence: set read deadline", "session", s.id, "err", err)
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(h.cfg.ReadTimeout))
	})

	s.attach(conn)

	wg.Add(1)
	go func() {
		defer wg.Done()
		h.keepalive(ctx, conn, maxAge)
	}()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage || !h.dispatch(ctx, &wg, s, data) {
			closePolicy(conn, "unsupported")
			return
		}
	}
}

// dispatch handles one client frame. It returns false when the frame must
// close the connection (unknown type or malformed JSON). client seq is ignored.
func (h *handler) dispatch(ctx context.Context, wg *sync.WaitGroup, s *Session, data []byte) bool {
	var env clientEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return false
	}
	if env.Type != "user.text" {
		return false
	}
	var p userTextPayload
	if len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return false
		}
	}
	s.handleText(ctx, wg, h.cfg.Starter, p.Text)
	return true
}

// keepalive pings the client and closes the socket (1008) once maxAge is up.
func (h *handler) keepalive(ctx context.Context, conn *websocket.Conn, maxAge time.Duration) {
	ping := time.NewTicker(h.cfg.PingInterval)
	defer ping.Stop()
	age := time.NewTimer(maxAge)
	defer age.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				closeQuietly(conn)
				return
			}
		case <-age.C:
			closePolicy(conn, "session expired")
			closeQuietly(conn)
			return
		}
	}
}

// closePolicy sends close code 1008 with a short reason.
func closePolicy(conn *websocket.Conn, reason string) {
	msg := websocket.FormatCloseMessage(websocket.ClosePolicyViolation, reason)
	if err := conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(writeTimeout)); err != nil {
		slog.Debug("presence: write close frame", "err", err)
	}
}

func closeQuietly(conn *websocket.Conn) {
	if err := conn.Close(); err != nil {
		slog.Debug("presence: close", "err", err)
	}
}
