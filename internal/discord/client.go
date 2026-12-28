package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/httpguard"
)

// ErrClientNotConfigured indicates post was invoked on a nil receiver, i.e.
// DISCORD_WEBHOOK_URL was not set at startup so NewClient returned nil.
// Callers should treat this as "skip silently" (mirrors
// internal/notion.ErrClientNotConfigured).
var ErrClientNotConfigured = errors.New("discord: client not configured (DISCORD_WEBHOOK_URL unset)")

// Client sends messages to a Discord webhook.
type Client struct {
	webhookURL string
	http       *http.Client
}

// NewClient returns a Client configured from DISCORD_WEBHOOK_URL env var.
// Returns nil if the env var is not set (graceful degradation).
func NewClient() *Client {
	url := os.Getenv("DISCORD_WEBHOOK_URL")
	if url == "" {
		return nil
	}
	safeClient := httpguard.NewSafeHTTPClient()
	httpguard.SetClientBudget(safeClient, 10*time.Second)

	return &Client{
		webhookURL: url,
		http:       safeClient,
	}
}

// scrubbedError is a transport error with the request URL removed. [F1207-66]
// net/http wraps failures in *url.Error, whose text embeds the full URL, and
// a Discord webhook URL IS the credential (id + token). The type answers
// errors.Is for the original error (timeouts, cancellations, ECONNREFUSED stay
// classifiable) and deliberately has NO Unwrap, so errors.As cannot hand back
// the *url.Error and its URL.
type scrubbedError struct {
	msg   string
	inner error
}

func (e *scrubbedError) Error() string        { return e.msg }
func (e *scrubbedError) Is(target error) bool { return errors.Is(e.inner, target) }

// scrubURLError drops the URL from a *url.Error; any other error passes
// through unchanged.
func scrubURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	return &scrubbedError{msg: ue.Op + ": " + ue.Err.Error(), inner: err}
}

type webhookPayload struct {
	Content string         `json:"content,omitempty"`
	Embeds  []webhookEmbed `json:"embeds,omitempty"`
	// AllowedMentions is set by post on every message.
	AllowedMentions allowedMentions `json:"allowed_mentions"`
}

// allowedMentions limits who a message may ping. A webhook message without it
// pings everyone it names; an empty Parse pings nobody. [F1224-682]
type allowedMentions struct {
	Parse []string `json:"parse"`
}

type webhookEmbed struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Color       int    `json:"color,omitempty"`
}

// Send posts a plain text message to the Discord webhook.
func (c *Client) Send(ctx context.Context, message string) error {
	payload := webhookPayload{Content: message}
	return c.post(ctx, payload)
}

// SendEmbed posts an embed message to the Discord webhook.
// color is a hex string like "0x00FF00"; invalid values default to 0.
func (c *Client) SendEmbed(ctx context.Context, title, description, color string) error {
	var colorInt int
	if _, err := fmt.Sscanf(color, "0x%x", &colorInt); err != nil {
		colorInt = 0
	}
	payload := webhookPayload{
		Embeds: []webhookEmbed{
			{Title: title, Description: description, Color: colorInt},
		},
	}
	return c.post(ctx, payload)
}

// post is the single low-level sender both Send and SendEmbed funnel
// through. The nil-receiver guard here is the defence-in-depth layer: the
// "no SIGSEGV when Discord isn't configured" property must not rely solely
// on cmd/server/main.go:952's wireDiscordSender being the only call site
// that ever holds a possibly-nil *Client (security review PR #157 m-2;
// mirrors internal/notion.Client.UpsertDailyPage's receiver-level guard).
func (c *Client) post(ctx context.Context, payload webhookPayload) error {
	if c == nil {
		return ErrClientNotConfigured
	}
	payload.AllowedMentions = allowedMentions{Parse: []string{}}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshaling discord payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("creating discord request: %w", scrubURLError(err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("sending discord webhook: %w", scrubURLError(err))
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)); err != nil {
		return fmt.Errorf("draining discord response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord webhook returned status %d", resp.StatusCode)
	}
	return nil
}
