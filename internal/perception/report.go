package perception

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Report is the fixed fields of what was seen in one picture, for one reply.
// The evidence class of each field is its name. It lives in memory only.
// [F1224-582]
type Report struct {
	Codes       []Code   `json:"codes"`       // sensor_observed: read by the decoder
	Text        []string `json:"text"`        // model_extracted: copied by the model
	Entities    []Entity `json:"entities"`    // model_inferred: recognised by the model
	Uncertainty []string `json:"uncertainty"` // what the model could not make out
}

// Entity is one thing the model recognised.
type Entity struct {
	Name  string `json:"name"`
	Basis string `json:"basis"`
}

// The bases of an entity, strongest first.
const (
	basisCode       = "code"       // a code's own content names it
	basisLabel      = "label"      // the name was read on it
	basisAppearance = "appearance" // it only looks like it
)

// The caps of the fields a model fills. [F1224-582]
const (
	maxTexts           = 20
	maxEntities        = 10
	maxUncertainties   = 5
	maxSentenceRunes   = 200
	maxEntityNameRunes = 120
)

// Empty is a report with nothing in it; its lists are sent as [], not null.
func Empty() Report {
	return Report{Codes: []Code{}, Text: []string{}, Entities: []Entity{}, Uncertainty: []string{}}
}

// errUnreadable carries nothing of the reply, which may quote the picture.
var errUnreadable = errors.New("perception: the reply is not the agreed JSON")

// reply is the JSON a model is asked for.
type reply struct {
	Answer      string   `json:"answer"`
	Text        []string `json:"text"`
	Entities    []Entity `json:"entities"`
	Uncertainty []string `json:"uncertainty"`
}

// Parse splits the reply of a model into the answer for the user and the
// fields. A cut off reply keeps its answer if that is whole, and a reply that
// is not an object at all is the answer. Codes is never filled here: the model
// has no way to add one. [F1224-582]
func Parse(output string) (string, Report, error) {
	trimmed := strings.TrimSpace(output)
	if !strings.HasPrefix(trimmed, "{") {
		return output, Empty(), nil
	}
	var in reply
	if err := json.Unmarshal([]byte(trimmed), &in); err != nil {
		in = reply{Answer: wholeAnswer(trimmed)}
	}
	if strings.TrimSpace(in.Answer) == "" {
		return "", Report{}, errUnreadable
	}
	r := Empty()
	r.Text = sentences(r.Text, in.Text, maxTexts)
	r.Uncertainty = sentences(r.Uncertainty, in.Uncertainty, maxUncertainties)
	for _, e := range in.Entities {
		name := clean(e.Name, maxEntityNameRunes)
		if name == "" || len(r.Entities) == maxEntities {
			continue
		}
		// The grade is ours to give: nothing was read off a label when no text was.
		basis := strings.ToLower(e.Basis)
		if basis != basisCode && (basis != basisLabel || len(r.Text) == 0) {
			basis = basisAppearance
		}
		r.Entities = append(r.Entities, Entity{Name: name, Basis: basis})
	}
	sortByBasis(r.Entities)
	return in.Answer, r, nil
}

// wholeAnswer is the "answer" string of a cut off object, "" when it was cut
// too.
func wholeAnswer(object string) string {
	dec := json.NewDecoder(bytes.NewReader([]byte(object)))
	if _, err := dec.Token(); err != nil {
		return ""
	}
	for {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return ""
		}
		if key == "answer" {
			var answer string
			if err := json.Unmarshal(value, &answer); err != nil {
				return ""
			}
			return answer
		}
	}
}

// sentences appends the non-empty items of in, cleaned, up to limit of them.
func sentences(out, in []string, limit int) []string {
	for _, s := range in {
		if s = clean(s, maxSentenceRunes); s != "" && len(out) < limit {
			out = append(out, s)
		}
	}
	return out
}

func sortByBasis(entities []Entity) {
	rank := map[string]int{basisCode: 0, basisLabel: 1, basisAppearance: 2}
	slices.SortStableFunc(entities, func(a, b Entity) int { return cmp.Compare(rank[a.Basis], rank[b.Basis]) })
}

// DemoteCodeBasis is for a picture no code was read from: nothing can be named
// by a code, so those entities only look like it, and they move down. The
// entities of the report it was copied from are left alone. [F1224-583]
func (r *Report) DemoteCodeBasis() {
	entities := slices.Clone(r.Entities)
	for i := range entities {
		if entities[i].Basis == basisCode {
			entities[i].Basis = basisAppearance
		}
	}
	sortByBasis(entities)
	r.Entities = entities
}

// schema is written out as text because the order of its keys is the order the
// model writes in: "answer" first, so a cut off reply still has it, and "name"
// before "basis", so the last property of an entity is the short one. No
// maxItems or maxLength: the API does not enforce them, the caps are ours.
// [F1224-581]
const schema = `{"type":"object","properties":{` +
	`"answer":{"type":"string"},` +
	`"text":{"type":"array","items":{"type":"string"}},` +
	`"entities":{"type":"array","items":{"type":"object","properties":{` +
	`"name":{"type":"string"},` +
	`"basis":{"type":"string","enum":["code","label","appearance"]}},` +
	`"required":["name","basis"],"additionalProperties":false}},` +
	`"uncertainty":{"type":"array","items":{"type":"string"}}},` +
	`"required":["answer","text","entities","uncertainty"],"additionalProperties":false}`

// Schema is the JSON schema of the reply to a message with a picture.
// [F1224-581]
func Schema() json.RawMessage { return json.RawMessage(schema) }
