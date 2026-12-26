package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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

// withDimensions rewrites the frame header of a baseline JPEG and cuts the file
// right after the scan header: the header can be read, the pixels cannot.
func withDimensions(t *testing.T, data []byte, w, h int) []byte {
	t.Helper()
	at := bytes.Index(data, []byte{0xFF, 0xC0})
	if at < 0 {
		t.Fatal("no SOF0 marker")
	}
	out := slices.Clone(data)
	out[at+5], out[at+6] = byte(h>>8), byte(h)
	out[at+7], out[at+8] = byte(w>>8), byte(w)
	scan := bytes.Index(out, []byte{0xFF, 0xDA})
	if scan < 0 {
		t.Fatal("no SOS marker")
	}
	return out[:scan+2+int(out[scan+2])<<8+int(out[scan+3])]
}

// [F1224-531] Only a real JPEG within the limits is kept, and its size is read
// before the whole picture is decoded.
func TestPresenceImages_RejectsBadInput(t *testing.T) {
	good := jpegOf(t, 8, 8)
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatalf("png: %v", err)
	}
	const unsupported = `{"error":"unsupported_image"}`
	const tooLarge = `{"error":"image_too_large"}`
	for name, tc := range map[string]struct {
		contentType string
		body        []byte
		status      int
		want        string
	}{
		"png bytes":            {"image/jpeg", pngData.Bytes(), 415, unsupported},
		"wrong type":           {"image/png", good, 415, unsupported},
		"no type":              {"", good, 415, unsupported},
		"truncated":            {"image/jpeg", good[:len(good)-20], 415, unsupported},
		"empty":                {"image/jpeg", []byte{}, 400, `{"error":"invalid_request"}`},
		"one byte too many":    {"image/jpeg", make([]byte, 1_000_001), 413, tooLarge},
		"too wide":             {"image/jpeg", jpegOf(t, 1569, 1), 413, tooLarge},
		"too tall":             {"image/jpeg", jpegOf(t, 1, 1569), 413, tooLarge},
		"huge header, no data": {"image/jpeg", withDimensions(t, good, 4000, 4000), 413, tooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			env := imageEnv(t, Config{}, true)
			code, body := env.postImage(tc.contentType, tc.body)
			wantResponse(t, code, body, tc.status, tc.want)
		})
	}
	t.Run("largest accepted", func(t *testing.T) {
		imageEnv(t, Config{}, true).upload(jpegOf(t, 1568, 1568))
	})
}

// has reports whether the store still holds id, without using it.
func (s *imageStore) has(id uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entries[id]
	return ok
}

func (s *imageStore) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

// [F1224-532] A picture lives in memory until it has not been used for the TTL,
// and all of them together stay within the cap.
func TestPresenceImages_ExpireAndEvict(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		env := imageEnv(t, Config{ImageTTL: time.Second}, true)
		store := env.hub.routes.images
		data := jpegOf(t, 8, 8)
		idle, used := uuid.MustParse(env.upload(data)), uuid.MustParse(env.upload(data))
		for range 8 {
			time.Sleep(200 * time.Millisecond)
			if _, code := store.take(used); code != "" {
				t.Fatalf("take of a picture in use = %s", code)
			}
		}
		if store.has(idle) {
			t.Error("the unused picture is still held after the TTL")
		}
		if !store.has(used) {
			t.Error("the picture in use was dropped")
		}
		waitFor(t, "expiry of the picture no longer used", func() bool { return !store.has(used) })
		if n := store.size(); n != 0 {
			t.Errorf("size = %d after everything expired, want 0", n)
		}
	})
	t.Run("cap", func(t *testing.T) {
		store := newImageStore(0)
		data := make([]byte, 12<<20)
		first, second := store.put(data), store.put(data)
		if _, code := store.take(first); code != "" {
			t.Fatalf("take = %s", code)
		}
		third := store.put(data)
		if !store.has(first) || store.has(second) || !store.has(third) {
			t.Errorf("held = first %v second %v third %v, want only the second dropped",
				store.has(first), store.has(second), store.has(third))
		}
		if n := store.size(); n > 32<<20 {
			t.Errorf("size = %d, over 32 MiB", n)
		}
	})
}
