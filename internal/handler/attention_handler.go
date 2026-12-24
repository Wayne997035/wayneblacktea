package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// attentionBodyLimit caps the POST body; a key and a mode fit many times over.
const attentionBodyLimit = 1024

const codeRequestTooLarge = "request_too_large"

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
	mutes, err := h.store.ListMutes(c.Request().Context())
	if err != nil {
		return err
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
	if err := h.store.PutMute(c.Request().Context(), in.Key, until, now); err != nil {
		return err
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
	if err := h.store.DeleteMute(c.Request().Context(), key); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// mutableKey reports whether some mode accepts key: the key shapes are defined
// by today.MuteUntil only.
func mutableKey(key string, now time.Time) bool {
	_, broad := today.MuteUntil(key, "forever", now)
	_, single := today.MuteUntil(key, "ack", now)
	return broad || single
}
