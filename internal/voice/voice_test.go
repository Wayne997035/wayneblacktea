package voice

import (
	"bytes"
	"context"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
)

// countingTranscriber stands for the provider: every call is one paid request.
type countingTranscriber struct {
	calls       int
	contentType string
}

func (f *countingTranscriber) Transcribe(_ context.Context, _ []byte, contentType, _ string) (string, error) {
	f.calls++
	f.contentType = contentType
	return "ok", nil
}

// lockedBuffer collects log output.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

func voiceEcho(t Transcriber) *echo.Echo {
	e := echo.New()
	h := NewHandler(t)
	e.GET("/api/voice", h.Status)
	e.POST("/api/voice/transcriptions", h.Transcribe)
	return e
}

// post sends one clip. The wrapped reader leaves Content-Length unset.
func post(ctx context.Context, e *echo.Echo, query, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/voice/transcriptions"+query,
		struct{ io.Reader }{bytes.NewReader(body)})
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func wantJSON(t *testing.T, rec *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != status || got != body {
		t.Errorf("response = %d %s, want %d %s", rec.Code, got, status, body)
	}
}

// [F1224-460] Without a Transcriber the feature reports itself off.
func TestVoiceStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		transcriber Transcriber
		want        string
	}{
		"off": {nil, `{"enabled":false}`},
		"on":  {&countingTranscriber{}, `{"enabled":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			voiceEcho(tc.transcriber).ServeHTTP(rec,
				httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/voice", nil))
			wantJSON(t, rec, http.StatusOK, tc.want)
		})
	}
	wantJSON(t, post(context.Background(), voiceEcho(nil), "?lang=zh", "audio/webm", []byte("a")),
		http.StatusServiceUnavailable, `{"error":"voice_unavailable"}`)
}

// [F1224-463] Bad input never reaches the provider.
func TestVoiceTranscribe_RejectsBadInput(t *testing.T) {
	clip := []byte("clip")
	for name, tc := range map[string]struct {
		query, contentType string
		body               []byte
		status             int
		code               string
	}{
		"no lang":          {"", "audio/webm", clip, 400, "invalid_request"},
		"unknown lang":     {"?lang=xx", "audio/webm", clip, 400, "invalid_request"},
		"lang before type": {"?lang=xx", "text/plain", clip, 400, "invalid_request"},
		"text":             {"?lang=zh", "text/plain", clip, 415, "unsupported_audio"},
		"other audio":      {"?lang=zh", "audio/wav", clip, 415, "unsupported_audio"},
		"no type":          {"?lang=zh", "", clip, 415, "unsupported_audio"},
		"broken type":      {"?lang=zh", "audio/webm; =", clip, 415, "unsupported_audio"},
		"empty body":       {"?lang=zh", "audio/webm", nil, 400, "invalid_request"},
		"1 MiB plus one":   {"?lang=zh", "audio/webm", make([]byte, 1<<20+1), 413, "audio_too_large"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &countingTranscriber{}
			rec := post(context.Background(), voiceEcho(fake), tc.query, tc.contentType, tc.body)
			wantJSON(t, rec, tc.status, `{"error":"`+tc.code+`"}`)
			if fake.calls != 0 {
				t.Errorf("provider called %d times, want 0", fake.calls)
			}
		})
	}
	for contentType, want := range map[string]string{
		"audio/webm;codecs=opus": "audio/webm", "Audio/MP4": "audio/mp4", "audio/ogg": "audio/ogg",
	} {
		t.Run("accepts "+contentType, func(t *testing.T) {
			fake := &countingTranscriber{}
			rec := post(context.Background(), voiceEcho(fake), "?lang=en", contentType, make([]byte, 1<<20))
			wantJSON(t, rec, http.StatusOK, `{"text":"ok"}`)
			if fake.calls != 1 || fake.contentType != want {
				t.Errorf("calls = %d type = %q, want 1 and %q", fake.calls, fake.contentType, want)
			}
		})
	}
}

// [F1224-464] A successful clip leaves neither audio nor transcript in the log,
// and the package has no way to store either.
func TestVoiceTranscribe_NothingPersisted(t *testing.T) {
	logs := captureLogs(t)
	const audio, text = "SENTINEL-AUDIO-9f1c", "SENTINEL-TEXT-77ab"
	g := fakeProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"text":"`+text+`"}`)
	})
	rec := post(context.Background(), voiceEcho(g), "?lang=zh", "audio/webm", []byte(audio))
	wantJSON(t, rec, http.StatusOK, `{"text":"`+text+`"}`)
	for _, secret := range []string{audio, text, testKey} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log holds %q: %s", secret, logs.String())
		}
	}

	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v %v", files, err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("import: %v", err)
			}
			if strings.Contains(path, "wayneblacktea") && !strings.HasSuffix(path, "/internal/httpguard") {
				t.Errorf("%s imports %s", name, path)
			}
			if path == "os" || path == "database/sql" {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}
