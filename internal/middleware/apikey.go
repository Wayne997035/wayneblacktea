package middleware

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v3/internal/websession"
	"github.com/labstack/echo/v4"
)

// WbtSessionCookie is the name of the httpOnly browser session cookie.
const WbtSessionCookie = auth.SessionCookieName

// APIKeyMiddleware returns an Echo middleware that validates the caller's identity.
// It accepts two authentication paths in priority order:
//  1. X-API-Key header — used by MCP clients, CLI tools, and curl.
//  2. wbt_session cookie — used by the React SPA (httpOnly, Secure, SameSite=Strict).
//
// On success, an auth.Authorized capability token is stored in the Echo context
// under auth.ContextKey. Downstream handlers may retrieve it via auth.FromContext.
// The expected key is passed at construction time so it is read from env once at startup.
//
// A request with X-API-Key never reads sessions. A cookie request is looked up
// in sessions (a nil store refuses it), must carry an allowed Origin unless it
// is a GET/HEAD/OPTIONS, extends the session and gets its cookie re-sent.
// allowedOrigins is the comma-separated CORS list; a nil now means time.Now.
func APIKeyMiddleware(
	apiKey string, sessions websession.Store, allowedOrigins string, now func() time.Time,
) echo.MiddlewareFunc {
	if now == nil {
		now = time.Now
	}
	g := cookieGate{apiKey: apiKey, sessions: sessions, origins: ParseOrigins(allowedOrigins), now: now}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if rawKey := c.Request().Header.Get("X-API-Key"); rawKey != "" {
				authorized, err := auth.Authenticate(apiKey, rawKey)
				if err != nil {
					return unauthorized(c)
				}
				c.Set(auth.ContextKey, authorized)
				return next(c)
			}
			return g.serve(c, next)
		}
	}
}

func unauthorized(c echo.Context) error {
	return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
}

// cookieGate is the cookie half of APIKeyMiddleware.
type cookieGate struct {
	apiKey   string
	sessions websession.Store
	origins  []string
	now      func() time.Time
}

func (g cookieGate) serve(c echo.Context, next echo.HandlerFunc) error {
	req := c.Request()
	cookie, err := c.Cookie(WbtSessionCookie)
	if err != nil || g.sessions == nil {
		return unauthorized(c)
	}
	at := g.now()
	authorized, sess, err := auth.AuthenticateSession(req.Context(), g.sessions, g.apiKey, cookie.Value, at)
	if errors.Is(err, auth.ErrSessionStore) {
		slog.Warn("auth: session lookup failed", "err", err)
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session_store_unavailable"})
	}
	if err != nil {
		return unauthorized(c)
	}
	// SameSite=Strict does not separate two origins of one site, so a write
	// also needs an exact allowed Origin. [F1224-256]
	if !safeMethod(req.Method) && !OriginAllowed(req.Header.Get("Origin"), g.origins) {
		return c.JSON(http.StatusForbidden, map[string]string{"error": "bad_origin"})
	}
	// Re-sent on every response, not only when the row is written: WebSocket
	// traffic extends the row without a response that could carry a cookie.
	// [F1224-254]
	left := g.extend(c, sess, at).Sub(at)
	maxAge := int((left + time.Second - 1) / time.Second)
	c.SetCookie(auth.SessionCookie(cookie.Value, maxAge, req.TLS != nil))

	c.Set(auth.ContextKey, authorized)
	c.SetRequest(req.WithContext(auth.WithSessionID(req.Context(), sess.ID)))
	return next(c)
}

// extend slides the session when it was last seen an hour or more ago and
// returns the expiry the cookie should carry. A failed write is logged and the
// request passes. [F1224-251]
func (g cookieGate) extend(c echo.Context, sess websession.Session, at time.Time) time.Time {
	if at.Sub(sess.LastSeenAt) < websession.TouchInterval {
		return sess.ExpiresAt
	}
	if _, err := g.sessions.Touch(c.Request().Context(), sess.ID, at); err != nil {
		slog.Warn("auth: session extend failed", "session", sess.ID, "err", err)
		return sess.ExpiresAt
	}
	// Either this call or a concurrent one just moved the expiry to at+TTL.
	return at.Add(websession.TTL)
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}
