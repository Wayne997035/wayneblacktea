package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	"github.com/Wayne997035/wayneblacktea/v2/internal/contextpack"
	"github.com/Wayne997035/wayneblacktea/v2/internal/llm"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/policy"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
	"github.com/Wayne997035/wayneblacktea/v2/internal/websession"
)

// presenceRunner is the one Runner method the starter needs; the field is an
// interface so the test can observe the RunParams it receives.
type presenceRunner interface {
	Run(ctx context.Context, p wbtruntime.RunParams) (wbtruntime.Run, error)
}

// runnerStarter adapts the runtime Runner to presence.RunStarter. [F1209-32]
type runnerStarter struct {
	run         presenceRunner
	maxDuration time.Duration // of one run; zero means chatRunTimeout
	// profile is the context each turn compiles; the zero value is the full
	// pack. The re-answer shares this type, so Run must not choose it.
	// [F1224-557]
	profile contextpack.Profile
}

// The whole-run limits: a chat message, and a re-answer by the stronger model,
// which is slower and thinks before it answers. [F1224-357]
const (
	chatRunTimeout     = 60 * time.Second
	reanswerRunTimeout = 90 * time.Second
)

// runCostCapMicroUSD is what one run may cost, US$0.20: a run that has cost
// more asks no model again. An answer already received is kept. [F1224-661]
const runCostCapMicroUSD = 200_000

// newRunnerStarter returns the starter for r. For r == nil it returns an
// untyped nil interface (NOT an interface wrapping a nil pointer), so presence
// sees "no starter" and answers runtime_unavailable instead of panicking on a
// nil dereference. [F1209-32]
func newRunnerStarter(r *wbtruntime.Runner) presence.RunStarter {
	if r == nil {
		return nil
	}
	// [F1224-557] Every conversation turn, typed or spoken, is compact.
	return runnerStarter{run: r, profile: contextpack.ProfileCompact}
}

var _ presence.ImageStarter = runnerStarter{}

// seesImages reports whether a message with a picture can be answered: there is
// a Runner and at least one of its candidates reads pictures. [F1224-530]
func seesImages(runner *wbtruntime.Runner, cands []llm.GenerateClient) bool {
	return runner != nil && slices.ContainsFunc(cands, func(c llm.GenerateClient) bool {
		return c.Capabilities().ImageInput
	})
}

// Run starts one conversation turn. Budget: MaxTurns 4, MaxDuration 60s unless
// s says otherwise, MaxCostMicroUSD runCostCapMicroUSD. [F1209-32] [F1224-661]
func (s runnerStarter) Run(
	ctx context.Context, sessionID uuid.UUID, text string, history []wbtruntime.ChatMessage,
) (wbtruntime.Run, error) {
	return s.start(ctx, sessionID, text, history, nil)
}

// RunWithImage is Run with the picture attached to the message. [F1224-533]
func (s runnerStarter) RunWithImage(
	ctx context.Context, sessionID uuid.UUID, text string, history []wbtruntime.ChatMessage, img llm.Image,
) (wbtruntime.Run, error) {
	return s.start(ctx, sessionID, text, history, &img)
}

// start builds the RunParams both entry points share.
func (s runnerStarter) start(
	ctx context.Context, sessionID uuid.UUID, text string, history []wbtruntime.ChatMessage, img *llm.Image,
) (wbtruntime.Run, error) {
	maxDuration := s.maxDuration
	if maxDuration <= 0 {
		maxDuration = chatRunTimeout
	}
	run, err := s.run.Run(ctx, wbtruntime.RunParams{
		Trigger:   wbtruntime.Trigger{Type: "user_intent"},
		Principal: wbtruntime.Principal{Kind: policy.KindHuman, ID: "web"}, // [F1224-290]
		Budget: wbtruntime.Budget{
			MaxTurns: 4, MaxDuration: maxDuration, MaxCostMicroUSD: runCostCapMicroUSD,
		},
		PresenceSessionID: &sessionID,
		Objective:         text,
		History:           history,
		ContextProfile:    s.profile,
		Image:             img,
	})
	if err != nil {
		return run, fmt.Errorf("presence: runner: %w", err)
	}
	return run, nil
}

// presenceTiming lets tests drive the clock and the ping period; the zero value
// is the production setting.
type presenceTiming struct {
	now          func() time.Time
	pingInterval time.Duration
}

// registerPresence mounts the presence routes on api, so the group's auth
// middleware guards both the POST and the WebSocket handshake. main.go calls
// it with newRunnerStarter(runner). The returned Hub is what the approval routes
// append result sentences through. [F1209-32] [F1224-266] [F1224-312]
func registerPresence(
	api *echo.Group, starter presence.RunStarter, allowedOrigins, apiKey string,
	sessions websession.Store, timing presenceTiming,
) *presence.Hub {
	now := timing.now
	if now == nil {
		now = time.Now
	}
	return presence.RegisterRoutes(api, presence.Config{
		Starter:        starter,
		AllowedOrigins: allowedOrigins,
		PingInterval:   timing.pingInterval,
		Credential:     sessionCredential(apiKey, sessions, now),
	})
}

// sessionCredential builds the credential of a handshake that already passed
// APIKeyMiddleware. An X-API-Key request wins over the cookie there and stays
// valid: the key is read at startup, so changing it means a restart, which
// closes every socket. [F1224-258] [F1224-259]
func sessionCredential(
	apiKey string, sessions websession.Store, now func() time.Time,
) func(*http.Request) (presence.Credential, error) {
	fingerprint := websession.Fingerprint(apiKey)
	return func(r *http.Request) (presence.Credential, error) {
		if r.Header.Get("X-API-Key") != "" {
			return keyCredential{}, nil
		}
		id, ok := auth.SessionID(r.Context())
		cookies := r.CookiesNamed(apimw.WbtSessionCookie)
		if !ok || len(cookies) == 0 {
			return noCredential{}, nil
		}
		return cookieCredential{
			sessions: sessions, now: now, id: id,
			tokenHash: websession.HashToken(cookies[0].Value), fingerprint: fingerprint,
		}, nil
	}
}

// keyCredential is an X-API-Key connection: always valid, nothing to extend.
type keyCredential struct{}

func (keyCredential) Verify(context.Context) (bool, error) { return true, nil }
func (keyCredential) Touch(context.Context) error          { return nil }

// noCredential refuses a handshake that carries no web session.
type noCredential struct{}

func (noCredential) Verify(context.Context) (bool, error) { return false, nil }
func (noCredential) Touch(context.Context) error          { return nil }

// cookieCredential is one web session, looked up again on every check.
type cookieCredential struct {
	sessions    websession.Store
	now         func() time.Time
	id          uuid.UUID
	tokenHash   string
	fingerprint string
}

func (c cookieCredential) Verify(ctx context.Context) (bool, error) {
	_, ok, err := c.sessions.Lookup(ctx, c.tokenHash, c.fingerprint, c.now())
	if err != nil {
		return false, fmt.Errorf("presence: look up session: %w", err)
	}
	return ok, nil
}

func (c cookieCredential) Touch(ctx context.Context) error {
	if _, err := c.sessions.Touch(ctx, c.id, c.now()); err != nil {
		return fmt.Errorf("presence: touch session: %w", err)
	}
	return nil
}
