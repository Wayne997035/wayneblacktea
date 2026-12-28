package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/today"
)

// todayBuilder is the shared query; *today.Service is it.
type todayBuilder interface {
	Build(ctx context.Context, now time.Time) today.Snapshot
}

// TodayHandler serves GET /api/today.
type TodayHandler struct{ svc todayBuilder }

// NewTodayHandler returns a handler reading svc.
func NewTodayHandler(svc todayBuilder) *TodayHandler { return &TodayHandler{svc: svc} }

// GetToday answers 200 also when a source is down: each block carries its own
// error. [F1224-275] [F1224-276]
func (h *TodayHandler) GetToday(c echo.Context) error {
	return c.JSON(http.StatusOK, h.svc.Build(c.Request().Context(), time.Now()))
}
