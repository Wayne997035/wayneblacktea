package contextpack

import "time"

// ContextLayer ranks how hard an Item is to evict from a context pack. Lower
// is harder to evict (spec 12_CONTEXT_COMPILER.md L0-L5). [F1127-50]
type ContextLayer int

const (
	// ContextLayerHardPolicy is L0: stable identity and hard policy. No Item
	// type maps here today.
	ContextLayerHardPolicy ContextLayer = 0
	// ContextLayerObjectiveState is L1: current objective and work state.
	ContextLayerObjectiveState ContextLayer = 1
	// ContextLayerDirectlyRelevant is L2: directly relevant decisions, rules,
	// procedures and skills.
	ContextLayerDirectlyRelevant ContextLayer = 2
	// ContextLayerWorldState is L3: world state and current observations. No
	// Item type maps here today.
	ContextLayerWorldState ContextLayer = 3
	// ContextLayerSupportingKnowledge is L4: supporting knowledge and outcomes.
	ContextLayerSupportingKnowledge ContextLayer = 4
	// ContextLayerBroadRetrieval is L5: optional broad retrieval. Reserved; no
	// Item is tagged with it yet.
	ContextLayerBroadRetrieval ContextLayer = 5
)

// ItemProvenance is the typed provenance of one Item. It sits next to, and
// never replaces, the free-form Item.Provenance map. [F1127-51]
//
// Known limitation: the domain rows behind an Item expose a single timestamp,
// so ObservedAt, CreatedAt and UpdatedAt all carry that same value rather than
// three independent ones.
type ItemProvenance struct {
	SourceType string       `json:"source_type"`
	SourceID   string       `json:"source_id"`
	ObservedAt time.Time    `json:"observed_at"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
	Stale      bool         `json:"stale"`
	Reason     string       `json:"reason"`
	Layer      ContextLayer `json:"layer"`
}

// layerForType maps an Item.Type to its ContextLayer. Pure and deterministic;
// an unknown type falls to the weakest layer in use rather than to L0, which
// would make it unevictable. [F1127-50]
func layerForType(t string) ContextLayer {
	switch t {
	case TypeTask, TypeProject, TypeSession:
		return ContextLayerObjectiveState
	case TypeDecision, TypeRule, TypeProcedure, TypeSkill:
		return ContextLayerDirectlyRelevant
	default: // TypeKnowledge, TypeAtom, TypeOutcome, TypeReflection
		return ContextLayerSupportingKnowledge
	}
}

// newItemProvenance builds the typed provenance from the real timestamp the
// constructor holds. Stale uses the same cutoff as isRecent. [F1127-51]
func newItemProvenance(itemType, id, sourceTable string, t time.Time) ItemProvenance {
	return ItemProvenance{
		SourceType: itemType,
		SourceID:   id,
		ObservedAt: t,
		CreatedAt:  t,
		UpdatedAt:  t,
		Stale:      time.Since(t) >= recentWindow,
		Reason:     "retrieved from " + sourceTable,
		Layer:      layerForType(itemType),
	}
}
