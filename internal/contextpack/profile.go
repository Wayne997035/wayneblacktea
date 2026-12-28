package contextpack

import (
	"slices"
	"sort"
)

// Profile selects how much context Assemble gathers. [F1224-555]
type Profile string

const (
	// ProfileFull is the zero value: every source, the caller's budget.
	ProfileFull Profile = ""
	// ProfileCompact is the context of a conversation turn.
	ProfileCompact Profile = "compact"
)

// CompactBudgetChars is the character budget of ProfileCompact. It is an
// extrapolated value, not one measured on this project. [F1224-555]
const CompactBudgetChars = 6000

// compactOrder lists the types ProfileCompact keeps; the later a type, the
// sooner it is dropped. A conversation has no task or project, but they are
// listed because an unlisted type disappears altogether, and the current task
// and project are always kept. [F1224-555]
var compactOrder = []string{TypeTask, TypeProject, TypeKnowledge, TypeAtom, TypeSession, TypeDecision}

// retrieves reports whether the source emitting typ is queried. [F1224-555]
func (p Profile) retrieves(typ string) bool {
	return p != ProfileCompact || slices.Contains(compactOrder, typ)
}

// budget is the character budget for a requested budget of chars. [F1224-555]
func (p Profile) budget(chars int) int {
	if p != ProfileCompact {
		return chars
	}
	return min(chars, CompactBudgetChars)
}

// arrange caps each type and orders the scored items for trimToBudget, which
// keeps a prefix. ProfileFull orders all items by score. ProfileCompact goes
// type by type in compactOrder; inside a type the higher score comes first and
// ties keep the retrieval order, which is the search rank or newest first.
// [F1224-556]
func (p Profile) arrange(items []Item) []Item {
	if p != ProfileCompact {
		items = capPerType(items)
		sort.SliceStable(items, func(i, j int) bool {
			return items[i].Score > items[j].Score
		})
		return items
	}
	out := make([]Item, 0, len(items))
	for _, typ := range compactOrder {
		var group []Item
		for _, it := range items {
			if it.Type == typ {
				group = append(group, it)
			}
		}
		sort.SliceStable(group, func(i, j int) bool {
			return group[i].Score > group[j].Score
		})
		out = append(out, group[:min(len(group), typeCap[typ])]...)
	}
	return out
}
