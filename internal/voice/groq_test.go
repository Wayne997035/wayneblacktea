package voice

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "gsk-SENTINEL-KEY-4e2d"

// fakeProvider returns a Groq whose endpoint is an httptest server.
func fakeProvider(t *testing.T, h http.HandlerFunc) *Groq {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	g := NewGroq(testKey)
	g.setEndpoint(srv.URL)
	return g
}

// [F1224-461] The request the provider receives, and the text that comes back.
func TestVoiceTranscribe_ForwardsToProvider(t *testing.T) {
	audio := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x00, 0xff, '\r', '\n'}
	for _, tc := range []struct{ lang, contentType, file, prompt string }{
		{"zh", "audio/webm", "audio.webm", zhPrompt},
		{"en", "audio/mp4", "audio.mp4", ""},
		{"en", "audio/ogg", "audio.ogg", ""},
	} {
		t.Run(tc.lang+" "+tc.file, func(t *testing.T) {
			logs := captureLogs(t)
			g := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer "+testKey || r.Method != http.MethodPost {
					t.Errorf("method %s, authorization ok = %v", r.Method, got == "Bearer "+testKey)
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<21)
				if err := r.ParseMultipartForm(1 << 21); err != nil {
					t.Errorf("multipart: %v", err)
					return
				}
				for field, want := range map[string]string{
					"model": "whisper-large-v3-turbo", "language": tc.lang,
					"response_format": "verbose_json", "temperature": "0", "prompt": tc.prompt,
				} {
					if got := r.FormValue(field); got != want {
						t.Errorf("field %s = %q, want %q", field, got, want)
					}
				}
				f, header, err := r.FormFile("file")
				if err != nil {
					t.Errorf("file: %v", err)
					return
				}
				got, err := io.ReadAll(f)
				if err != nil || string(got) != string(audio) {
					t.Errorf("file content = %x %v, want %x", got, err, audio)
				}
				if header.Filename != tc.file || header.Header.Get("Content-Type") != tc.contentType {
					t.Errorf("file = %q %q, want %q %q",
						header.Filename, header.Header.Get("Content-Type"), tc.file, tc.contentType)
				}
				_, _ = io.WriteString(w, `{"text":"今天進度"}`)
			})
			rec := post(context.Background(), voiceEcho(g), "?lang="+tc.lang, tc.contentType, audio)
			wantJSON(t, rec, http.StatusOK, `{"text":"今天進度"}`)
			if strings.Contains(logs.String()+rec.Body.String(), testKey) {
				t.Error("key leaked")
			}
		})
	}
	t.Run("redirect is not followed", redirectNotFollowed)
	t.Run("production client", productionClient)
}

func redirectNotFollowed(t *testing.T) {
	var second atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		_, _ = io.WriteString(w, `{"text":"elsewhere"}`)
	}))
	defer other.Close()
	g := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	rec := post(context.Background(), voiceEcho(g), "?lang=zh", "audio/webm", []byte("a"))
	wantJSON(t, rec, http.StatusBadGateway, `{"error":"transcription_failed"}`)
	if n := second.Load(); n != 0 {
		t.Errorf("redirect target got %d requests, want 0", n)
	}
}

func productionClient(t *testing.T) {
	g := NewGroq(testKey)
	if g.endpoint != "https://api.groq.com/openai/v1/audio/transcriptions" {
		t.Errorf("endpoint = %q", g.endpoint)
	}
	if g.http.Timeout != 15*time.Second {
		t.Errorf("timeout = %v, want 15s", g.http.Timeout)
	}
	tr, ok := g.http.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != 15*time.Second || tr.DialContext == nil {
		t.Fatalf("transport = %#v, want the safe one with a 15s header timeout", g.http.Transport)
	}
	if g.http.CheckRedirect == nil {
		t.Fatal("redirects are followed")
	}
	err := g.http.CheckRedirect(httptest.NewRequestWithContext(context.Background(),
		http.MethodPost, "http://127.0.0.1/", nil), nil)
	if !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
}

// [F1224-464] Every provider failure is one fixed code, one attempt, and a log
// line without the body, the key or the audio.
func TestVoiceTranscribe_UpstreamFailure(t *testing.T) {
	const sentinel, audio = "SENTINEL-UPSTREAM-BODY-b33f", "SENTINEL-AUDIO-9f1c"
	reply := func(status int, body string) func(http.ResponseWriter, <-chan struct{}) {
		return func(w http.ResponseWriter, _ <-chan struct{}) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		respond func(http.ResponseWriter, <-chan struct{})
		log     string
	}{
		"server error": {reply(500, sentinel), `"status":500,`},
		"rate limited": {reply(429, sentinel), `"status":429,`},
		"other 2xx":    {reply(201, `{"text":"`+sentinel+`"}`), `"status":201,`},
		"bad json":     {reply(200, sentinel), `"reason":"invalid_json"`},
		"over 1 MiB":   {reply(200, `{"text":"`+strings.Repeat("a", 1<<20)+`"}`), `"reason":"invalid_json"`},
		"stalled":      {func(_ http.ResponseWriter, release <-chan struct{}) { <-release }, `"reason":"timeout"`},
		"stalled body": {func(w http.ResponseWriter, release <-chan struct{}) {
			_, _ = io.WriteString(w, `{"text":"`+sentinel)
			_ = http.NewResponseController(w).Flush()
			<-release
		}, `"reason":"read_body"`},
		"connection dropped": {
			func(http.ResponseWriter, <-chan struct{}) { panic(http.ErrAbortHandler) },
			`"reason":"transport"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			var hits atomic.Int32
			release := make(chan struct{})
			g := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				tc.respond(w, release)
			})
			t.Cleanup(func() { close(release) }) // runs before the server closes
			g.http.Timeout = 300 * time.Millisecond

			start := time.Now()
			rec := post(context.Background(), voiceEcho(g), "?lang=zh", "audio/webm", []byte(audio))
			wantJSON(t, rec, http.StatusBadGateway, `{"error":"transcription_failed"}`)
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %v", took)
			}
			if n := hits.Load(); n != 1 {
				t.Errorf("provider got %d requests, want 1", n)
			}
			out := logs.String()
			for _, want := range []string{tc.log, `"audio_bytes":19`, `"duration_ms":`} {
				if !strings.Contains(out, want) {
					t.Errorf("log lacks %s: %s", want, out)
				}
			}
			for _, secret := range []string{sentinel, testKey, audio, "audio.webm"} {
				if strings.Contains(out+rec.Body.String(), secret) {
					t.Errorf("%q leaked: %s %s", secret, out, rec.Body.String())
				}
			}
		})
	}
}

// [F1224-465] A clip with no human voice gives "" instead of a made-up line.
func TestVoiceTranscribe_NoSpeech(t *testing.T) {
	seg := func(noSpeech, logprob string) string {
		return `{"no_speech_prob":` + noSpeech + `,"avg_logprob":` + logprob + `}`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"silence":             {`{"text":"謝謝觀看","segments":[` + seg("0.9", "-1.4") + `,` + seg("0.7", "-1.0") + `]}`, ""},
		"confident words":     {`{"text":"好","segments":[` + seg("0.9", "-0.5") + `]}`, "好"},
		"unsure but speaking": {`{"text":"好","segments":[` + seg("0.1", "-1.8") + `]}`, "好"},
		"at no-speech limit":  {`{"text":"好","segments":[` + seg("0.6", "-1.8") + `]}`, "好"},
		"one voiced segment":  {`{"text":"好","segments":[` + seg("0.9", "-1.4") + `,` + seg("0.1", "-0.2") + `]}`, "好"},
		"no segments field":   {`{"text":"好"}`, "好"},
		"empty segments":      {`{"text":"好","segments":[]}`, "好"},
		"trimmed":             {`{"text":"  好 \n"}`, "好"},
	} {
		t.Run(name, func(t *testing.T) {
			g := fakeProvider(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) })
			rec := post(context.Background(), voiceEcho(g), "?lang=zh", "audio/webm", []byte("a"))
			wantJSON(t, rec, http.StatusOK, `{"text":"`+tc.want+`"}`)
		})
	}
}
