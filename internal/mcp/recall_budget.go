package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
)

// recallRuneBudget caps the whole recall response, counted in runes of the
// compact JSON encoding jsonText produces (server.go: json.Marshal). It is the
// same ceiling list tools use (list_budget.go) because the failure it guards
// against is the same: a client rejecting an oversized tool result whole.
//
// Unlike truncateListByRuneBudget there is NO keep-the-first-row exemption:
// that exemption exists so a paginated list always makes progress, and recall
// has no pagination. A single row larger than the budget is dropped and
// reported in the notice.
const recallRuneBudget = listRuneBudget

// Indexes into the omitted-row counters; the order is also the tie-break order
// (later wins) and the order the notice prints.
const (
	recallBranchEpisodic = iota
	recallBranchKnowledge
	recallBranchDecisions
	recallBranchProcedural
	recallBranchAtoms
	recallBranchCount
)

// recallRunes is the only place recall counts size: runes, never bytes, so a
// CJK response is not over-truncated to a third of the budget.
func recallRunes(b []byte) int {
	return utf8.RuneCount(b)
}

// recallSlot addresses one branch value inside the response map.
type recallSlot struct {
	idx       int
	container map[string]any
	key       string
}

// dropLastRow removes the final row of a typed slice. It re-slices only; the
// rows themselves are never touched.
func dropLastRow[T any](rows []T) ([]T, bool) {
	if len(rows) == 0 {
		return rows, false
	}
	return rows[:len(rows)-1], true
}

// recallRowCount reports how many rows a branch value holds and whether its
// dynamic type is one enforceRecallRuneBudget knows how to trim row by row.
func recallRowCount(v any) (n int, known bool) {
	switch x := v.(type) {
	case []any:
		return len(x), true
	case []recallKnowledgeItem:
		return len(x), true
	case []recallDecisionItem:
		return len(x), true
	case []procedural.ProceduralMemory:
		return len(x), true
	case []recallAtomItem:
		return len(x), true
	}
	rv := reflect.ValueOf(v)
	switch {
	case !rv.IsValid():
		return 0, false
	case rv.Kind() == reflect.Slice:
		return rv.Len(), false
	default:
		return 1, false
	}
}

// dropLastRecallRow trims the last row of a branch value of a known type.
func dropLastRecallRow(v any) any {
	switch x := v.(type) {
	case []any:
		out, _ := dropLastRow(x)
		return out
	case []recallKnowledgeItem:
		out, _ := dropLastRow(x)
		return out
	case []recallDecisionItem:
		out, _ := dropLastRow(x)
		return out
	case []procedural.ProceduralMemory:
		out, _ := dropLastRow(x)
		return out
	case []recallAtomItem:
		out, _ := dropLastRow(x)
		return out
	}
	return []any{}
}

// recallBudgetNotice builds the truncation notice from constants and integers
// only; it never carries any stored text.
func recallBudgetNotice(maxRunes int, omitted [recallBranchCount]int) string {
	return fmt.Sprintf("recall response exceeded %d runes; omitted rows: "+
		"episodic=%d knowledge=%d decisions=%d procedural=%d atoms=%d; "+
		"narrow the query or use search_knowledge/list_decisions/search_atoms/query_procedural for the full rows",
		maxRunes,
		omitted[recallBranchEpisodic], omitted[recallBranchKnowledge], omitted[recallBranchDecisions],
		omitted[recallBranchProcedural], omitted[recallBranchAtoms])
}

// recallSlotSize is the rune size of one branch value's encoding; a value that
// cannot be encoded sorts as the largest so it is dropped first.
func recallSlotSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return math.MaxInt
	}
	return recallRunes(b)
}

// recallBuildSlots collects the addressable branch values of out in tie-break
// order. The semantic map is copied so the caller's map is never mutated; a
// semantic value of unknown shape is replaced by two empty branches and counted
// once under knowledge (fail closed).
func recallBuildSlots(out map[string]any, omitted *[recallBranchCount]int) []recallSlot {
	var slots []recallSlot
	add := func(idx int, container map[string]any, key string) {
		if _, ok := container[key]; ok {
			slots = append(slots, recallSlot{idx: idx, container: container, key: key})
		}
	}
	add(recallBranchEpisodic, out, "episodic")
	if sem, ok := out["semantic"].(map[string]any); ok {
		semCopy := make(map[string]any, len(sem))
		for k, v := range sem {
			semCopy[k] = v
		}
		out["semantic"] = semCopy
		add(recallBranchKnowledge, semCopy, "knowledge")
		add(recallBranchDecisions, semCopy, "decisions")
	} else if raw, present := out["semantic"]; present {
		n, _ := recallRowCount(raw)
		omitted[recallBranchKnowledge] += n
		out["semantic"] = map[string]any{"knowledge": []any{}, "decisions": []any{}}
	}
	add(recallBranchProcedural, out, "procedural")
	add(recallBranchAtoms, out, "atoms")
	return slots
}

// recallPickVictim returns the index of the slot with the largest encoding that
// still holds rows (ties: the later slot), or -1 when no slot has rows.
func recallPickVictim(slots []recallSlot) int {
	victim, victimSize := -1, -1
	for i, sl := range slots {
		n, _ := recallRowCount(sl.container[sl.key])
		if n == 0 {
			continue
		}
		if size := recallSlotSize(sl.container[sl.key]); size >= victimSize {
			victim, victimSize = i, size
		}
	}
	return victim
}

// enforceRecallRuneBudget keeps the whole recall response within maxRunes.
//
// It always sets truncated_by_budget; only when rows were dropped does it add
// budget_notice. Rows are dropped whole, from the last row of whichever branch
// currently encodes largest (ties: the later branch), until the response,
// notice included, fits. A branch value of a dynamic type it does not know is
// dropped as a whole rather than passed through, so an unrecognised branch can
// never defeat the cap. Every pass removes at least one row or ends the loop.
func enforceRecallRuneBudget(result map[string]any, maxRunes int) map[string]any {
	// [F1203-73] aggregate response budget; unknown branch types fail closed.
	out := make(map[string]any, len(result)+2)
	for k, v := range result {
		out[k] = v
	}
	var omitted [recallBranchCount]int
	slots := recallBuildSlots(out, &omitted)

	setSignal := func() {
		total := 0
		for _, n := range omitted {
			total += n
		}
		out["truncated_by_budget"] = total > 0
		if total > 0 {
			out["budget_notice"] = recallBudgetNotice(maxRunes, omitted)
		}
	}

	for {
		setSignal()
		b, err := json.Marshal(out)
		if err == nil && recallRunes(b) <= maxRunes {
			return out
		}

		victim := recallPickVictim(slots)
		if victim < 0 {
			// Nothing left to drop yet still over budget (or unencodable):
			// empty every branch and stop.
			for _, sl := range slots {
				n, _ := recallRowCount(sl.container[sl.key])
				omitted[sl.idx] += n
				sl.container[sl.key] = []any{}
			}
			setSignal()
			return out
		}

		sl := slots[victim]
		v := sl.container[sl.key]
		if n, known := recallRowCount(v); known {
			omitted[sl.idx]++
			sl.container[sl.key] = dropLastRecallRow(v)
		} else {
			omitted[sl.idx] += n
			sl.container[sl.key] = []any{}
		}
	}
}
