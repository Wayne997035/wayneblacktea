package presence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/presence/store"
)

// Limits of the control channel (spec sprint-talk-c "Limits"). [F1209-30]
const (
	maxFrameBytes = 16384
	maxTextRunes  = 4000

	defaultMaxSessions  = 100
	defaultReapAfter    = 60 * time.Second
	defaultPingInterval = 30 * time.Second
	defaultReadTimeout  = 60 * time.Second

	// defaultMaxConnAge is only an upper bound on one socket; the credential is
	// re-checked on every ping and before every message.
	defaultMaxConnAge = 24 * time.Hour

	// credentialTimeout bounds each Verify and Touch, so a stalled database
	// cannot hold the ping loop or the read loop.
	credentialTimeout = 5 * time.Second
	// maxVerifyFailures is how many consecutive keepalive checks may fail
	// before the socket is closed.
	maxVerifyFailures = 2

	reasonRevoked     = "session revoked"
	reasonCheckFailed = "session check failed"
)

// Credential is what authorised one handshake, re-checked while the socket
// lives. [F1224-258] [F1224-259]
type Credential interface {
	// Verify reports whether the credential is still valid. It writes nothing.
	Verify(ctx context.Context) (bool, error)
	// Touch records a use, extending the session.
	Touch(ctx context.Context) error
}

// Config wires the presence routes. Zero durations and MaxSessions take the
// spec defaults; tests inject shorter values. [F1209-30]
type Config struct {
	// Starter runs one user message. nil is allowed: every user.text then gets
	// runtime.result{failed, runtime_unavailable}.
	Starter RunStarter
	// Retry re-answers one turn with the stronger model (answer.retry). nil
	// means there is none: no answer is offered for it and every request is
	// refused. [F1224-352]
	Retry RunStarter
	// Images says a model that reads pictures is wired. false refuses every
	// upload and every message with a picture. A server that already
	// registered the routes hands it over with Hub.SetImages. [F1224-530]
	Images bool
	// ImageTTL is how long an unused picture is kept; zero means 30 minutes.
	// [F1224-532]
	ImageTTL time.Duration
	// AllowedOrigins is the comma-separated list used for CORS (same string
	// returned by resolveAllowedOrigins).
	AllowedOrigins string

	MaxSessions  int
	ReapAfter    time.Duration
	PingInterval time.Duration
	ReadTimeout  time.Duration
	MaxConnAge   time.Duration

	// Store keeps the conversation summaries so a session can be resumed. nil
	// means nothing is read or written. A server that already registered the
	// routes hands it over with Hub.SetRecovery. [F1224-428]
	Store store.Store
	// WorkspaceID scopes every read and write of Store.
	WorkspaceID *uuid.UUID

	// Credential returns the credential of a handshake request. Required:
	// RegisterRoutes panics on nil, there is no "unrestricted" default.
	Credential func(r *http.Request) (Credential, error)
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
	images   *imageStore
	// limit is shared by every session of these routes. [F1224-660]
	limit *messageLimit
}

// RegisterRoutes mounts the presence endpoints on g, so the group's middleware
// (APIKeyMiddleware) runs on the handshake. The returned Hub reaches the
// sessions these routes hold. [F1209-30] [F1224-312]
func RegisterRoutes(g *echo.Group, cfg Config) *Hub {
	if cfg.Credential == nil {
		panic("presence: Config.Credential is required")
	}
	cfg = cfg.withDefaults()
	allowed := apimw.ParseOrigins(cfg.AllowedOrigins)
	h := &handler{
		cfg:    cfg,
		reg:    newRegistry(cfg.MaxSessions, cfg.ReapAfter),
		images: newImageStore(cfg.ImageTTL),
		limit:  newMessageLimit(time.Now),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin:     func(r *http.Request) bool { return originAllowed(r, allowed) },
		},
	}
	g.POST("/presence/sessions", h.create)
	g.GET("/presence/sessions/:id/control", h.control)
	h.registerImageRoutes(g)
	return &Hub{reg: h.reg, routes: h}
}

// originAllowed is the CSWSH defence. An Origin must equal one allow-list entry
// exactly. A missing Origin is accepted only for a request that carried an
// X-API-Key header: APIKeyMiddleware authenticates by header alone when one is
// present, so "middleware passed + header non-empty" means the header was
// valid. Cookie-only auth without Origin is refused. [F1209-30] [F1224-256]
func originAllowed(r *http.Request, allowed []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("X-API-Key") != ""
	}
	return apimw.OriginAllowed(origin, allowed)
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
	cred, valid, err := h.authorize(c.Request())
	if err != nil {
		s.release()
		slog.Warn("presence: handshake credential check failed", "session", s.id, "err", err)
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session_check_failed"})
	}
	if !valid {
		s.release()
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}
	conn, err := h.upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		// gorilla already wrote the HTTP error (e.g. 403 for a refused Origin).
		s.release()
		slog.Warn("presence: upgrade refused", "session", s.id, "err", err)
		return nil
	}
	h.serve(s, conn, cred, parseClientID(c.QueryParam("client_id")))
	return nil
}

// authorize resolves the handshake's credential and checks it once. [F1224-265]
func (h *handler) authorize(r *http.Request) (Credential, bool, error) {
	cred, err := h.cfg.Credential(r)
	if err != nil {
		return nil, false, fmt.Errorf("presence: credential: %w", err)
	}
	valid, err := verify(r.Context(), cred)
	return cred, valid, err
}

func verify(ctx context.Context, cred Credential) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, credentialTimeout)
	defer cancel()
	valid, err := cred.Verify(ctx)
	if err != nil {
		return false, fmt.Errorf("presence: verify credential: %w", err)
	}
	return valid, nil
}

func touch(ctx context.Context, s *Session, cred Credential) {
	ctx, cancel := context.WithTimeout(ctx, credentialTimeout)
	defer cancel()
	if err := cred.Touch(ctx); err != nil {
		slog.Warn("presence: session extend failed", "session", s.id, "err", err)
	}
}

type clientEnvelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type userTextPayload struct {
	Text string `json:"text"`
	// ImageID names an uploaded picture; "" means none. [F1224-533]
	ImageID string `json:"image_id"`
}

// serve owns one connection until it ends, then tears everything down: the
// session is marked DEGRADED, the run context is cancelled, the keepalive and
// run goroutines are awaited and only then is the session removed, so a resume
// cannot read the row before the cancelled run is stored. [F1209-29]
// [F1209-30] [F1224-424]
func (h *handler) serve(s *Session, conn *websocket.Conn, cred Credential, holder uuid.UUID) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() {
		s.markClosed()
		cancel()
		if err := conn.Close(); err != nil {
			slog.Debug("presence: close", "session", s.id, "err", err)
		}
		wg.Wait()
		h.reg.remove(s.id)
	}()

	conn.SetReadLimit(maxFrameBytes)
	if err := conn.SetReadDeadline(time.Now().Add(h.cfg.ReadTimeout)); err != nil {
		slog.Warn("presence: set read deadline", "session", s.id, "err", err)
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(h.cfg.ReadTimeout))
	})

	s.setRetryable(h.cfg.Retry != nil)
	s.attach(conn, holder)

	wg.Add(1)
	go func() {
		defer wg.Done()
		h.keepalive(ctx, s, conn, cred)
	}()

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage {
			closePolicy(conn, "unsupported")
			return
		}
		if code, reason := h.dispatch(ctx, &wg, s, cred, data); code != 0 {
			closeWith(conn, code, reason)
			return
		}
	}
}

// clientAction is what one parsed frame asks for. It reports whether the request
// counts as use of the credential.
type clientAction func(ctx context.Context, wg *sync.WaitGroup) bool

// parseFrame turns a client frame into its action, doing nothing yet. ok is
// false for an unknown type or malformed JSON. [F1224-352]
func (h *handler) parseFrame(s *Session, data []byte) (action clientAction, ok bool) {
	var env clientEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, false
	}
	switch env.Type {
	case frameUserText:
		var p userTextPayload
		if !decodePayload(env.Payload, &p) {
			return nil, false
		}
		return func(ctx context.Context, wg *sync.WaitGroup) bool {
			return s.handleText(ctx, wg, h.cfg.Starter, h.pictures(), h.limit, p.Text, p.ImageID)
		}, true
	case frameAnswerRetry:
		var p answerRetryPayload
		if !decodePayload(env.Payload, &p) {
			return nil, false
		}
		return func(ctx context.Context, wg *sync.WaitGroup) bool {
			return s.handleRetry(ctx, wg, h.cfg.Retry, h.pictures(), h.limit, p.TurnID)
		}, true
	case frameAnswerSelect:
		var p answerSelectPayload
		if !decodePayload(env.Payload, &p) {
			return nil, false
		}
		return func(context.Context, *sync.WaitGroup) bool {
			s.handleSelect(p.TurnID, p.Version)
			return false
		}, true
	case frameNewConversation:
		// The payload is not read: only the sender's own session is discarded.
		return func(context.Context, *sync.WaitGroup) bool {
			s.discard()
			return false
		}, true
	case frameUserInterrupt:
		// The payload is not read: only the sender's own run can be stopped.
		// Like every action it waits for Verify, and it is not use of the
		// credential. [F1224-497] [F1224-503]
		return func(context.Context, *sync.WaitGroup) bool {
			s.interrupt()
			return false
		}, true
	default:
		return nil, false
	}
}

// decodePayload reads the payload of a frame into v; an absent one leaves v
// zero.
func decodePayload(raw json.RawMessage, v any) bool {
	return len(raw) == 0 || json.Unmarshal(raw, v) == nil
}

// dispatch handles one client frame. A non-zero code means the connection must
// close with it: an unknown type or malformed JSON, or a credential that is no
// longer valid or cannot be checked. client seq is ignored. Nothing is acted on
// before Verify, and only an admitted run counts as use.
// [F1224-259] [F1224-265]
func (h *handler) dispatch(
	ctx context.Context, wg *sync.WaitGroup, s *Session, cred Credential, data []byte,
) (code int, reason string) {
	action, ok := h.parseFrame(s, data)
	if !ok {
		return websocket.ClosePolicyViolation, "unsupported"
	}
	valid, err := verify(ctx, cred)
	if err != nil {
		slog.Warn("presence: session check failed", "session", s.id, "err", err)
		return websocket.CloseInternalServerErr, reasonCheckFailed
	}
	if !valid {
		return websocket.ClosePolicyViolation, reasonRevoked
	}
	if action(ctx, wg) {
		touch(ctx, s, cred)
	}
	return 0, ""
}

// keepalive pings the client, re-checks the credential on every ping and closes
// the socket when it was revoked (1008), when it could not be checked twice in
// a row (1011), or once MaxConnAge is up (1008). It never records a use.
// [F1224-258] [F1224-265]
func (h *handler) keepalive(ctx context.Context, s *Session, conn *websocket.Conn, cred Credential) {
	ping := time.NewTicker(h.cfg.PingInterval)
	defer ping.Stop()
	age := time.NewTimer(h.cfg.MaxConnAge)
	defer age.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				closeQuietly(conn)
				return
			}
			valid, err := verify(ctx, cred)
			switch {
			case err != nil:
				failures++
				slog.Warn("presence: session check failed", "session", s.id, "failures", failures, "err", err)
				if failures >= maxVerifyFailures {
					closeWith(conn, websocket.CloseInternalServerErr, reasonCheckFailed)
					closeQuietly(conn)
					return
				}
			case !valid:
				closePolicy(conn, reasonRevoked)
				closeQuietly(conn)
				return
			default:
				failures = 0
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
	closeWith(conn, websocket.ClosePolicyViolation, reason)
}

func closeWith(conn *websocket.Conn, code int, reason string) {
	msg := websocket.FormatCloseMessage(code, reason)
	if err := conn.WriteControl(websocket.CloseMessage, msg, time.Now().Add(writeTimeout)); err != nil {
		slog.Debug("presence: write close frame", "err", err)
	}
}

func closeQuietly(conn *websocket.Conn) {
	if err := conn.Close(); err != nil {
		slog.Debug("presence: close", "err", err)
	}
}
