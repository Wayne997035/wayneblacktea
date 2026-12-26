package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// jpegOf is a w x h JPEG made on the spot.
func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

// imageEnv is newEnv with pictures switched on or off.
func imageEnv(t *testing.T, cfg Config, on bool) *testEnv {
	t.Helper()
	env := newEnv(t, cfg)
	env.hub.SetImages(on)
	return env
}

// images sends one request to /presence/images and returns status and body.
// The wrapped reader leaves Content-Length unset.
func (e *testEnv) images(method string, h http.Header, contentType string, body []byte) (int, string) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		r = struct{ io.Reader }{bytes.NewReader(body)}
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.srv.URL+"/api/presence/images", r)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s images: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		e.t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(out))
}

func (e *testEnv) postImage(contentType string, body []byte) (int, string) {
	e.t.Helper()
	return e.images(http.MethodPost, apiKeyHeader(), contentType, body)
}

// upload stores one picture and returns its id.
func (e *testEnv) upload(data []byte) string {
	e.t.Helper()
	code, body := e.postImage("image/jpeg", data)
	var out struct {
		ImageID string `json:"image_id"`
	}
	if code != http.StatusCreated || json.Unmarshal([]byte(body), &out) != nil {
		e.t.Fatalf("upload = %d %s, want 201", code, body)
	}
	if _, err := uuid.Parse(out.ImageID); err != nil {
		e.t.Fatalf("image_id %q is not a UUID", out.ImageID)
	}
	return out.ImageID
}

func wantResponse(t *testing.T, code int, body string, wantCode int, wantBody string) {
	t.Helper()
	if code != wantCode || body != wantBody {
		t.Errorf("response = %d %s, want %d %s", code, body, wantCode, wantBody)
	}
}

// [F1224-530] The upload route and the question whether pictures can be seen.
func TestPresenceImages_Upload(t *testing.T) {
	data := jpegOf(t, 8, 8)

	t.Run("off", func(t *testing.T) {
		env := imageEnv(t, Config{}, false)
		code, body := env.images(http.MethodGet, apiKeyHeader(), "", nil)
		wantResponse(t, code, body, http.StatusOK, `{"enabled":false}`)
		code, body = env.postImage("image/jpeg", data)
		wantResponse(t, code, body, http.StatusServiceUnavailable, `{"error":"image_unavailable"}`)
	})
	t.Run("on", func(t *testing.T) {
		env := imageEnv(t, Config{}, true)
		code, body := env.images(http.MethodGet, apiKeyHeader(), "", nil)
		wantResponse(t, code, body, http.StatusOK, `{"enabled":true}`)
		if a, b := env.upload(data), env.upload(data); a == b {
			t.Errorf("two uploads got the same id %s", a)
		}
	})
	t.Run("credentials", func(t *testing.T) {
		env := imageEnv(t, Config{}, true)
		code, body := env.images(http.MethodPost, http.Header{}, "image/jpeg", data)
		wantResponse(t, code, body, http.StatusUnauthorized, `{"error":"unauthorized"}`)
		h := cookieHeader()
		h.Set("Origin", "https://evil.example")
		code, body = env.images(http.MethodPost, h, "image/jpeg", data)
		wantResponse(t, code, body, http.StatusForbidden, `{"error":"bad_origin"}`)
	})
	t.Run("rate limit", func(t *testing.T) {
		env := imageEnv(t, Config{}, true)
		for i := 1; i <= 8; i++ {
			want := http.StatusCreated
			if i > 5 {
				want = http.StatusTooManyRequests
			}
			if code, body := env.postImage("image/jpeg", data); code != want {
				t.Errorf("post %d = %d %s, want %d", i, code, body, want)
			}
		}
		for i := 1; i <= 8; i++ {
			if code, _ := env.images(http.MethodGet, apiKeyHeader(), "", nil); code != http.StatusOK {
				t.Errorf("get %d = %d, want 200", i, code)
			}
		}
	})
}
