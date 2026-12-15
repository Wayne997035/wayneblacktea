package discordbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// redactBCaptureSlog swaps slog.Default for a buffer-backed logger and
// restores it on cleanup. Tests using it must not call t.Parallel().
func redactBCaptureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// TestRunAnalyze_FetchErrorReplyHasNoQuery pins [F1214-03] and [F1214-11]:
// whatever field url.Parse puts a query in (the "?" missing, it lands in the
// host or an IPv6 zone), the reply shown to the Discord user carries no part
// of it. None of these inputs reaches DNS.
//
// [F1215-02] Each reply is the fixed text for its refusal, so neither refusal
// can lean on the later error scrubbing: the first and fourth inputs do not
// parse (url.Parse rejects them); the rest parse but have a host no host
// can have.
func TestRunAnalyze_FetchErrorReplyHasNoQuery(t *testing.T) {
	unparsable := "Fetch failed: " + errUnparsableURL.Error()
	implausible := "Fetch failed: " + errImplausibleHost.Error()
	cases := []struct{ in, want string }{
		{"http://[::1/a'&token=SECRET", unparsable},
		{"https://api.example.com&api_key=SECRET", implausible},
		{"https://user:pw@example.com&token=SECRET", implausible},
		{"https://[fe80::1&token=SECRET]", unparsable},
		{"https://[fe80::1%25en0&token=SECRET]/x", implausible},
		{"https://h<SECRET>.example", implausible},
		{"Https://api.example.com&api_key=SECRET", implausible},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got := newTestBot("").runAnalyze(tc.in)
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			for _, leak := range []string{"token=", "api_key", "SECRET", "'&"} {
				if strings.Contains(got, leak) {
					t.Errorf("reply leaks %q: %q", leak, got)
				}
			}
		})
	}
}

// TestRunAnalyze_URLInputIsNormalisedBeforeFetch pins [F1214-11]: a URL with
// surrounding spaces, a capitalised scheme or Discord's angle brackets is
// fetched as a URL, not analysed (and echoed) as text.
func TestRunAnalyze_URLInputIsNormalisedBeforeFetch(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  Https://u:p@example.com/a?token=SECRET", "https://u:p@example.com/a?token=SECRET"},
		{"<https://example.com/a?b=c>", "https://example.com/a?b=c"},
		{"\ufeffhttps://example.com/a?b=c", "https://example.com/a?b=c"}, // [F1215-03]
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			var got []string
			prev := fetchURL
			fetchURL = func(_ context.Context, u string) (string, string, error) {
				got = append(got, u)
				return "", "", errors.New("stub")
			}
			t.Cleanup(func() { fetchURL = prev })

			newTestBot("").runAnalyze(tc.in)
			if len(got) != 1 {
				t.Fatalf("fetchURL called %d times, want 1 (input took the text path)", len(got))
			}
			if got[0] != tc.want {
				t.Errorf("fetchURL got %q, want %q", got[0], tc.want)
			}
		})
	}
}

// TestRunAnalyze_FetchLogHasHostOnly pins F1213-45: the "fetched URL" log
// carries the host and the title length, never the URL's userinfo, path or
// query, nor the external page title.
func TestRunAnalyze_FetchLogHasHostOnly(t *testing.T) {
	buf := redactBCaptureSlog(t)
	prev := fetchURL
	fetchURL = func(context.Context, string) (string, string, error) {
		return "SECRET-PAGE-TITLE", "short", nil
	}
	t.Cleanup(func() { fetchURL = prev })

	got := newTestBot("").runAnalyze("https://u:p@example.com/a?token=x")
	if !strings.Contains(got, "extracted content too short") {
		t.Fatalf("runAnalyze should stop at the short-content guard, got: %q", got)
	}
	out := buf.String()
	for _, want := range []string{"url_host=example.com", "title_len=17", "content_len=5"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q, got: %s", want, out)
		}
	}
	for _, leak := range []string{"u:p", "token=", "/a", "SECRET-PAGE-TITLE"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q, got: %s", leak, out)
		}
	}
}

// TestHostOf pins F1213-45: hostOf keeps the hostname only.
func TestHostOf(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"userinfo, port, path and query dropped", "https://u:p@example.com:8443/a?token=x", "example.com"},
		{"plain url", "http://example.org/x", "example.org"},
		{"unparseable yields empty, not the raw text", "%%", ""},
		{"no host", "/just/a/path", ""},
		// [F1213-70] IPv6 literals: brackets, port, zone and userinfo go; a
		// missing ']' fails to parse and yields "".
		{"ipv6 with port, path and query", "http://[2001:db8::1]:8080/p?x=1", "2001:db8::1"},
		{"ipv6 loopback", "https://[::1]/", "::1"},
		{"ipv6 with zone id", "http://[fe80::1%25eth0]/x", "fe80::1%eth0"},
		{"ipv4-mapped ipv6 with userinfo and port", "http://u:p@[::ffff:1.2.3.4]:80/", "::ffff:1.2.3.4"},
		{"ipv6 missing closing bracket", "http://[::1", ""},
		// [F1214-11] With the "?" missing, url.Parse folds the query into the
		// hostname or an IPv6 zone; such a host yields "". Real names with an
		// underscore, kana or Devanagari vowel signs are kept.
		{"query folded into the host", "https://example.com&token=SECRET", ""},
		{"query folded into an ipv6 zone", "https://[fe80::1%25en0&token=SECRET]/x", ""},
		{"underscore kept", "https://my_host.example/", "my_host.example"},
		{"kana host kept", "https://例え.jp/x", "例え.jp"},
		{"devanagari host kept", "https://उदाहरण.भारत/x", "उदाहरण.भारत"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostOf(tc.in); got != tc.want {
				t.Errorf("hostOf(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// newTestBot constructs a *Bot wired to the given apiURL without opening a
// Discord WebSocket (session and analyzer are intentionally nil — only the
// HTTP-based run* methods are under test here).
func newTestBot(apiURL string) *Bot {
	return &Bot{
		apiURL:     strings.TrimRight(apiURL, "/"),
		apiKey:     "test-api-key",
		httpClient: &http.Client{Timeout: 5 * time.Second},
	}
}

// ---------------------------------------------------------------------------
// truncate
// ---------------------------------------------------------------------------

func TestTruncate_ShortString(t *testing.T) {
	if got := truncate("hello", 10); got != "hello" {
		t.Errorf("truncate(%q, 10) = %q, want %q", "hello", got, "hello")
	}
}

func TestTruncate_ExactLength(t *testing.T) {
	s := "1234567890"
	if got := truncate(s, 10); got != s {
		t.Errorf("truncate exact-length: got %q, want %q", got, s)
	}
}

func TestTruncate_LongerString(t *testing.T) {
	s := "abcdefghij"
	got := truncate(s, 5)
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncate should append ellipsis, got %q", got)
	}
	// The prefix before "…" must be the first 5 chars.
	if !strings.HasPrefix(got, "abcde") {
		t.Errorf("truncate prefix wrong, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// runNote
// ---------------------------------------------------------------------------

// TestRunNote_success verifies that runNote POSTs to /api/knowledge and returns
// a confirmation message on HTTP 201.
func TestRunNote_success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/knowledge" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runNote("interesting Go tip about channels")
	if !strings.Contains(msg, "knowledge base") {
		t.Errorf("runNote success should mention 'knowledge base', got: %q", msg)
	}
}

// TestRunNote_apiError verifies that runNote returns an error message when the
// API responds with 500.
func TestRunNote_apiError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runNote("note that will fail")
	if !strings.Contains(strings.ToLower(msg), "fail") && !strings.Contains(strings.ToLower(msg), "error") {
		t.Errorf("runNote API error should indicate failure, got: %q", msg)
	}
}

// TestRunNote_duplicate verifies that runNote surfaces a user-friendly message
// on 409 Conflict (already saved).
func TestRunNote_duplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"error":"already saved similar content"}`)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runNote("duplicate note")
	if !strings.Contains(strings.ToLower(msg), "fail") && !strings.Contains(strings.ToLower(msg), "already") {
		t.Errorf("runNote duplicate should mention already saved, got: %q", msg)
	}
}

// ---------------------------------------------------------------------------
// runSearch
// ---------------------------------------------------------------------------

// TestRunSearch_success verifies that runSearch returns formatted results when
// the API returns matching knowledge items.
func TestRunSearch_success(t *testing.T) {
	items := []map[string]any{
		{"title": "Go concurrency patterns", "content": "goroutines and channels"},
		{"title": "Redis caching", "content": "cache-aside pattern"},
	}
	body, _ := json.Marshal(items)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/knowledge/search") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runSearch("Go concurrency")
	if !strings.Contains(msg, "Go concurrency patterns") {
		t.Errorf("runSearch should include result title, got: %q", msg)
	}
}

// TestRunSearch_noResults verifies that runSearch returns a "no results" message
// when the API returns an empty array.
func TestRunSearch_noResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runSearch("nonexistent query")
	if !strings.Contains(strings.ToLower(msg), "no result") {
		t.Errorf("runSearch empty response should say no results, got: %q", msg)
	}
}

// TestRunSearch_invalidJSON verifies that runSearch returns a "no results"
// message when the API returns malformed JSON.
func TestRunSearch_invalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `not-json`)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runSearch("any query")
	if !strings.Contains(strings.ToLower(msg), "no result") {
		t.Errorf("runSearch malformed JSON should return no results, got: %q", msg)
	}
}

// ---------------------------------------------------------------------------
// runRecent
// ---------------------------------------------------------------------------

// TestRunRecent_success verifies that runRecent returns a formatted list when
// the API returns knowledge items.
func TestRunRecent_success(t *testing.T) {
	items := []map[string]any{
		{"title": "Redis patterns", "type": "article", "created_at": "2025-01-15T10:00:00Z"},
		{"title": "Go channels", "type": "til", "created_at": "2025-01-14T08:00:00Z"},
	}
	body, _ := json.Marshal(items)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/knowledge") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runRecent()
	if !strings.Contains(msg, "Redis patterns") {
		t.Errorf("runRecent should include item title, got: %q", msg)
	}
	if !strings.Contains(msg, "Go channels") {
		t.Errorf("runRecent should include second item, got: %q", msg)
	}
}

// TestRunRecent_empty verifies that runRecent returns a "no items" message
// when the API returns an empty array.
func TestRunRecent_empty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runRecent()
	if !strings.Contains(strings.ToLower(msg), "no item") {
		t.Errorf("runRecent empty response should say no items, got: %q", msg)
	}
}

// TestRunRecent_requestError verifies that runRecent surfaces an error message
// when the HTTP request fails (server closed before request).
func TestRunRecent_requestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	// Close the server before the request so the connection is refused.
	srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runRecent()
	if !strings.Contains(strings.ToLower(msg), "fail") && !strings.Contains(strings.ToLower(msg), "error") &&
		!strings.Contains(strings.ToLower(msg), "refused") && !strings.Contains(strings.ToLower(msg), "no item") {
		t.Errorf("runRecent with closed server should surface error, got: %q", msg)
	}
}

// ---------------------------------------------------------------------------
// runReview
// ---------------------------------------------------------------------------

// TestRunReview_success verifies that runReview returns a confirmation message
// when the API responds with 201 Created.
func TestRunReview_success(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/learning/concepts" {
			http.NotFound(w, r)
			return
		}
		var err error
		receivedBody, err = io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runReview("Goroutines", "concurrent execution units in Go", "go,concurrency")
	if !strings.Contains(strings.ToLower(msg), "concept saved") && !strings.Contains(strings.ToLower(msg), "saved") {
		t.Errorf("runReview success should confirm save, got: %q", msg)
	}

	// Verify the title is in the sent payload.
	var payload map[string]any
	if err := json.Unmarshal(receivedBody, &payload); err != nil {
		t.Fatalf("could not parse sent payload: %v", err)
	}
	if payload["title"] != "Goroutines" {
		t.Errorf("payload title = %v, want Goroutines", payload["title"])
	}
}

// TestRunReview_missingTitle verifies that runReview returns a usage hint when
// title is empty.
func TestRunReview_missingTitle(t *testing.T) {
	b := newTestBot("http://localhost:9999") // server never reached
	msg := b.runReview("", "content here", "")
	if !strings.Contains(strings.ToLower(msg), "required") && !strings.Contains(strings.ToLower(msg), "usage") {
		t.Errorf("runReview empty title should ask for required fields, got: %q", msg)
	}
}

// TestRunReview_missingContent verifies that runReview returns a usage hint
// when content is empty.
func TestRunReview_missingContent(t *testing.T) {
	b := newTestBot("http://localhost:9999")
	msg := b.runReview("Some Title", "", "")
	if !strings.Contains(strings.ToLower(msg), "required") && !strings.Contains(strings.ToLower(msg), "usage") {
		t.Errorf("runReview empty content should ask for required fields, got: %q", msg)
	}
}

// TestRunReview_apiError verifies that runReview surfaces an error on 500.
func TestRunReview_apiError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, "internal error")
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runReview("Title", "Content", "")
	if !strings.Contains(strings.ToLower(msg), "api returned") && !strings.Contains(strings.ToLower(msg), "error") {
		t.Errorf("runReview API error should report failure, got: %q", msg)
	}
}

// TestRunReview_tagsOptional verifies that tags field is omitted from the
// payload when no tags are supplied.
func TestRunReview_tagsOptional(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		receivedBody, err = io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	b.runReview("Title", "Content", "")

	var payload map[string]any
	if err := json.Unmarshal(receivedBody, &payload); err != nil {
		t.Fatalf("could not parse sent payload: %v", err)
	}
	if _, ok := payload["tags"]; ok {
		t.Error("tags key should be absent from payload when no tags provided")
	}
}

// ---------------------------------------------------------------------------
// runSaveAnyway
// ---------------------------------------------------------------------------

// TestRunSaveAnyway_success verifies that runSaveAnyway returns a confirmation
// message on 201.
func TestRunSaveAnyway_success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runSaveAnyway("https://example.com/interesting-page")
	if !strings.Contains(strings.ToLower(msg), "saved") {
		t.Errorf("runSaveAnyway success should confirm saved, got: %q", msg)
	}
}

// TestRunSaveAnyway_emptyInput verifies that runSaveAnyway rejects empty input.
func TestRunSaveAnyway_emptyInput(t *testing.T) {
	b := newTestBot("http://localhost:9999")
	msg := b.runSaveAnyway("")
	if !strings.Contains(strings.ToLower(msg), "provide") && !strings.Contains(strings.ToLower(msg), "url") {
		t.Errorf("runSaveAnyway empty input should ask for input, got: %q", msg)
	}
}

// TestRunSaveAnyway_duplicate verifies that runSaveAnyway surfaces a friendly
// message on 409 Conflict.
func TestRunSaveAnyway_duplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"error":"already saved similar content"}`)
	}))
	defer srv.Close()

	b := newTestBot(srv.URL)
	msg := b.runSaveAnyway("https://example.com/duplicate")
	if !strings.Contains(strings.ToLower(msg), "already") && !strings.Contains(strings.ToLower(msg), "saved") {
		t.Errorf("runSaveAnyway duplicate should mention already saved, got: %q", msg)
	}
}

// TestRunSaveAnyway_URLTitleHasNoSecrets pins [F1214-11]: the bookmark title
// shown in the reply and saved is scheme and host only, while the saved
// content and url keep the whole URL (capitalised scheme lower-cased).
func TestRunSaveAnyway_URLTitleHasNoSecrets(t *testing.T) {
	cases := []struct{ in, saved string }{
		{"https://u:p@example.com/a/data&api_key=SECRET", "https://u:p@example.com/a/data&api_key=SECRET"},
		{"Https://u:p@example.com/a?token=SECRET", "https://u:p@example.com/a?token=SECRET"},
		{"\u200bhttps://u:p@example.com/a?token=SECRET", "https://u:p@example.com/a?token=SECRET"}, // [F1215-03]
		{"\u3164https://u:p@example.com/a?token=SECRET", "https://u:p@example.com/a?token=SECRET"}, // [F1215-05]
		// [F1215-06]
		{string(rune(0x1D159)) + "https://u:p@example.com/a?token=SECRET", "https://u:p@example.com/a?token=SECRET"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			var sent map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&sent)
				w.WriteHeader(http.StatusCreated)
			}))
			defer srv.Close()

			msg := newTestBot(srv.URL).runSaveAnyway(tc.in)
			for _, leak := range []string{"SECRET", "u:p", "/a"} {
				if strings.Contains(msg, leak) {
					t.Errorf("reply leaks %q: %q", leak, msg)
				}
			}
			if sent["title"] != "https://example.com" {
				t.Errorf("saved title = %v, want %q", sent["title"], "https://example.com")
			}
			if sent["content"] != tc.saved || sent["url"] != tc.saved {
				t.Errorf("saved content / url = %v / %v, want %q", sent["content"], sent["url"], tc.saved)
			}
		})
	}
}

// englandFlag is the England flag emoji: U+1F3F4 and six tag characters,
// which are format characters (Cf).
const englandFlag = "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F"

// TestRunSaveAnyway_TextKeepsTypedCharacters pins [F1215-04]: text that is
// not a URL is saved as typed, less surrounding space; format characters
// that carry meaning (a flag's tag characters, a right-to-left mark) stay.
func TestRunSaveAnyway_TextKeepsTypedCharacters(t *testing.T) {
	for _, in := range []string{
		"hi " + englandFlag,
		"שלום\u200f",
	} {
		t.Run(in, func(t *testing.T) {
			var sent map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&sent)
				w.WriteHeader(http.StatusCreated)
			}))
			defer srv.Close()

			newTestBot(srv.URL).runSaveAnyway("  " + in + "  ")
			if sent["content"] != in {
				t.Errorf("saved content = %q, want %q", sent["content"], in)
			}
		})
	}
}

// TestNormalizeURLInput pins [F1214-11], [F1215-03], [F1215-04], [F1215-05]
// and [F1215-06]: a URL behind surrounding space or characters that do not
// show (format characters, other default-ignorables, variation selectors,
// U+2800, U+1D159) loses them, Discord's angle brackets and its scheme's
// letter case; any other text loses only surrounding space, so a flag's tag
// characters or a right-to-left mark stay as typed.
func TestNormalizeURLInput(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Https://x", "https://x"},
		{"HTTP://x/A?B", "http://x/A?B"},
		{"  https://x  ", "https://x"},
		{"\u200bhttps://x", "https://x"},
		{"\ufeffHttps://x/a?b\u2060", "https://x/a?b"},
		{"<\u200bhttps://x>", "https://x"},
		{"\u200b看這個 https://x", "\u200b看這個 https://x"},
		{"hi " + englandFlag, "hi " + englandFlag},
		{" שלום\u200f ", "שלום\u200f"},
		{"\u0600123", "\u0600123"},
		{"\u3164https://x", "https://x"},
		{"\ufe0fhttps://x", "https://x"},
		{"\u034fhttps://x", "https://x"},
		{"\u2800https://x", "https://x"},
		{"\x00https://x", "https://x"},
		{"<\u115fhttps://x>", "https://x"},
		{string(rune(0x1D159)) + "https://x", "https://x"}, // [F1215-06]
		{"<https://x>" + string(rune(0x1D159)), "https://x"},
		{string(rune(0x1D159)) + "看這個", string(rune(0x1D159)) + "看這個"},
		{"<Https://x/a?b>", "https://x/a?b"},
		{"https://x", "https://x"},
		{"ftp://x", "ftp://x"},
		{"xhttps://x", "xhttps://x"},
		{"HTTPS:/x", "HTTPS:/x"},
		{"<ftp://x>", "<ftp://x>"},
		{"<https://x", "<https://x"},
		{" 看這個 https://x ", "看這個 https://x"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := normalizeURLInput(tc.in); got != tc.want {
			t.Errorf("normalizeURLInput(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// handleReview parsing
// ---------------------------------------------------------------------------

// TestHandleReview_ParsesFieldsCorrectly verifies that the "!review title :: content :: tags"
// format is parsed and the correct title/content/tags are extracted.
func TestHandleReview_ParsesFieldsCorrectly(t *testing.T) {
	type testCase struct {
		name    string
		raw     string
		wantMsg string // substring expected in reply
	}
	cases := []testCase{
		{
			name:    "valid full review with tags",
			raw:     "Goroutines :: concurrent execution :: go,concurrency",
			wantMsg: "Goroutines",
		},
		{
			name:    "missing content returns usage hint",
			raw:     "Title only",
			wantMsg: "required",
		},
		{
			name:    "empty input returns usage hint",
			raw:     "",
			wantMsg: "required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var receivedMsg string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
			}))
			defer srv.Close()

			b := newTestBot(srv.URL)

			// Replicate the handleReview parsing logic and call runReview
			// (handleReview itself calls reply() via discordgo.Session which
			// requires a real WebSocket — we test the logic layer directly).
			parts := splitReviewRaw(tc.raw)
			receivedMsg = b.runReview(parts[0], parts[1], parts[2])

			if !strings.Contains(strings.ToLower(receivedMsg), strings.ToLower(tc.wantMsg)) {
				t.Errorf("case %q: got %q, want substring %q", tc.name, receivedMsg, tc.wantMsg)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// ParseAllowedUserIDs + isAuthorised + New fail-closed
// ---------------------------------------------------------------------------

func TestParseAllowedUserIDs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"empty", "", nil},
		{"single", "123", []string{"123"}},
		{"comma list", "111,222,333", []string{"111", "222", "333"}},
		{"trims whitespace", " 111 , 222 , 333 ", []string{"111", "222", "333"}},
		{"drops empty entries", "111,,222,  ,333", []string{"111", "222", "333"}},
		{"only commas", ",,,,", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseAllowedUserIDs(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("len = %d, want %d (got=%v)", len(got), len(tc.want), got)
			}
			for _, want := range tc.want {
				if _, ok := got[want]; !ok {
					t.Errorf("missing %q in %v", want, got)
				}
			}
		})
	}
}

func TestIsAuthorised_failClosedOnEmptyAllowlist(t *testing.T) {
	b := &Bot{allowedUsers: ParseAllowedUserIDs("")}
	if b.isAuthorised("anything") {
		t.Error("empty allowlist must reject everyone")
	}
	if b.isAuthorised("") {
		t.Error("empty allowlist must reject empty user")
	}
}

func TestIsAuthorised_acceptsListedDeniesOthers(t *testing.T) {
	b := &Bot{allowedUsers: ParseAllowedUserIDs("alice,bob")}
	if !b.isAuthorised("alice") {
		t.Error("alice should be allowed")
	}
	if !b.isAuthorised("bob") {
		t.Error("bob should be allowed")
	}
	if b.isAuthorised("eve") {
		t.Error("eve should be rejected")
	}
	if b.isAuthorised("") {
		t.Error("empty user id should be rejected")
	}
}

func TestNew_failsWhenTokenSetButAllowlistEmpty(t *testing.T) {
	// Use a syntactically valid (but invalid for auth) bot token format so
	// discordgo.New itself doesn't reject it before our allowlist check runs.
	_, err := New("Mzk1.NotARealToken.AAAAAAAAAA", "http://example.test", "key", "", "", nil)
	if err == nil {
		t.Fatal("New must reject empty allowlist when token is set")
	}
	if !strings.Contains(err.Error(), "DISCORD_ALLOWED_USER_IDS") {
		t.Errorf("error should mention allowlist env var, got: %v", err)
	}
}

func TestNew_emptyTokenAndEmptyAllowlistIsAllowed(t *testing.T) {
	// Bot can be constructed with both empty — useful for tests / memory-only
	// scenarios where the caller will never call Start.
	b, err := New("", "http://example.test", "key", "", "", nil)
	if err != nil {
		t.Fatalf("New(empty token, empty allowlist) should not error: %v", err)
	}
	if b == nil {
		t.Fatal("bot is nil")
	}
	// Even so, isAuthorised must remain fail-closed.
	if b.isAuthorised("anyone") {
		t.Error("bot constructed with empty allowlist must still reject all users")
	}
}

// splitReviewRaw replicates the parsing logic from Bot.handleReview so tests
// can exercise runReview directly without a discordgo.Session.
func splitReviewRaw(raw string) [3]string {
	parts := strings.SplitN(raw, "::", 3)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	var out [3]string
	if len(parts) > 0 {
		out[0] = parts[0]
	}
	if len(parts) > 1 {
		out[1] = parts[1]
	}
	if len(parts) > 2 {
		out[2] = parts[2]
	}
	return out
}
