package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v3/internal/httpguard"
	"github.com/Wayne997035/wayneblacktea/v3/internal/redact"
)

const geminiEmbedURL = "https://generativelanguage.googleapis.com/v1beta/models/gemini-embedding-001:embedContent"

// ContextEmbedder is the minimal interface for context-aware text embeddings.
// Both EmbeddingClient (Gemini) and OpenAICompatibleEmbeddingClient satisfy it.
// It mirrors ai.ContextEmbeddingProvider — defined here to avoid an import cycle
// (internal/ai already imports internal/search).
type ContextEmbedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// NewEmbeddingClientFromEnv returns an embedding client selected by env vars.
//
// Resolution order:
//  1. EMBEDDING_PROVIDER=openai-compatible → OpenAICompatibleEmbeddingClient
//     using EMBEDDING_BASE_URL / EMBEDDING_MODEL / EMBEDDING_API_KEY.
//  2. EMBEDDING_PROVIDER=gemini (or unset) → Gemini EmbeddingClient
//     using GEMINI_API_KEY. Returns nil if the key is absent.
//
// Returns nil when the selected provider is not configured; callers treat nil
// as "no embedding available" and skip vector writes.
func NewEmbeddingClientFromEnv() ContextEmbedder {
	provider := strings.TrimSpace(strings.ToLower(os.Getenv("EMBEDDING_PROVIDER")))
	switch provider {
	case "openai-compatible":
		c, err := NewOpenAICompatibleEmbeddingClient(
			os.Getenv("EMBEDDING_BASE_URL"),
			os.Getenv("EMBEDDING_MODEL"),
			os.Getenv("EMBEDDING_API_KEY"),
		)
		if err != nil {
			slog.Warn("search: openai-compatible embedding client misconfigured, embedding disabled", "err", redact.ForLLM(err.Error()))
			return nil
		}
		if c == nil {
			return nil
		}
		return c
	default: // "gemini" or unset
		c := NewEmbeddingClient()
		if c.apiKey == "" {
			return nil
		}
		return c
	}
}

// EmbeddingClient calls the Gemini embedding API to generate vector embeddings.
type EmbeddingClient struct {
	apiKey string
	client *http.Client
}

// NewEmbeddingClient returns an EmbeddingClient configured from GEMINI_API_KEY env var.
func NewEmbeddingClient() *EmbeddingClient {
	safeClient := httpguard.NewSafeHTTPClient()
	httpguard.SetClientBudget(safeClient, 30*time.Second)
	// [F1224-794] A redirect would take the API key to another host, and with a 307
	// or 308 the text too. The answer itself comes back instead, and is no 200.
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &EmbeddingClient{
		apiKey: os.Getenv("GEMINI_API_KEY"),
		client: safeClient,
	}
}

type embedPart struct {
	Text string `json:"text"`
}

type embedContent struct {
	Parts []embedPart `json:"parts"`
}

type embedRequest struct {
	Model                string       `json:"model"`
	Content              embedContent `json:"content"`
	OutputDimensionality int          `json:"outputDimensionality,omitempty"`
}

type embedValues struct {
	Values []float32 `json:"values"`
}

type embedResponse struct {
	Embedding embedValues `json:"embedding"`
}

// credentialRe matches common credential patterns that should not be sent to
// external APIs. Replacement is [REDACTED].
var credentialRe = regexp.MustCompile(
	`(?i)(ghp_[A-Za-z0-9]+` +
		`|sk-[A-Za-z0-9_-]{20,}` + // OpenAI sk-... / Anthropic sk-ant-... style keys
		`|sk[-_]live[-_][A-Za-z0-9]+` +
		`|xoxb-[A-Za-z0-9-]+` +
		`|Bearer\s+ey[A-Za-z0-9._-]+` +
		`|AKIA[0-9A-Z]{16}` +
		`|AIza[A-Za-z0-9_-]{35,}` + // Google API keys (Gemini, Maps, etc.)
		`|ya29\.[A-Za-z0-9_-]{20,}` + // Google OAuth tokens
		`|postgres://[^:\s]+:[^@\s]+@` +
		`|mongodb://[^:\s]+:[^@\s]+@` +
		`|password[=:]\s*['"]?[^\s'"]{3,}` +
		`|api[_-]?key[=:]\s*['"]?[^\s'"]{8,})`,
)

// Embed returns a 768-dimension embedding vector for the given text (truncated via outputDimensionality).
// Returns nil, nil if GEMINI_API_KEY is not set (graceful degradation).
// Credential patterns are scrubbed from text before sending to the Gemini API.
func (c *EmbeddingClient) Embed(ctx context.Context, text string) ([]float32, error) {
	if c.apiKey == "" {
		return nil, nil
	}
	text = credentialRe.ReplaceAllString(text, "[REDACTED]")

	body := embedRequest{
		Model: "models/gemini-embedding-001",
		Content: embedContent{
			Parts: []embedPart{{Text: text}},
		},
		OutputDimensionality: 768,
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshaling embed request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiEmbedURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("creating embed request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling gemini embed API: %w", sanitizeURLError(err))
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			// Best-effort close; response already fully read.
			_ = closeErr
		}
	}()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MB limit
	if err != nil {
		return nil, fmt.Errorf("reading embed response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		// Sanitise the response body before it propagates to logs: Gemini error JSON
		// can echo account/project metadata. Redact credential patterns and cap length
		// (matches the OpenAI-compatible client's error-body handling).
		sanitized := credentialRe.ReplaceAllString(truncateBytes(respBytes, 256), "[REDACTED]")
		return nil, fmt.Errorf("gemini embed API returned %d: %s", resp.StatusCode, sanitized)
	}

	var result embedResponse
	if err := json.Unmarshal(respBytes, &result); err != nil {
		return nil, fmt.Errorf("parsing embed response: %w", err)
	}

	return result.Embedding.Values, nil
}

// sanitizeURLError redacts query-string API keys from URL-embedded error messages.
// Go's net/http *url.Error includes the full request URL on network failures.
// Gemini no longer sends keys in the URL; OpenAI-compatible embedding endpoints
// may still be operator-configured with sensitive query parameters.
func sanitizeURLError(err error) error {
	if err == nil {
		return nil
	}
	sanitized := regexp.MustCompile(`key=[^&\s"]+`).ReplaceAllString(err.Error(), "key=REDACTED")
	if sanitized == err.Error() {
		return err
	}
	return errors.New(sanitized)
}
