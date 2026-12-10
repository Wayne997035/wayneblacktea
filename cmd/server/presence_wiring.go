package main

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/auth"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/presence"
	wbtruntime "github.com/Wayne997035/wayneblacktea/v2/internal/runtime"
)

// presenceRunner is the one Runner method the starter needs; the field is an
// interface so the test can observe the RunParams it receives.
type presenceRunner interface {
	Run(ctx context.Context, p wbtruntime.RunParams) (wbtruntime.Run, error)
}

// runnerStarter adapts the runtime Runner to presence.RunStarter. [F1209-32]
type runnerStarter struct {
	run presenceRunner
}

// newRunnerStarter returns the starter for r. For r == nil it returns an
// untyped nil interface (NOT an interface wrapping a nil pointer), so presence
// sees "no starter" and answers runtime_unavailable instead of panicking on a
// nil dereference. [F1209-32]
func newRunnerStarter(r *wbtruntime.Runner) presence.RunStarter {
	if r == nil {
		return nil
	}
	return runnerStarter{run: r}
}

// Run starts one conversation turn. Budget: MaxTurns 4, MaxDuration 60s,
// MaxCostMicroUSD 0 (spec sprint-talk-c line 62). [F1209-32]
func (s runnerStarter) Run(
	ctx context.Context, sessionID uuid.UUID, text string, history []wbtruntime.ChatMessage,
) (wbtruntime.Run, error) {
	run, err := s.run.Run(ctx, wbtruntime.RunParams{
		Trigger:           wbtruntime.Trigger{Type: "user_intent"},
		Principal:         wbtruntime.Principal{Kind: "user", ID: "web"},
		Budget:            wbtruntime.Budget{MaxTurns: 4, MaxDuration: 60 * time.Second},
		PresenceSessionID: &sessionID,
		Objective:         text,
		History:           history,
	})
	if err != nil {
		return run, fmt.Errorf("presence: runner: %w", err)
	}
	return run, nil
}

// registerPresence mounts the presence routes on api, so the group's auth
// middleware guards both the POST and the WebSocket handshake. main.go calls
// it with newRunnerStarter(runner). [F1209-32]
func registerPresence(api *echo.Group, starter presence.RunStarter, allowedOrigins string) {
	presence.RegisterRoutes(api, presence.Config{
		Starter:          starter,
		AllowedOrigins:   allowedOrigins,
		CredentialExpiry: sessionCredentialExpiry,
	})
}

// sessionCredentialExpiry reports when the session cookie that authorised r
// expires, so a WebSocket opened with it closes no later than the cookie.
// An X-API-Key request wins over the cookie in APIKeyMiddleware and has no
// expiry here: the key is read at startup, so changing it means a restart,
// which closes every socket. [SE229-02]
func sessionCredentialExpiry(r *http.Request) (time.Time, bool) {
	if r.Header.Get("X-API-Key") != "" {
		return time.Time{}, false
	}
	ck, err := r.Cookie(apimw.WbtSessionCookie)
	if err != nil {
		return time.Time{}, false
	}
	return auth.SessionExpiresAt(ck.Value)
}
