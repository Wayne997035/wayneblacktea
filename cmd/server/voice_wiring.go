package main

import (
	"strings"

	"github.com/labstack/echo/v4"
	echolog "github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"

	"github.com/Wayne997035/wayneblacktea/v3/internal/voice"
)

// newVoiceTranscriber builds the speech-to-text client. A blank key gives an
// untyped nil: voice input is off and the server starts as usual. [F1224-460]
func newVoiceTranscriber(apiKey string) voice.Transcriber {
	if strings.TrimSpace(apiKey) == "" {
		return nil
	}
	return voice.NewGroq(apiKey)
}

// registerVoiceRoutes mounts the voice routes on the api group, so both need a
// credential. Each POST is a paid request: one per second per IP, burst 5.
// [F1224-460] [F1224-462]
func registerVoiceRoutes(api *echo.Group, t voice.Transcriber) {
	h := voice.NewHandler(t)
	limit := echolog.RateLimiter(echolog.NewRateLimiterMemoryStoreWithConfig(
		echolog.RateLimiterMemoryStoreConfig{Rate: rate.Limit(1), Burst: 5}))
	api.GET("/voice", h.Status)
	api.POST("/voice/transcriptions", h.Transcribe, limit)
}
