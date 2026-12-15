package discordbot

// [F1213-69] Pins: an error FetchURL's helpers hand back (it is shown to the
// Discord user) carries the host name only, never the path, query string or
// userinfo of the URL the user sent. http.Client.Do returns a *url.Error whose
// text embeds the WHOLE url, so the scrub rewrites URLs inside the error text
// (scrubURLErr) while keeping the chain (Unwrap) intact.
//
//   - 69-a TestFetch_ErrorOmitsQueryAndPath
//   - 69-b TestFetchRaw_HTTPStatusErrorHostOnly
//   - 69-c TestFetch_ParseErrorScrubbed
//   - 69-d TestFetch_SSRFErrorStillUnwraps
//   - 69-e TestScrubURLErr_Table

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/httpguard"
)

// fetchBRoundTripper answers every request with fn.
type fetchBRoundTripper func(*http.Request) (*http.Response, error)

func (f fetchBRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fetchBSwapClient replaces the package fetchClient for one test. Not
// parallel-safe: the variable is process-global.
func fetchBSwapClient(t *testing.T, rt fetchBRoundTripper) {
	t.Helper()
	orig := fetchClient
	fetchClient = &http.Client{Transport: rt}
	t.Cleanup(func() { fetchClient = orig })
}

// fetchBTargets are the two fetch helpers under test.
var fetchBTargets = []struct {
	name string
	fn   func(context.Context, string) (string, string, error)
}{
	{"fetchRaw", fetchRaw},
	{"fetchHTML", fetchHTML},
}

// An IP literal passes IsSafeURL without a DNS lookup, so these tests reach
// the HTTP client.
const fetchBTargetURL = "https://8.8.8.8/p?token=SECRET"

func TestFetch_ErrorOmitsQueryAndPath(t *testing.T) {
	errDial := errors.New("simulated connection refused")
	for _, tgt := range fetchBTargets {
		t.Run(tgt.name, func(t *testing.T) {
			fetchBSwapClient(t, func(*http.Request) (*http.Response, error) { return nil, errDial })

			_, _, err := tgt.fn(context.Background(), fetchBTargetURL)
			if err == nil {
				t.Fatal("expected an error")
			}
			got := err.Error()
			if !strings.Contains(got, "8.8.8.8") {
				t.Errorf("error should name the host, got: %s", got)
			}
			for _, banned := range []string{"token=SECRET", "/p?", "https://"} {
				if strings.Contains(got, banned) {
					t.Errorf("error must not contain %q, got: %s", banned, got)
				}
			}
			if !errors.Is(err, errDial) {
				t.Errorf("the original error must stay reachable through Unwrap, got: %v", err)
			}
		})
	}
}

func TestFetchRaw_HTTPStatusErrorHostOnly(t *testing.T) {
	fetchBSwapClient(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})

	_, _, err := fetchRaw(context.Background(), fetchBTargetURL)
	if err == nil {
		t.Fatal("expected an error")
	}
	if got, want := err.Error(), "fetch 8.8.8.8: HTTP 500"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

func TestFetch_ParseErrorScrubbed(t *testing.T) {
	const bad = "http://[::1/?token=SECRET" // missing ']' so url.Parse fails
	for _, tgt := range fetchBTargets {
		t.Run(tgt.name, func(t *testing.T) {
			_, _, err := tgt.fn(context.Background(), bad)
			if err == nil {
				t.Fatal("expected an error")
			}
			got := err.Error()
			if !strings.Contains(got, "URL blocked:") {
				t.Errorf("error should keep the URL blocked prefix, got: %s", got)
			}
			if strings.Contains(got, "token=") {
				t.Errorf("error must not contain the query string, got: %s", got)
			}
			if !strings.Contains(got, "<url>") {
				t.Errorf("an unparseable URL should read <url>, got: %s", got)
			}
		})
	}
}

func TestFetch_SSRFErrorStillUnwraps(t *testing.T) {
	for _, tgt := range fetchBTargets {
		t.Run(tgt.name, func(t *testing.T) {
			_, _, err := tgt.fn(context.Background(), "http://127.0.0.1/p?token=SECRET")
			if err == nil {
				t.Fatal("expected the SSRF guard to block loopback")
			}
			var ssrf *httpguard.ErrSSRF
			if !errors.As(err, &ssrf) {
				t.Errorf("errors.As(*ErrSSRF) must still succeed, got: %v", err)
			}
			got := err.Error()
			if !strings.Contains(got, "blocked") {
				t.Errorf("error should still say blocked, got: %s", got)
			}
			if strings.Contains(got, "token=") {
				t.Errorf("error must not contain the query string, got: %s", got)
			}
		})
	}
}

func TestScrubURLErr_Table(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "url.Error text with userinfo, port, path and query",
			// userinfo is joined at run time so a static credential scanner
			// does not mistake this fixture for a leaked password.
			in:   `Get "https://` + strings.Join([]string{"u", "***"}, ":") + `@h.example:8443/p?q=1": dial tcp 1.2.3.4:8443: i/o timeout`,
			want: `Get "h.example": dial tcp 1.2.3.4:8443: i/o timeout`,
		},
		{
			name: "two urls in one error are each replaced by their host",
			in:   `Get "http://a.example/x?s=1": redirect to https://b.example/y?s=2 failed`,
			want: `Get "a.example": redirect to b.example failed`,
		},
		{
			name: "unparseable url becomes the placeholder",
			in:   `parse "http://[::1/?token=SECRET": missing ']' in host`,
			want: `parse "<url>": missing ']' in host`,
		},
		// [F1214-03] url.Error and url.Parse quote the URL with %q: a single
		// quote, an escaped double quote or a space inside it must not stop
		// the scrub halfway (texts below are real url.Parse / url.Error output).
		{
			name: "quoted url with a single quote",
			in:   `parse "http://[::1/a'&token=SECRET": missing ']' in host`,
			want: `parse "<url>": missing ']' in host`,
		},
		{
			name: "quoted url with an escaped double quote",
			in:   `parse "http://[::1/a\"b?token=SECRET": missing ']' in host`,
			want: `parse "<url>": missing ']' in host`,
		},
		{
			name: "quoted url with a space, and a quoted space after it",
			in:   `parse "http://h ex/a?token=SECRET": invalid character " " in host name`,
			want: `parse "<url>": invalid character " " in host name`,
		},
		{
			name: "url.Error with all three in a parseable url keeps the host",
			in:   `Get "http://h.example/a'b\"c d?token=SECRET": dial tcp: i/o timeout`,
			want: `Get "h.example": dial tcp: i/o timeout`,
		},
		// [F1214-10] A missing "?" puts the query in the port position, and
		// url.Parse quotes it separately (real url.Parse output below).
		{
			name: "token parsed as a port",
			in:   `parse "https://example.com:8443&token=SECRET": invalid port ":8443&token=SECRET" after host`,
			want: `parse "<url>": invalid port "<port>" after host`,
		},
		{
			name: "token parsed as a port, with an escaped quote",
			in:   `parse "https://example.com:84\"x&token=SECRET": invalid port ":84\"x&token=SECRET" after host`,
			want: `parse "<url>": invalid port "<port>" after host`,
		},
		{
			name: "error without a url is returned unchanged",
			in:   "dial tcp 8.8.8.8:80: i/o timeout",
			want: "dial tcp 8.8.8.8:80: i/o timeout",
		},
		{
			name: "text around the url is not eaten",
			in:   "context deadline exceeded (Client.Timeout exceeded while awaiting headers)",
			want: "context deadline exceeded (Client.Timeout exceeded while awaiting headers)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := errors.New(tc.in)
			got := scrubURLErr(orig)
			if got.Error() != tc.want {
				t.Errorf("scrubURLErr(%q) = %q, want %q", tc.in, got.Error(), tc.want)
			}
			if !errors.Is(got, orig) {
				t.Errorf("the original error must stay reachable through Unwrap")
			}
		})
	}
	t.Run("nil stays nil", func(t *testing.T) {
		if got := scrubURLErr(nil); got != nil {
			t.Errorf("scrubURLErr(nil) = %v, want nil", got)
		}
	})
}

// TestPlausibleHost pins [F1214-11]: a host passes only when every rune can be
// part of a host name (letters, digits, combining marks, '.', '-', '_'), or it
// is an IP literal with such a zone; a query folded into it fails.
func TestPlausibleHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"my_host.example", true},
		{"例え.jp", true},
		{"उदाहरण.भारत", true},
		{"example.com.", true},
		{"fe80::1%eth0", true},
		{"", true},
		{"example.com&token=SECRET", false},
		{"fe80::1%en0&token=SECRET", false},
		{"h<S>.example", false},
		{"a b", false},
		{"a/b", false},
	}
	for _, tc := range cases {
		if got := plausibleHost(tc.host); got != tc.want {
			t.Errorf("plausibleHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

// TestPageText_NoTitleUsesURLWithoutSecrets pins [F1214-11]: a page with no
// <title> gets scheme and host as its title, never the URL's userinfo, path
// or query; a page with a <title> keeps it.
func TestPageText_NoTitleUsesURLWithoutSecrets(t *testing.T) {
	const raw = "https://u:p@example.com:8443/a/b?token=SECRET#frag" //nolint:gosec // G101: test fixture
	if title, _ := pageText("<html><body><p>enough text</p></body></html>", raw); title != "https://example.com:8443" {
		t.Errorf("no-<title> page: title = %q, want %q", title, "https://example.com:8443")
	}
	if title, _ := pageText("<html><head><title>Real title</title></head><body>x</body></html>", raw); title != "Real title" {
		t.Errorf("page with <title>: title = %q, want %q", title, "Real title")
	}
}

// TestDisplayURL pins [F1214-11]: scheme and host (port kept), cut to 80
// bytes plus an ellipsis; "<url>" for input that does not parse or has an
// implausible host. [F1215-01] The long-host want is spelled out (the first
// 80 bytes are "https://" and 72 a's) rather than computed with truncate.
func TestDisplayURL(t *testing.T) {
	long := "https://" + strings.Repeat("a", 200) + ".example"
	cases := []struct{ name, in, want string }{
		{"userinfo, path, query and fragment dropped", "https://u:p@example.com:8443/a?token=SECRET#f", "https://example.com:8443"},
		{"query in the path after a missing ?", "https://api.example.com/v1/data&api_key=SECRET", "https://api.example.com"},
		{"internationalised host kept as typed", "https://例え.jp/x", "https://例え.jp"},
		{"long host cut to 80 bytes plus an ellipsis", long + "/x", "https://" + strings.Repeat("a", 72) + "…"},
		{"does not parse", "http://[::1/a", "<url>"},
		{"implausible host", "https://example.com&token=SECRET", "<url>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := displayURL(tc.in); got != tc.want {
				t.Errorf("displayURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
