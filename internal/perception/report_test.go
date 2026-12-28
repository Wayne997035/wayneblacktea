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

// [F1224-582] What is taken from a reply, how it is graded and capped, and what
// survives a cut off one.
func TestReport_Parse(t *testing.T) {
	parse := func(t *testing.T, output string) (string, Report) {
		t.Helper()
		answer, r, err := Parse(output)
		if err != nil {
			t.Fatalf("Parse(%q): %v", output, err)
		}
		return answer, r
	}
	encoded := func(t *testing.T, r Report) string {
		t.Helper()
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b)
	}
	const empty = `{"codes":[],"text":[],"entities":[],"uncertainty":[]}`
	wantFields := func(t *testing.T, output, answer, fields string) {
		t.Helper()
		got, r := parse(t, output)
		if got != answer {
			t.Errorf("answer = %q, want %q", got, answer)
		}
		if s := encoded(t, r); s != fields {
			t.Errorf("fields = %s, want %s", s, fields)
		}
	}

	t.Run("complete", func(t *testing.T) {
		wantFields(t, `{"answer":"oats","text":["500 g","a\nb",""],"entities":[{"name":"oats","basis":"label"},`+
			`{"name":" ","basis":"label"}],"uncertainty":["date"]}`, "oats",
			`{"codes":[],"text":["500 g","a b"],"entities":[{"name":"oats","basis":"label"}],"uncertainty":["date"]}`)
	})
	t.Run("basis", func(t *testing.T) {
		wantFields(t, `{"answer":"a","text":["t"],"entities":[{"name":"x","basis":"Label"},{"name":"y","basis":"guess"}]}`,
			"a", `{"codes":[],"text":["t"],"entities":[{"name":"x","basis":"label"},`+
				`{"name":"y","basis":"appearance"}],"uncertainty":[]}`)
	})
	t.Run("label without text", func(t *testing.T) {
		wantFields(t, `{"answer":"a","text":[""],"entities":[{"name":"x","basis":"label"}]}`, "a",
			`{"codes":[],"text":[],"entities":[{"name":"x","basis":"appearance"}],"uncertainty":[]}`)
	})
	t.Run("order", func(t *testing.T) {
		_, r := parse(t, `{"answer":"a","text":["t"],"entities":[{"name":"1","basis":"appearance"},`+
			`{"name":"2","basis":"label"},{"name":"3","basis":"code"},{"name":"4","basis":"appearance"},`+
			`{"name":"5","basis":"label"},{"name":"6","basis":"code"}]}`)
		var names strings.Builder
		for _, e := range r.Entities {
			names.WriteString(e.Name)
		}
		if names.String() != "362514" {
			t.Errorf("order = %s, want 362514", names.String())
		}
	})
	t.Run("caps", func(t *testing.T) {
		many := func(n int, item string) string {
			return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
		}
		long := func(n int) string { return `"` + strings.Repeat("a", n) + `"` }
		_, r := parse(t, `{"answer":"a","text":`+many(21, long(201))+
			`,"entities":`+many(11, `{"name":`+long(121)+`,"basis":"code"}`)+
			`,"uncertainty":`+many(6, long(201))+`}`)
		if len(r.Text) != 20 || len(r.Entities) != 10 || len(r.Uncertainty) != 5 {
			t.Fatalf("counts = %d %d %d, want 20 10 5", len(r.Text), len(r.Entities), len(r.Uncertainty))
		}
		for got, want := range map[string]int{r.Text[0]: 200, r.Entities[0].Name: 120, r.Uncertainty[0]: 200} {
			if got != strings.Repeat("a", want)+"…" {
				t.Errorf("item of %d runes, want %d and the mark", len([]rune(got)), want)
			}
		}
	})
	t.Run("cut off after the answer", func(t *testing.T) {
		wantFields(t, `{"answer":"done","text":["ha`, "done", empty)
		wantFields(t, `{"answer":"done"`, "done", empty)
	})
	t.Run("plain text", func(t *testing.T) {
		wantFields(t, "just words {", "just words {", empty)
	})
}

// [F1224-582] A reply without a whole answer is an error that repeats nothing of
// it.
func TestReport_ParseRefuses(t *testing.T) {
	for name, output := range map[string]string{
		"cut off in the answer": `{"answer":"SENTINEL-HALF`,
		"empty answer":          `{"answer":""}`,
		"no answer":             `{"text":["SENTINEL-HALF"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			answer, _, err := Parse(output)
			if err == nil || answer != "" || strings.Contains(err.Error(), "SENTINEL") {
				t.Errorf("answer = %q, err = %v, want an error without the reply", answer, err)
			}
		})
	}
}
