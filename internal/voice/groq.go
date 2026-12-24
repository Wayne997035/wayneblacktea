package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/httpguard"
)

const (
	groqEndpoint = "https://api.groq.com/openai/v1/audio/transcriptions"
	groqModel    = "whisper-large-v3-turbo"
	// groqTimeout bounds the whole call, body included. There is no retry.
	groqTimeout     = 15 * time.Second
	groqMaxResponse = 1 << 20

	// zhPrompt steers Whisper away from Simplified Chinese.
	zhPrompt = "以下是台灣使用者說的繁體中文,句子裡可能夾雜英文技術術語。"

	// Whisper's own no_speech_threshold and logprob_threshold defaults
	// (openai/whisper transcribe.py). [F1224-465]
	noSpeechThreshold = 0.6
	logprobThreshold  = -1.0
)

// providerError is a failed provider call. It holds a status code and a fixed
// reason, so nothing the provider sent can reach a log or a response.
type providerError struct {
	status int
	reason string
}

func (e *providerError) Error() string {
	return fmt.Sprintf("voice provider: status %d: %s", e.status, e.reason)
}

// Groq is the Transcriber backed by Groq's speech-to-text endpoint.
type Groq struct {
	apiKey   string
	endpoint string
	http     *http.Client
}

// NewGroq returns a Groq transcriber for apiKey.
func NewGroq(apiKey string) *Groq {
	client := httpguard.NewSafeHTTPClient()
	// Assigning Timeout alone leaves the 5s response-header timeout in place.
	httpguard.SetClientBudget(client, groqTimeout)
	// A redirect would carry the audio to another host.
	client.CheckRedirect = noRedirect
	return &Groq{apiKey: apiKey, endpoint: groqEndpoint, http: client}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// setEndpoint swaps the URL, used only by tests. The safe client refuses
// loopback addresses, so a plain one replaces it.
func (g *Groq) setEndpoint(u string) {
	g.endpoint = u
	g.http = &http.Client{Timeout: groqTimeout, CheckRedirect: noRedirect}
}

// Transcribe implements Transcriber. A clip with no human voice gives "".
// [F1224-461] [F1224-464] [F1224-465]
func (g *Groq) Transcribe(ctx context.Context, audio []byte, contentType, lang string) (string, error) {
	body, formType, err := groqForm(audio, contentType, lang)
	if err != nil {
		return "", &providerError{reason: "build_request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, body)
	if err != nil {
		return "", &providerError{reason: "build_request"}
	}
	req.Header.Set("Authorization", "Bearer "+g.apiKey)
	req.Header.Set("Content-Type", formType)

	resp, err := g.http.Do(req)
	if err != nil {
		return "", &providerError{reason: transportReason(err, "transport")}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", &providerError{status: resp.StatusCode, reason: "http_status"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, groqMaxResponse))
	if err != nil {
		return "", &providerError{status: resp.StatusCode, reason: "read_body"}
	}
	var out groqResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", &providerError{status: resp.StatusCode, reason: "invalid_json"}
	}
	if out.noSpeech() {
		return "", nil
	}
	return strings.TrimSpace(out.Text), nil
}

// transportReason tells a timeout apart from any other failure to get a reply.
func transportReason(err error, other string) string {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return other
}

// groqForm builds the multipart upload.
func groqForm(audio []byte, contentType, lang string) (*bytes.Buffer, string, error) {
	buf := &bytes.Buffer{}
	w := multipart.NewWriter(buf)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+audioFileName(contentType)+`"`)
	header.Set("Content-Type", contentType)
	file, err := w.CreatePart(header)
	if err != nil {
		return nil, "", fmt.Errorf("create file part: %w", err)
	}
	if _, err := file.Write(audio); err != nil {
		return nil, "", fmt.Errorf("write file part: %w", err)
	}
	fields := [][2]string{
		{"model", groqModel},
		{"language", lang},
		{"response_format", "verbose_json"},
		{"temperature", "0"},
	}
	if lang == "zh" {
		fields = append(fields, [2]string{"prompt", zhPrompt})
	}
	for _, f := range fields {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return nil, "", fmt.Errorf("write field %s: %w", f[0], err)
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", fmt.Errorf("close form: %w", err)
	}
	return buf, w.FormDataContentType(), nil
}

type groqResponse struct {
	Text     string `json:"text"`
	Segments []struct {
		NoSpeechProb float64 `json:"no_speech_prob"`
		AvgLogprob   float64 `json:"avg_logprob"`
	} `json:"segments"`
}

// noSpeech reports whether there are segments and every one is silence: high
// no-speech probability and low confidence in the words. [F1224-465]
func (r groqResponse) noSpeech() bool {
	for _, s := range r.Segments {
		if s.NoSpeechProb <= noSpeechThreshold || s.AvgLogprob > logprobThreshold {
			return false
		}
	}
	return len(r.Segments) > 0
}
