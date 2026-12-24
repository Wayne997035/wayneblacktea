package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
)

const (
	approvalTimeout = 5 * time.Second
	// maxApprovalBody is far above {"target_hash":"sha256:<64 hex>"}.
	maxApprovalBody = 4 << 10

	approvalRejectedSentence = "The user rejected the proposal; nothing was created."

	codeApprovalUnavailable = "approval_unavailable"
	codeInvalidRequest      = "invalid_request"
)

// approvalGateway is the decision side of *capability.Gateway.
type approvalGateway interface {
	Pending(ctx context.Context) ([]capability.ApprovalView, error)
	Approve(ctx context.Context, id uuid.UUID, p policy.Principal, targetHash string) (capability.ApprovalView, bool, error)
	Reject(ctx context.Context, id uuid.UUID, p policy.Principal) (capability.ApprovalView, bool, error)
}

// approvalHistory is *presence.Hub.
type approvalHistory interface {
	AppendHistory(sessionID uuid.UUID, text string)
}

// ApprovalHandler serves the proposed writes waiting for the user. All three
// endpoints need a browser login session: an API key alone is refused.
// [F1224-310]
type ApprovalHandler struct {
	gateway approvalGateway
	history approvalHistory
}

// NewApprovalHandler returns a handler over g. A nil g answers every request
// approval_unavailable; a nil history appends nothing.
func NewApprovalHandler(g approvalGateway, history approvalHistory) *ApprovalHandler {
	return &ApprovalHandler{gateway: g, history: history}
}

// approvalPrincipal is who decides: the person at the web screen.
func approvalPrincipal() policy.Principal {
	return policy.Principal{Kind: policy.KindHuman, ID: "web"}
}

func approvalError(c echo.Context, status int, code string) error {
	return c.JSON(status, map[string]string{"error": code})
}

// refuse answers the requests that never reach the gateway. It reports whether
// it did.
func (h *ApprovalHandler) refuse(c echo.Context) (bool, error) {
	if _, ok := auth.SessionID(c.Request().Context()); !ok {
		return true, approvalError(c, http.StatusForbidden, "session_required")
	}
	if h.gateway == nil {
		return true, approvalError(c, http.StatusServiceUnavailable, codeApprovalUnavailable)
	}
	return false, nil
}

// fail maps err to its fixed code. The error text is neither returned nor
// logged: it may carry what the user wrote. [F1224-311]
func (h *ApprovalHandler) fail(c echo.Context, id uuid.UUID, err error) error {
	status, code := http.StatusServiceUnavailable, codeApprovalUnavailable
	switch {
	case errors.Is(err, capability.ErrApprovalNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, capability.ErrAlreadyDecided):
		status, code = http.StatusConflict, "already_decided"
	case errors.Is(err, capability.ErrTargetChanged):
		status, code = http.StatusConflict, "target_changed"
	case errors.Is(err, capability.ErrApprovalExpired):
		status, code = http.StatusGone, "approval_expired"
	}
	slog.Warn("approval: request refused", "action_id", id, "code", code,
		"timed_out", errors.Is(err, context.DeadlineExceeded))
	return approvalError(c, status, code)
}

// List answers GET /api/runtime/actions.
func (h *ApprovalHandler) List(c echo.Context) error {
	if done, err := h.refuse(c); done {
		return err
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), approvalTimeout)
	defer cancel()
	views, err := h.gateway.Pending(ctx)
	if err != nil {
		slog.Warn("approval: list failed", "timed_out", errors.Is(err, context.DeadlineExceeded))
		return approvalError(c, http.StatusServiceUnavailable, codeApprovalUnavailable)
	}
	if views == nil {
		views = []capability.ApprovalView{}
	}
	return c.JSON(http.StatusOK, map[string]any{"actions": views})
}

// Approve answers POST /api/runtime/actions/:id/approve.
func (h *ApprovalHandler) Approve(c echo.Context) error {
	if done, err := h.refuse(c); done {
		return err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return approvalError(c, http.StatusBadRequest, codeInvalidRequest)
	}
	targetHash, ok := readTargetHash(c.Request().Body)
	if !ok {
		return approvalError(c, http.StatusBadRequest, codeInvalidRequest)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), approvalTimeout)
	defer cancel()
	view, changed, err := h.gateway.Approve(ctx, id, approvalPrincipal(), targetHash)
	if err != nil {
		return h.fail(c, id, err)
	}
	// [F1224-312] Only the call that made the decision adds the sentence.
	if changed {
		if sentence, ok := approvedSentence(view.Args); ok {
			h.remember(view, sentence)
		} else {
			slog.Warn("approval: result not added to the conversation", "action_id", id, "args_bytes", len(view.Args))
		}
	}
	return c.JSON(http.StatusOK, view)
}

// Reject answers POST /api/runtime/actions/:id/reject.
func (h *ApprovalHandler) Reject(c echo.Context) error {
	if done, err := h.refuse(c); done {
		return err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return approvalError(c, http.StatusBadRequest, codeInvalidRequest)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), approvalTimeout)
	defer cancel()
	view, changed, err := h.gateway.Reject(ctx, id, approvalPrincipal())
	if err != nil {
		return h.fail(c, id, err)
	}
	if changed {
		h.remember(view, approvalRejectedSentence)
	}
	return c.JSON(http.StatusOK, view)
}

// remember adds sentence to the conversation that proposed view, if any.
func (h *ApprovalHandler) remember(view capability.ApprovalView, sentence string) {
	if h.history == nil || view.PresenceSessionID == nil {
		return
	}
	h.history.AppendHistory(*view.PresenceSessionID, sentence)
}

// readTargetHash reads {"target_hash":"..."} from a bounded body.
func readTargetHash(body io.Reader) (string, bool) {
	raw, err := io.ReadAll(io.LimitReader(body, maxApprovalBody+1))
	if err != nil || len(raw) > maxApprovalBody {
		return "", false
	}
	var in struct {
		TargetHash string `json:"target_hash"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.TargetHash == "" {
		return "", false
	}
	return in.TargetHash, true
}

// approvedSentence is what the model is told after an approval, built from the
// arguments the card showed.
func approvedSentence(args json.RawMessage) (string, bool) {
	var in struct {
		Title   string `json:"title"`
		DueDate string `json:"due_date"`
	}
	if err := json.Unmarshal(args, &in); err != nil || in.Title == "" {
		return "", false
	}
	due := ""
	if in.DueDate != "" {
		due = " (due " + in.DueDate + ")"
	}
	return `The user approved; the task "` + in.Title + `"` + due + " was created.", true
}
