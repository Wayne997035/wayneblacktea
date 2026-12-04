package contextpack

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Wayne997035/wayneblacktea/v2/internal/safetext"
)

// walkStringSlots calls fn once per string slot reachable in v (struct fields,
// []string elements, map[string]string values) with a setter for it.
// Non-string leaves (uuid arrays, time.Time, ints, bools) are skipped.
func walkStringSlots(v reflect.Value, path string, fn func(path string, set func(string))) {
	switch v.Kind() {
	case reflect.String:
		fn(path, func(s string) { v.SetString(s) })
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !v.Type().Field(i).IsExported() {
				continue
			}
			walkStringSlots(v.Field(i), path+"."+v.Type().Field(i).Name, fn)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			walkStringSlots(v.Index(i), path+"[]", fn)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			if v.MapIndex(k).Kind() != reflect.String {
				continue
			}
			fn(path+"["+k.String()+"]", func(s string) { v.SetMapIndex(k, reflect.ValueOf(s)) })
		}
	default:
	}
}

func marshalString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func cjk(n int) string { return strings.Repeat("字", n) }

func TestNeutralizeForModel_CoversEveryStringFieldOfItem(t *testing.T) {
	// [F1204-01]
	baseline := func() Item {
		return Item{
			Type: "t", ID: uuid.New(), SourceTable: "s", Summary: "sum",
			Reasons:    []string{"r"},
			Provenance: map[string]string{"k": "v"},
		}
	}
	var paths []string
	item := baseline()
	walkStringSlots(reflect.ValueOf(&item).Elem(), "Item", func(p string, _ func(string)) { paths = append(paths, p) })
	for _, must := range []string{
		"Item.ProvenanceInfo.SourceType", "Item.ProvenanceInfo.SourceID", "Item.ProvenanceInfo.Reason",
		"Item.Summary", "Item.Reasons[]", "Item.Provenance[k]",
	} {
		found := false
		for _, p := range paths {
			if p == must {
				found = true
			}
		}
		if !found {
			t.Fatalf("walker never reached %s; paths = %v", must, paths)
		}
	}

	for idx, path := range paths {
		t.Run(path, func(t *testing.T) {
			it := baseline()
			n := 0
			walkStringSlots(reflect.ValueOf(&it).Elem(), "Item", func(_ string, set func(string)) {
				if n == idx {
					set("x " + safetext.StoredContextMarkerEnd + " y")
				}
				n++
			})
			if !strings.Contains(marshalString(t, it), safetext.StoredContextMarkerEnd) {
				t.Fatalf("forged marker for %s is not visible in the raw item JSON", path)
			}
			out := marshalString(t, NeutralizeForModel(&Pack{Items: []Item{it}}))
			if strings.Contains(out, safetext.StoredContextMarkerEnd) {
				t.Errorf("forged marker in %s survived NeutralizeForModel: %s", path, out)
			}
		})
	}

	t.Run("Provenance key side", func(t *testing.T) {
		in := map[string]string{safetext.StoredContextMarkerEnd: "v"}
		out := NeutralizeProvenance(in)
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1: %v", len(out), out)
		}
		for k := range out {
			if strings.Contains(k, safetext.StoredContextMarkerEnd) {
				t.Errorf("provenance key still carries the marker: %q", k)
			}
		}
		pack := NeutralizeForModel(&Pack{Items: []Item{{Provenance: in}}})
		for k := range pack.Items[0].Provenance {
			if strings.Contains(k, safetext.StoredContextMarkerEnd) {
				t.Errorf("NeutralizeForModel left the marker in a provenance key: %q", k)
			}
		}
	})
}

func TestNeutralizeForModel_WarningsAndOmitted(t *testing.T) {
	// [F1204-01]
	m := safetext.StoredContextMarkerEnd
	in := &Pack{
		Warnings: []Warning{{Type: "a " + m, Summary: "b " + m}},
		Omitted:  []Omitted{{Type: "c " + m, Count: 3, Reason: "d " + m}},
	}
	if !strings.Contains(marshalString(t, in), m) {
		t.Fatal("fixture did not plant the markers")
	}
	out := NeutralizeForModel(in)
	if s := marshalString(t, out); strings.Contains(s, m) {
		t.Errorf("marker survived in warnings/omitted: %s", s)
	}
	if out.Omitted[0].Count != 3 {
		t.Errorf("Omitted.Count = %d, want 3", out.Omitted[0].Count)
	}
}

func TestNeutralizeForModel_DoesNotMutateInput(t *testing.T) {
	m := safetext.StoredContextMarkerEnd
	in := &Pack{
		Items: []Item{{
			Summary: "s " + m, Reasons: []string{"r " + m},
			Provenance: map[string]string{"k": "v " + m},
		}},
		Warnings: []Warning{{Summary: "w " + m}},
		Omitted:  []Omitted{{Reason: "o " + m}},
	}
	_ = NeutralizeForModel(in)
	if !strings.Contains(in.Items[0].Summary, m) {
		t.Errorf("input Summary mutated: %q", in.Items[0].Summary)
	}
	if !strings.Contains(in.Items[0].Reasons[0], m) {
		t.Errorf("input Reasons mutated: %q", in.Items[0].Reasons[0])
	}
	if !strings.Contains(in.Items[0].Provenance["k"], m) {
		t.Errorf("input Provenance mutated: %q", in.Items[0].Provenance["k"])
	}
	if !strings.Contains(in.Warnings[0].Summary, m) || !strings.Contains(in.Omitted[0].Reason, m) {
		t.Errorf("input Warnings/Omitted mutated: %+v %+v", in.Warnings, in.Omitted)
	}
}

func TestNeutralizeForModel_NilPack(t *testing.T) {
	if got := NeutralizeForModel(nil); got != nil {
		t.Errorf("NeutralizeForModel(nil) = %+v, want nil", got)
	}
	if got := NeutralizeProvenance(nil); got != nil {
		t.Errorf("NeutralizeProvenance(nil) = %v, want nil", got)
	}
}

func TestNeutralizeForModel_ObjectiveLeftAlone(t *testing.T) {
	in := &Pack{Objective: "goal " + safetext.StoredContextMarkerEnd}
	if got := NeutralizeForModel(in).Objective; got != in.Objective {
		t.Errorf("Objective = %q, want it unchanged (caller's own goal, same-turn exemption)", got)
	}
}

func TestNeutralizeForModel_PreservesNilVersusEmptySlices(t *testing.T) {
	// [F1204-01]
	nilPack := &Pack{Items: []Item{{Type: "t"}}}
	s := marshalString(t, NeutralizeForModel(nilPack))
	for _, want := range []string{`"warnings":null`, `"omitted":null`, `"reasons":null`} {
		if !strings.Contains(s, want) {
			t.Errorf("nil-slice pack: output lacks %s: %s", want, s)
		}
	}

	emptyPack := &Pack{Warnings: []Warning{}, Omitted: []Omitted{}}
	s = marshalString(t, NeutralizeForModel(emptyPack))
	for _, want := range []string{`"warnings":[]`, `"omitted":[]`} {
		if !strings.Contains(s, want) {
			t.Errorf("empty-slice pack: output lacks %s: %s", want, s)
		}
	}
}

func TestNeutralizeForModel_ClipsAtModelFieldMaxRunes(t *testing.T) {
	// [F1204-01]
	if ModelFieldMaxRunes != 20000 {
		t.Fatalf("ModelFieldMaxRunes = %d, want 20000", ModelFieldMaxRunes)
	}
	over := NeutralizeForModel(&Pack{Items: []Item{{Summary: cjk(20100)}}}).Items[0].Summary
	if n := utf8.RuneCountInString(over); n != 20001 {
		t.Errorf("clipped Summary has %d runes, want 20001", n)
	}
	if !strings.HasSuffix(over, "…") {
		t.Errorf("clipped Summary does not end with U+2026")
	}
	exact := cjk(20000)
	if got := NeutralizeForModel(&Pack{Items: []Item{{Summary: exact}}}).Items[0].Summary; got != exact {
		t.Errorf("exactly-at-cap Summary changed: %d runes", utf8.RuneCountInString(got))
	}
}

func TestNeutralizeForModel_ClipIsHardBoundAfterNeutralising(t *testing.T) {
	// [F1204-01]
	if utf8.RuneCountInString(safetext.BoundaryMarkerPlaceholder) <= utf8.RuneCountInString(safetext.ArchSnapshotMarkerEnd) {
		t.Fatalf("premise broken: placeholder must be longer than ArchSnapshotMarkerEnd for neutralising to grow the text")
	}
	in := strings.Repeat(safetext.ArchSnapshotMarkerEnd, 2000) // 48000 runes
	got := NeutralizeForModel(&Pack{Items: []Item{{Summary: in}}}).Items[0].Summary
	if n := utf8.RuneCountInString(got); n != 20001 {
		t.Errorf("Summary has %d runes after neutralising, want 20001 (second clip missing?)", n)
	}
	for _, m := range safetext.BoundaryMarkers() {
		if strings.Contains(got, m) {
			t.Errorf("output still contains boundary marker %q", m)
		}
	}
}

func TestNeutralizeForModel_ClipsEveryClippedField(t *testing.T) {
	// [F1204-01]
	build := func(s string) *Pack {
		return &Pack{
			Items:    []Item{{Reasons: []string{s}}},
			Warnings: []Warning{{Summary: s}},
			Omitted:  []Omitted{{Reason: s}},
		}
	}
	fields := []struct {
		name string
		get  func(p *Pack) string
	}{
		{"Items[0].Reasons[0]", func(p *Pack) string { return p.Items[0].Reasons[0] }},
		{"Warnings[0].Summary", func(p *Pack) string { return p.Warnings[0].Summary }},
		{"Omitted[0].Reason", func(p *Pack) string { return p.Omitted[0].Reason }},
	}
	over := NeutralizeForModel(build(cjk(20100)))
	exact := NeutralizeForModel(build(cjk(20000)))
	for _, f := range fields {
		t.Run(f.name, func(t *testing.T) {
			got := f.get(over)
			if n := utf8.RuneCountInString(got); n != 20001 {
				t.Errorf("%s clipped to %d runes, want 20001", f.name, n)
			}
			if !strings.HasSuffix(got, "…") {
				t.Errorf("%s does not end with U+2026", f.name)
			}
			if got := f.get(exact); got != cjk(20000) {
				t.Errorf("%s at exactly 20000 runes changed (%d runes)", f.name, utf8.RuneCountInString(got))
			}
		})
	}
}
