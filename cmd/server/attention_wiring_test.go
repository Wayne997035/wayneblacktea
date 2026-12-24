package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v2/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v2/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v2/internal/storage"
	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

const mutesPath = "/api/attention/mutes"

type attentionServer struct {
	e *echo.Echo
	// svc is the service handed to wireNotices, the one get_progress keeps.
	svc *today.Service
}

// attentionApp is the today and mute routes behind the api group run() builds,
// over real stores and in run()'s order.
func attentionApp(t *testing.T, stores storage.ServerStores, mutationRL echo.MiddlewareFunc) attentionServer {
	t.Helper()
	e := echo.New()
	sessions := stores.WebSession()
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), passThrough)
	svc := today.New(stores.GTD(), stores.Proposal())
	registerTodayRoutes(e, api, handler.NewTodayHandler(wireNotices(svc, stores)))
	registerAttentionRoutes(api, handler.NewAttentionHandler(stores.AttentionMute(), nil), mutationRL)
	return attentionServer{e: e, svc: svc}
}

// [F1224-482] All three routes need a credential, and a cookie write its origin.
func TestAttentionRoutes_RequireAuth(t *testing.T) {
	e := attentionApp(t, wiringStores(t), passThrough).e
	key := map[string]string{"X-API-Key": approvalKey}
	const forever = `{"key":"kind:due","mode":"forever"}`
	const other = `{"key":"kind:setup","mode":"forever"}`
	const one = mutesPath + "/kind%3Adue"
	if rec := personaRequest(e, http.MethodPost, mutesPath, forever, key); rec.Code != http.StatusNoContent {
		t.Fatalf("POST with key = %d %s, want 204", rec.Code, rec.Body)
	}
	for method, path := range map[string]string{
		http.MethodGet: mutesPath, http.MethodPost: mutesPath, http.MethodDelete: one,
	} {
		if rec := personaRequest(e, method, path, other, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credential = %d, want 401", method, rec.Code)
		}
	}

	login := personaRequest(e, http.MethodPost, "/api/session", "", key)
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body)
	}
	evil := map[string]string{"Origin": "http://evil.example"}
	for method, path := range map[string]string{http.MethodPost: mutesPath, http.MethodDelete: one} {
		rec := personaRequest(e, method, path, other, evil, cookies...)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "bad_origin") {
			t.Errorf("%s from a wrong origin = %d %s, want 403 bad_origin", method, rec.Code, rec.Body)
		}
	}
	list := personaRequest(e, http.MethodGet, mutesPath, "", key)
	if body := list.Body.String(); strings.Count(body, `"key"`) != 1 || !strings.Contains(body, `"key":"kind:due"`) {
		t.Errorf("mutes = %s, want only kind:due", body)
	}
	good := personaRequest(e, http.MethodPost, mutesPath, other,
		map[string]string{"Origin": wiringOrigin}, cookies...)
	if good.Code != http.StatusNoContent {
		t.Errorf("control: cookie with its origin = %d %s, want 204", good.Code, good.Body)
	}
}

// [F1224-482] The writes go through the mutation limiter, the list does not.
func TestAttentionRoutes_WritesAreRateLimited(t *testing.T) {
	limited := 0
	e := attentionApp(t, wiringStores(t), func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			limited++
			return next(c)
		}
	}).e
	key := map[string]string{"X-API-Key": approvalKey}
	for _, step := range []struct {
		method, path, body string
		status, calls      int
	}{
		{http.MethodGet, mutesPath, "", http.StatusOK, 0},
		{http.MethodPost, mutesPath, `{"key":"kind:due","mode":"forever"}`, http.StatusNoContent, 1},
		{http.MethodDelete, mutesPath + "/kind%3Adue", "", http.StatusNoContent, 2},
	} {
		rec := personaRequest(e, step.method, step.path, step.body, key)
		if rec.Code != step.status || limited != step.calls {
			t.Errorf("%s = %d limiter calls = %d, want %d and %d",
				step.method, rec.Code, limited, step.status, step.calls)
		}
	}
}
