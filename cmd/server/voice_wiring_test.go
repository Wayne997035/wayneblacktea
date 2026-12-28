package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/Wayne997035/wayneblacktea/v3/internal/handler"
	apimw "github.com/Wayne997035/wayneblacktea/v3/internal/middleware"
	"github.com/Wayne997035/wayneblacktea/v3/internal/voice"
)

const (
	voicePath = "/api/voice"
	clipPath  = "/api/voice/transcriptions?lang=zh"
)

// countedVoice stands for the provider: every call is one paid request.
type countedVoice struct{ calls int }

func (v *countedVoice) Transcribe(context.Context, []byte, string, string) (string, error) {
	v.calls++
	return "ok", nil
}

// voiceApp is the voice routes behind the api group run() builds, with the
// global middleware when global is true.
func voiceApp(t *testing.T, tr voice.Transcriber, global bool) *echo.Echo {
	t.Helper()
	sessions := newRuntimeWiringStores(t).WebSession()
	e := echo.New()
	if global {
		useGlobalMiddleware(e, wiringOrigin)
	}
	api := e.Group("/api", apimw.APIKeyMiddleware(approvalKey, sessions, wiringOrigin, nil))
	registerSessionRoutes(e, api, handler.NewAuthSessionHandler(approvalKey, sessions, nil), passThrough)
	registerVoiceRoutes(api, tr)
	return e
}

// sendClip posts body; sized false leaves Content-Length unset.
func sendClip(
	e *echo.Echo, body []byte, sized bool, header map[string]string, cookies ...*http.Cookie,
) *httptest.ResponseRecorder {
	var r io.Reader = bytes.NewReader(body)
	if !sized {
		r = struct{ io.Reader }{r}
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, clipPath, r)
	req.Header.Set("Content-Type", "audio/webm")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

var voiceKey = map[string]string{"X-API-Key": approvalKey}

// [F1224-460] No key: the routes exist, say off, and nothing fails to start.
func TestVoiceWiring_NoKeyDisabled(t *testing.T) {
	for _, key := range []string{"", "  "} {
		tr := newVoiceTranscriber(key)
		if tr != nil {
			t.Fatalf("key %q: transcriber = %#v, want untyped nil", key, tr)
		}
		e := voiceApp(t, tr, true)
		get := personaRequest(e, http.MethodGet, voicePath, "", voiceKey)
		if get.Code != http.StatusOK || strings.TrimSpace(get.Body.String()) != `{"enabled":false}` {
			t.Errorf("GET = %d %s", get.Code, get.Body.String())
		}
		post := sendClip(e, []byte("a"), true, voiceKey)
		if post.Code != http.StatusServiceUnavailable || !strings.Contains(post.Body.String(), "voice_unavailable") {
			t.Errorf("POST = %d %s", post.Code, post.Body.String())
		}
	}
	on := personaRequest(voiceApp(t, newVoiceTranscriber("test-key"), false),
		http.MethodGet, voicePath, "", voiceKey)
	if on.Code != http.StatusOK || strings.TrimSpace(on.Body.String()) != `{"enabled":true}` {
		t.Errorf("GET with a key = %d %s, want enabled", on.Code, on.Body.String())
	}
}

// [F1224-460] run() mounts the routes on the api group, once.
func TestVoiceWiring_RunMountsRoutes(t *testing.T) {
	top, calls := sourceFunc(t, "main.go", "run")
	const want = `registerVoiceRoutes(api, newVoiceTranscriber(os.Getenv("GROQ_API_KEY")))`
	if !slices.Contains(top, want) {
		t.Errorf("run() has no top-level statement %q", want)
	}
	for name, n := range map[string]int{"registerVoiceRoutes": 1, "set api": 1} {
		if calls[name] != n {
			t.Errorf("run(): %s appears %d times, want %d", name, calls[name], n)
		}
	}
}

// [F1224-462] No credential and a foreign origin never reach the provider.
func TestVoiceTranscribe_AuthAndOrigin(t *testing.T) {
	provider := &countedVoice{}
	e := voiceApp(t, provider, true)
	if rec := sendClip(e, []byte("a"), true, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST without credential = %d, want 401", rec.Code)
	}
	if rec := personaRequest(e, http.MethodGet, voicePath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET without credential = %d, want 401", rec.Code)
	}
	login := personaRequest(e, http.MethodPost, "/api/session", "", voiceKey)
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login = %d %s, no cookie", login.Code, login.Body.String())
	}
	for _, origin := range []string{"http://evil.example", ""} {
		rec := sendClip(e, []byte("a"), true, map[string]string{"Origin": origin}, cookies...)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "bad_origin") {
			t.Errorf("origin %q = %d %s, want 403 bad_origin", origin, rec.Code, rec.Body.String())
		}
	}
	if provider.calls != 0 {
		t.Fatalf("provider called %d times, want 0", provider.calls)
	}
	good := sendClip(e, []byte("a"), true, map[string]string{"Origin": wiringOrigin}, cookies...)
	if good.Code != http.StatusOK || provider.calls != 1 {
		t.Errorf("control: cookie with its origin = %d calls %d, want 200 and 1", good.Code, provider.calls)
	}
}

// [F1224-462] Past a burst of 5 one IP gets 429; GET is not limited.
func TestVoiceTranscribe_RateLimited(t *testing.T) {
	provider := &countedVoice{}
	e := voiceApp(t, provider, false)
	var codes []int
	for range 8 {
		codes = append(codes, sendClip(e, []byte("a"), true, voiceKey).Code)
	}
	want := []int{200, 200, 200, 200, 200, 429, 429, 429}
	if !slices.Equal(codes, want) || provider.calls != 5 {
		t.Errorf("codes = %v calls = %d, want %v and 5", codes, provider.calls, want)
	}
	for range 10 {
		if rec := personaRequest(e, http.MethodGet, voicePath, "", voiceKey); rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, want 200", rec.Code)
		}
	}
}

// [F1224-463] The global body limit (1,000,000 bytes) is under this route's
// own cap. Neither size reaches the provider.
func TestVoiceTranscribe_RejectsBadInput(t *testing.T) {
	big := make([]byte, 1_000_001)
	for name, sized := range map[string]bool{"without length": false, "with length": true} {
		t.Run(name, func(t *testing.T) {
			provider := &countedVoice{}
			rec := sendClip(voiceApp(t, provider, true), big, sized, voiceKey)
			if rec.Code != http.StatusRequestEntityTooLarge || provider.calls != 0 {
				t.Errorf("= %d calls %d, want 413 and 0", rec.Code, provider.calls)
			}
			// With a length the global limit answers, in its own words.
			if got := strings.TrimSpace(rec.Body.String()); !sized && got != `{"error":"audio_too_large"}` {
				t.Errorf("body = %s", got)
			}
		})
	}
}
