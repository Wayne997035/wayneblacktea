package llm

import (
	"encoding/json"
	"testing"
)

const (
	respReadFence    = "```"
	respReadObjA1    = `{"a":1}`
	respReadFenceObj = respReadFence + "json\n" + respReadObjA1 + "\n" + respReadFence
)

// [F1211-02]
func TestExtractJSON_FenceThenProse(t *testing.T) {
	raw := respReadFenceObj + "\n\n**Rationale:**\n- x {y}"
	if got := ExtractJSON(raw); got != respReadObjA1 {
		t.Errorf("ExtractJSON = %q, want %q", got, respReadObjA1)
	}
	var v map[string]int
	if err := UnmarshalModelJSON(raw, &v); err != nil || v["a"] != 1 {
		t.Errorf("UnmarshalModelJSON err=%v v=%v", err, v)
	}
}

// [F1211-03]
func TestExtractJSON_FencedArray(t *testing.T) {
	want := `[{"id":"1"}]`
	raw := respReadFence + "json\n" + want + "\n" + respReadFence
	if got := ExtractJSON(raw); got != want {
		t.Errorf("ExtractJSON = %q, want %q", got, want)
	}
	var v []map[string]string
	if err := UnmarshalModelJSON(raw, &v); err != nil || len(v) != 1 || v[0]["id"] != "1" {
		t.Errorf("UnmarshalModelJSON err=%v v=%v", err, v)
	}
}

// [F1211-03]
func TestExtractJSON_BareFence(t *testing.T) {
	raw := respReadFence + "\n" + respReadObjA1 + "\n" + respReadFence
	if got := ExtractJSON(raw); got != respReadObjA1 {
		t.Errorf("ExtractJSON = %q, want %q", got, respReadObjA1)
	}
}

// [F1211-03]
func TestExtractJSON_CRLF(t *testing.T) {
	raw := "\r\n  " + respReadFence + "json\r\n" + respReadObjA1 + "\r\n" + respReadFence + "\r\n"
	if got := ExtractJSON(raw); got != respReadObjA1 {
		t.Errorf("ExtractJSON = %q, want %q", got, respReadObjA1)
	}
}

// [F1211-03] The BOM is built from a rune; a literal BOM in Go source is a
// compile error.
func TestExtractJSON_BOMBeforeFence(t *testing.T) {
	raw := string(rune(0xFEFF)) + respReadFenceObj
	if got := ExtractJSON(raw); got != respReadObjA1 {
		t.Errorf("ExtractJSON = %q, want %q", got, respReadObjA1)
	}
}

// [F1211-04] Without a fence the bytes come back untouched, whitespace included.
func TestExtractJSON_NoFence(t *testing.T) {
	for _, raw := range []string{respReadObjA1, `[1]`, "  \n" + respReadObjA1 + "\n", "Sorry", ""} {
		if got := ExtractJSON(raw); got != raw {
			t.Errorf("ExtractJSON(%q) = %q, want unchanged", raw, got)
		}
	}
}

// [F1211-04] Trailing text after a bare value is still an error, exactly as
// json.Unmarshal reports it.
func TestExtractJSON_NoFenceTrailingStillErrors(t *testing.T) {
	raw := respReadObjA1 + " trailing"
	var got, want map[string]int
	gotErr := UnmarshalModelJSON(raw, &got)
	wantErr := json.Unmarshal([]byte(raw), &want)
	if gotErr == nil || wantErr == nil {
		t.Fatalf("expected both to fail: got=%v want=%v", gotErr, wantErr)
	}
	if gotErr.Error() != wantErr.Error() {
		t.Errorf("error text changed: got %q want %q", gotErr, wantErr)
	}
}

// [F1211-04]
func TestExtractJSON_BackticksInString(t *testing.T) {
	raw := `{"c":"x ` + respReadFence + ` y"}`
	if got := ExtractJSON(raw); got != raw {
		t.Errorf("ExtractJSON = %q, want unchanged", got)
	}
	var v map[string]string
	if err := UnmarshalModelJSON(raw, &v); err != nil || v["c"] != "x "+respReadFence+" y" {
		t.Errorf("UnmarshalModelJSON err=%v v=%v", err, v)
	}
}

// [F1211-05] A fence inside a JSON string value must not end the value.
func TestExtractJSON_BackticksInFencedString(t *testing.T) {
	raw := respReadFence + "json\n" + `{"c":"a ` + respReadFence + ` b"}` + "\n" + respReadFence + "\ntail"
	var v map[string]string
	if err := UnmarshalModelJSON(raw, &v); err != nil {
		t.Fatalf("UnmarshalModelJSON: %v", err)
	}
	if want := "a " + respReadFence + " b"; v["c"] != want {
		t.Errorf("c = %q, want %q", v["c"], want)
	}
}

// [F1211-05] A value cut off inside the fence must error and leave v untouched.
func TestExtractJSON_FencedTruncatedErrors(t *testing.T) {
	raw := respReadFence + "json\n" + `{"a":`
	v := map[string]int{"keep": 7}
	if err := UnmarshalModelJSON(raw, &v); err == nil {
		t.Fatal("expected error for truncated fenced JSON")
	}
	if len(v) != 1 || v["keep"] != 7 {
		t.Errorf("v was modified: %v", v)
	}
}

// [F1211-06]
func TestUnmarshalModelJSON_NotJSONErrors(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"prose", "Sorry"},
		{"fenced prose", respReadFence + "\nhello\n" + respReadFence},
		{"empty", ""},
		{"whitespace", " \n\t "},
		{"fence only", respReadFence},
		{"fence lang only", respReadFence + "json\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var v map[string]any
			if err := UnmarshalModelJSON(tc.raw, &v); err == nil {
				t.Errorf("UnmarshalModelJSON(%q) = nil error, v=%v", tc.raw, v)
			}
		})
	}
}
