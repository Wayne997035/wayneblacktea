package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// sentBody runs one Generate against a fake API that answers reply and returns
// the raw request body.
func sentBody(t *testing.T, reply string, req GenerateRequest) ([]byte, GenerateResult, error) {
	t.Helper()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if body, err = io.ReadAll(io.LimitReader(r.Body, 1<<20)); err != nil {
			t.Errorf("read request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	client := anthropic.NewClient(option.WithAPIKey("test-key"), option.WithBaseURL(srv.URL))
	res, err := NewClaudeClientWithSDK(&client, "").Generate(context.Background(), req)
	return body, res, err
}

func replyWith(stop string) string {
	return `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5",` +
		`"content":[{"type":"text","text":"half an ans"}],"stop_reason":"` + stop + `",` +
		`"usage":{"input_tokens":3,"output_tokens":4}}`
}

type sentRequest struct {
	OutputConfig *struct {
		Format struct {
			Type   string         `json:"type"`
			Schema map[string]any `json:"schema"`
		} `json:"format"`
	} `json:"output_config"`
	Messages []struct {
		Content []map[string]any `json:"content"`
	} `json:"messages"`
}

func decodeSent(t *testing.T, body []byte) (sentRequest, map[string]any) {
	t.Helper()
	var req sentRequest
	var keys map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode: %v in %s", err, body)
	}
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return req, keys
}

const testSchema = `{"type":"object","properties":{"zeta":{"type":"string"},"alpha":{"type":"string"}}}`

func jpegWith(note string) *Image {
	return &Image{MediaType: "image/jpeg", Data: []byte("px"), Note: note}
}

// [F1224-581] The asked for reply shape and the decoder's note reach the API.
func TestClaudeProvider_Generate_JSONSchema(t *testing.T) {
	t.Run("schema and note", sendsSchemaAndNote)
	t.Run("neither", sendsNeither)
	t.Run("schema enforcement failed", discardsBrokenReply)
}

func sendsSchemaAndNote(t *testing.T) {
	t.Helper()
	body, res, err := sentBody(t, replyWith("end_turn"),
		GenerateRequest{User: "q", Image: jpegWith("NOTE"), JSONSchema: json.RawMessage(testSchema)})
	if err != nil || res.Text != "half an ans" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	req, _ := decodeSent(t, body)
	if req.OutputConfig == nil || req.OutputConfig.Format.Type != "json_schema" {
		t.Fatalf("output_config = %+v in %s", req.OutputConfig, body)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(testSchema), &want); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if !reflect.DeepEqual(req.OutputConfig.Format.Schema, want) {
		t.Errorf("schema = %v, want %v", req.OutputConfig.Format.Schema, want)
	}
	// Only the raw bytes show the order of the keys.
	if z, a := strings.Index(string(body), `"zeta"`), strings.Index(string(body), `"alpha"`); z < 0 || z > a {
		t.Errorf("zeta at %d, alpha at %d: the order of the schema is lost: %s", z, a, body)
	}
	blocks := req.Messages[0].Content
	if len(blocks) != 3 || blocks[1]["source"] == nil {
		t.Fatalf("blocks = %v", blocks)
	}
	if want := "NOTE\n" + safetext.AttachedImageMarkerEnd + "\n\nq"; blocks[2]["text"] != want {
		t.Errorf("third block = %q, want %q", blocks[2]["text"], want)
	}
}

func sendsNeither(t *testing.T) {
	t.Helper()
	body, _, err := sentBody(t, replyWith("end_turn"), GenerateRequest{User: "q", Image: jpegWith("")})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	req, keys := decodeSent(t, body)
	if _, ok := keys["output_config"]; ok {
		t.Errorf("output_config sent without a schema: %s", body)
	}
	if want := safetext.AttachedImageMarkerEnd + "\n\nq"; req.Messages[0].Content[2]["text"] != want {
		t.Errorf("third block = %q, want %q", req.Messages[0].Content[2]["text"], want)
	}
}

func discardsBrokenReply(t *testing.T) {
	t.Helper()
	_, res, err := sentBody(t, replyWith("schema_enforcement_failed"),
		GenerateRequest{User: "q", JSONSchema: json.RawMessage(testSchema)})
	var provErr *Retryable
	if !errors.As(err, &provErr) {
		t.Fatalf("err = %v, want a *Retryable", err)
	}
	if res.Text != "" || res.ErrorClass != "schema_enforcement_failed" || res.Usage.OutputTokens != 4 {
		t.Errorf("res = %+v, want no text, the error class and the usage", res)
	}
}
