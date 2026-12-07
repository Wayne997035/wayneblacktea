package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/httpguard"
)

const (
	openAICompatibleTimeout = 30 * time.Second
	openAICompatibleMaxBody = 1 << 20
)

// OpenAICompatibleClient is a JSONClient targeting any OpenAI-compatible
// chat-completions endpoint (Ollama, vLLM, LM Studio, DeepSeek, OpenAI, etc.).
// API key is optional — Ollama and some self-hosted endpoints do not require one.
//
// SECURITY:
//   - Bearer token injected only via Authorization header (never in URL).
//   - Response body capped at 1 MiB via io.LimitReader.
//   - Transport errors are sanitised by sanitiseTransportErr.
type OpenAICompatibleClient struct {
	apiKey   string // optional
	model    string
	http     *http.Client
	endpoint string // e.g. http://localhost:11434/v1/chat/completions
	// userinfo comes from BASE_URL and is only sent as Basic auth at request
	// time; it is never part of endpoint, so no error text can echo it.
	// [SE221-09]
	userinfo *url.Userinfo
}

// OpenAICompatibleConfig holds construction inputs read from env.
type OpenAICompatibleConfig struct {
	// BaseURL is the server root, e.g. "http://localhost:11434".
	// The client appends "/v1/chat/completions" automatically.
	BaseURL string
	// Model is required when BaseURL is non-empty.
	Model string
	// APIKey is optional. When empty no Authorization header is sent.
	APIKey string
}

// NewOpenAICompatibleClient builds a client from config. Returns (nil, nil)
// when BaseURL is empty so the caller can `if c == nil { skip }` — same
// "missing config, skip" contract as NewClaudeClient and NewGroqClient.
func NewOpenAICompatibleClient(cfg OpenAICompatibleConfig) (*OpenAICompatibleClient, error) {
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		return nil, nil //nolint:nilnil // documented "missing config, skip" sentinel
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("openai-compatible: OPENAI_COMPATIBLE_MODEL is required when OPENAI_COMPATIBLE_BASE_URL is set")
	}

	// Validate scheme and IP range BEFORE constructing the endpoint.
	// Only scheme + constructor-blocked IPs (169.254/16, link-local) are
	// rejected here; loopback and RFC-1918 ranges are intentionally allowed at
	// construction time so Ollama/vLLM on localhost or a private network work.
	// DNS-rebinding protection is enforced at connect time by SafeDial.
	parsed, err := url.Parse(baseURL)
	// [F221-11] Shapes such as `https:TOKEN@gw` parse cleanly with an empty
	// host; the whole string would then land in the endpoint and every call
	// would echo it. Reject them here with the same fixed, non-echo error.
	// [F222-01][F222-05] An "@" left after removing the userinfo (a credential
	// with an unencoded / ? or #, with or without a parsed userinfo) means the
	// credential would land in the endpoint; reject that too.
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		httpguard.AtOutsideUserinfo(parsed) {
		return nil, errors.New("openai-compatible: BASE_URL must be an http:// or https:// URL")
	}
	if host := parsed.Hostname(); host != "" {
		if ip := net.ParseIP(host); ip != nil {
			if blocked, reason := httpguard.IsConstructorBlockedIP(ip); blocked {
				return nil, fmt.Errorf("openai-compatible: BASE_URL blocked address: %s", reason)
			}
		}
	}

	safeClient := httpguard.NewSafeHTTPClient()
	httpguard.SetClientBudget(safeClient, openAICompatibleTimeout)

	endpoint := strings.TrimRight(baseURL, "/") + "/v1/chat/completions"
	var userinfo *url.Userinfo
	if parsed.User != nil {
		// [SE221-09] keep the credential out of the URL string net/http echoes.
		userinfo = parsed.User
		parsed.User = nil
		endpoint = strings.TrimRight(parsed.String(), "/") + "/v1/chat/completions"
	}
	if userinfo != nil && cfg.APIKey == "" {
		// [F221-10] the Basic credential is set by hand per request, so net/http
		// would carry it over port / scheme / subdomain redirects. Limit it to
		// same-origin hops. The Bearer (API key) path is deliberately untouched.
		safeClient.CheckRedirect = httpguard.StripAuthOnCrossOrigin(safeClient.CheckRedirect)
	}
	return &OpenAICompatibleClient{
		apiKey:   cfg.APIKey,
		model:    model,
		http:     safeClient,
		endpoint: endpoint,
		userinfo: userinfo,
	}, nil
}

// Name implements JSONClient.
func (c *OpenAICompatibleClient) Name() string { return "openai-compatible" }

// Model implements modelNamer (health.go) so the startup log names the model
// this provider was pointed at. [GTD ab472814]
func (c *OpenAICompatibleClient) Model() string { return c.model }

// CompleteJSON sends a chat completion request and returns choices[0] content.
func (c *OpenAICompatibleClient) CompleteJSON(ctx context.Context, req JSONRequest) (string, error) {
	out, _, err := c.CompleteJSONUsage(ctx, req)
	return out, err
}

// CompleteJSONUsage implements UsageReporter — [F1207-08]. Same call as
// CompleteJSON plus the response's usage block; a response without one
// reports zero tokens.
func (c *OpenAICompatibleClient) CompleteJSONUsage(ctx context.Context, req JSONRequest) (string, Usage, error) {
	var usage Usage
	out, err := c.completeJSON(ctx, req, &usage)
	// usage is returned even on error: a response that parsed but had empty
	// content still cost tokens. It stays zero when the failure came first.
	return out, usage, err
}

func (c *OpenAICompatibleClient) completeJSON(ctx context.Context, req JSONRequest, usage *Usage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, openAICompatibleTimeout)
	defer cancel()

	payload := map[string]any{
		"model": c.model,
		"messages": []map[string]string{
			{"role": "system", "content": req.System},
			{"role": "user", "content": req.User},
		},
		"max_tokens":  req.MaxTokens,
		"temperature": req.Temperature,
	}
	if req.JSONMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: "marshal", Err: err}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: "build_request", Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	} else if c.userinfo != nil {
		// [SE221-09] same header net/http would have derived from URL userinfo;
		// [F221-10] limited to same-origin hops by the CheckRedirect wrapper.
		p, _ := c.userinfo.Password()
		httpReq.SetBasicAuth(c.userinfo.Username(), p)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: classifyTransport(err), Err: sanitiseTransportErr(err)}
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, openAICompatibleMaxBody))
	if readErr != nil {
		return "", &Retryable{Provider: c.Name(), Reason: "read_body", Err: readErr}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		// [F1207-32] header only. [F1207-39] body sinks use redactedSnippet.
		retryAfter, _ := parseRetryAfter(resp.Header, time.Now())
		return "", &Retryable{
			Provider: c.Name(), Reason: reasonHTTP429, RetryAfter: retryAfter,
			Err: fmt.Errorf("status 429: %s", redactedSnippet(raw, 256)),
		}
	}
	if resp.StatusCode >= 500 {
		return "", &Retryable{
			Provider: c.Name(), Reason: reasonHTTP5xx,
			Err: fmt.Errorf("status %d: %s", resp.StatusCode, redactedSnippet(raw, 256)),
		}
	}
	if resp.StatusCode != http.StatusOK {
		return "", &Retryable{
			Provider: c.Name(),
			Reason:   fmt.Sprintf("http_%d", resp.StatusCode),
			Err:      fmt.Errorf("status %d: %s", resp.StatusCode, redactedSnippet(raw, 256)),
		}
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		// [F1207-49] raw: usage is parsed apart from the answer.
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", &Retryable{Provider: c.Name(), Reason: reasonInvalidJSON, Err: err}
	}
	// Tokens were spent even if the content below turns out empty.
	*usage = parseOpenAIUsage(parsed.Usage)
	if len(parsed.Choices) == 0 {
		return "", &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("no choices returned")}
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		return "", &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("empty message content")}
	}
	return content, nil
}

// Compile-time assertion that OpenAICompatibleClient satisfies JSONClient.
var _ JSONClient = (*OpenAICompatibleClient)(nil)

// Compile-time assertion that OpenAICompatibleClient satisfies UsageReporter. [F1207-08]
var _ UsageReporter = (*OpenAICompatibleClient)(nil)
