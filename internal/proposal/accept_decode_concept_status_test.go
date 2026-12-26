package proposal

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// [F1224-691] Only the two statuses the weekly review may propose are accepted,
// and a refusal never echoes what it received.
func TestDecodeConceptStatusPayload(t *testing.T) {
	t.Parallel()
	const conceptID = "7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11"
	valid := `{"source_entity_id":"` + conceptID + `","title":"遺忘曲線","new_status":"mastered","review_count":12}`

	id, p, err := DecodeConceptStatusPayload([]byte(valid))
	if err != nil {
		t.Fatalf("DecodeConceptStatusPayload: %v", err)
	}
	want := ConceptStatusPayload{
		SourceEntityID: conceptID, Title: "遺忘曲線", NewStatus: ConceptStatusMastered, ReviewCount: 12,
	}
	if id != uuid.MustParse(conceptID) || p != want {
		t.Errorf("got id %s payload %+v, want %s %+v", id, p, conceptID, want)
	}
	notHelpful := strings.Replace(valid, `"mastered"`, `"not_helpful"`, 1)
	if _, p, err := DecodeConceptStatusPayload([]byte(notHelpful)); err != nil || p.NewStatus != ConceptStatusNotHelpful {
		t.Errorf("not_helpful: status %q err %v", p.NewStatus, err)
	}

	cases := []struct {
		name, payload, wantText, mustNotContain string
	}{
		{"not json", `{oops`, "decoding concept_status payload", ""},
		{"numeric id", `{"source_entity_id":7,"new_status":"mastered"}`, "decoding concept_status payload", ""},
		{
			"not a uuid", `{"source_entity_id":"zzz-secret","new_status":"mastered"}`,
			"concept_status payload has an invalid concept id", "zzz-secret",
		},
		{
			"active", `{"source_entity_id":"` + conceptID + `","new_status":"active"}`,
			"concept_status payload has an unknown status", "active",
		},
		{
			"no status", `{"source_entity_id":"` + conceptID + `"}`,
			"concept_status payload has an unknown status", conceptID,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := DecodeConceptStatusPayload([]byte(tc.payload))
			if err == nil {
				t.Fatalf("decoding %s succeeded, want an error", tc.payload)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not contain %q", err, tc.wantText)
			}
			if tc.mustNotContain != "" && strings.Contains(err.Error(), tc.mustNotContain) {
				t.Errorf("error %q echoes %q", err, tc.mustNotContain)
			}
		})
	}
}
