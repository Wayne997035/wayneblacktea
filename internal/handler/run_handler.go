package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// runHistoryTimeout bounds all the reads of one request.
const runHistoryTimeout = 5 * time.Second

const codeRunsUnavailable = "runs_unavailable"

// RunHandler serves GET /api/runtime/runs: what each run did, how it ended and
// what it cost. [F1224-568]
type RunHandler struct {
	history *runtime.RunHistory
}

// NewRunHandler serves h.
func NewRunHandler(h *runtime.RunHistory) *RunHandler {
	return &RunHandler{history: h}
}

// List answers one page of runs, newest first. The response never carries the
// cause of a failure. [F1224-568]
func (h *RunHandler) List(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), runHistoryTimeout)
	defer cancel()
	page, err := h.history.Page(ctx, c.QueryParam("filter"), c.QueryParam("cursor"))
	if errors.Is(err, runtime.ErrInvalidRunQuery) {
		return c.JSON(http.StatusBadRequest, errResp(codeInvalidRequest))
	}
	if err != nil {
		slog.Warn("runs: history read failed", "error", err)
		return c.JSON(http.StatusInternalServerError, errResp(codeRunsUnavailable))
	}
	return c.JSON(http.StatusOK, page)
}
