package handler

import (
	"crypto/hmac"
	"log/slog"
	"net/http"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// WbtSessionCookie is the name of the httpOnly browser session cookie.
const WbtSessionCookie = auth.SessionCookieName

// AuthSessionHandler manages browser login sessions so that the React SPA
// never needs to keep the raw API_KEY.
type AuthSessionHandler struct {
	apiKey   string
	sessions websession.Store
	now      func() time.Time
}

// NewAuthSessionHandler creates an AuthSessionHandler. A nil now means
// time.Now.
func NewAuthSessionHandler(apiKey string, sessions websession.Store, now func() time.Time) *AuthSessionHandler {
	if now == nil {
		now = time.Now
	}
	return &AuthSessionHandler{apiKey: apiKey, sessions: sessions, now: now}
}

func sessionStoreUnavailable(c echo.Context, op string, err error) error {
	slog.Warn("auth: session store failed", "op", op, "err", err)
	return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "session_store_unavailable"})
}

// IssueSession stores a new session and sets its random credential as the
// wbt_session cookie. A still-held earlier cookie has its row replaced.
// The caller must present the raw API key in the X-API-Key header; this
// prevents unauthenticated third parties from minting session cookies.
// [F1224-250] [F1224-263]
func (h *AuthSessionHandler) IssueSession(c echo.Context) error {
	if h.apiKey == "" || h.sessions == nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "server misconfiguration"})
	}
	req := c.Request()
	if !hmac.Equal([]byte(req.Header.Get("X-API-Key")), []byte(h.apiKey)) {
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}
	replace := ""
	if old, err := c.Cookie(WbtSessionCookie); err == nil && old.Value != "" {
		replace = websession.HashToken(old.Value)
	}
	token, err := websession.NewToken()
	if err != nil {
		return sessionStoreUnavailable(c, "token", err)
	}
	if _, err := h.sessions.Create(req.Context(), websession.NewSession{
		TokenHash:   websession.HashToken(token),
		Fingerprint: websession.Fingerprint(h.apiKey),
		UserAgent:   req.UserAgent(),
	}, replace, h.now()); err != nil {
		return sessionStoreUnavailable(c, "create", err)
	}
	c.SetCookie(auth.SessionCookie(token, int(websession.TTL/time.Second), req.TLS != nil))
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// Logout deletes the session the request's cookie authorised. Its Set-Cookie
// replaces the one the middleware re-sent, so the response carries one.
// [F1224-262]
func (h *AuthSessionHandler) Logout(c echo.Context) error {
	req := c.Request()
	id, ok := auth.SessionID(req.Context())
	if !ok {
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}
	if _, err := h.sessions.Delete(req.Context(), id, websession.Fingerprint(h.apiKey)); err != nil {
		return sessionStoreUnavailable(c, "delete", err)
	}
	c.Response().Header().Set("Set-Cookie", auth.SessionCookie("", -1, req.TLS != nil).String())
	return c.NoContent(http.StatusNoContent)
}

// sessionView is one row of GET /api/sessions.
type sessionView struct {
	ID         uuid.UUID `json:"id"`
	UserAgent  string    `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current"`
}

// ListSessions returns the logged-in devices of the current API key. current
// is false for every row when the caller used X-API-Key. [F1224-257]
func (h *AuthSessionHandler) ListSessions(c echo.Context) error {
	ctx := c.Request().Context()
	sessions, err := h.sessions.List(ctx, websession.Fingerprint(h.apiKey), h.now())
	if err != nil {
		return sessionStoreUnavailable(c, "list", err)
	}
	current, hasCurrent := auth.SessionID(ctx)
	out := make([]sessionView, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, sessionView{
			ID: s.ID, UserAgent: s.UserAgent,
			CreatedAt: s.CreatedAt, LastSeenAt: s.LastSeenAt, ExpiresAt: s.ExpiresAt,
			Current: hasCurrent && s.ID == current,
		})
	}
	return c.JSON(http.StatusOK, out)
}

// RevokeSession logs out another device. The caller's own session goes through
// Logout so the cookie is cleared with it. [F1224-257]
func (h *AuthSessionHandler) RevokeSession(c echo.Context) error {
	ctx := c.Request().Context()
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid_session_id"})
	}
	if current, ok := auth.SessionID(ctx); ok && current == id {
		return c.JSON(http.StatusConflict, map[string]string{"error": "current_session"})
	}
	deleted, err := h.sessions.Delete(ctx, id, websession.Fingerprint(h.apiKey))
	if err != nil {
		return sessionStoreUnavailable(c, "delete", err)
	}
	if !deleted {
		return c.JSON(http.StatusNotFound, map[string]string{"error": "session_not_found"})
	}
	return c.NoContent(http.StatusNoContent)
}
