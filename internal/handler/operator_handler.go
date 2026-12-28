package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/operator"
)

// operatorTimeout bounds each request of the operator routes.
const operatorTimeout = 5 * time.Second

// codeOperatorsUnavailable is every error the contract has no code for.
const codeOperatorsUnavailable = "operators_unavailable"

// operatorErrors is how the errors of the controls are answered. [F1224-605]
var operatorErrors = []struct {
	err    error
	status int
	code   string
}{
	{operator.ErrUnknownOperator, http.StatusNotFound, "unknown_operator"},
	{operator.ErrNotConfigured, http.StatusConflict, "not_configured"},
	{operator.ErrDisabled, http.StatusConflict, "operator_disabled"},
	{operator.ErrAlreadyRunning, http.StatusConflict, "already_running"},
	{operator.ErrDailyBudget, http.StatusConflict, "daily_budget_exceeded"},
}

// OperatorService is what the operator routes read and control.
type OperatorService interface {
	List(ctx context.Context) (operator.Overview, error)
	Pause(ctx context.Context, key string) (operator.View, error)
	Resume(ctx context.Context, key string) (operator.View, error)
	Disable(ctx context.Context, key string) (operator.View, error)
	Run(ctx context.Context, key string) (operator.View, error)
	DryRun(ctx context.Context, key string) (operator.View, error)
}

// OperatorHandler serves /api/operators. No route reads a body: the only input
// is the key in the path. [F1224-605]
type OperatorHandler struct {
	svc OperatorService
}

// NewOperatorHandler serves svc.
func NewOperatorHandler(svc OperatorService) *OperatorHandler {
	return &OperatorHandler{svc: svc}
}

// List returns every operator and what they spent today.
func (h *OperatorHandler) List(c echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), operatorTimeout)
	defer cancel()
	out, err := h.svc.List(ctx)
	if err != nil {
		return operatorFailed(c, err)
	}
	return c.JSON(http.StatusOK, out)
}

// Pause stops the schedule of the operator.
func (h *OperatorHandler) Pause(c echo.Context) error {
	return operatorControl(c, http.StatusOK, h.svc.Pause)
}

// Resume makes the operator active again.
func (h *OperatorHandler) Resume(c echo.Context) error {
	return operatorControl(c, http.StatusOK, h.svc.Resume)
}

// Disable stops the operator and its run in progress.
func (h *OperatorHandler) Disable(c echo.Context) error {
	return operatorControl(c, http.StatusOK, h.svc.Disable)
}

// Run starts a run in the background.
func (h *OperatorHandler) Run(c echo.Context) error {
	return operatorControl(c, http.StatusAccepted, h.svc.Run)
}

// DryRun starts a run in the background that stores no proposal. [F1224-607]
func (h *OperatorHandler) DryRun(c echo.Context) error {
	return operatorControl(c, http.StatusAccepted, h.svc.DryRun)
}

// operatorControl applies one control to the operator of the path and answers
// it with status.
func operatorControl(
	c echo.Context, status int, apply func(context.Context, string) (operator.View, error),
) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), operatorTimeout)
	defer cancel()
	view, err := apply(ctx, c.Param("key"))
	if err != nil {
		return operatorFailed(c, err)
	}
	return c.JSON(status, view)
}

// operatorFailed answers err with its code only; the cause of any other error
// is logged.
func operatorFailed(c echo.Context, err error) error {
	for _, known := range operatorErrors {
		if errors.Is(err, known.err) {
			return c.JSON(known.status, errResp(known.code))
		}
	}
	slog.Warn("operators: request failed", "error", err)
	return c.JSON(http.StatusInternalServerError, errResp(codeOperatorsUnavailable))
}
