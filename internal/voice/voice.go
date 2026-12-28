// Package voice turns one recorded clip from the web UI into text. Neither the
// audio nor the transcript is stored or logged.
package voice

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
)

// maxAudioBytes is this route's own cap, independent of any global body limit.
const maxAudioBytes = 1 << 20

const (
	codeInvalidRequest = "invalid_request"
	reasonUnknown      = "unknown"
)

// Transcriber turns one audio clip into text. lang is "zh" or "en".
type Transcriber interface {
	Transcribe(ctx context.Context, audio []byte, contentType, lang string) (string, error)
}

// Handler serves the voice routes. A nil Transcriber means the feature is off.
type Handler struct{ transcriber Transcriber }

// NewHandler returns the voice handler.
func NewHandler(t Transcriber) *Handler { return &Handler{transcriber: t} }

// Status answers GET /api/voice. [F1224-460]
func (h *Handler) Status(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]bool{"enabled": h.transcriber != nil})
}

// Transcribe answers POST /api/voice/transcriptions. The body is the raw audio.
// Every check runs before the provider is called, which costs money.
// [F1224-460] [F1224-461] [F1224-463]
func (h *Handler) Transcribe(c echo.Context) error {
	if h.transcriber == nil {
		return fail(c, http.StatusServiceUnavailable, "voice_unavailable")
	}
	lang := c.QueryParam("lang")
	if lang != "zh" && lang != "en" {
		return fail(c, http.StatusBadRequest, codeInvalidRequest)
	}
	mediaType, _, err := mime.ParseMediaType(c.Request().Header.Get("Content-Type"))
	if err != nil || audioFileName(mediaType) == "" {
		return fail(c, http.StatusUnsupportedMediaType, "unsupported_audio")
	}
	audio, err := io.ReadAll(http.MaxBytesReader(c.Response().Writer, c.Request().Body, maxAudioBytes))
	if err != nil {
		// The second case is the global BodyLimit, which trips while reading
		// a body without a Content-Length.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, echo.ErrStatusRequestEntityTooLarge) {
			return fail(c, http.StatusRequestEntityTooLarge, "audio_too_large")
		}
		return fail(c, http.StatusBadRequest, codeInvalidRequest)
	}
	if len(audio) == 0 {
		return fail(c, http.StatusBadRequest, codeInvalidRequest)
	}
	start := time.Now()
	text, err := h.transcriber.Transcribe(c.Request().Context(), audio, mediaType, lang)
	if err != nil {
		logFailure(err, time.Since(start), len(audio))
		return fail(c, http.StatusBadGateway, "transcription_failed")
	}
	return c.JSON(http.StatusOK, map[string]string{"text": text})
}

// audioFileName is the upload name for an accepted media type, "" for any
// other. The caller's own file name is never used.
func audioFileName(mediaType string) string {
	switch mediaType {
	case "audio/webm":
		return "audio.webm"
	case "audio/mp4":
		return "audio.mp4"
	case "audio/ogg":
		return "audio.ogg"
	default:
		return ""
	}
}

// logFailure writes only fixed values and numbers: never the error text, which
// an implementation could fill with the provider's body. [F1224-464]
func logFailure(err error, took time.Duration, audioBytes int) {
	status, reason := 0, reasonUnknown
	var pe *providerError
	if errors.As(err, &pe) {
		status, reason = pe.status, pe.reason
	}
	slog.Warn("voice: transcription failed", "status", status, "reason", reason,
		"duration_ms", took.Milliseconds(), "audio_bytes", audioBytes)
}

func fail(c echo.Context, status int, code string) error {
	return c.JSON(status, map[string]string{"error": code})
}
