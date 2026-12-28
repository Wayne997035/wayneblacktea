package presence

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"go/parser"
	"go/token"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/runtime"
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
func withDimensions(t *testing.T, data []byte, w, h uint16) []byte {
	t.Helper()
	at := bytes.Index(data, []byte{0xFF, 0xC0})
	if at < 0 {
		t.Fatal("no SOF0 marker")
	}
	out := slices.Clone(data)
	binary.BigEndian.PutUint16(out[at+5:], h)
	binary.BigEndian.PutUint16(out[at+7:], w)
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
		"too many scans":       {"image/jpeg", withScans(good, maxScans), 415, unsupported}, // [F1224-785]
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
	t.Run("most scans accepted", func(t *testing.T) {
		imageEnv(t, Config{}, true).upload(withScans(good, maxScans-1))
	})
}

// withScans is data, a JPEG of one scan, with n more scan headers. They follow its
// end, where the decoder does not look: only counting them can refuse the picture.
func withScans(data []byte, n int) []byte {
	return slices.Concat(data, bytes.Repeat([]byte{0xff, 0xda}, n))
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

// imageRecorder is a recorder that also takes pictures.
type imageRecorder struct {
	recorder

	imu    sync.Mutex
	images []llm.Image
	plain  int // calls of Run, without a picture
}

func newImageRecorder() *imageRecorder {
	return &imageRecorder{recorder: recorder{fn: echoAnswers}}
}

func (r *imageRecorder) Run(
	ctx context.Context, id uuid.UUID, text string, hist []runtime.ChatMessage,
) (runtime.Run, error) {
	r.imu.Lock()
	r.plain++
	r.imu.Unlock()
	return r.recorder.Run(ctx, id, text, hist)
}

func (r *imageRecorder) RunWithImage(
	ctx context.Context, id uuid.UUID, text string, hist []runtime.ChatMessage, img llm.Image,
) (runtime.Run, error) {
	r.imu.Lock()
	r.images = append(r.images, img)
	r.imu.Unlock()
	return r.recorder.Run(ctx, id, text, hist)
}

// image is the picture of the n-th call that carried one, from 1.
func (r *imageRecorder) image(n int) llm.Image {
	r.imu.Lock()
	defer r.imu.Unlock()
	if n > len(r.images) {
		return llm.Image{}
	}
	return r.images[n-1]
}

// seen reports how many calls carried a picture and how many did not.
func (r *imageRecorder) seen() (withImage, plain int) {
	r.imu.Lock()
	defer r.imu.Unlock()
	return len(r.images), r.plain
}

func sendImageText(t *testing.T, conn *websocket.Conn, text, imageID string) {
	t.Helper()
	sendFrame(t, conn, frameUserText, map[string]string{"text": text, "image_id": imageID})
}

func askImage(t *testing.T, conn *websocket.Conn, text, imageID string) rframe {
	t.Helper()
	sendImageText(t, conn, text, imageID)
	return resultOf(t, readRun(t, conn))
}

// [F1224-533] A question with a picture goes to RunWithImage with that picture.
func TestPresenceImages_QuestionCarriesImage(t *testing.T) {
	starter := newImageRecorder()
	env := imageEnv(t, Config{Starter: starter}, true)
	conn, _ := env.mustConnect()
	imageID := env.upload(jpegOf(t, 24, 10))

	wantResult(t, askImage(t, conn, "how much is this?", imageID), map[string]any{"status": string(runtime.StatusCompleted)})
	if with, plain := starter.seen(); with != 1 || plain != 0 {
		t.Fatalf("calls = %d with a picture, %d without, want 1 and 0", with, plain)
	}
	img := starter.image(1)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil || img.MediaType != "image/jpeg" || cfg.Width != 24 || cfg.Height != 10 {
		t.Errorf("picture = %s %dx%d (%v), want the uploaded 24x10 jpeg", img.MediaType, cfg.Width, cfg.Height, err)
	}
	if q := starter.question(1); q != "how much is this?" {
		t.Errorf("question = %q, want it unchanged", q)
	}

	ask(t, conn, "thanks")
	ask(t, conn, "again")
	askImage(t, conn, "an empty id is no picture", "")
	if with, plain := starter.seen(); with != 1 || plain != 3 {
		t.Errorf("calls = %d with a picture, %d without, want 1 and 3", with, plain)
	}
	wantResult(t, askImage(t, conn, "look once more", imageID), map[string]any{"status": string(runtime.StatusCompleted)})
	if with, _ := starter.seen(); with != 2 {
		t.Errorf("calls with a picture = %d, want 2: an id can be used again", with)
	}
}

// wantRefused sends a question with a picture and reads its single rejection.
func wantRefused(t *testing.T, conn *websocket.Conn, text, imageID, code string) {
	t.Helper()
	sendImageText(t, conn, text, imageID)
	f := readFrame(t, conn)
	if f.Type != frameResult {
		t.Fatalf("frame = %s, want the rejection", f.raw)
	}
	wantResult(t, f, map[string]any{"status": statusRejected, "error_code": code, "retry": false})
}

// [F1224-533] A refused question with a picture calls no model, and the
// picture is never silently left out.
func TestPresenceImages_RejectedCodes(t *testing.T) {
	data := jpegOf(t, 8, 8)
	// run connects, lets refuse send its refused message, then asks a plain one.
	run := func(t *testing.T, cfg Config, on bool, refuse func(*testEnv, *websocket.Conn)) {
		t.Helper()
		starter := newImageRecorder()
		if cfg.Starter == nil {
			cfg.Starter = starter
		}
		env := imageEnv(t, cfg, on)
		conn, _ := env.mustConnect()
		refuse(env, conn)
		if n := env.hub.routes.images.adopted(); n != 0 { // [F1224-534]
			t.Errorf("a refused message counted %d times against the day", n)
		}
		if n := starter.calls(); n != 0 {
			t.Errorf("starter called %d times by a refused message, want 0", n)
		}
		wantResult(t, ask(t, conn, "plain"), map[string]any{"status": string(runtime.StatusCompleted)})
	}

	for name, imageID := range map[string]string{"unknown id": uuid.NewString(), "not a uuid": "../etc/passwd"} {
		t.Run(name, func(t *testing.T) {
			run(t, Config{}, true, func(_ *testEnv, conn *websocket.Conn) {
				wantRefused(t, conn, "what is it?", imageID, "image_expired")
			})
		})
	}
	t.Run("expired", func(t *testing.T) {
		run(t, Config{ImageTTL: 30 * time.Millisecond}, true, func(env *testEnv, conn *websocket.Conn) {
			imageID := env.upload(data)
			waitFor(t, "expiry", func() bool { return !env.hub.routes.images.has(uuid.MustParse(imageID)) })
			wantRefused(t, conn, "what is it?", imageID, "image_expired")
		})
	})
	t.Run("off", func(t *testing.T) {
		run(t, Config{}, false, func(_ *testEnv, conn *websocket.Conn) {
			wantRefused(t, conn, "what is it?", uuid.NewString(), "image_unavailable")
		})
	})
	t.Run("blank text", func(t *testing.T) {
		run(t, Config{}, true, func(env *testEnv, conn *websocket.Conn) {
			wantRefused(t, conn, "  ", env.upload(data), "invalid_text")
		})
	})
	t.Run("starter takes no pictures", func(t *testing.T) {
		plain := &recorder{fn: echoAnswers}
		run(t, Config{Starter: plain}, true, func(env *testEnv, conn *websocket.Conn) {
			wantRefused(t, conn, "what is it?", env.upload(data), "image_unavailable")
			if n := plain.calls(); n != 0 {
				t.Errorf("starter called %d times by a refused message, want 0", n)
			}
		})
	})
	t.Run("busy", func(t *testing.T) {
		starter := newImageRecorder()
		started, release := make(chan struct{}), make(chan struct{})
		starter.fn = func(n int, _ []runtime.ChatMessage) (runtime.Run, error) {
			if n == 1 {
				close(started)
				<-release
			}
			return completedRun("done", 1), nil
		}
		env := imageEnv(t, Config{Starter: starter}, true)
		conn, _ := env.mustConnect()
		imageID := env.upload(data)
		sendText(t, conn, "first")
		await(t, started, "the first run")
		if f := readFrame(t, conn); f.state() != StateReasoning {
			t.Fatalf("frame = %s, want REASONING", f.raw)
		}
		wantRefused(t, conn, "what is it?", imageID, "busy")
		if n := env.hub.routes.images.adopted(); n != 0 {
			t.Errorf("a refused message counted %d times against the day", n)
		}
		close(release)
		readRun(t, conn)
		if with, _ := starter.seen(); with != 0 {
			t.Errorf("calls with a picture = %d, want 0", with)
		}
	})
}

// [F1224-532] Neither the picture nor its id reaches the stored row or the log,
// and images.go has no way to store either.
func TestPresenceImages_NothingPersisted(t *testing.T) {
	logs := captureLog(t)
	st := newStore(t)
	starter := newImageRecorder()
	env := imageEnv(t, Config{Starter: starter, Store: st}, true)
	conn, id := env.mustConnect()
	data := jpegOf(t, 32, 32)
	imageID := env.upload(data)
	askImage(t, conn, "what is it?", imageID)

	rec, ok := row(t, st, id)
	if !ok || len(rec.Turns) != 1 {
		t.Fatalf("row = %v %+v, want the one turn", ok, rec)
	}
	stored, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	secrets := []string{imageID}
	for _, b := range [][]byte{data, starter.image(1).Data} {
		if len(b) < 30 {
			t.Fatalf("picture of %d bytes, the check would be empty", len(b))
		}
		secrets = append(secrets, base64.StdEncoding.EncodeToString(b)[:40])
	}
	for _, secret := range secrets {
		if strings.Contains(string(stored), secret) {
			t.Errorf("the row holds %q: %s", secret, stored)
		}
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds %q: %s", secret, logs.String())
		}
	}

	f, err := parser.ParseFile(token.NewFileSet(), "images.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse images.go: %v", err)
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatalf("import: %v", err)
		}
		if path == "os" || path == "database/sql" || strings.HasSuffix(path, "/internal/presence/store") {
			t.Errorf("images.go imports %s", path)
		}
	}
}

// exifSegment is an APP1 segment holding sentinel.
func exifSegment(sentinel string) []byte {
	body := append([]byte("Exif\x00\x00"), sentinel...)
	length := uint16(2) // the length field counts itself
	for range body {
		length++
	}
	return append(binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, length), body...)
}

// [F1224-531] What the model gets is a re-encoded picture: no position data and
// nothing appended to the file.
func TestPresenceImages_StripsMetadata(t *testing.T) {
	const inside, after = "SENTINEL-EXIF-5b1d", "SENTINEL-TAIL-83aa"
	plain := jpegOf(t, 16, 12)
	dirty := slices.Concat(plain[:2], exifSegment(inside), plain[2:], []byte(after))
	if _, err := jpeg.Decode(bytes.NewReader(dirty)); err != nil {
		t.Fatalf("the test picture does not decode: %v", err)
	}

	starter := newImageRecorder()
	env := imageEnv(t, Config{Starter: starter}, true)
	conn, _ := env.mustConnect()
	askImage(t, conn, "what is this?", env.upload(dirty))

	got := starter.image(1).Data
	for _, secret := range [][]byte{[]byte(inside), []byte(after), {0xFF, 0xE1}} {
		if bytes.Contains(got, secret) {
			t.Errorf("the model's copy still holds %q", secret)
		}
	}
	img, err := jpeg.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("the model's copy does not decode: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 16 || b.Dy() != 12 {
		t.Errorf("size = %dx%d, want 16x12", b.Dx(), b.Dy())
	}
}

func (s *imageStore) adopted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

func (s *imageStore) setNow(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = func() time.Time { return t }
}

// [F1224-534] A hundred pictures a day, the day being Taipei's.
func TestPresenceImages_DailyLimit(t *testing.T) {
	taipei := time.FixedZone("Asia/Taipei", 8*60*60)
	lateNight := time.Date(2026, 12, 26, 23, 59, 0, 0, taipei) // 15:59 UTC
	morning := time.Date(2026, 12, 27, 0, 1, 0, 0, taipei)     // 16:01 UTC, the same UTC day

	starter, strong := newImageRecorder(), newImageRecorder()
	env := imageEnv(t, Config{Starter: starter, Retry: strong}, true)
	store := env.hub.routes.images
	store.setNow(lateNight)
	conn, _ := env.mustConnect()
	imageID := env.upload(jpegOf(t, 8, 8))

	var last rframe
	for i := 1; i <= 100; i++ {
		if last = askImage(t, conn, "again", imageID); last.str("status") != string(runtime.StatusCompleted) {
			t.Fatalf("question %d = %s", i, last.raw)
		}
	}
	refused(t, conn, last.str("turn_id"), "image_daily_limit")
	if n := strong.calls(); n != 0 {
		t.Errorf("stronger model called %d times over the limit, want 0", n)
	}
	wantRefused(t, conn, "one too many", imageID, "image_daily_limit")
	if with, plain := starter.seen(); with != 100 || plain != 0 {
		t.Errorf("calls = %d with a picture, %d without, want 100 and 0", with, plain)
	}

	store.setNow(morning)
	next := askImage(t, conn, "next day", imageID)
	wantResult(t, next, map[string]any{"status": string(runtime.StatusCompleted)})
	wantResult(t, retryTurn(t, conn, next.str("turn_id")), map[string]any{"status": string(runtime.StatusCompleted)})
	if n := store.adopted(); n != 2 {
		t.Errorf("counted %d today, want 2: a re-answer is one look", n)
	}
}

// [F1224-535] The stronger model re-answers with the same picture, or says it
// is gone; it never answers from the text alone.
func TestPresenceImages_RetryCarriesImage(t *testing.T) {
	setup := func(t *testing.T, cfg Config) (*imageRecorder, *imageRecorder, *testEnv, *websocket.Conn) {
		t.Helper()
		normal, strong := newImageRecorder(), newImageRecorder()
		cfg.Starter, cfg.Retry = normal, strong
		env := imageEnv(t, cfg, true)
		conn, _ := env.mustConnect()
		return normal, strong, env, conn
	}

	t.Run("same picture and question", func(t *testing.T) {
		normal, strong, env, conn := setup(t, Config{})
		first := askImage(t, conn, "total?", env.upload(jpegOf(t, 20, 30)))
		wantResult(t, first, map[string]any{"can_reanswer": true})
		wantResult(t, retryTurn(t, conn, first.str("turn_id")),
			map[string]any{"status": string(runtime.StatusCompleted), "retry": true, "version": 2})
		if with, plain := strong.seen(); with != 1 || plain != 0 {
			t.Fatalf("stronger model = %d with a picture, %d without, want 1 and 0", with, plain)
		}
		if !bytes.Equal(strong.image(1).Data, normal.image(1).Data) {
			t.Error("the stronger model got another picture")
		}
		if q := strong.question(1); q != "total?" {
			t.Errorf("question = %q, want total?", q)
		}
	})
	t.Run("expired", func(t *testing.T) {
		normal, strong, env, conn := setup(t, Config{ImageTTL: 500 * time.Millisecond})
		imageID := env.upload(jpegOf(t, 8, 8))
		first := askImage(t, conn, "total?", imageID)
		waitFor(t, "expiry", func() bool { return !env.hub.routes.images.has(uuid.MustParse(imageID)) })
		refused(t, conn, first.str("turn_id"), "image_expired")
		if n := strong.calls(); n != 0 {
			t.Errorf("stronger model called %d times, want 0", n)
		}
		ask(t, conn, "and now?")
		if hist := normal.history(2); len(hist) != 2 || hist[1].Content != "a1" {
			t.Errorf("history = %+v, want the first answer kept", hist)
		}
	})
	t.Run("without a picture", func(t *testing.T) {
		_, strong, _, conn := setup(t, Config{})
		first := ask(t, conn, "no picture")
		wantResult(t, retryTurn(t, conn, first.str("turn_id")), map[string]any{"status": string(runtime.StatusCompleted)})
		if with, plain := strong.seen(); with != 0 || plain != 1 {
			t.Errorf("stronger model = %d with a picture, %d without, want 0 and 1", with, plain)
		}
	})
}

// heldImages holds every run with a picture until it is stopped.
type heldImages struct {
	*imageRecorder

	h *held
}

func (s heldImages) RunWithImage(
	ctx context.Context, _ uuid.UUID, _ string, _ []runtime.ChatMessage, _ llm.Image,
) (runtime.Run, error) {
	return s.h.stoppable(ctx)
}

// [F1224-536] Later turns, the stored summary and a reload know a question had
// a picture, without pretending it can still be seen.
func TestPresenceImages_HistoryAndSummary(t *testing.T) {
	const note = "(This message had an image you can no longer see. " +
		"If the answer depends on it, ask for it again.) "

	t.Run("history and reload", func(t *testing.T) {
		starter := newImageRecorder()
		env := imageEnv(t, Config{Starter: starter, Retry: newImageRecorder(), Store: newStore(t)}, true)
		conn, id := env.mustConnect()
		first := askImage(t, conn, "total?", env.upload(jpegOf(t, 8, 8)))
		ask(t, conn, "and the date?")
		wantHistory(t, starter.history(2), userMsg(note+"total?"), botMsg("a1"))
		ask(t, conn, "third")
		wantHistory(t, starter.history(3),
			userMsg(note+"total?"), botMsg("a1"), userMsg("and the date?"), botMsg("a2"))

		env.leave(conn, id)
		conn, frames := env.resume(id)
		summary := summaryOf(t, frames)
		if len(summary) != 3 {
			t.Fatalf("summary = %+v, want 3 turns", summary)
		}
		one, _ := summary[0].(map[string]any)
		two, _ := summary[1].(map[string]any)
		if one["image"] != true || one["user"] != "total?" {
			t.Errorf("first turn = %+v, want image true and the question unchanged", one)
		}
		if _, ok := two["image"]; ok {
			t.Errorf("second turn = %+v, want no image key", two)
		}
		ask(t, conn, "after reload")
		if hist := starter.history(4); len(hist) == 0 || hist[0] != userMsg(note+"total?") {
			t.Errorf("history after reload = %+v, want the note on the first question", hist)
		}
		refused(t, conn, first.str("turn_id"), errCodeReanswerUnavailable)
	})
	t.Run("stopped question is forgotten", func(t *testing.T) {
		starter := heldImages{imageRecorder: newImageRecorder(), h: newHeld()}
		st := newStore(t)
		env := imageEnv(t, Config{Starter: starter, Store: st}, true)
		conn, id := env.mustConnect()
		imageID := env.upload(jpegOf(t, 8, 8))
		startRun(t, conn, starter.h, func() { sendImageText(t, conn, "never mind", imageID) })
		sendInterrupt(t, conn)
		stopped(t, conn, false)
		ask(t, conn, "next")
		if hist := starter.history(1); len(hist) != 0 {
			t.Errorf("history = %+v, want empty", hist)
		}
		rec, ok := row(t, st, id)
		if !ok || len(rec.Turns) != 1 || rec.Turns[0].User != "next" || rec.Turns[0].Image {
			t.Errorf("row = %v %+v, want only the later turn", ok, rec.Turns)
		}
	})
}

// [F1224-660] A question refused for being over the message budget does not
// use up one of the day's looks at a picture.
func TestPresenceImages_RateLimitedKeepsDailyCount(t *testing.T) {
	env := imageEnv(t, Config{Starter: newImageRecorder()}, true)
	useMessageLimit(env)
	conn, _ := env.mustConnect()
	imageID := env.upload(jpegOf(t, 8, 8))
	for range 6 {
		wantResult(t, askImage(t, conn, "look", imageID), map[string]any{"status": string(runtime.StatusCompleted)})
	}
	wantRefused(t, conn, "look", imageID, "rate_limited")
	if n := env.hub.routes.images.adopted(); n != 6 {
		t.Errorf("counted %d today, want 6", n)
	}
}
