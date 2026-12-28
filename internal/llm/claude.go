package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"github.com/Wayne997035/wayneblacktea/v3/internal/safetext"
)

const (
	// DefaultClaudeModel is the single source for the default Claude model of
	// every direct-call feature (atomizer, drafter, reflection, summarizer,
	// reviewer, classifier, snapshot, llm fallback). [F1210-02]
	DefaultClaudeModel = "claude-haiku-5-5"
	// StrongClaudeModel answers a turn the user asks to have answered again.
	// Its thinking cannot be turned off, so it must stay out of
	// thinkingOffModels and needs a large output cap. [F1224-354]
	StrongClaudeModel = "claude-sonnet-5-6"
	claudeTimeout     = 30 * time.Second
	claudeMaxBody     = 1 << 20 // response cap, same as groqMaxBody [F1124-60]

	// claudeProviderName is the stable provider label returned by Name().
	claudeProviderName = "claude"
)

// ClaudeClient is a JSONClient that wraps the Anthropic SDK's Messages API.
// We do NOT duplicate model defaults from internal/ai — feature packages
// (ActivityClassifier, ConceptReviewer) keep their own MaxTokens / model
// constants and pass them through JSONRequest.
type ClaudeClient struct {
	client  *anthropic.Client
	model   string
	timeout time.Duration // of one call; zero means claudeTimeout
}

// callTimeout bounds one call. [F1224-354]
func (c *ClaudeClient) callTimeout() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return claudeTimeout
}

// ClaudeConfig holds construction inputs read from env. Empty Model defaults
// to DefaultClaudeModel.
type ClaudeConfig struct {
	APIKey string
	Model  string
	// Timeout bounds one call. Zero means 30s. [F1224-354]
	Timeout time.Duration
	// DisableRetries turns off the SDK's own resending, which by default sends
	// a request up to three times on connection errors, 408, 409, 429 and 5xx.
	// For a paid model where one button press must be one request. [F1224-354]
	DisableRetries bool
}

// NewClaudeClient builds a ClaudeClient. Returns (nil, nil) when APIKey is
// empty so the caller can `if c == nil { skip }`.
func NewClaudeClient(cfg ClaudeConfig) (*ClaudeClient, error) {
	if cfg.APIKey == "" {
		return nil, nil //nolint:nilnil // documented "missing key, skip" sentinel
	}
	model := cfg.Model
	if model == "" {
		model = DefaultClaudeModel
	}
	return newClaudeClientOpts(cfg, model), nil
}

// newClaudeClientOpts is the single production construction path. It installs
// the response-body cap middleware so every Messages.New call (CompleteJSON and
// Generate) is bounded. extra options (e.g. option.WithBaseURL) are applied
// after the defaults; tests use them to reach an httptest server through the
// real construction path. [F1124-60]
func newClaudeClientOpts(cfg ClaudeConfig, model string, extra ...option.RequestOption) *ClaudeClient {
	opts := []option.RequestOption{
		option.WithAPIKey(cfg.APIKey),
		option.WithMiddleware(capResponseBody),
		AnthropicNoRedirect(),
	}
	if cfg.DisableRetries {
		opts = append(opts, option.WithMaxRetries(0))
	}
	opts = append(opts, extra...)
	c := anthropic.NewClient(opts...)
	return &ClaudeClient{client: &c, model: model, timeout: cfg.Timeout}
}

// capResponseBody wraps the response body in a 1 MiB reader (client.go package
// doc SECURITY rule). Exceeding the cap surfaces as a read error inside the SDK,
// which the callers wrap as *Retryable. [F1124-60]
func capResponseBody(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	resp, err := next(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, claudeMaxBody)
	return resp, nil
}

// NewClaudeClientWithSDK is intended for tests with a pre-configured client
// (e.g. option.WithBaseURL pointing at a httptest.Server). It bypasses the
// API-key check.
func NewClaudeClientWithSDK(client *anthropic.Client, model string) *ClaudeClient {
	if model == "" {
		model = DefaultClaudeModel
	}
	return &ClaudeClient{client: client, model: model}
}

// Name implements JSONClient.
func (c *ClaudeClient) Name() string { return claudeProviderName }

// Model implements modelNamer (health.go) so the startup log and the health
// surface can report WHICH model this provider talks to, not just that a
// provider named "claude" exists. [GTD ab472814]
func (c *ClaudeClient) Model() string { return c.model }

// CompleteJSON sends a single Messages.New call and returns the concatenated
// text of all text blocks, unmodified (fences are the caller's to unwrap).
// Errors are wrapped in *Retryable so the chain falls through.
func (c *ClaudeClient) CompleteJSON(ctx context.Context, req JSONRequest) (string, error) {
	out, _, err := c.CompleteJSONUsage(ctx, req)
	return out, err
}

// CompleteJSONUsage implements UsageReporter — [F1207-08]. Same call as
// CompleteJSON plus resp.Usage from the Messages response.
func (c *ClaudeClient) CompleteJSONUsage(ctx context.Context, req JSONRequest) (string, Usage, error) {
	var usage Usage
	out, err := c.completeJSON(ctx, req, &usage)
	// usage is returned even on error: a response that parsed but had empty
	// content still cost tokens. It stays zero when the failure came first.
	return out, usage, err
}

func (c *ClaudeClient) completeJSON(ctx context.Context, req JSONRequest, usage *Usage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout())
	defer cancel()

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: int64(maxTokens),
		System: []anthropic.TextBlockParam{
			{Text: req.System},
		},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(req.User)),
		},
	}
	ApplyThinkingOff(&params, c.model) // [F1211-10]
	resp, err := c.client.Messages.New(ctx, params)
	if err != nil {
		// Use Anthropic SDK's own error-classification surface. Most
		// transport / 5xx errors come back as plain errors; we tag the
		// reason heuristically based on the error string and treat all of
		// them as retryable so the chain falls through.
		return "", &Retryable{Provider: c.Name(), Reason: classifyClaudeErr(err), Err: sanitiseClaudeErr(err)}
	}
	// Tokens were spent even if the content below turns out empty.
	*usage = Usage{InputTokens: int(resp.Usage.InputTokens), OutputTokens: int(resp.Usage.OutputTokens)}
	// req.Task is a log label only (client.go JSONRequest). [F1211-10]
	NoteTruncation(req.Task, c.model, resp, params.MaxTokens)
	// Select text blocks by type: a thinking block may come first. The raw text
	// is returned; callers unwrap fences at their parse point (UnmarshalModelJSON).
	text := ResponseText(resp)
	if text == "" {
		return "", &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("no text content")}
	}
	return text, nil
}

// reasonSchemaEnforcement is both the stop_reason of a reply that could not be
// made to follow its schema and the Retryable.Reason of it; the SDK has no
// constant for it. [F1224-581]
const reasonSchemaEnforcement = "schema_enforcement_failed"

// ReasonRefusal is the Retryable.Reason of a reply the model refused to give.
// [F1224-355]
const ReasonRefusal = "refusal"

// classifyClaudeErr maps an Anthropic SDK error to a chain reason label.
// Uses the SDK's typed *anthropic.Error (which exposes StatusCode) so that
// the classification is not confused by port numbers in the request URL that
// the SDK includes in its Error() string.
func classifyClaudeErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return reasonTimeout
	}
	if errors.Is(err, context.Canceled) {
		return reasonCancelled
	}
	type timeoutErr interface{ Timeout() bool }
	var te timeoutErr
	if errors.As(err, &te) && te.Timeout() {
		return reasonTimeout
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == 429:
			return reasonHTTP429
		case apiErr.StatusCode >= 500:
			return reasonHTTP5xx
		}
		return reasonProviderErr
	}
	return reasonProviderErr
}

// claudeRequestIDMax caps the request id echoed in an error. [F1207-67]
// Documented ids are "req_" + 24 characters (28 bytes); 64 leaves more than 2x
// headroom and fits a 36-character UUID from a gateway. The documented maximum
// length is not specified (unverified).
const claudeRequestIDMax = 64

// sanitiseClaudeErr reduces an Anthropic API error to status + request-id only.
// *anthropic.Error.Error() embeds the full request URL (which may carry base-URL
// userinfo such as a proxy password) and the raw response body; client.go forbids
// both in Retryable.Err. Classification MUST use the ORIGINAL err (see
// classifyClaudeErr), never this sanitised copy. Other errors fall back to
// sanitiseTransportErr. [F1124-61]
func sanitiseClaudeErr(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		// [F1207-67] request_id is a response-header value the server controls:
		// bound it and run it through the same redaction as other error text.
		return fmt.Errorf("anthropic API error: status=%d request_id=%s", apiErr.StatusCode,
			redactBounded(apiErr.RequestID, claudeRequestIDMax))
	}
	return sanitiseTransportErr(err)
}

// SanitiseProviderErr is the exported form of sanitiseClaudeErr for callers
// outside this package that hold a raw *anthropic.Error from a direct SDK call
// (internal/ai, internal/snapshot). The result keeps only status + request id
// for SDK errors; other errors pass through sanitiseTransportErr, so wrapped
// sentinels such as context.Canceled still satisfy errors.Is. nil stays nil.
// [F1127-70]
func SanitiseProviderErr(err error) error {
	return sanitiseClaudeErr(err)
}

// Compile-time assertion that ClaudeClient satisfies JSONClient.
var _ JSONClient = (*ClaudeClient)(nil)

// Compile-time assertion that ClaudeClient satisfies UsageReporter. [F1207-08]
var _ UsageReporter = (*ClaudeClient)(nil)

// Compile-time assertion that ClaudeClient satisfies GenerateClient. [F1123-50]
var _ GenerateClient = (*ClaudeClient)(nil)

// claudeMaxContext is the context window Capabilities reports.
// 未驗證:保守值,僅供 5b 路由做上限比較 (unverified: conservative value, used
// only by the 5b router for an upper-bound comparison; no request is truncated).
const claudeMaxContext = 200_000

// Capabilities implements GenerateClient. [F1123-50]
//
// ImageInput is true because Generate sends GenerateRequest.Image as an image
// block [F1124-63] [F1224-537];
// TestClaudeProvider_Capabilities_ImageInputMatchesGeneratePath keeps the two
// in step.
func (c *ClaudeClient) Capabilities() Capabilities {
	return Capabilities{
		Text:        true,
		ImageInput:  true,
		ToolCalling: true,
		MaxContext:  claudeMaxContext,
	}
}

// Generate implements GenerateClient. [F1123-50]
//
// Request mapping [F1123-53]: MaxTokens <= 0 becomes 1024. Temperature > 0 is
// sent verbatim; 0 is NOT sent (SDK default), so an explicit 0 cannot be
// expressed. An empty System sends no system field.
//
// Security: same rules as client.go package doc — API key only in header (SDK),
// per-call timeout, prompt / response never logged. Tool calls are parsed, never
// executed.
func (c *ClaudeClient) Generate(ctx context.Context, req GenerateRequest) (GenerateResult, error) {
	res := GenerateResult{Provider: c.Name(), Model: c.model}

	// [F1123-52] Validate tools before any request is sent. A bad schema is the
	// caller's fault, so it is NOT *Retryable (no provider fallthrough).
	tools, err := toClaudeTools(req.Tools)
	if err != nil {
		res.ErrorClass = reasonInvalidRequest
		return res, err
	}

	ctx, cancel := context.WithTimeout(ctx, c.callTimeout())
	defer cancel()

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 1024 // [F1123-53]
	}
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: int64(maxTokens),
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(userBlocks(req)...)},
	}
	if req.System != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	if req.Temperature > 0 {
		params.Temperature = anthropic.Float(req.Temperature)
	}
	if len(tools) > 0 {
		params.Tools = tools
	}
	if err := setReplySchema(&params, req.JSONSchema); err != nil {
		res.ErrorClass = reasonInvalidRequest
		return res, err
	}
	// [F1213-01] Same as completeJSON: a model that thinks by default must not
	// spend the output cap on thinking before it answers.
	ApplyThinkingOff(&params, c.model)

	start := time.Now()
	resp, err := c.client.Messages.New(ctx, params)
	res.Latency = time.Since(start) // [F1123-51]
	if err != nil {
		res.ErrorClass = classifyClaudeErr(err)
		return res, &Retryable{Provider: c.Name(), Reason: res.ErrorClass, Err: sanitiseClaudeErr(err)}
	}
	// [F1213-01] Before the empty-content return so a cut-off empty reply is logged once.
	NoteTruncation(req.Task, c.model, resp, params.MaxTokens)
	// Filled before any failure below: those tokens were spent.
	res.StopReason = string(resp.StopReason)
	res.Usage = Usage{InputTokens: int(resp.Usage.InputTokens), OutputTokens: int(resp.Usage.OutputTokens)}
	// Judged before the empty-content case. [F1224-355] [F1224-581]
	if reason, discard := discardedReply(resp.StopReason); discard != nil {
		res.ErrorClass = reason
		return res, &Retryable{Provider: c.Name(), Reason: reason, Err: discard}
	}
	if len(resp.Content) == 0 {
		res.ErrorClass = reasonEmptyContent
		return res, &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("no content blocks")}
	}

	var text strings.Builder
	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "tool_use":
			res.ToolCalls = append(res.ToolCalls, ToolCallResult{ID: block.ID, Name: block.Name, Input: block.Input})
		}
	}
	res.Text = text.String()
	// [F1124-62] Blocks present but neither text nor tool_use (e.g. thinking
	// only) is an empty answer; tool-only responses remain successful.
	if res.Text == "" && len(res.ToolCalls) == 0 {
		res.ErrorClass = reasonEmptyContent
		return res, &Retryable{Provider: c.Name(), Reason: reasonEmptyContent, Err: errors.New("no text or tool_use content")}
	}
	return res, nil
}

// discardedReply says why the output of an HTTP 200 reply must be thrown away:
// a refusal, or a reply that could not be made to follow its schema. A nil error
// means it is kept. [F1224-355] [F1224-581]
func discardedReply(stop anthropic.StopReason) (string, error) {
	if stop == anthropic.StopReasonRefusal {
		return ReasonRefusal, errors.New("model refused")
	}
	if stop == reasonSchemaEnforcement {
		return reasonSchemaEnforcement, errors.New("reply broke the schema")
	}
	return "", nil
}

// setReplySchema asks for a reply following schema, when there is one. The SDK
// type holds the schema as a map, which would send its keys sorted, so the bytes
// are sent as they are. [F1224-581]
func setReplySchema(params *anthropic.MessageNewParams, schema json.RawMessage) error {
	if len(schema) == 0 {
		return nil
	}
	body, err := json.Marshal(struct {
		Type   string          `json:"type"`
		Schema json.RawMessage `json:"schema"`
	}{Type: "json_schema", Schema: schema})
	if err != nil {
		return fmt.Errorf("llm: invalid reply schema: %w", err)
	}
	params.OutputConfig.Format = param.Override[anthropic.JSONOutputFormatParam](json.RawMessage(body))
	return nil
}

// userBlocks is the content of the user message. A picture goes before the
// question, between the two fence markers, so words visible in it are read as
// data. [F1224-537]
func userBlocks(req GenerateRequest) []anthropic.ContentBlockParamUnion {
	if req.Image == nil {
		return []anthropic.ContentBlockParamUnion{anthropic.NewTextBlock(req.User)}
	}
	return []anthropic.ContentBlockParamUnion{
		anthropic.NewTextBlock(safetext.AttachedImageMarkerStart),
		anthropic.NewImageBlockBase64(req.Image.MediaType, base64.StdEncoding.EncodeToString(req.Image.Data)),
		anthropic.NewTextBlock(afterImage(req)),
	}
}

// afterImage is the block after the picture: the note, still inside the fence,
// the closing marker and the question. [F1224-580]
func afterImage(req GenerateRequest) string {
	text := safetext.AttachedImageMarkerEnd + "\n\n" + req.User
	if req.Image.Note != "" {
		text = req.Image.Note + "\n" + text
	}
	return text
}

// toClaudeTools converts ToolDefs to SDK params. Any invalid schema fails the
// whole call with an error naming the tool. [F1123-52]
func toClaudeTools(defs []ToolDef) ([]anthropic.ToolUnionParam, error) {
	if len(defs) == 0 {
		return nil, nil
	}
	out := make([]anthropic.ToolUnionParam, 0, len(defs))
	for _, d := range defs {
		schema, err := toClaudeSchema(d.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("llm: invalid input schema for tool %q: %w", d.Name, err)
		}
		tp := anthropic.ToolParam{Name: d.Name, InputSchema: schema}
		if d.Description != "" {
			tp.Description = anthropic.String(d.Description)
		}
		out = append(out, anthropic.ToolUnionParam{OfTool: &tp})
	}
	return out, nil
}

// toClaudeSchema maps a JSON Schema object onto the SDK's ToolInputSchemaParam.
func toClaudeSchema(raw json.RawMessage) (anthropic.ToolInputSchemaParam, error) {
	var schema anthropic.ToolInputSchemaParam
	// The zero Type marshals as an absent key; set the SDK constant explicitly
	// so every tool carries "type":"object".
	schema.Type = schema.Type.Default()
	if len(raw) == 0 {
		return schema, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return schema, errors.New("not valid JSON")
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return schema, errors.New("schema must be a JSON object")
	}
	for key, val := range obj {
		switch key {
		case "type":
			if s, isStr := val.(string); !isStr || s != "object" {
				return schema, errors.New(`"type" must be "object"`)
			}
		case "properties":
			schema.Properties = val
		case "required":
			arr, isArr := val.([]any)
			if !isArr {
				return schema, errors.New(`"required" must be an array of strings`)
			}
			req := make([]string, 0, len(arr))
			for _, e := range arr {
				s, isStr := e.(string)
				if !isStr {
					return schema, errors.New(`"required" must be an array of strings`)
				}
				req = append(req, s)
			}
			schema.Required = req
		default:
			if schema.ExtraFields == nil {
				schema.ExtraFields = map[string]any{}
			}
			schema.ExtraFields[key] = val
		}
	}
	return schema, nil
}
