package perception

import "encoding/json"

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
