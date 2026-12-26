package perception

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// keyOrder reads one JSON object and returns its keys as written.
func keyOrder(t *testing.T, raw json.RawMessage) ([]string, map[string]json.RawMessage) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		t.Fatalf("not an object: %v", err)
	}
	var keys []string
	values := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("key: %v", err)
		}
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("value of %s: %v", key, err)
		}
		keys = append(keys, key)
		values[key] = v
	}
	return keys, values
}

// wantObject checks a closed object with these properties, all required, in
// this order.
func wantObject(t *testing.T, raw json.RawMessage, props ...string) map[string]json.RawMessage {
	t.Helper()
	_, obj := keyOrder(t, raw)
	if string(obj["type"]) != `"object"` || string(obj["additionalProperties"]) != "false" {
		t.Errorf("object = %s, want a closed object", raw)
	}
	var required []string
	if err := json.Unmarshal(obj["required"], &required); err != nil || !slices.Equal(required, props) {
		t.Errorf("required = %s, want %v", obj["required"], props)
	}
	keys, values := keyOrder(t, obj["properties"])
	if !slices.Equal(keys, props) {
		t.Errorf("properties = %v, want %v", keys, props)
	}
	return values
}

// [F1224-581] "answer" is written first so a cut off reply still has it, and no
// keyword the API cannot enforce is used.
func TestReport_Schema(t *testing.T) {
	raw := Schema()
	if !json.Valid(raw) {
		t.Fatalf("not JSON: %s", raw)
	}
	props := wantObject(t, raw, "answer", "text", "entities", "uncertainty")
	for name, want := range map[string]string{
		"answer":      `{"type":"string"}`,
		"text":        `{"type":"array","items":{"type":"string"}}`,
		"uncertainty": `{"type":"array","items":{"type":"string"}}`,
	} {
		if string(props[name]) != want {
			t.Errorf("%s = %s, want %s", name, props[name], want)
		}
	}
	_, entities := keyOrder(t, props["entities"])
	item := wantObject(t, entities["items"], "name", "basis")
	if got, want := string(item["basis"]), `{"type":"string","enum":["code","label","appearance"]}`; got != want {
		t.Errorf("basis = %s, want %s", got, want)
	}
	for _, word := range []string{"maxItems", "maxLength", "minimum"} {
		if strings.Contains(string(raw), word) {
			t.Errorf("schema uses %s", word)
		}
	}
}
