package middleware

import (
	"net/http"
	"slices"
	"strings"

	"github.com/labstack/echo/v4"
	echomiddleware "github.com/labstack/echo/v4/middleware"
)

// ParseOrigins splits and trims a comma-separated allow-list, dropping empty
// entries.
func ParseOrigins(s string) []string {
	var out []string
	for _, o := range strings.Split(s, ",") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// OriginAllowed reports whether origin equals one allow-list entry exactly. An
// empty origin never matches. The cookie-write check and the WebSocket
// handshake share it. [F1224-256]
func OriginAllowed(origin string, allowed []string) bool {
	return origin != "" && slices.Contains(allowed, origin)
}

// CORSMiddleware returns an Echo CORS middleware.
// allowedOrigins is a comma-separated list of explicit origins.
// AllowCredentials is set to true so that the browser can send the
// wbt_session httpOnly cookie in cross-origin requests.
//
// IMPORTANT: allowedOrigins must not be "*" or empty — wildcard origins are
// incompatible with AllowCredentials=true and browsers reject such responses.
// This function panics at startup when an unsafe value is detected to prevent
// silent misconfiguration in production.
func CORSMiddleware(allowedOrigins string) echo.MiddlewareFunc {
	if allowedOrigins == "*" || allowedOrigins == "" {
		// Wildcard origin with AllowCredentials=true is silently rejected by all
		// browsers and creates a false sense of security. Callers must set
		// ALLOWED_ORIGINS to explicit origins (e.g. https://app.example.com).
		panic("CORSMiddleware: ALLOWED_ORIGINS must not be '*' or empty when AllowCredentials=true; set ALLOWED_ORIGINS env var")
	}
	origins := strings.Split(allowedOrigins, ",")
	for i, o := range origins {
		origins[i] = strings.TrimSpace(o)
	}

	return echomiddleware.CORSWithConfig(echomiddleware.CORSConfig{
		AllowOrigins: origins,
		// PUT is for /api/control/persona. [F1224-376]
		AllowMethods: []string{
			http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions,
		},
		AllowHeaders:     []string{"Content-Type", "X-API-Key"},
		AllowCredentials: true,
	})
}
