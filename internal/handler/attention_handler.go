package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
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

// Put mutes a key for as long as its mode says. [F1224-480]
func (h *AttentionHandler) Put(c echo.Context) error {
	var in struct {
		Key  string `json:"key"`
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(c.Request().Body).Decode(&in); err != nil {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	now := h.now()
	until, _ := today.MuteUntil(in.Key, in.Mode, now)
	if err := h.store.PutMute(c.Request().Context(), in.Key, until, now); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// Delete lifts the mute of one key; an unknown one is not an error. [F1224-480]
func (h *AttentionHandler) Delete(c echo.Context) error {
	// echo routes on the encoded path and leaves the parameter encoded.
	key, err := url.PathUnescape(c.Param("key"))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	if err := h.store.DeleteMute(c.Request().Context(), key); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}
