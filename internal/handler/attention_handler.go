package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// attentionBodyLimit caps the POST body; a key and a mode fit many times over.
const attentionBodyLimit = 1024

// attentionStoreTimeout bounds each store call of the three routes.
const attentionStoreTimeout = 5 * time.Second

const (
	codeRequestTooLarge      = "request_too_large"
	codeAttentionUnavailable = "attention_unavailable"
)

// AttentionHandler serves /api/attention/mutes: what the user has dismissed on
// the reminder line. [F1224-480]
type AttentionHandler struct {
	store today.MuteStore
	now   func() time.Time
}

// NewAttentionHandler serves store. A nil now means time.Now.
func NewAttentionHandler(store today.MuteStore, now func() time.Time) *AttentionHandler {
	if now == nil {
		now = time.Now
	}
	return &AttentionHandler{store: store, now: now}
}

// List returns the mutes still in force, in the store's order. [F1224-480]
func (h *AttentionHandler) List(c echo.Context) error {
	now := h.now()
	ctx, cancel := context.WithTimeout(c.Request().Context(), attentionStoreTimeout)
	defer cancel()
	mutes, err := h.store.ListMutes(ctx)
	if err != nil {
		return attentionFailed(c, err)
	}
	mutes = slices.DeleteFunc(slices.Clone(mutes), func(m today.Mute) bool {
		return m.Until != nil && !m.Until.After(now)
	})
	if mutes == nil {
		mutes = []today.Mute{}
	}
	return c.JSON(http.StatusOK, map[string][]today.Mute{"mutes": mutes})
}

// Put mutes a key for as long as its mode says. The end is computed here and
// nothing is written for a key or mode today.MuteUntil refuses.
// [F1224-480] [F1224-481]
func (h *AttentionHandler) Put(c echo.Context) error {
	var in struct {
		Key  string `json:"key"`
		Mode string `json:"mode"`
	}
	// The whole body is read first: anything after the object refuses it.
	raw, err := io.ReadAll(http.MaxBytesReader(c.Response(), c.Request().Body, attentionBodyLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return c.JSON(http.StatusRequestEntityTooLarge, errResp(codeRequestTooLarge))
	}
	if err != nil || json.Unmarshal(raw, &in) != nil {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	now := h.now()
	until, ok := today.MuteUntil(in.Key, in.Mode, now)
	if !ok {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), attentionStoreTimeout)
	defer cancel()
	if err := h.store.PutMute(ctx, in.Key, until, now); err != nil {
		return attentionFailed(c, err)
	}
	return c.NoContent(http.StatusNoContent)
}

// Delete lifts the mute of one key; a key with no mute is not an error, one the
// rules could never produce is refused. [F1224-480] [F1224-481]
func (h *AttentionHandler) Delete(c echo.Context) error {
	// echo routes on the encoded path and leaves the parameter encoded.
	key, err := url.PathUnescape(c.Param("key"))
	if err != nil || !mutableKey(key, h.now()) {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), attentionStoreTimeout)
	defer cancel()
	if err := h.store.DeleteMute(ctx, key); err != nil {
		return attentionFailed(c, err)
	}
	return c.NoContent(http.StatusNoContent)
}

// attentionFailed logs the cause; the caller only learns it is unavailable.
// [F1224-482]
func attentionFailed(c echo.Context, err error) error {
	slog.Warn("attention: store call failed", "error", err)
	return c.JSON(http.StatusInternalServerError, errResp(codeAttentionUnavailable))
}

// mutableKey reports whether some mode accepts key: the key shapes are defined
// by today.MuteUntil only.
func mutableKey(key string, now time.Time) bool {
	_, broad := today.MuteUntil(key, "forever", now)
	_, single := today.MuteUntil(key, "ack", now)
	return broad || single
}
