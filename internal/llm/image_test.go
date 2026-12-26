package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

func testJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

// userContent is the content of the single user message of a captured body.
func userContent(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	msgs := bodyArray(t, body, "messages")
	if len(msgs) != 1 {
		t.Fatalf("messages = %d, want 1", len(msgs))
	}
	msg, _ := msgs[0].(map[string]any)
	var out []map[string]any
	for _, b := range bodyArray(t, msg, "content") {
		blk, _ := b.(map[string]any)
		out = append(out, blk)
	}
	return out
}

// wantJPEGBlock checks blk is a base64 image block holding data.
func wantJPEGBlock(t *testing.T, blk map[string]any, data []byte) {
	t.Helper()
	source, _ := blk["source"].(map[string]any)
	if blk["type"] != "image" || source["type"] != "base64" || source["media_type"] != "image/jpeg" {
		t.Fatalf("block = %v, want a base64 jpeg image", blk["type"])
	}
	encoded, _ := source["data"].(string)
	if got, err := base64.StdEncoding.DecodeString(encoded); err != nil || !bytes.Equal(got, data) {
		t.Errorf("image data does not decode back to the sent bytes (err=%v)", err)
	}
}

// [F1224-537] The picture travels between the two fence markers, before the
// question; without a picture the request holds one unfenced text block.
func TestClaudeProvider_Generate_ImageFenced(t *testing.T) {
	ok := genResponse([]map[string]any{{"type": "text", "text": "x"}}, "end_turn")
	srv, capt := newGenServer(t, 200, ok)
	c := newTestClaudeClient(srv.URL)
	data := testJPEG(t)

	req := GenerateRequest{User: "how much?", Image: &Image{MediaType: "image/jpeg", Data: data}}
	if _, err := c.Generate(context.Background(), req); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	blocks := userContent(t, capt.last(t))
	if len(blocks) != 3 {
		t.Fatalf("content = %d blocks, want 3: %v", len(blocks), blocks)
	}
	if blocks[0]["type"] != blockTypeText || blocks[0]["text"] != safetext.AttachedImageMarkerStart {
		t.Errorf("block 0 = %v, want the start marker", blocks[0])
	}
	wantJPEGBlock(t, blocks[1], data)
	wantText := safetext.AttachedImageMarkerEnd + "\n\nhow much?"
	if blocks[2]["type"] != blockTypeText || blocks[2]["text"] != wantText {
		t.Errorf("block 2 = %v, want %q", blocks[2], wantText)
	}

	if _, err := c.Generate(context.Background(), GenerateRequest{User: "how much?"}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	plain := userContent(t, capt.last(t))
	if len(plain) != 1 || plain[0]["type"] != blockTypeText || plain[0]["text"] != "how much?" {
		t.Errorf("content without a picture = %v, want one plain text block", plain)
	}
}

// [F1224-537] A provider that cannot send a picture must not send the text
// alone.
func TestOpenAIChat_RejectsImage(t *testing.T) {
	for _, p := range chatProviders(t) {
		t.Run(p.name, func(t *testing.T) {
			srv, capt := newGenServer(t, 200, chatOKBody)
			res, err := p.make(srv.URL).Generate(context.Background(),
				GenerateRequest{User: "u", Image: &Image{MediaType: "image/jpeg", Data: testJPEG(t)}})
			if err == nil {
				t.Fatal("err = nil, want a rejection")
			}
			var retry *Retryable
			if errors.As(err, &retry) {
				t.Errorf("error is *Retryable (%s), want a caller error", retry.Reason)
			}
			if res.ErrorClass != reasonInvalidRequest {
				t.Errorf("ErrorClass = %q, want %q", res.ErrorClass, reasonInvalidRequest)
			}
			if n := capt.count(); n != 0 {
				t.Errorf("sent %d requests, want 0", n)
			}
		})
	}
}
