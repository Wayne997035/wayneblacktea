package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v2/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
)

// stubApprovalGateway records what the handler passed and answers view.
type stubApprovalGateway struct {
	view capability.ApprovalView

	calls     int
	principal policy.Principal
	hash      string
	budget    time.Duration
}

func (s *stubApprovalGateway) seen(ctx context.Context) {
	s.calls++
	if at, ok := ctx.Deadline(); ok {
		s.budget = time.Until(at)
	}
}

func (s *stubApprovalGateway) Pending(ctx context.Context) ([]capability.ApprovalView, error) {
	s.seen(ctx)
	return nil, nil
}

func (s *stubApprovalGateway) Approve(
	ctx context.Context, _ uuid.UUID, p policy.Principal, targetHash string,
) (capability.ApprovalView, bool, error) {
	s.seen(ctx)
	s.principal, s.hash = p, targetHash
	return s.view, true, nil
}

func (s *stubApprovalGateway) Reject(
	ctx context.Context, _ uuid.UUID, p policy.Principal,
) (capability.ApprovalView, bool, error) {
	s.seen(ctx)
	s.principal = p
	return s.view, true, nil
}

type stubHistory struct{ lines []string }

func (s *stubHistory) AppendHistory(id uuid.UUID, text string) {
	s.lines = append(s.lines, id.String()+" "+text)
}

// approvalRequest calls one handler method the way the router does, as a
// logged-in browser when signedIn is true.
func approvalRequest(
	t *testing.T, fn echo.HandlerFunc, id, body string, signedIn bool,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if signedIn {
		ctx = auth.WithSessionID(ctx, uuid.New())
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues(id)
	if err := fn(c); err != nil {
		t.Fatalf("handler: %v", err)
	}
	return rec
}

// [F1224-310] [F1224-311] Requests that must not reach the gateway.
func TestApprovalHandler_RefusesBeforeTheGateway(t *testing.T) {
	gw := &stubApprovalGateway{}
	h := handler.NewApprovalHandler(gw, nil)
	id := uuid.NewString()
	good := `{"target_hash":"sha256:ab"}`
	cases := []struct {
		name     string
		fn       echo.HandlerFunc
		id, body string
		signedIn bool
		status   int
		want     string
	}{
		{"list without a session", h.List, "", "", false, 403, `{"error":"session_required"}`},
		{"approve without a session", h.Approve, id, good, false, 403, `{"error":"session_required"}`},
		{"reject without a session", h.Reject, id, "{}", false, 403, `{"error":"session_required"}`},
		{"approve bad id", h.Approve, "nope", good, true, 400, `{"error":"invalid_request"}`},
		{"reject bad id", h.Reject, "nope", "{}", true, 400, `{"error":"invalid_request"}`},
		{"approve no body", h.Approve, id, "", true, 400, `{"error":"invalid_request"}`},
		{"approve no hash", h.Approve, id, "{}", true, 400, `{"error":"invalid_request"}`},
		{"approve hash of the wrong type", h.Approve, id, `{"target_hash":1}`, true, 400, `{"error":"invalid_request"}`},
		{
			"approve oversized body", h.Approve, id,
			`{"target_hash":"` + strings.Repeat("a", 5000) + `"}`, true, 400, `{"error":"invalid_request"}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := approvalRequest(t, c.fn, c.id, c.body, c.signedIn)
			if rec.Code != c.status || strings.TrimSpace(rec.Body.String()) != c.want {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), c.status, c.want)
			}
		})
	}
	if gw.calls != 0 {
		t.Fatalf("gateway calls = %d, want 0", gw.calls)
	}
}

// [F1224-310] The decision is made as the web human, with the hash from the
// body, under a deadline of five seconds.
func TestApprovalHandler_GatewayCall(t *testing.T) {
	gw := &stubApprovalGateway{}
	h := handler.NewApprovalHandler(gw, nil)
	for name, fn := range map[string]echo.HandlerFunc{"list": h.List, "approve": h.Approve, "reject": h.Reject} {
		t.Run(name, func(t *testing.T) {
			*gw = stubApprovalGateway{}
			rec := approvalRequest(t, fn, uuid.NewString(), `{"target_hash":"sha256:ab"}`, true)
			if rec.Code != http.StatusOK || gw.calls != 1 {
				t.Fatalf("got %d %s, calls %d", rec.Code, rec.Body.String(), gw.calls)
			}
			if gw.budget <= 4*time.Second || gw.budget > 5*time.Second {
				t.Fatalf("deadline = %v, want 5s", gw.budget)
			}
			if name == "list" {
				return
			}
			if gw.principal != (policy.Principal{Kind: policy.KindHuman, ID: "web"}) {
				t.Fatalf("principal = %+v", gw.principal)
			}
			if name == "approve" && gw.hash != "sha256:ab" {
				t.Fatalf("hash = %q", gw.hash)
			}
		})
	}
}

// [F1224-311] With no gateway every endpoint answers the fixed 503.
func TestApprovalHandler_NoGateway(t *testing.T) {
	h := handler.NewApprovalHandler(nil, nil)
	for _, fn := range []echo.HandlerFunc{h.List, h.Approve, h.Reject} {
		rec := approvalRequest(t, fn, uuid.NewString(), `{"target_hash":"sha256:ab"}`, true)
		if rec.Code != 503 || strings.TrimSpace(rec.Body.String()) != `{"error":"approval_unavailable"}` {
			t.Fatalf("got %d %s", rec.Code, rec.Body.String())
		}
	}
}

// [F1224-312] The sentence names the title exactly as stored, adds the due date
// when there is one, and is skipped without a session to add it to.
func TestApprovalHandler_ResultSentence(t *testing.T) {
	session := uuid.New()
	cases := []struct {
		name, args string
		session    *uuid.UUID
		want       []string
	}{
		{
			"plain title", `{"title":"A <b>& 中"}`, &session,
			[]string{session.String() + ` The user approved; the task "A <b>& 中" was created.`},
		},
		{
			"with a due date", `{"title":"tax","due_date":"2026-12-25"}`, &session,
			[]string{session.String() + ` The user approved; the task "tax" (due 2026-12-25) was created.`},
		},
		{"no conversation", `{"title":"tax"}`, nil, nil},
		{"arguments unreadable", `[]`, &session, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gw := &stubApprovalGateway{view: capability.ApprovalView{
				PresenceSessionID: c.session, Args: json.RawMessage(c.args),
			}}
			hist := &stubHistory{}
			h := handler.NewApprovalHandler(gw, hist)
			rec := approvalRequest(t, h.Approve, uuid.NewString(), `{"target_hash":"sha256:ab"}`, true)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
			if !slices.Equal(hist.lines, c.want) {
				t.Fatalf("history = %q, want %q", hist.lines, c.want)
			}
		})
	}
}
