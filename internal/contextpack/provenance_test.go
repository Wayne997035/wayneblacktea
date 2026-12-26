package contextpack

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/atom"
	"github.com/Wayne997035/wayneblacktea/v2/internal/behaviorrule"
	"github.com/Wayne997035/wayneblacktea/v2/internal/db"
	"github.com/Wayne997035/wayneblacktea/v2/internal/outcome"
	"github.com/Wayne997035/wayneblacktea/v2/internal/procedural"
	"github.com/Wayne997035/wayneblacktea/v2/internal/reflection"
	"github.com/Wayne997035/wayneblacktea/v2/internal/skill"
	"github.com/Wayne997035/wayneblacktea/v2/internal/worksession"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestContextPack_LayerForType_CoversEveryTypeConstant compares layerForType
// with the complete table of g9:34, one row per Type* constant. [F1127-50]
func TestContextPack_LayerForType_CoversEveryTypeConstant(t *testing.T) {
	want := map[string]ContextLayer{
		TypeTask:       ContextLayerObjectiveState,
		TypeProject:    ContextLayerObjectiveState,
		TypeSession:    ContextLayerObjectiveState,
		TypeDecision:   ContextLayerDirectlyRelevant,
		TypeRule:       ContextLayerDirectlyRelevant,
		TypeProcedure:  ContextLayerDirectlyRelevant,
		TypeSkill:      ContextLayerDirectlyRelevant,
		TypeKnowledge:  ContextLayerSupportingKnowledge,
		TypeAtom:       ContextLayerSupportingKnowledge,
		TypeOutcome:    ContextLayerSupportingKnowledge,
		TypeReflection: ContextLayerSupportingKnowledge,
	}
	if len(want) != 11 {
		t.Fatalf("expected table of 11 Type constants, got %d", len(want))
	}
	for typ, layer := range want {
		t.Run(typ, func(t *testing.T) {
			if got := layerForType(typ); got != layer {
				t.Errorf("layerForType(%q) = %d, want %d", typ, got, layer)
			}
			if layerForType(typ) == ContextLayerHardPolicy {
				t.Errorf("layerForType(%q) is L0, no Type may be unevictable", typ)
			}
		})
	}
	t.Run("unknown type is not L0", func(t *testing.T) {
		if got := layerForType("no-such-type"); got == ContextLayerHardPolicy {
			t.Errorf("unknown type mapped to L0")
		}
	})
}

// TestContextPack_EveryItemHasTypedProvenance feeds each of the 12 itemFromX
// constructors a row with a fixed CreatedAt and checks the typed provenance.
// One row per constructor, named after it, so the sub-test count can be
// compared with `grep -c '^func itemFrom' retrieval.go`. [F1127-51]
func TestContextPack_EveryItemHasTypedProvenance(t *testing.T) {
	near := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second)
	pgTS := func(ts time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: ts, Valid: true} }

	cases := []struct {
		name  string
		typ   string
		build func(ts time.Time) Item
	}{
		{"itemFromTask", TypeTask, func(ts time.Time) Item {
			return itemFromTask(db.Task{ID: uuid.New(), Title: "t", CreatedAt: pgTS(ts)})
		}},
		{"itemFromProject", TypeProject, func(ts time.Time) Item {
			return itemFromProject(db.Project{ID: uuid.New(), Title: "p", CreatedAt: pgTS(ts)}, "repo")
		}},
		{"itemFromWorkSession", TypeSession, func(ts time.Time) Item {
			return itemFromWorkSession(&worksession.Session{
				ID: uuid.New(), Title: "w", CreatedAt: ts.Format(time.RFC3339),
			})
		}},
		{"itemFromDecision", TypeDecision, func(ts time.Time) Item {
			return itemFromDecision(db.Decision{ID: uuid.New(), Title: "d", Decision: "x", CreatedAt: pgTS(ts)})
		}},
		{"itemFromKnowledge", TypeKnowledge, func(ts time.Time) Item {
			return itemFromKnowledge(db.KnowledgeItem{ID: uuid.New(), Title: "k", Content: "c", CreatedAt: pgTS(ts)})
		}},
		{"itemFromAtom", TypeAtom, func(ts time.Time) Item {
			return itemFromAtom(atom.Atom{ID: uuid.New(), Content: "a", CreatedAt: ts})
		}},
		{"itemFromProcedural", TypeProcedure, func(ts time.Time) Item {
			return itemFromProcedural(procedural.ProceduralMemory{ID: uuid.New(), Title: "p", CreatedAt: ts})
		}},
		{"itemFromSkill", TypeSkill, func(ts time.Time) Item {
			it, err := itemFromSkill(&skill.Skill{ID: uuid.NewString(), Name: "s", CreatedAt: ts})
			if err != nil {
				t.Fatalf("itemFromSkill: %v", err)
			}
			return it
		}},
		{"itemFromOutcome", TypeOutcome, func(ts time.Time) Item {
			return itemFromOutcome(outcome.Outcome{ID: uuid.New(), Result: "failed", CreatedAt: ts})
		}},
		{"itemFromReflection", TypeReflection, func(ts time.Time) Item {
			return itemFromReflection(&reflection.Reflection{ID: uuid.New(), Summary: "r", CreatedAt: ts})
		}},
		{"itemFromBehaviorRule", TypeRule, func(ts time.Time) Item {
			return itemFromBehaviorRule(&behaviorrule.BehaviorRule{ID: uuid.New(), Condition: "c", Action: "a", CreatedAt: ts})
		}},
		{"itemFromSessionHandoff", TypeSession, func(ts time.Time) Item {
			return itemFromSessionHandoff(&db.SessionHandoff{ID: uuid.New(), Intent: "i", CreatedAt: pgTS(ts)})
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertTypedProvenance(t, tc.build(near), tc.typ, near, tc.name == "itemFromWorkSession")
			// The "old" fixture lives in this one sub-test body, not its own
			// t.Run, so the sub-test count stays equal to the constructor count.
			if tc.name == "itemFromTask" {
				old := time.Now().Add(-2 * recentWindow).UTC().Truncate(time.Second)
				oit := tc.build(old)
				if !oit.ProvenanceInfo.Stale {
					t.Error("Stale = false for a fixture older than recentWindow")
				}
				if oit.Provenance["recent"] == provTrue {
					t.Errorf("legacy Provenance[recent] = %q, want it not true", oit.Provenance["recent"])
				}
			}
		})
	}
}

// assertTypedProvenance checks the typed provenance of an item built from a
// fixture whose only timestamp is near (24h old, inside recentWindow).
func assertTypedProvenance(t *testing.T, it Item, wantType string, near time.Time, skipLegacyRecent bool) {
	t.Helper()
	pi := it.ProvenanceInfo
	if it.Type != wantType {
		t.Fatalf("Type = %q, want %q", it.Type, wantType)
	}
	for field, got := range map[string]time.Time{
		"ObservedAt": pi.ObservedAt, "CreatedAt": pi.CreatedAt, "UpdatedAt": pi.UpdatedAt,
	} {
		if !got.Equal(near) {
			t.Errorf("%s = %v, want fixture time %v", field, got, near)
		}
	}
	if pi.SourceType != it.Type {
		t.Errorf("SourceType = %q, want %q", pi.SourceType, it.Type)
	}
	if pi.SourceID == "" || pi.SourceID != it.ID.String() {
		t.Errorf("SourceID = %q, want Item.ID %q", pi.SourceID, it.ID)
	}
	if pi.Layer != layerForType(it.Type) {
		t.Errorf("Layer = %d, want %d", pi.Layer, layerForType(it.Type))
	}
	if pi.Reason == "" {
		t.Error("Reason is empty")
	}
	if pi.Stale {
		t.Error("Stale = true for a 24h-old fixture")
	}
	if !skipLegacyRecent && it.Provenance["recent"] != provTrue {
		t.Errorf("legacy Provenance[recent] = %q, want true (map must be unchanged)", it.Provenance["recent"])
	}
}

// [F1224-658] A creation time that cannot be read means an unknown age: the
// item is stale, carries no recent flag, and one warning names the session.
func TestItemFromWorkSession_UnreadableCreatedAtIsStale(t *testing.T) {
	// Not parallel: swaps slog.Default() for a capture logger.
	for name, createdAt := range map[string]string{"empty": "", "word": "yesterday"} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			id := uuid.New()
			it := itemFromWorkSession(&worksession.Session{ID: id, Title: "w", CreatedAt: createdAt})

			if !it.ProvenanceInfo.Stale {
				t.Error("Stale = false, want true")
			}
			if !it.ProvenanceInfo.CreatedAt.IsZero() {
				t.Errorf("CreatedAt = %v, want the zero time", it.ProvenanceInfo.CreatedAt)
			}
			if v, ok := it.Provenance["recent"]; ok {
				t.Errorf("Provenance[recent] = %q, want no key", v)
			}
			if n := strings.Count(buf.String(), "level=WARN"); n != 1 || !strings.Contains(buf.String(), id.String()) {
				t.Errorf("want one warning naming %s, got %d: %s", id, n, buf.String())
			}
		})
	}
}
