package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v3/internal/capability"
	"github.com/Wayne997035/wayneblacktea/v3/internal/llm"
	"github.com/Wayne997035/wayneblacktea/v3/internal/policy"
)

// Intent is one tool call the model asked for. Name and Args are untrusted.
// [F1224-25]
type Intent struct {
	Name string
	Args json.RawMessage
}

// Observation is the result of an earlier tool call, fed back to the model.
// Capability is empty for the "not run" note. [F1224-25]
type Observation struct {
	Capability string
	Status     string
	Text       string
}

// CapabilityRecord is one Gateway outcome and the turn that asked for it.
// [F1224-231]
type CapabilityRecord struct {
	Turn    int
	Outcome capability.Outcome
}

// statusNotRun marks the note about the tool calls a turn did not execute.
const statusNotRun = "not_run"

// Prefixes that keep the two kinds of duplicate-guard key apart. [F1224-26]
const (
	outputKeyPrefix = "output\x00"
	intentKeyPrefix = "intent\x00"
)

// toolDefs turns capability declarations into the tools a model is offered.
func toolDefs(inv CapabilityInvoker) []llm.ToolDef {
	if inv == nil {
		return nil
	}
	var tools []llm.ToolDef
	for _, d := range inv.Declarations() {
		tools = append(tools, llm.ToolDef{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema})
	}
	return tools
}

// dupGuard counts consecutive turns with the same key. [F1224-26]
type dupGuard struct {
	last string
	run  int
}

// observe records key and returns how many times in a row it has been seen.
func (g *dupGuard) observe(key string) int {
	if g.run > 0 && key == g.last {
		g.run++
	} else {
		g.run = 1
	}
	g.last = key
	return g.run
}

// intentKey is the duplicate-guard key of a tool call: its name and the
// canonical form of its arguments. [F1224-26]
func intentKey(in Intent) string {
	return intentKeyPrefix + in.Name + "\x00" + canonicalArgs(in.Args)
}

// canonicalArgs re-encodes raw with sorted object keys and exact numbers. Input
// that is not exactly one JSON value is its own canonical form.
func canonicalArgs(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(raw)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return string(raw)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// awaitingApproval reports whether the latest outcome waits for the user, and
// the sentence to answer with. [F1224-302]
func awaitingApproval(run Run) (string, bool) {
	out := run.Capabilities[len(run.Capabilities)-1].Outcome
	return out.Evidence, out.Decision == policy.RequireConfirmation
}

// invokeIntent runs the first intent of a turn through the Gateway, records the
// outcome on run and returns obs with what the model should see next. The other
// intents are not run. [F1224-29] [F1224-233]
func invokeIntent(
	ctx context.Context, caps CapabilityInvoker, run *Run, turn int, turnID uuid.UUID,
	intents []Intent, obs []Observation,
) []Observation {
	out := caps.Invoke(ctx, capability.Invocation{
		RunID:     run.ID,
		TurnID:    &turnID,
		Principal: policy.Principal{Kind: run.Principal.Kind, ID: run.Principal.ID},
		Name:      intents[0].Name,
		Args:      intents[0].Args,

		PresenceSessionID: run.PresenceSessionID,
	})
	run.Capabilities = append(run.Capabilities, CapabilityRecord{Turn: turn, Outcome: out})
	// [F1224-233] Only a non-read that really ran counts as a write.
	if out.EffectClass != policy.EffectRead && out.Status == capability.StatusExecuted {
		run.HadCapabilityWrite = true
	}
	// Only the Gateway's own normalised name and evidence, never the model's.
	obs = append(obs, Observation{Capability: out.Capability, Status: string(out.Status), Text: out.Evidence})
	if n := len(intents) - 1; n > 0 {
		obs = append(obs, Observation{
			Status: statusNotRun,
			Text:   fmt.Sprintf("%d more tool call(s) were not run; only one runs per turn", n),
		})
	}
	return obs
}
