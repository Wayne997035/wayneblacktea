package discordbot

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var sessionNoise = regexp.MustCompile(
	`(?i)(you signed (in|out)|switched accounts|to refresh your session|` +
		`there was an error while loading|please reload this page|` +
		`open more actions menu|repository files navigation|change notification settings)`,
)

// githubRepoPattern matches bare GitHub repo URLs: github.com/{owner}/{repo}
// with no sub-path. Captures owner and repo name.
var githubRepoPattern = regexp.MustCompile(
	`^https?://github\.com/([^/]+)/([^/?#]+)/?$`,
)

// maxFetchBytes caps response body reads to 4 MB to prevent memory exhaustion.
const maxFetchBytes = 4 * 1024 * 1024

// fetchClient uses a safe dialer that enforces SSRF protection at the TCP layer.
var fetchClient = NewSafeHTTPClient()

// FetchURL fetches the URL and returns extracted title and text content.
// For bare GitHub repo URLs (github.com/{owner}/{repo}) it first attempts to
// fetch the raw README from raw.githubusercontent.com and falls back to the
// original HTML URL if that fails.
func FetchURL(ctx context.Context, rawURL string) (title, text string, err error) {
	// For bare GitHub repo URLs, try raw README first.
	if m := githubRepoPattern.FindStringSubmatch(rawURL); m != nil {
		owner, repo := m[1], m[2]
		rawReadmeURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/HEAD/README.md", owner, repo)
		t, tx, readmeErr := fetchRaw(ctx, rawReadmeURL)
		if readmeErr == nil && len(tx) >= 100 {
			if t == "" {
				t = repo + " — README"
			}
			if len(tx) > 8000 {
				tx = tx[:8000] + "…"
			}
			return t, tx, nil
		}
		// Fallback to original HTML path.
	}

	return fetchHTML(ctx, rawURL)
}

// urlInErrText finds a URL inside error text. [F1213-69]
var urlInErrText = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s"']+`)

// quotedInErrText finds a Go double-quoted string, escapes included, inside
// error text. [F1214-03] url.Error and url.Parse quote the whole URL with %q,
// and urlInErrText alone stops at the first quote or space inside it, leaving
// the rest of the query in the text.
var quotedInErrText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// portInErrText finds url.Parse's `invalid port %q after host`. [F1214-10]
// With the "?" missing, the query lands in the port position and is quoted on
// its own, without a "://" for scrubQuotedURL to recognise.
var portInErrText = regexp.MustCompile(`invalid port "(?:[^"\\]|\\.)*"`)

// scrubQuotedURL replaces a quoted string that holds a URL with the quoted
// host (or "<url>"); any other quoted string, including one that does not
// unquote, is returned unchanged for urlInErrText to handle.
func scrubQuotedURL(q string) string {
	unq, err := strconv.Unquote(q)
	if err != nil || !strings.Contains(unq, "://") {
		return q
	}
	return strconv.Quote(hostOrPlaceholder(unq))
}

// scrubbedErr is an error whose text has had its URLs reduced to host names,
// while Unwrap still reaches the original error. [F1213-69]
type scrubbedErr struct {
	msg string
	err error
}

func (e *scrubbedErr) Error() string { return e.msg }
func (e *scrubbedErr) Unwrap() error { return e.err }

// hostOrPlaceholder is hostOf with "<url>" for a value that has no host.
func hostOrPlaceholder(raw string) string {
	if h := hostOf(raw); h != "" {
		return h
	}
	return "<url>"
}

// scrubURLErr returns err with every URL in its text replaced by that URL's
// host name (or "<url>" when it has none). [F1213-69]
//
// The text of a fetch error is shown to the Discord user who sent the URL, and
// the URL may carry a token or credentials. http.Client.Do returns a *url.Error
// whose text embeds the whole URL (query string and userinfo included), and so
// do url.Parse failures, so rewriting only the "fetch %s" argument is not
// enough. The rewrite is done on the text, not by unpacking *url.Error,
// because the URL can sit in the middle of a chain (a redirect target, a
// "URL blocked: parse URL: parse ..." nesting).
//
// Unwrap returns the original error, so errors.As(*ErrSSRF) and the "blocked"
// wording keep working. Text without a URL is unchanged.
func scrubURLErr(err error) error {
	if err == nil {
		return nil
	}
	msg := quotedInErrText.ReplaceAllStringFunc(err.Error(), scrubQuotedURL)
	msg = portInErrText.ReplaceAllString(msg, `invalid port "<port>"`)
	msg = urlInErrText.ReplaceAllStringFunc(msg, hostOrPlaceholder)
	return &scrubbedErr{msg: msg, err: err}
}

// fetchRaw fetches a plain-text URL (e.g. raw.githubusercontent.com) and
// returns its content as title="" and text=body.
func fetchRaw(ctx context.Context, rawURL string) (title, text string, err error) {
	// Gate: validate URL scheme and resolve DNS before opening any connection.
	// [F1213-69] Every error below reaches the Discord user: host name only.
	if _, ssrfErr := IsSafeURL(ctx, rawURL); ssrfErr != nil {
		return "", "", fmt.Errorf("URL blocked: %w", scrubURLErr(ssrfErr))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("build request: %w", scrubURLErr(err))
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 wayneblacktea-bot/1.0")

	resp, err := fetchClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", hostOrPlaceholder(rawURL), scrubURLErr(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		return "", "", fmt.Errorf("fetch %s: HTTP %d", hostOrPlaceholder(rawURL), resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
	if err != nil {
		return "", "", fmt.Errorf("read body: %w", err)
	}

	return "", strings.TrimSpace(string(body)), nil
}

// fetchHTML fetches an HTML URL and extracts title and text via HTML parsing.
func fetchHTML(ctx context.Context, rawURL string) (title, text string, err error) {
	// Gate: validate URL scheme and resolve DNS before opening any connection.
	// [F1213-69] Every error below reaches the Discord user: host name only.
	if _, ssrfErr := IsSafeURL(ctx, rawURL); ssrfErr != nil {
		return "", "", fmt.Errorf("URL blocked: %w", scrubURLErr(ssrfErr))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("build request: %w", scrubURLErr(err))
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 wayneblacktea-bot/1.0")

	resp, err := fetchClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", hostOrPlaceholder(rawURL), scrubURLErr(err))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
	if err != nil {
		return "", "", fmt.Errorf("read body: %w", err)
	}

	title, text = extractText(string(body))
	if title == "" {
		title = rawURL
	}
	if len(text) > 8000 {
		text = text[:8000] + "…"
	}
	return title, text, nil
}

func extractText(raw string) (title, text string) {
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return "", raw
	}

	// Extract <title>
	var findTitle func(*html.Node)
	findTitle = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "title" && n.FirstChild != nil {
			title = strings.TrimSpace(n.FirstChild.Data)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findTitle(c)
		}
	}
	findTitle(doc)

	// Prefer <article> or <main> if present — avoids nav/header noise.
	root := findContentRoot(doc)

	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			skip := map[string]bool{
				"script": true, "style": true, "noscript": true,
				"nav": true, "footer": true, "header": true,
				"aside": true, "form": true, "button": true,
			}
			if skip[n.Data] {
				return
			}
		}
		if n.Type == html.TextNode {
			t := strings.TrimSpace(n.Data)
			if len(t) > 20 && !sessionNoise.MatchString(t) {
				sb.WriteString(t)
				sb.WriteString(" ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)

	text = strings.Join(strings.Fields(sb.String()), " ")
	return title, text
}

// findContentRoot returns the first <article> or <main> node, falling back to the document root.
func findContentRoot(doc *html.Node) *html.Node {
	var found *html.Node
	var search func(*html.Node)
	search = func(n *html.Node) {
		if found != nil {
			return
		}
		if n.Type == html.ElementNode && (n.Data == "article" || n.Data == "main") {
			found = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			search(c)
		}
	}
	search(doc)
	if found != nil {
		return found
	}
	return doc
}
